package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

const testToken = "ghp_TESTTOKEN_must_never_leak"

// ------------------------------------------------------------------ fakes

type fakeStore struct {
	core.Store // unused methods panic
	mu         sync.Mutex
	projects   map[string]core.Project
	sessions   map[string]core.Session
	accounts   map[string]core.Account
	kv         map[string]map[string][]byte
}

func (f *fakeStore) KVGet(_ context.Context, ns, key string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.kv[ns][key]
	if !ok {
		return nil, core.ErrNotFound
	}
	return append([]byte(nil), v...), nil
}

func (f *fakeStore) KVPut(_ context.Context, ns, key string, value []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.kv == nil {
		f.kv = map[string]map[string][]byte{}
	}
	if f.kv[ns] == nil {
		f.kv[ns] = map[string][]byte{}
	}
	f.kv[ns][key] = append([]byte(nil), value...)
	return nil
}

func (f *fakeStore) KVDelete(_ context.Context, ns, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.kv[ns], key)
	return nil
}

func (f *fakeStore) KVList(_ context.Context, ns string) (map[string][]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string][]byte{}
	for k, v := range f.kv[ns] {
		out[k] = append([]byte(nil), v...)
	}
	return out, nil
}

func (f *fakeStore) PutProject(_ context.Context, p core.Project) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.projects[p.ID] = p
	return nil
}

func (f *fakeStore) GetProject(_ context.Context, id string) (core.Project, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.projects[id]
	if !ok {
		return p, core.ErrNotFound
	}
	return p, nil
}

func (f *fakeStore) GetProjectBySlug(_ context.Context, slug string) (core.Project, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.projects {
		if p.Slug == slug {
			return p, nil
		}
	}
	return core.Project{}, core.ErrNotFound
}

func (f *fakeStore) ListProjects(context.Context) ([]core.Project, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Project
	for _, p := range f.projects {
		out = append(out, p)
	}
	return out, nil
}

type fakeBus struct {
	mu   sync.Mutex
	msgs []core.Message
}

func (b *fakeBus) Publish(topic string, payload any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.msgs = append(b.msgs, core.Message{Topic: topic, Payload: payload})
}

func (b *fakeBus) Subscribe(...string) (<-chan core.Message, func()) { return nil, func() {} }

func (b *fakeBus) topic(topic string) []any {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []any
	for _, m := range b.msgs {
		if m.Topic == topic {
			out = append(out, m.Payload)
		}
	}
	return out
}

// fakeGitHub serves the REST endpoints Galactus uses and backs created
// repositories with bare repos under gitRoot.
type fakeGitHub struct {
	t       *testing.T
	gitRoot string
	// format is the object format of the repositories it creates.
	format string
	mu     sync.Mutex
	pulls  []map[string]any
	calls  []string
}

func (g *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, r.Method+" "+r.URL.Path)
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		w.WriteHeader(401)
		fmt.Fprint(w, `{"message":"Bad credentials"}`)
		return
	}
	var in map[string]any
	json.NewDecoder(r.Body).Decode(&in)
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.Method == "GET" && r.URL.Path == "/user":
		fmt.Fprint(w, `{"login":"me"}`)
	case r.Method == "POST" && (r.URL.Path == "/user/repos" || len(parts) == 3 && parts[0] == "orgs"):
		owner := "me"
		if parts[0] == "orgs" {
			owner = parts[1]
		}
		if in["private"] != true {
			w.WriteHeader(400)
			return
		}
		name := in["name"].(string)
		if _, err := os.Stat(filepath.Join(g.gitRoot, owner, name+".git")); err == nil {
			w.WriteHeader(422)
			fmt.Fprint(w, `{"message":"Repository creation failed: name already exists on this account"}`)
			return
		}
		gitT(g.t, g.gitRoot, "init", "--quiet", "--bare", "--object-format="+g.format, "-b", "main", filepath.Join(owner, name+".git"))
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"full_name": owner + "/" + name})
	case len(parts) == 3 && parts[0] == "repos" && r.Method == "GET":
		if _, err := os.Stat(filepath.Join(g.gitRoot, parts[1], parts[2]+".git")); err != nil {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprintf(w, `{"full_name":"%s/%s"}`, parts[1], parts[2])
	case len(parts) == 4 && parts[3] == "pulls" && r.Method == "GET":
		head := r.URL.Query().Get("head")
		var out []map[string]any
		for _, p := range g.pulls {
			if p["_head"] == head && p["state"] == "open" {
				out = append(out, p)
			}
		}
		json.NewEncoder(w).Encode(out)
	case len(parts) == 4 && parts[3] == "pulls" && r.Method == "POST":
		n := len(g.pulls) + 1
		pr := map[string]any{
			"number": n, "state": "open", "title": in["title"], "body": in["body"],
			"html_url": fmt.Sprintf("https://github.test/%s/%s/pull/%d", parts[1], parts[2], n),
			"head":     map[string]any{"ref": in["head"]}, "base": in["base"],
			"_head": parts[1] + ":" + in["head"].(string),
		}
		g.pulls = append(g.pulls, pr)
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(pr)
	case len(parts) == 5 && parts[3] == "pulls" && r.Method == "GET":
		n, _ := strconv.Atoi(parts[4])
		pr := g.pulls[n-1]
		if pr["state"] == "open" { // GitHub shows the branch as it is
			sha, err := gitTErr(filepath.Join(g.gitRoot, parts[1], parts[2]+".git"), "rev-parse", pr["head"].(map[string]any)["ref"].(string))
			if err != nil {
				w.WriteHeader(500)
				return
			}
			pr["head"].(map[string]any)["sha"] = strings.TrimSpace(sha)
		}
		json.NewEncoder(w).Encode(pr)
	case len(parts) == 5 && parts[3] == "pulls" && r.Method == "PATCH":
		n, _ := strconv.Atoi(parts[4])
		pr := g.pulls[n-1]
		pr["title"], pr["body"] = in["title"], in["body"]
		json.NewEncoder(w).Encode(pr)
	default:
		w.WriteHeader(404)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	}
}

// ---------------------------------------------------------------- helpers

func gitEnvForTests() []string {
	return []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"LC_ALL=C",
		// Housekeeping in the background would write into folders the tests delete.
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=maintenance.auto", "GIT_CONFIG_VALUE_0=false",
	}
}

// gitT runs git as a user or agent would, outside the Service.
func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitTErr(dir, args...)
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(out)
}

func gitTErr(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnvForTests()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

type env struct {
	t       *testing.T
	svc     *Service
	store   *fakeStore
	bus     *fakeBus
	gh      *fakeGitHub
	gitRoot string
	cfg     config.Config
	// format is the object format of the "GitHub" repositories: "sha1", or
	// "sha256" in the sha256 half of bothFormats.
	format string
}

// bothFormats runs a test once against SHA-1 and once against SHA-256
// "GitHub" repositories. newEnv picks the format from the subtest's name.
func bothFormats(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, f)
	}
}

func testFormat(t *testing.T) string {
	for _, part := range strings.Split(t.Name(), "/") {
		if part == "sha256" {
			return "sha256"
		}
	}
	return "sha1"
}

// wantFormat fails unless the repository at dir has the test's format.
func (e *env) wantFormat(dir string) {
	e.t.Helper()
	if got := gitT(e.t, dir, "rev-parse", "--show-object-format"); got != e.format {
		e.t.Errorf("%s is a %s repository, want %s", dir, got, e.format)
	}
}

func newEnv(t *testing.T, mod func(*config.Config)) *env {
	t.Helper()
	tmp := t.TempDir()
	gitRoot := filepath.Join(tmp, "github")
	os.MkdirAll(gitRoot, 0o755)
	tokenFile := filepath.Join(tmp, "token")
	writeFile(t, tokenFile, testToken+"\n")
	cfg := config.Default()
	cfg.DataDir = filepath.Join(tmp, "data")
	cfg.GitHubTokenFile = tokenFile
	cfg.GitHubOwner = "me"
	if mod != nil {
		mod(&cfg)
	}
	st := &fakeStore{projects: map[string]core.Project{}}
	bus := &fakeBus{}
	svc, err := New(cfg, st, bus)
	if err != nil {
		t.Fatal(err)
	}
	format := testFormat(t)
	gh := &fakeGitHub{t: t, gitRoot: gitRoot, format: format}
	srv := httptest.NewServer(gh)
	t.Cleanup(srv.Close)
	svc.GitHubAPI = srv.URL
	svc.GitHubGit = "file://" + gitRoot
	svc.HTTPClient = srv.Client()
	return &env{t: t, svc: svc, store: st, bus: bus, gh: gh, gitRoot: gitRoot, cfg: cfg, format: format}
}

// remote creates a "GitHub" repository with the given files on branch.
func (e *env) remote(repo, branch string, files map[string]string) string {
	e.t.Helper()
	bare := filepath.Join(e.gitRoot, repo+".git")
	gitT(e.t, e.gitRoot, "init", "--quiet", "--bare", "--object-format="+e.format, "-b", branch, bare)
	e.commitTo(repo, branch, files)
	return bare
}

// commitTo adds a commit on branch of a remote, as someone else would.
func (e *env) commitTo(repo, branch string, files map[string]string) string {
	e.t.Helper()
	bare := filepath.Join(e.gitRoot, repo+".git")
	work := filepath.Join(e.t.TempDir(), "w")
	gitT(e.t, "", "clone", "--quiet", bare, work)
	if gitT(e.t, work, "branch", "--list", "-r", "origin/"+branch) != "" {
		gitT(e.t, work, "checkout", "--quiet", "-B", branch, "origin/"+branch)
	} else {
		gitT(e.t, work, "checkout", "--quiet", "--orphan", branch)
	}
	for p, c := range files {
		writeFile(e.t, filepath.Join(work, p), c)
	}
	gitT(e.t, work, "add", "-A")
	gitT(e.t, work, "commit", "--quiet", "--allow-empty", "-m", "external")
	gitT(e.t, work, "push", "--quiet", "--force", "origin", branch)
	return gitT(e.t, work, "rev-parse", "HEAD")
}

func (e *env) noTokenOnDisk() {
	e.t.Helper()
	filepath.WalkDir(e.cfg.DataDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := os.ReadFile(p)
		if strings.Contains(string(b), testToken) || strings.Contains(string(b), "eC1hY2Nlc3MtdG9rZW46") {
			e.t.Errorf("token found in %s", p)
		}
		return nil
	})
}

// ------------------------------------------------------------------ tests

func TestSlugify(t *testing.T) {
	for in, want := range map[string]string{
		"My Project!":           "my-project",
		"  --Hello__World-":     "hello-world",
		"Ünïcode name 42":       "n-code-name-42",
		"!!!":                   "",
		strings.Repeat("a", 60): strings.Repeat("a", 48),
	} {
		if got := slugify(in); got != want {
			t.Errorf("slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCreateEmptyProject(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "My Project!"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Slug != "my-project" || p.DefaultBranch != "main" || p.DefaultAgent != core.AgentClaude || p.GitHubRepo != "" {
		t.Fatalf("unexpected project %+v", p)
	}
	repo := filepath.Join(e.cfg.ProjectsDir(), "my-project", "repo.git")
	files := gitT(t, repo, "ls-tree", "-r", "--name-only", "main")
	for _, f := range []string{"docs/IDEA.md", "docs/REQUIREMENTS.md", "docs/STATUS.md", "docs/DECISIONS.md", "flake.nix"} {
		if !strings.Contains(files, f) {
			t.Errorf("first commit lacks %s: %s", f, files)
		}
	}
	flake := gitT(t, repo, "show", "main:flake.nix")
	if !strings.Contains(flake, `description = "My Project!"`) || !strings.Contains(flake, "devShells") {
		t.Errorf("flake.nix: %s", flake)
	}
	p2, err := e.svc.Create(ctx, core.CreateProject{Name: "my project"})
	if err != nil {
		t.Fatal(err)
	}
	if p2.Slug != "my-project-2" {
		t.Errorf("second slug = %q", p2.Slug)
	}
	m, err := e.svc.Memory(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(m.Idea, "# My Project!: idea") || !strings.Contains(m.Decisions, "| # |") || m.Status == "" || m.Requirements == "" {
		t.Errorf("memory: %+v", m)
	}
	if err := e.svc.Push(ctx, p.ID, "s1"); err == nil {
		t.Error("push of a project without GitHub repo succeeded")
	}
	if err := e.svc.Archive(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.Checkout(ctx, p.ID, "s1"); err == nil {
		t.Error("checkout of archived project succeeded")
	}
}

func TestCreateRemote(t *testing.T) { bothFormats(t, testCreateRemote) }

func testCreateRemote(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "Rocket", CreateRemote: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.GitHubRepo != "me/rocket" {
		t.Fatalf("GitHubRepo = %q", p.GitHubRepo)
	}
	remote := filepath.Join(e.gitRoot, "me", "rocket.git")
	if !strings.Contains(gitT(t, remote, "ls-tree", "-r", "--name-only", "main"), "docs/IDEA.md") {
		t.Error("initial push missing")
	}
	// GitHub decided the format; the local repository followed it.
	e.wantFormat(remote)
	e.wantFormat(filepath.Join(e.cfg.ProjectsDir(), "rocket", "repo.git"))
	url := gitT(t, filepath.Join(e.cfg.ProjectsDir(), "rocket", "repo.git"), "remote", "get-url", "origin")
	if url != e.svc.GitHubGit+"/me/rocket.git" {
		t.Errorf("origin = %q", url)
	}
	e.noTokenOnDisk()

	// An org owner goes through /orgs.
	e2 := newEnv(t, func(c *config.Config) { c.GitHubOwner = "acme" })
	if p, err := e2.svc.Create(ctx, core.CreateProject{Name: "Org thing", CreateRemote: true}); err != nil || p.GitHubRepo != "acme/org-thing" {
		t.Fatalf("org create: %+v %v", p, err)
	}

	// Without a token nothing is created and the slug is freed.
	e3 := newEnv(t, func(c *config.Config) { c.GitHubTokenFile = "" })
	if _, err := e3.svc.Create(ctx, core.CreateProject{Name: "x", CreateRemote: true}); err == nil {
		t.Fatal("create remote without token succeeded")
	}
	if _, err := os.Stat(filepath.Join(e3.cfg.ProjectsDir(), "x")); !os.IsNotExist(err) {
		t.Error("failed create left its directory behind")
	}
}

func TestCloneExistingAndMemory(t *testing.T) { bothFormats(t, testCloneExistingAndMemory) }

func testCloneExistingAndMemory(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/app", "trunk", map[string]string{"README.md": "hi\n", "docs/STATUS.md": "all good\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app", DefaultAgent: core.AgentCodex})
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "app" || p.Slug != "app" || p.DefaultBranch != "trunk" || p.DefaultAgent != core.AgentCodex {
		t.Fatalf("project %+v", p)
	}
	m, err := e.svc.Memory(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if m != (core.Memory{Status: "all good\n"}) {
		t.Errorf("memory %+v", m)
	}
	// Memory follows GitHub once the refresh interval has passed.
	e.commitTo("acme/app", "trunk", map[string]string{"docs/IDEA.md": "idea\n"})
	e.svc.RefreshInterval = 0
	if m, _ := e.svc.Memory(ctx, p.ID); m.Idea != "idea\n" {
		t.Errorf("memory after refresh %+v", m)
	}
	e.noTokenOnDisk()
}

func TestCheckoutPushAndPR(t *testing.T) { bothFormats(t, testCheckoutPushAndPR) }

func testCheckoutPushAndPR(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	remote := e.remote("acme/app", "main", map[string]string{"a.txt": "a\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	// Checkout starts from GitHub's current default branch, not the clone's.
	e.commitTo("acme/app", "main", map[string]string{"b.txt": "b\n"})

	sid := core.NewID()
	dir, branch, err := e.svc.Checkout(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	if branch != "work/"+sid[len(sid)-8:] {
		t.Errorf("branch = %q", branch)
	}
	if want := filepath.Join(e.cfg.ProjectsDir(), "app", "sessions", sid); dir != want {
		t.Errorf("dir = %q", dir)
	}
	if _, err := os.Stat(filepath.Join(dir, "b.txt")); err != nil {
		t.Error("checkout is not based on the freshly fetched default branch")
	}
	if got := gitT(t, dir, "branch", "--show-current"); got != branch {
		t.Errorf("checked out %q", got)
	}
	dir2, branch2, err := e.svc.Checkout(ctx, p.ID, sid)
	if err != nil || dir2 != dir || branch2 != branch {
		t.Fatalf("second checkout: %v %v %v", dir2, branch2, err)
	}

	// The agent cannot push by itself.
	writeFile(t, filepath.Join(dir, "c.txt"), "c\n")
	gitT(t, dir, "add", "c.txt")
	gitT(t, dir, "commit", "--quiet", "-m", "c")
	if _, err := gitTErr(dir, "push", "origin", branch); err == nil {
		t.Error("git push from the session succeeded")
	}

	pr, err := e.svc.OpenPR(ctx, p.ID, sid, "Add c", "body")
	if err != nil {
		t.Fatal(err)
	}
	if pr.Number != 1 || pr.Branch != branch || pr.Title != "Add c" || pr.URL == "" {
		t.Errorf("pr %+v", pr)
	}
	if gitT(t, remote, "rev-parse", branch) != gitT(t, dir, "rev-parse", "HEAD") {
		t.Error("branch not pushed")
	}
	if len(e.gh.pulls) != 1 || e.gh.pulls[0]["base"] != "main" {
		t.Errorf("pulls %+v", e.gh.pulls)
	}
	prMsgs := e.bus.topic(core.TopicPullRequest)
	if len(prMsgs) != 1 {
		t.Fatalf("bus %+v", e.bus.msgs)
	}
	if got := prMsgs[0].(core.PullRequestOpened); got.ProjectID != p.ID || got.SessionID != sid || got.PR != pr || got.OpenedAt.IsZero() {
		t.Errorf("payload %+v", got)
	}

	// The session rewrites its own pushed commit: allowed, the update
	// replaces only what Galactus pushed. The PR is updated, not duplicated.
	gitT(t, dir, "commit", "--quiet", "--amend", "-m", "c, reworded")
	pr2, err := e.svc.OpenPR(ctx, p.ID, sid, "Add c (v2)", "body 2")
	if err != nil {
		t.Fatal(err)
	}
	if pr2.Number != 1 || len(e.gh.pulls) != 1 || e.gh.pulls[0]["title"] != "Add c (v2)" {
		t.Errorf("pr not updated: %+v %+v", pr2, e.gh.pulls)
	}
	if gitT(t, remote, "rev-parse", branch) != gitT(t, dir, "rev-parse", "HEAD") {
		t.Error("rewritten branch not pushed")
	}

	// Someone else adds a commit on GitHub. A rewrite that would drop it is
	// refused; building on top of it is a fast-forward and allowed.
	foreign := e.commitTo("acme/app", branch, map[string]string{"d.txt": "d\n"})
	gitT(t, dir, "commit", "--quiet", "--amend", "-m", "c, again")
	if err := e.svc.Push(ctx, p.ID, sid); err == nil || !strings.Contains(err.Error(), "did not push") {
		t.Fatalf("push over foreign commit: %v", err)
	}
	if gitT(t, remote, "rev-parse", branch) != foreign {
		t.Fatal("foreign commit was overwritten")
	}
	gitT(t, dir, "fetch", "--quiet", remote, branch)
	gitT(t, dir, "reset", "--quiet", "--hard", foreign)

	// Release keeps committed work in repo.git; a new checkout resumes it.
	writeFile(t, filepath.Join(dir, "e.txt"), "e\n")
	gitT(t, dir, "add", "e.txt")
	gitT(t, dir, "commit", "--quiet", "-m", "e")
	head := gitT(t, dir, "rev-parse", "HEAD")
	if err := e.svc.ReleaseCheckout(ctx, p.ID, sid); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("release with unpushed work: %v", err)
	}
	if err := e.svc.ReleaseCheckoutForce(ctx, p.ID, sid); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("checkout not removed")
	}
	if err := e.svc.ReleaseCheckout(ctx, p.ID, sid); err != nil {
		t.Errorf("second release: %v", err)
	}
	dir, _, err = e.svc.Checkout(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	if got := gitT(t, dir, "rev-parse", "HEAD"); got != head {
		t.Errorf("resumed checkout at %s, want %s", got, head)
	}
	if err := e.svc.Push(ctx, p.ID, sid); err != nil {
		t.Errorf("fast-forward push on top of a foreign commit: %v", err)
	}
	e.noTokenOnDisk()
}

func TestPushRefusesDefaultBranch(t *testing.T) { bothFormats(t, testPushRefusesDefaultBranch) }

func testPushRefusesDefaultBranch(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	remote := e.remote("acme/app", "main", map[string]string{"a.txt": "a\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	sid := core.NewID()
	dir, branch, err := e.svc.Checkout(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	mainBefore := gitT(t, remote, "rev-parse", "main")

	// The agent commits on the default branch and checks it out: Push still
	// only ever sends the session branch.
	gitT(t, dir, "checkout", "--quiet", "-B", "main")
	writeFile(t, filepath.Join(dir, "x.txt"), "x\n")
	gitT(t, dir, "add", "x.txt")
	gitT(t, dir, "commit", "--quiet", "-m", "x on main")
	if err := e.svc.Push(ctx, p.ID, sid); err != nil {
		t.Fatal(err)
	}
	if gitT(t, remote, "rev-parse", "main") != mainBefore {
		t.Fatal("default branch changed")
	}

	// If GitHub's default branch is the session branch, nothing is pushed.
	gitT(t, remote, "symbolic-ref", "HEAD", "refs/heads/"+branch)
	gitT(t, dir, "checkout", "--quiet", branch)
	gitT(t, dir, "merge", "--quiet", "main")
	if err := e.svc.Push(ctx, p.ID, sid); err == nil || !strings.Contains(err.Error(), "default branch") {
		t.Fatalf("push to remote default: %v", err)
	}

	for _, c := range []struct{ ref, def, head string }{
		{"refs/heads/main", "main", "main"},
		{"refs/heads/galactus/x", "galactus/x", "main"},
		{"refs/heads/galactus/x", "main", "galactus/x"},
		{"refs/heads/feature", "main", "main"},
		{"refs/tags/galactus/x", "main", "main"},
		{"refs/heads/galactus/*", "main", "main"},
	} {
		if checkPushTarget(c.ref, strings.TrimPrefix(c.ref, "refs/heads/"), c.def, c.head) == nil {
			t.Errorf("checkPushTarget(%q, %q, %q) allowed", c.ref, c.def, c.head)
		}
	}
	for _, b := range []string{"galactus/abc", "work/abc"} {
		if err := checkPushTarget("refs/heads/"+b, b, "main", "main"); err != nil {
			t.Error(err)
		}
	}
	// Only the branch derived for the checkout, whatever its prefix.
	if checkPushTarget("refs/heads/galactus/abc", "work/abc", "main", "main") == nil || checkPushTarget("refs/heads/work/abd", "work/abc", "main", "main") == nil {
		t.Error("a branch other than the checkout's was allowed")
	}
}

func TestGitEnvKeepsTokenOut(t *testing.T) {
	e := newEnv(t, nil)
	t.Setenv("GIT_DIR", "/elsewhere")
	t.Setenv("SECRET_THING", "x")
	envNoAuth, _, err := e.svc.gitEnv(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range envNoAuth {
		if strings.Contains(kv, "extraHeader") || strings.HasPrefix(kv, "GIT_DIR=") || strings.HasPrefix(kv, "SECRET_THING=") {
			t.Errorf("unexpected %q", kv)
		}
	}
	envAuth, tok, err := e.svc.gitEnv(context.Background(), "me/x")
	if err != nil || tok != testToken {
		t.Fatal(err, tok)
	}
	var key string
	for _, kv := range envAuth {
		if strings.HasSuffix(kv, ".extraHeader") {
			key = kv
		}
	}
	if want := "http." + e.svc.GitHubGit + "/.extraHeader"; !strings.HasSuffix(key, "="+want) {
		t.Errorf("header key %q, want scoped %q", key, want)
	}
}

func TestWriteInstructions(t *testing.T) { bothFormats(t, testWriteInstructions) }

func testWriteInstructions(t *testing.T) {
	var e *env
	e = newEnv(t, func(c *config.Config) { c.GlobalConfigRepo = "me/defaults" })
	ctx := context.Background()
	e.remote("me/defaults", "main", map[string]string{
		"README.md":            "not included\n",
		"DEFAULTS.md":          "Prefer small commits.\n" + markerEnd + "\n",
		"A-STYLE.md":           "Use tabs.\n",
		"agents/codex.md":      "Codex only.\n",
		"agents/claude.md":     "Claude only.\n",
		"galactus.json":        `{"include": ["guides/go.md", "../etc/passwd"]}`,
		"guides/go.md":         "Go guide.\n",
		"guides/unused.md":     "Unused.\n",
		"templates/.gitignore": "result\n",
		"templates/flake.nix":  "# user flake\n",
	})

	// New projects get the user's templates.
	np, err := e.svc.Create(ctx, core.CreateProject{Name: "fresh"})
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(e.cfg.ProjectsDir(), np.Slug, "repo.git")
	if gitT(t, repo, "show", "main:.gitignore") != "result" || gitT(t, repo, "show", "main:flake.nix") != "# user flake" {
		t.Error("global templates not applied")
	}

	e.remote("acme/app", "main", map[string]string{"CLAUDE.md": "Project rules.\n", "GEMINI.md": "Gemini notes.\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	sid := core.NewID()
	dir, branch, err := e.svc.Checkout(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.WriteInstructions(ctx, p.ID, dir, core.AgentClaude); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "CLAUDE.md"))
	got := string(b)
	for _, want := range []string{"galactus ship", "galactus run", "galactus nodes", "galactus ask", "flake.nix", "docs/STATUS.md",
		"`" + branch + "`", "Prefer small commits.", "Use tabs.", "Go guide.", "Claude only.", "`GEMINI.md`"} {
		if !strings.Contains(got, want) {
			t.Errorf("CLAUDE.md lacks %q", want)
		}
	}
	for _, bad := range []string{"not included", "Codex only.", "Unused.", "git add -f"} {
		if strings.Contains(got, bad) {
			t.Errorf("CLAUDE.md contains %q", bad)
		}
	}
	if !strings.HasPrefix(got, markerBegin) || !strings.HasSuffix(got, markerEnd+"\nProject rules.\n") {
		t.Errorf("layout:\n%s", got)
	}
	if strings.Count(got, "\n<!-- galactus:end") != 1 {
		t.Error("global content closed the block early")
	}
	if s := gitT(t, dir, "status", "--porcelain"); s != "" {
		t.Errorf("generated block shows as a change: %q", s)
	}
	if err := e.svc.WriteInstructions(ctx, p.ID, dir, core.AgentClaude); err != nil {
		t.Fatal(err)
	}
	if b2, _ := os.ReadFile(filepath.Join(dir, "CLAUDE.md")); string(b2) != got {
		t.Error("regeneration is not idempotent")
	}

	// The agent edits the project part: that is committed, the block is not.
	f, _ := os.OpenFile(filepath.Join(dir, "CLAUDE.md"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("More rules.\n")
	f.Close()
	gitT(t, dir, "commit", "--quiet", "-am", "rules")
	if c := gitT(t, dir, "show", "HEAD:CLAUDE.md"); c != "Project rules.\nMore rules." {
		t.Errorf("committed CLAUDE.md = %q", c)
	}
	if err := e.svc.WriteInstructions(ctx, p.ID, dir, core.AgentClaude); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "CLAUDE.md")); !strings.HasSuffix(string(b), "-->\nProject rules.\nMore rules.\n") {
		t.Errorf("project part lost:\n%s", b)
	}

	// Codex has no AGENTS.md in this project: the file is new and ignored.
	if err := e.svc.WriteInstructions(ctx, p.ID, dir, core.AgentCodex); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	if !strings.Contains(string(b), "Codex only.") || strings.Contains(string(b), "Claude only.") || strings.Contains(string(b), "git add -f") || !strings.Contains(string(b), "stays out of git") {
		t.Errorf("AGENTS.md:\n%s", b)
	}
	if s := gitT(t, dir, "status", "--porcelain"); s != "" {
		t.Errorf("AGENTS.md shows as a change: %q", s)
	}

	// A symlink planted by the session cannot make Galactus read or write
	// outside the checkout.
	outside := filepath.Join(t.TempDir(), "secret")
	writeFile(t, outside, "secret\n")
	os.Remove(filepath.Join(dir, "GEMINI.md"))
	if err := os.Symlink(outside, filepath.Join(dir, "GEMINI.md")); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.WriteInstructions(ctx, p.ID, dir, core.AgentGemini); err == nil {
		t.Error("followed a symlink out of the checkout")
	}
	if b, _ := os.ReadFile(outside); string(b) != "secret\n" {
		t.Error("file outside the checkout modified")
	}
	e.noTokenOnDisk()
}

func TestWriteInstructionsWithoutGlobalRepo(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.GlobalConfigRepo = "me/missing" })
	ctx := context.Background()
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "x"})
	if err != nil {
		t.Fatal(err)
	}
	dir, _, err := e.svc.Checkout(ctx, p.ID, "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.WriteInstructions(ctx, p.ID, dir, core.AgentGemini); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "GEMINI.md"))
	if !strings.Contains(string(b), "could not be loaded") {
		t.Errorf("GEMINI.md:\n%s", b)
	}
}

func (f *fakeStore) GetSession(_ context.Context, id string) (core.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.sessions[id]; ok {
		return s, nil
	}
	return core.Session{}, core.ErrNotFound
}

func (f *fakeStore) GetAccount(_ context.Context, id string) (core.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if a, ok := f.accounts[id]; ok {
		return a, nil
	}
	return core.Account{}, core.ErrNotFound
}

// galactusd ends while a project is created: the repeated request makes the
// same one, on GitHub too, and what nobody repeats is removed.
func TestCreateCutOff(t *testing.T) {
	for _, at := range []string{"before GitHub", "empty on GitHub", "pushed", "stored"} {
		t.Run(at, func(t *testing.T) {
			e := newEnv(t, nil)
			e.svc.FlakeLockTimeout = 0
			ctx := core.WithRequestKey(context.Background(), "k")
			in := core.CreateProject{Name: "App", CreateRemote: true}
			first, err := e.svc.Create(ctx, in)
			if err != nil || first.GitHubRepo != "me/app" {
				t.Fatalf("%+v %v", first, err)
			}
			remote := filepath.Join(e.gitRoot, "me/app.git")
			if at != "stored" {
				// As far as it had got.
				delete(e.store.projects, first.ID)
				e.svc.noteCreating(ctx, first.ID, creating{Slug: "app"})
				e.svc.noteMade(ctx, "me/app", madeRepo{Project: first.ID, Made: at != "before GitHub"})
			}
			switch at {
			case "before GitHub":
				os.RemoveAll(remote)
			case "empty on GitHub":
				gitT(t, remote, "update-ref", "-d", "refs/heads/main")
			}
			again, err := e.svc.Create(ctx, in)
			if err != nil || again.ID != first.ID || again.Slug != "app" || again.GitHubRepo != "me/app" || len(e.store.projects) != 1 {
				t.Fatalf("again: %+v %v", again, err)
			}
			if gitT(t, remote, "rev-parse", "main") != gitT(t, e.svc.repoDir(again), "rev-parse", "main") {
				t.Error("the project is not what is on GitHub")
			}
			other, err := e.svc.Create(core.WithRequestKey(ctx, "k2"), core.CreateProject{Name: "App"})
			if err != nil || other.Slug != "app-2" {
				t.Errorf("another one: %+v %v", other, err)
			}
			if _, err := e.svc.Create(core.WithRequestKey(ctx, "k3"), core.CreateProject{Name: "App", CreateRemote: true}); err != nil {
				t.Errorf("a third: %v", err)
			}
		})
	}
	e := newEnv(t, nil)
	ctx := context.Background()
	for _, slug := range []string{"left", "fresh"} {
		os.MkdirAll(filepath.Join(e.cfg.ProjectsDir(), slug, "repo.git"), 0o700)
	}
	e.svc.noteCreating(ctx, "a", creating{Slug: "left"})
	between := time.Now()
	time.Sleep(time.Millisecond)
	e.svc.noteCreating(ctx, "b", creating{Slug: "fresh"})
	e.svc.clearCreations(ctx, between)
	if _, err := os.Stat(filepath.Join(e.cfg.ProjectsDir(), "left")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("left behind: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.cfg.ProjectsDir(), "fresh")); err != nil {
		t.Errorf("under way and removed: %v", err)
	}
	// Someone else's repository of that name is not taken over.
	e.remote("me/theirs", "main", map[string]string{"a.txt": "a\n"})
	key := core.WithRequestKey(ctx, "k")
	for range 2 {
		if _, err := e.svc.Create(key, core.CreateProject{Name: "Theirs", CreateRemote: true}); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%v", err)
		}
	}
}

// GitHub cannot be reached between the creation of the repository and the
// first push: for a moment, which nobody notices, or longer. Then the name is
// not lost: the next click takes the repository over.
func TestCreateThroughOutage(t *testing.T) {
	defer func(w []time.Duration) { outagePauses = w }(outagePauses)
	outagePauses = []time.Duration{time.Millisecond, time.Millisecond}
	for _, failures := range []int{1, 100} {
		e := newEnv(t, nil)
		e.svc.FlakeLockTimeout = 0
		dir := t.TempDir()
		real, git, left := e.svc.gitBin, filepath.Join(dir, "git"), filepath.Join(dir, "left")
		writeFile(t, left, strings.Repeat("x\n", failures))
		writeFile(t, git, "#!/bin/sh\nif [ \"$1\" = push ] && [ -s "+left+" ]; then\n  sed -i.old 1d "+left+"\n"+
			"  echo \"fatal: unable to access 'https://github.com/': Could not resolve host: github.com\" >&2; exit 128\nfi\nexec "+real+" \"$@\"\n")
		os.Chmod(git, 0o755)
		e.svc.gitBin = git
		in := core.CreateProject{Name: "App", CreateRemote: true}
		p, err := e.svc.Create(context.Background(), in)
		if failures > 1 {
			if err == nil || !strings.Contains(err.Error(), "Could not resolve host") {
				t.Fatalf("GitHub was down: %v", err)
			}
			e.svc.gitBin = real
			p, err = e.svc.Create(context.Background(), in)
		}
		if err != nil || p.Slug != "app" || p.GitHubRepo != "me/app" || len(e.store.projects) != 1 {
			t.Fatalf("%d failures: %+v %v", failures, p, err)
		}
		if gitT(t, filepath.Join(e.gitRoot, "me/app.git"), "rev-parse", "main") != gitT(t, e.svc.repoDir(p), "rev-parse", "main") {
			t.Error("the project is not in its repository")
		}
		if n, _ := e.store.KVList(context.Background(), kvNamespace); len(n[madeKey("me/app")]) != 0 {
			t.Error("still written down")
		}
	}

	// An existing repository, with work in it and without.
	for repo, work := range map[string]map[string]string{"me/old": {"a.txt": "a\n"}, "me/bare": nil} {
		for _, fails := range []string{"clone", "push"} {
			e := newEnv(t, nil)
			e.svc.FlakeLockTimeout = 0
			if work != nil {
				e.remote(repo, "main", work)
			} else {
				gitT(t, e.gitRoot, "init", "--quiet", "--bare", "-b", "main", repo+".git")
			}
			dir := t.TempDir()
			git, failed := filepath.Join(dir, "git"), filepath.Join(dir, "failed")
			writeFile(t, git, "#!/bin/sh\nif [ \"$1\" = "+fails+" ] && [ ! -e "+failed+" ]; then\n  touch "+failed+"\n"+
				"  echo 'fatal: unable to access: Could not resolve host: github.com' >&2; exit 128\nfi\nexec "+e.svc.gitBin+" \"$@\"\n")
			os.Chmod(git, 0o755)
			e.svc.gitBin = git
			if p, err := e.svc.Create(context.Background(), core.CreateProject{GitHubRepo: repo}); err != nil || p.GitHubRepo != repo {
				t.Errorf("%s, %s fails once: %v", repo, fails, err)
			}
		}
	}

	// What somebody put work into meanwhile is not taken over by a new click.
	e := newEnv(t, nil)
	e.remote("me/app", "main", map[string]string{"a.txt": "a\n"})
	e.commitTo("me/app", "main", map[string]string{"b.txt": "b\n"})
	e.svc.noteMade(context.Background(), "me/app", madeRepo{Project: "gone", Made: true})
	if _, err := e.svc.Create(context.Background(), core.CreateProject{Name: "App", CreateRemote: true}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("%v", err)
	}
}
