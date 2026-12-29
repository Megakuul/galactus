package project

// The code of a project in one file, to take it to another Galactus: a git
// bundle of its branches, and of what its sessions have committed and nobody
// else has. Looking and exporting change nothing here.

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

const maxBundledBranches = 5000

// Unsaved is a session with files nobody committed, which no bundle has.
type Unsaved struct {
	SessionID string
	Files     int
}

// UnsavedFiles lists the sessions whose working tree has uncommitted files.
func (s *Service) UnsavedFiles(ctx context.Context, projectID string) ([]Unsaved, error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	unlock := s.lock(p.ID)
	defer unlock()
	ids, err := s.sessionTrees(p)
	if err != nil {
		return nil, err
	}
	var out []Unsaved
	for _, id := range ids {
		dir, err := s.existingCheckout(p, id)
		if err != nil {
			return nil, err
		}
		in, err := s.inspect(ctx, p, dir)
		if err != nil {
			return nil, fmt.Errorf("the working tree of session %s cannot be read: %w", id, err)
		}
		if in.Uncommitted > 0 {
			out = append(out, Unsaved{SessionID: id, Files: in.Uncommitted})
		}
	}
	return out, nil
}

// sessionTrees lists the sessions that have a working tree.
func (s *Service) sessionTrees(p core.Project) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.projectDir(p), "sessions"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if (e.IsDir() || e.Type()&os.ModeSymlink != 0) && !strings.HasPrefix(e.Name(), ".") {
			ids = append(ids, e.Name())
		}
	}
	return ids, nil
}

// Bundle writes the project's code to file, which must not exist, and returns
// the branches in it. The default branch is the bundle's HEAD.
func (s *Service) Bundle(ctx context.Context, projectID, file string) (branches []string, err error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	unlock := s.lock(p.ID)
	defer unlock()
	// GitHub's branches as they are now, if it can be reached.
	if err := s.refresh(ctx, &p, s.RefreshInterval); err != nil {
		s.warn("project: exporting the branches known here", "project", p.ID, "err", err)
	}
	repo := s.repoDir(p)
	format, err := s.objectFormat(ctx, p)
	if err != nil {
		return nil, err
	}
	all := file + ".git" // beside it, so whoever clears up finds both
	defer os.RemoveAll(all)
	if _, err := s.git(ctx, filepath.Dir(file), "init", "--quiet", "--bare", "--object-format="+string(format), "--initial-branch="+p.DefaultBranch, all); err != nil {
		return nil, err
	}
	// Its objects are borrowed, so nothing is copied before the bundle is.
	if err := os.WriteFile(filepath.Join(all, "objects", "info", "alternates"), []byte(s.objectsDir(p)+"\n"), 0o600); err != nil {
		return nil, err
	}

	has := map[string]string{} // branch -> commit
	put := func(branch, sha string) error {
		if _, err := s.git(ctx, all, "update-ref", "refs/heads/"+branch, sha); err != nil {
			return err
		}
		has[branch] = sha
		return nil
	}
	from := "refs/heads/"
	if p.GitHubRepo != "" {
		// refs/heads has the branches from when it was cloned.
		from = "refs/remotes/origin/"
	}
	refs, err := s.git(ctx, repo, "for-each-ref", "--format=%(objectname) %(refname)", from, "refs/heads/"+p.DefaultBranch, "refs/tags/")
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(refs) {
		sha, ref, _ := strings.Cut(strings.TrimSpace(line), " ")
		if strings.HasPrefix(ref, "refs/tags/") {
			if _, err := s.git(ctx, all, "update-ref", ref, sha); err != nil {
				return nil, err
			}
			continue
		}
		branch := strings.TrimPrefix(strings.TrimPrefix(ref, "refs/heads/"), "refs/remotes/origin/")
		if branch == "HEAD" || branch == p.DefaultBranch && ref != "refs/heads/"+branch {
			continue
		}
		if err := put(branch, sha); err != nil {
			return nil, err
		}
	}

	if p.GitHubRepo != "" {
		// Branches only this copy has, from before the project was linked. Most
		// are those of the clone, which GitHub's contain. One command, as
		// there may be thousands of each.
		args := []string{"for-each-ref", "--format=%(objectname) %(refname)"}
		for _, tip := range slices.Compact(slices.Sorted(maps.Values(has))) {
			args = append(args, "--no-merged="+tip)
		}
		refs, err := s.git(ctx, repo, append(args, "refs/heads/")...)
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(refs) {
			sha, ref, _ := strings.Cut(strings.TrimSpace(line), " ")
			if err := put(freeBranch(has, strings.TrimPrefix(ref, "refs/heads/"), "here"), sha); err != nil {
				return nil, err
			}
		}
	}

	ids, err := s.sessionTrees(p)
	if err != nil {
		return nil, err
	}
	published := maps.Clone(has)
	for _, id := range ids {
		if err := s.bundleSession(ctx, p, id, all, published, has, put); err != nil {
			return nil, fmt.Errorf("the commits of session %s cannot be read: %w", id, err)
		}
	}
	if has[p.DefaultBranch] == "" {
		return nil, fmt.Errorf("default branch %s has no commits", p.DefaultBranch)
	}
	if _, err := s.git(ctx, all, "bundle", "create", "--quiet", file, "HEAD", "--branches", "--tags"); err != nil {
		return nil, err
	}
	for b := range has {
		branches = append(branches, b)
	}
	sort.Strings(branches)
	return branches, nil
}

// bundleSession adds what a session has committed to its branches, and its
// stash, unless a published branch has it. The working tree belongs to an agent:
// its objects come through the snapshot, and its names are checked.
func (s *Service) bundleSession(ctx context.Context, p core.Project, id, all string, published, has map[string]string, put func(branch, sha string) error) error {
	dir, err := s.existingCheckout(p, id)
	if err != nil {
		return err
	}
	refs, err := s.sessionRefs(ctx, p, dir)
	if err != nil {
		return err
	}
	root, err := openCheckout(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	short := id[max(0, len(id)-8):]
	snap := ""
	names := make([]string, 0, len(refs))
	for name := range refs {
		if name != "HEAD" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	names = append(names, "HEAD") // last: it is one of them, or detached
	for _, name := range names {
		sha := refs[name]
		branch, isBranch := strings.CutPrefix(name, "refs/heads/")
		switch {
		case name == "refs/stash":
			branch = "stash-" + short
		case name == "HEAD":
			branch = "head-" + short // detached, or one of the branches
		case !isBranch:
			continue
		case !plainBranch(branch):
			branch = "branch-" + short
		}
		if sha == "" {
			continue
		}
		if snap == "" {
			if snap, err = s.snapshot(ctx, p, root, dir); err != nil {
				return err
			}
		}
		if _, err := s.git(ctx, snap, "update-ref", "refs/heads/session", sha); err != nil {
			return fmt.Errorf("%s points at %s, which the working tree does not have", name, shortSHA(sha))
		}
		if _, err := s.git(ctx, all, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", snap, "+refs/heads/session:refs/galactus/session"); err != nil {
			return err
		}
		if slices.Contains(slices.Collect(maps.Values(has)), sha) {
			continue
		}
		if known, err := s.reachable(ctx, all, sha, published); err != nil {
			return err
		} else if known {
			continue
		}
		if err := put(freeBranch(has, branch, short), sha); err != nil {
			return err
		}
	}
	return nil
}

// reachable reports whether one of the branches has the commit. It takes one
// command, however many there are.
func (s *Service) reachable(ctx context.Context, repo, sha string, branches map[string]string) (bool, error) {
	with, err := s.git(ctx, repo, "for-each-ref", "--format=%(refname:lstrip=2)", "--contains="+sha, "refs/heads/")
	if err != nil {
		return false, err
	}
	for b := range strings.Lines(with) {
		if branches[strings.TrimSpace(b)] != "" {
			return true, nil
		}
	}
	return false, nil
}

// freeBranch is the name, or one like it that is free.
func freeBranch(has map[string]string, name, suffix string) string {
	for i := 1; ; i++ {
		free := name
		if i > 1 {
			free = name + "-" + suffix + "-" + strconv.Itoa(i)
		}
		// git keeps no branch a/b beside one named a.
		if !slices.ContainsFunc(branchesOf(has), func(b string) bool {
			return b == free || strings.HasPrefix(b, free+"/") || strings.HasPrefix(free, b+"/")
		}) {
			return free
		}
	}
}

func branchesOf(has map[string]string) []string {
	out := make([]string, 0, len(has))
	for b := range has {
		out = append(out, b)
	}
	return out
}

// plainBranch: a branch name without anything git gives a meaning.
func plainBranch(b string) bool {
	if b == "" || len(b) > 200 || b == "HEAD" || strings.HasPrefix(b, "-") || strings.Contains(b, "..") || strings.Contains(b, "//") || strings.HasSuffix(b, "/") || strings.HasPrefix(b, "/") {
		return false
	}
	for part := range strings.SplitSeq(b, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") || strings.HasSuffix(part, ".") {
			return false
		}
	}
	return strings.Trim(b, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-/+#@") == ""
}

// CreateFromBundle is Create for a project whose code is in a bundle. It has no
// GitHub repository; SetRepository links it afterwards. branch is the default
// branch. The bundle comes from a user: it is read like a repository of
// somebody else's.
func (s *Service) CreateFromBundle(ctx context.Context, in core.CreateProject, bundle, branch string) (core.Project, error) {
	if in.GitHubRepo != "" || in.CreateRemote {
		return core.Project{}, invalid("a project from a bundle is linked afterwards")
	}
	if !plainBranch(branch) || isSessionBranch(branch) {
		return core.Project{}, invalid("%q cannot be a default branch", branch)
	}
	return s.create(ctx, in, func(p *core.Project) error { return s.unbundle(ctx, p, bundle, branch) })
}

func (s *Service) unbundle(ctx context.Context, p *core.Project, bundle, branch string) error {
	repo := s.repoDir(*p)
	if err := s.newRepoDir(*p); err != nil {
		return err
	}
	if _, err := s.git(ctx, s.projectDir(*p), "clone", "--bare", "--quiet", bundle, repo); err != nil {
		return fmt.Errorf("%w: the code in this file cannot be read: %v", core.ErrInvalid, err)
	}
	if _, err := s.git(ctx, repo, "remote", "remove", "origin"); err != nil {
		return err
	}
	// Nothing that is missing may surface later, in a session.
	if _, err := s.git(ctx, repo, "fsck", "--connectivity-only", "--no-dangling", "--no-progress"); err != nil {
		return fmt.Errorf("%w: the code in this file is incomplete: %v", core.ErrInvalid, err)
	}
	refs, err := s.git(ctx, repo, "for-each-ref", "--format=%(objecttype) %(refname)")
	if err != nil {
		return err
	}
	n, found := 0, false
	for line := range strings.Lines(refs) {
		kind, ref, _ := strings.Cut(strings.TrimSpace(line), " ")
		n++
		switch {
		case strings.HasPrefix(ref, "refs/tags/"):
		case strings.HasPrefix(ref, "refs/heads/") && kind == "commit":
			found = found || ref == "refs/heads/"+branch
		default:
			return invalid("this file has %s, which is no branch", ref)
		}
	}
	if n > maxBundledBranches {
		return invalid("this file has %d branches and tags, more than %d", n, maxBundledBranches)
	}
	if !found {
		return invalid("this file lacks the default branch %s", branch)
	}
	p.DefaultBranch = branch
	_, err = s.git(ctx, repo, "symbolic-ref", "HEAD", "refs/heads/"+branch)
	return err
}
