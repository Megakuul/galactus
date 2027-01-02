// Package project implements core.Projects: project directories, git and
// GitHub. It is the only code that reads the GitHub token.
//
// Layout under cfg.ProjectsDir():
//
//	<slug>/repo.git                  bare repository, the source of truth
//	<slug>/sessions/<sessionID>/     one session's working tree
//	<slug>/snapshots/<sessionID>.git copy of that tree's object files (never mounted)
//
// repo.git mirrors GitHub: refs/remotes/origin/* are GitHub's branches,
// refs/heads/<default> follows origin's default branch, refs/heads/galactus/*
// are session branches collected from the checkouts, and
// refs/galactus/pushed/<branch> records what Galactus itself last pushed
// (the lease for force pushes).
//
// Session working trees are standalone clones of repo.git (their own .git
// directory, objects copied, not hardlinked), not `git worktree`s. A linked
// worktree keeps its index and HEAD inside repo.git and needs repo.git's
// object store, so a sandbox that shows the session only its directory could
// not commit, and one that mounted repo.git would let the agent write hooks
// and config that galactusd later executes with the token in reach. A
// standalone clone works with only its own directory mounted. Commits come
// back through a snapshot of the checkout's objects (snapshot.go).
//
// The checkout's .git is under the agent's control, and anything git reads
// from there (hooks, core.fsmonitor, filter drivers, ...) would run outside
// the sandbox, and alternates or symlinks there would reach other projects.
// So once a checkout exists Galactus never runs git with it as repository:
// refs are read in Go, objects are copied into a snapshot galactusd owns,
// and the indexView in instructions.go takes only an index copy and the
// working tree with its own git directory and config (list at the top of
// checkout.go). Files there
// are read and written through os.Root, so symlinks cannot reach outside the
// checkout. The GitHub token is only ever in the environment of git
// processes working on repo.git or the global config mirror.
package project

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/storage"
)

var secretFile = config.Secret

// Service implements core.Projects.
type Service struct {
	// GitHubAPI is the REST API base URL, GitHubGit the base of clone URLs
	// ("<GitHubGit>/owner/name.git"). Tests point them at fakes; any URL git
	// understands (also file://) works for GitHubGit.
	GitHubAPI string
	GitHubGit string
	// HTTPClient is used for the REST API.
	HTTPClient *http.Client
	// TokenSource, when set, supplies the GitHub token in place of the
	// configuration's github_token_file. It is asked at every operation, so
	// a token the owner enters in the console works without a restart.
	// "" means there is none.
	TokenSource func() (string, error)
	// TokenFor, when set, supplies the token for the repositories of one
	// GitHub user or organisation, in place of TokenSource, which is then
	// only the main token.
	TokenFor func(owner string) (string, error)
	// Apps, when set, are the GitHub Apps in use. One installed at an owner
	// is used for its repositories, unless a token is named for that owner.
	Apps AppStore
	apps appState
	// UserIdentity, when set, supplies the name and e-mail of commits made
	// for a user; empty values fall back to Identity.
	UserIdentity func(userID string) (name, email string)
	// Identity, when set, supplies the owner new repositories are created
	// under and the name and e-mail of commits, in place of the
	// configuration's github_owner, git_name and git_email. Asked at every
	// operation; an empty name or e-mail falls back to the configuration's.
	Identity func() (owner, name, email string)
	// CoAuthorEmail, when set, returns the address of Galactus's GitHub
	// account, "" for none: with it commits of projects with visible AI
	// traces name Galactus as co-author (CommitHook).
	CoAuthorEmail func() string
	// ConsoleChecks, when set, are the checks for all projects written in the
	// console (checks.go).
	ConsoleChecks func() []core.DeliveryCheck
	// TestNotes, when set, is what is known of a project's tests, for the
	// instructions (internal/testlog).
	TestNotes func(ctx context.Context, projectID string) string
	// ConsoleRules, when set, returns the rules for all projects written in
	// the console and the repository chosen there (instructions.go).
	ConsoleRules func() (text, repo string)
	// RefreshInterval bounds how often read paths (Memory, global config)
	// fetch from GitHub. Checkout, SyncCheckout and Push always fetch.
	RefreshInterval time.Duration
	// CheckoutFetchTimeout bounds the fetch at session start. When it fails
	// or times out the checkout is made from repo.git's last state, so a
	// session starts on a poor connection.
	CheckoutFetchTimeout time.Duration
	// FlakeLockTimeout bounds `nix flake lock` for a new project (it needs
	// the network); 0 creates projects without a lock file.
	FlakeLockTimeout time.Duration
	// Gate, when set, is asked before anything reaches a default branch, a pull
	// request or a branch on GitHub (leaving.go). Set before use.
	Gate core.Gate
	// Log receives warnings (e.g. a checkout made from stale state).
	Log *slog.Logger

	cfg    config.Config
	disks  *storage.Disks
	store  core.Store
	bus    core.Bus
	gitBin string
	// filterClean is the clean filter command written into checkouts.
	filterClean string
	// nixBin is the nix binary for flakeLock, "" when there is none.
	nixBin string
	now    func() time.Time

	createMu sync.Mutex
	mu       sync.Mutex
	locks    map[string]*sync.Mutex
	fetched  map[string]time.Time
	// globalErr is why the global configuration repository could not be read
	// at the last try, "" when it could.
	globalErr string
	// globalFailed is the last try to copy one that has no copy yet. Every
	// turn of a session asks while it is missing.
	globalFailed struct {
		repo string
		at   time.Time
		err  error
	}
	// formats caches the object format per repo.git (objfmt.go).
	formats map[string]objectFormat
	// skipFormatProbe makes createRemote rely on the refused push alone
	// (tests of that fallback).
	skipFormatProbe bool
	// readers counts the git processes per repository (disks.go).
	readers map[string]int
	// frozen are the repositories where none may start; the channel is closed
	// when they may again.
	frozen map[string]chan struct{}
	// icons caches Icon per project (icon.go).
	icons iconCache
}

var _ core.Projects = (*Service)(nil)

// KeepFree is storage.Disks.KeepFree for working trees.
func (s *Service) KeepFree(bytes func() uint64) { s.disks.KeepFree(bytes) }

func New(cfg config.Config, store core.Store, bus core.Bus) (*Service, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("project: config has no data_dir")
	}
	if store == nil {
		return nil, errors.New("project: store is nil")
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return nil, fmt.Errorf("project: git binary not found: %w", err)
	}
	if cfg.GitName == "" {
		cfg.GitName = "galactus"
	}
	if cfg.GitEmail == "" {
		cfg.GitEmail = "galactus@localhost"
	}
	if err := os.MkdirAll(cfg.ProjectsDir(), 0o700); err != nil {
		return nil, fmt.Errorf("project: %w", err)
	}
	s := &Service{
		GitHubAPI:            "https://api.github.com",
		GitHubGit:            "https://github.com",
		HTTPClient:           &http.Client{Timeout: 60 * time.Second},
		RefreshInterval:      time.Minute,
		CheckoutFetchTimeout: 90 * time.Second,
		FlakeLockTimeout:     2 * time.Minute,
		Log:                  slog.Default(),
		cfg:                  cfg,
		disks:                storage.New(cfg.DataDir, cfg.DisksDir),
		store:                store,
		bus:                  bus,
		gitBin:               gitBin,
		filterClean:          cleanFilterCommand(),
		now:                  time.Now,
		locks:                map[string]*sync.Mutex{},
		fetched:              map[string]time.Time{},
		formats:              map[string]objectFormat{},
		readers:              map[string]int{},
		frozen:               map[string]chan struct{}{},
	}
	// Not under `go test`: any test of any package that creates a project
	// would otherwise reach for the network. Tests of flakeLock set nixBin.
	if !testing.Testing() {
		s.nixBin, _ = exec.LookPath("nix")
	}
	if cfg.GitHubAPIURL != "" {
		s.GitHubAPI = strings.TrimRight(cfg.GitHubAPIURL, "/")
	}
	if cfg.GitHubGitURL != "" {
		s.GitHubGit = strings.TrimRight(cfg.GitHubGitURL, "/")
	}
	return s, nil
}

func (s *Service) publish(topic string, payload any) {
	if s.bus != nil {
		s.bus.Publish(topic, payload)
	}
}

func (s *Service) warn(msg string, args ...any) {
	if s.Log != nil {
		s.Log.Warn(msg, args...)
	}
}

// invalid returns a validation error the caller can show to the user.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{core.ErrInvalid}, args...)...)
}

// lock serialises git operations on one repository (by key).
func (s *Service) lock(key string) func() {
	s.mu.Lock()
	l, ok := s.locks[key]
	if !ok {
		l = &sync.Mutex{}
		s.locks[key] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (s *Service) projectDir(p core.Project) string {
	return filepath.Join(s.cfg.ProjectsDir(), p.Slug)
}
func (s *Service) repoDir(p core.Project) string { return filepath.Join(s.projectDir(p), "repo.git") }

func (s *Service) Get(ctx context.Context, id string) (core.Project, error) {
	p, err := s.store.GetProject(ctx, id)
	return withDefaults(p), err
}

func (s *Service) List(ctx context.Context) ([]core.Project, error) {
	ps, err := s.store.ListProjects(ctx)
	for i := range ps {
		ps[i] = withDefaults(ps[i])
	}
	return ps, err
}

// Archive hides the project; its directory and repository stay on disk.
func (s *Service) Archive(ctx context.Context, id string) error {
	p, err := s.store.GetProject(ctx, id)
	if err != nil {
		return err
	}
	if p.Archived {
		return nil
	}
	p.Archived = true
	if err := s.store.PutProject(ctx, p); err != nil {
		return err
	}
	s.publish(core.TopicProject, p)
	return nil
}

func (s *Service) Create(ctx context.Context, in core.CreateProject) (core.Project, error) {
	return s.create(ctx, in, nil)
}

// create makes a project. fill, when set, puts its repo.git there and names the
// default branch; otherwise that begins empty or as a clone from GitHub.
func (s *Service) create(ctx context.Context, in core.CreateProject, fill func(*core.Project) error) (core.Project, error) {
	id := core.RequestID(ctx, "project")
	if id != "" {
		if p, err := s.store.GetProject(ctx, id); err == nil {
			return p, nil // the answer to the first request got lost
		}
	}
	id = cmp.Or(id, core.NewID())
	name := in.Name
	repo := strings.TrimSpace(in.GitHubRepo)
	if strings.TrimSpace(name) == "" && repo != "" {
		name = repo[strings.LastIndex(repo, "/")+1:]
	}
	name, err := core.ProjectName(name)
	if err != nil {
		return core.Project{}, err
	}
	if repo != "" && !validRepo(repo) {
		return core.Project{}, invalid("github_repo %q is not owner/name", repo)
	}
	if repo != "" && in.CreateRemote {
		return core.Project{}, invalid("create_remote and github_repo are mutually exclusive")
	}
	if err := s.repoTaken(ctx, id, repo); err != nil {
		return core.Project{}, err
	}
	owner := strings.TrimSpace(in.GitHubOwner)
	if owner == "" {
		owner, _, _ = s.identity()
	} else if !validRepoPart(owner) {
		return core.Project{}, invalid("github_owner %q is not a GitHub user or organisation", owner)
	}
	if in.CreateRemote && owner == "" {
		return core.Project{}, invalid("create_remote needs an owner for new repositories: set it in the console under Settings > Integrations (or github_owner in the configuration)")
	}
	agent := in.DefaultAgent
	if agent == "" {
		agent = core.AgentClaude
	}
	if _, err := instructionFile(agent); err != nil {
		return core.Project{}, invalid("%v", err)
	}
	traces, err := checkTracesValue(in.AITraces)
	if err != nil {
		return core.Project{}, err
	}
	audience, err := s.checkAudience(ctx, in.Audience)
	if err != nil {
		return core.Project{}, err
	}
	delivery, err := checkDeliveryValue(in.Delivery)
	if err != nil {
		return core.Project{}, err
	}
	autoPush, err := checkAutoPushValue(in.AutoPush)
	if err != nil {
		return core.Project{}, err
	}

	standIn, err := checkStandInValue(in.StandIn)
	if err != nil {
		return core.Project{}, err
	}

	isolation := core.Project{Isolated: in.Isolated, Accounts: in.Accounts, DefaultAgent: agent}
	if err := s.checkIsolation(ctx, &isolation, nil); err != nil {
		return core.Project{}, err
	}

	s.createMu.Lock()
	slug, err := "", s.clearCreating(ctx, id)
	if err == nil {
		slug, err = s.reserveSlug(ctx, name)
	}
	if err == nil {
		err = s.noteCreating(ctx, id, creating{Slug: slug})
	}
	s.createMu.Unlock()
	if err != nil {
		if slug != "" {
			os.Remove(filepath.Join(s.cfg.ProjectsDir(), slug))
		}
		return core.Project{}, err
	}
	defer s.endCreating(ctx, id)
	p := core.Project{
		ID:           id,
		Slug:         slug,
		Name:         name,
		GitHubRepo:   repo,
		DefaultAgent: agent,
		CreatedAt:    s.now().UTC(),
		AITraces:     traces,
		Audience:     audience,
		Delivery:     delivery,
		AutoPush:     autoPush,
		StandIn:      standIn,
		Isolated:     isolation.Isolated,
		Accounts:     isolation.Accounts,
	}
	unlock := s.lock(p.ID)
	defer unlock()

	ok, remote := false, ""
	defer func() {
		if ok && remote != "" {
			s.forgetMade(ctx, remote)
		}
		if !ok {
			_ = s.disks.RemoveBelow(context.WithoutCancel(ctx), s.projectDir(p))
		}
	}()
	// The slug's directory is new, whatever an earlier one of that name held.
	s.forgetFormat(p)
	if fill != nil {
		if err := fill(&p); err != nil {
			return core.Project{}, err
		}
	} else if repo != "" {
		// The object format is whatever GitHub's repository has.
		var empty bool
		err := throughOutage(ctx, func() (err error) {
			if err := s.newRepoDir(p); err != nil {
				return err
			}
			empty, err = s.cloneExisting(ctx, &p)
			return err
		})
		if err != nil {
			return core.Project{}, err
		}
		if empty {
			files, err := s.initEmpty(ctx, &p)
			if err != nil {
				return core.Project{}, err
			}
			first := true
			err = throughOutage(ctx, func() error {
				if first {
					first = false
					return s.firstPush(ctx, &p, files)
				}
				return s.adoptRemote(ctx, &p, files) // the push may have arrived
			})
			if err != nil {
				return core.Project{}, err
			}
		}
	} else {
		files, err := s.initEmpty(ctx, &p)
		if err != nil {
			return core.Project{}, err
		}
		if in.CreateRemote {
			if err := throughOutage(ctx, func() error { return s.createRemote(ctx, &p, owner, files) }); err != nil {
				return core.Project{}, err
			}
			remote = p.GitHubRepo
		}
	}
	if err := os.MkdirAll(filepath.Join(s.projectDir(p), "sessions"), 0o700); err != nil {
		return core.Project{}, err
	}
	if err := s.store.PutProject(ctx, p); err != nil {
		return core.Project{}, err
	}
	ok = true
	s.publish(core.TopicProject, p)
	return p, nil
}

// reserveSlug picks a free slug and creates its directory, which is what
// makes it taken even before the project reaches the store.
func (s *Service) reserveSlug(ctx context.Context, name string) (string, error) {
	base := slugify(name)
	if base == "" {
		base = "project"
	}
	for i := 1; i < 1000; i++ {
		slug := base
		if i > 1 {
			slug = fmt.Sprintf("%s-%d", base, i)
		}
		if _, err := s.store.GetProjectBySlug(ctx, slug); err == nil {
			continue
		} else if !errors.Is(err, core.ErrNotFound) {
			return "", err
		}
		err := os.Mkdir(filepath.Join(s.cfg.ProjectsDir(), slug), 0o700)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		return slug, nil
	}
	return "", fmt.Errorf("%w: no free slug for %q", core.ErrConflict, name)
}

// slugify maps a name to [a-z0-9-], at most 48 characters.
func slugify(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
		if b.Len() >= 48 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func validRepo(repo string) bool {
	owner, name, ok := strings.Cut(repo, "/")
	return ok && validRepoPart(owner) && validRepoPart(name) && name != "." && name != ".."
}

func validRepoPart(s string) bool {
	if s == "" || len(s) > 100 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

// cloneExisting makes repo.git a bare clone of an existing GitHub repository.
// empty: that has no commits at all yet.
func (s *Service) cloneExisting(ctx context.Context, p *core.Project) (empty bool, err error) {
	repo := s.repoDir(*p)
	if _, err := s.gitAuth(ctx, s.projectDir(*p), p.GitHubRepo, "clone", "--bare", "--quiet", s.remoteURL(p.GitHubRepo), repo); err != nil {
		return false, cloneError(p.GitHubRepo, err)
	}
	if err := s.configureOrigin(ctx, repo, p.GitHubRepo); err != nil {
		return false, err
	}
	if _, err := s.gitAuth(ctx, repo, p.GitHubRepo, "fetch", "--quiet", "--prune", "origin"); err != nil {
		return false, err
	}
	head, err := s.git(ctx, repo, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return false, err
	}
	p.DefaultBranch = head
	if sha, _ := s.revParse(ctx, repo, "refs/heads/"+head); sha == "" {
		if refs, err := s.git(ctx, repo, "for-each-ref", "--count=1"); err != nil || refs == "" {
			return err == nil, err
		}
		return false, invalid("%s has no commits on its default branch %q; push a first commit there, or create the project empty", p.GitHubRepo, head)
	}
	return false, nil
}

// configureOrigin points origin at the GitHub repository with a refspec that
// keeps GitHub's branches apart from the local ones.
func (s *Service) configureOrigin(ctx context.Context, repo, ghRepo string) error {
	if _, err := s.git(ctx, repo, "remote", "get-url", "origin"); err != nil {
		if _, err := s.git(ctx, repo, "remote", "add", "origin", s.remoteURL(ghRepo)); err != nil {
			return err
		}
	} else if _, err := s.git(ctx, repo, "remote", "set-url", "origin", s.remoteURL(ghRepo)); err != nil {
		return err
	}
	_, err := s.git(ctx, repo, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
	return err
}

// initEmpty creates repo.git with a first commit holding the memory files,
// a starter flake and the user's templates, and returns those files. The
// repository is SHA-1; firstPush makes it anew when GitHub's is not.
func (s *Service) initEmpty(ctx context.Context, p *core.Project) (map[string]file, error) {
	// An empty repository on GitHub has named its default branch already.
	if p.DefaultBranch == "" || isSessionBranch(p.DefaultBranch) {
		p.DefaultBranch = "main"
	}
	files, err := projectTemplates(p.Name)
	if err != nil {
		return nil, err
	}
	// The user's templates win over the built-in ones.
	if g, err := s.globalConfig(ctx); err == nil && g != nil {
		for path, f := range g.templates {
			files[path] = f
		}
	}
	// Pin the toolchain from the first commit. The user's templates may
	// bring their own lock, which is kept. Without nix or network the
	// project is created anyway and its status file says what is missing.
	if flake, ok := files["flake.nix"]; ok {
		if _, locked := files["flake.lock"]; !locked {
			if lock, err := s.flakeLock(ctx, flake.data); err == nil {
				files["flake.lock"] = file{data: lock, mode: 0o644}
			} else if st, ok := files["docs/STATUS.md"]; ok {
				note := fmt.Sprintf(flakeLockNote, err)
				if i := bytes.Index(st.data, []byte("## Known problems\n")); i >= 0 {
					i += len("## Known problems\n")
					st.data = append(append(append([]byte{}, st.data[:i]...), ("\n"+note)...), st.data[i:]...)
				} else {
					st.data = append(st.data, ("\n## Known problems\n\n" + note)...)
				}
				files["docs/STATUS.md"] = st
			}
		}
	}
	return files, s.buildInitial(ctx, p, files, formatSHA1)
}

// buildInitial (re)creates repo.git in the given object format with one
// commit holding files.
func (s *Service) buildInitial(ctx context.Context, p *core.Project, files map[string]file, format objectFormat) error {
	work := filepath.Join(s.projectDir(*p), "init")
	defer os.RemoveAll(work)
	if err := os.RemoveAll(work); err != nil {
		return err
	}
	if err := s.newRepoDir(*p); err != nil {
		return err
	}
	s.forgetFormat(*p)
	// The format is always named: git's own default is about to change.
	if _, err := s.git(ctx, s.projectDir(*p), "init", "--quiet", format.initArg(), "-b", p.DefaultBranch, work); err != nil {
		return err
	}
	for path, f := range files {
		full := filepath.Join(work, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, f.data, f.mode); err != nil {
			return err
		}
	}
	if _, err := s.git(ctx, work, "add", "--all"); err != nil {
		return err
	}
	if _, err := s.git(ctx, work, "commit", "--quiet", "-m", "Start "+p.Name); err != nil {
		return err
	}
	if _, err := s.git(ctx, s.projectDir(*p), "clone", "--bare", "--quiet", "--no-hardlinks", work, s.repoDir(*p)); err != nil {
		return err
	}
	_, err := s.git(ctx, s.repoDir(*p), "remote", "remove", "origin")
	return err
}

// createRemote creates the private GitHub repository and pushes the default
// branch to it.
func (s *Service) createRemote(ctx context.Context, p *core.Project, owner string, files map[string]file) error {
	gh, err := s.githubToCreate(ctx, owner)
	if err != nil {
		return err
	}
	full, again, err := s.makeRepo(ctx, gh, owner, p.Slug, p.Name, p.ID)
	if err != nil {
		return err
	}
	p.GitHubRepo = full
	if again {
		return s.adoptRemote(ctx, p, files)
	}
	return s.firstPush(ctx, p, files)
}

// firstPush pushes the default branch of a new project into its empty GitHub
// repository.
//
// GitHub decides the object format of the repository it creates (SHA-256
// for new ones), and a push between formats is refused. The local
// repository holds nothing but the first commit at this point, so it is
// made anew in GitHub's format: the one an empty clone of the new
// repository reports, and if that told nothing and the push is refused for
// the hash algorithm, the other one.
func (s *Service) firstPush(ctx context.Context, p *core.Project, files map[string]file) error {
	full, repo := p.GitHubRepo, s.repoDir(*p)
	if err := s.configureOrigin(ctx, repo, full); err != nil {
		return err
	}
	refs, err := s.gitAuth(ctx, repo, p.GitHubRepo, "ls-remote", "origin")
	if err != nil {
		return err
	}
	if strings.TrimSpace(refs) != "" {
		return fmt.Errorf("repository %s is not empty; refusing to push its default branch", full)
	}
	local, err := s.objectFormat(ctx, *p)
	if err != nil {
		return err
	}
	rebuild := func(format objectFormat) error {
		if err := s.buildInitial(ctx, p, files, format); err != nil {
			return err
		}
		local = format
		return s.configureOrigin(ctx, repo, full)
	}
	if remote, ok := s.remoteFormat(ctx, full); ok && remote != local && !s.skipFormatProbe {
		if err := rebuild(remote); err != nil {
			return err
		}
	}
	ref := "refs/heads/" + p.DefaultBranch
	push := func() error {
		_, err := s.gitAuth(ctx, repo, p.GitHubRepo, "push", "--quiet", "--force-with-lease="+ref+":", "origin", ref+":"+ref)
		return err
	}
	err = push()
	if err != nil && strings.Contains(err.Error(), "hash algorithm") {
		other := formatSHA256
		if local == formatSHA256 {
			other = formatSHA1
		}
		if err = rebuild(other); err == nil {
			err = push()
		}
	}
	if err != nil {
		return fmt.Errorf("initial push to %s: %w", full, err)
	}
	_, err = s.gitAuth(ctx, repo, p.GitHubRepo, "fetch", "--quiet", "--prune", "origin")
	return err
}

// remoteFormat is the object format of an empty GitHub repository, learned
// from what a clone of it becomes (the server advertises its format even
// without refs). ok is false when that could not be determined.
func (s *Service) remoteFormat(ctx context.Context, ghRepo string) (objectFormat, bool) {
	tmp, err := os.MkdirTemp(s.cfg.DataDir, ".format-")
	if err != nil {
		return "", false
	}
	defer os.RemoveAll(tmp)
	probe := filepath.Join(tmp, "probe.git")
	if _, err := s.gitAuth(ctx, tmp, ghRepo, "clone", "--bare", "--quiet", s.remoteURL(ghRepo), probe); err != nil {
		return "", false
	}
	f, err := s.repoFormat(ctx, probe)
	return f, err == nil
}

// refresh fetches origin into repo.git, moves the local default branch to
// GitHub's and follows a change of GitHub's default branch (updating *p, the
// store and publishing TopicProject). maxAge > 0 skips the fetch if one
// happened more recently. Callers hold the project lock.
func (s *Service) refresh(ctx context.Context, p *core.Project, maxAge time.Duration) error {
	if p.GitHubRepo == "" {
		return nil
	}
	repo := s.repoDir(*p)
	s.mu.Lock()
	last := s.fetched[repo]
	s.mu.Unlock()
	if maxAge > 0 && s.now().Sub(last) < maxAge {
		return nil
	}
	if err := s.configureOrigin(ctx, repo, p.GitHubRepo); err != nil {
		return err
	}
	if _, err := s.gitAuth(ctx, repo, p.GitHubRepo, "fetch", "--quiet", "--prune", "--no-tags", "origin"); err != nil {
		return err
	}
	// A session branch can never become the default: Push would then
	// refuse every push, which is the safe outcome anyway.
	if head, err := s.remoteDefault(ctx, repo, p.GitHubRepo); err == nil && head != "" && head != p.DefaultBranch && !isSessionBranch(head) {
		if sha, _ := s.revParse(ctx, repo, "refs/remotes/origin/"+head); sha != "" {
			if err := s.setDefaultBranch(ctx, p, head); err != nil {
				return err
			}
		}
	}
	if sha, err := s.revParse(ctx, repo, "refs/remotes/origin/"+p.DefaultBranch); err != nil {
		return err
	} else if sha != "" {
		if _, err := s.git(ctx, repo, "update-ref", "refs/heads/"+p.DefaultBranch, sha); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.fetched[repo] = s.now()
	s.mu.Unlock()
	// The default branch may have moved; Icon looks again.
	s.iconMoved(p.ID)
	return nil
}

// setDefaultBranch records that GitHub's default branch is now branch.
func (s *Service) setDefaultBranch(ctx context.Context, p *core.Project, branch string) error {
	if _, err := s.git(ctx, s.repoDir(*p), "symbolic-ref", "HEAD", "refs/heads/"+branch); err != nil {
		return err
	}
	cur, err := s.store.GetProject(ctx, p.ID)
	if err != nil {
		return err
	}
	s.warn("project: GitHub default branch changed", "project", p.Slug, "from", cur.DefaultBranch, "to", branch)
	cur.DefaultBranch = branch
	if err := s.store.PutProject(ctx, cur); err != nil {
		return err
	}
	*p = cur
	s.publish(core.TopicProject, cur)
	return nil
}

func (s *Service) activeProject(ctx context.Context, id string) (core.Project, error) {
	p, err := s.store.GetProject(ctx, id)
	if err != nil {
		return p, err
	}
	if p.Archived {
		return p, fmt.Errorf("%w: project %s is archived", core.ErrConflict, p.Slug)
	}
	return p, nil
}
