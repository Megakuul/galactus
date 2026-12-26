package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestSetRepository(t *testing.T) { bothFormats(t, testSetRepository) }

func testSetRepository(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	e.remote("me/app", "main", map[string]string{"a.txt": "1\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "App", GitHubRepo: "me/app"})
	if err != nil {
		t.Fatal(err)
	}
	dir, branch, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]string{"me/app": "already", "nonsense": "owner/name", "me/missing": "does not exist"} {
		if _, err := e.svc.SetRepository(ctx, p.ID, repo); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", repo, err)
		}
	}

	// Moved and developed further, with another default branch: the session
	// goes on and pushes there.
	gitT(t, e.gitRoot, "clone", "--quiet", "--bare", "me/app.git", "you/moved.git")
	gitT(t, filepath.Join(e.gitRoot, "you/moved.git"), "branch", "-m", "main", "trunk")
	tip := e.commitTo("you/moved", "trunk", map[string]string{"b.txt": "2\n"})
	got, err := e.svc.SetRepository(ctx, p.ID, " you/moved ")
	if err != nil {
		t.Fatal(err)
	}
	if got.GitHubRepo != "you/moved" || got.DefaultBranch != "trunk" || e.store.projects[p.ID].GitHubRepo != "you/moved" {
		t.Errorf("project %+v", got)
	}
	writeFile(t, filepath.Join(dir, "c.txt"), "3\n")
	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "--quiet", "-m", "feat: c")
	if err := e.svc.Push(ctx, p.ID, "s1"); err != nil {
		t.Fatal(err)
	}
	if gitT(t, filepath.Join(e.gitRoot, "you/moved.git"), "rev-parse", branch) != gitT(t, dir, "rev-parse", "HEAD") {
		t.Error("the session's branch is not in the new repository")
	}
	dir2, _, err := e.svc.Checkout(ctx, p.ID, "s2")
	if err != nil || gitT(t, dir2, "rev-parse", "HEAD") != tip {
		t.Errorf("a new session does not start from the new default branch: %v", err)
	}

	// Another history: not while a working tree of the old one is there.
	e.remote("me/other", "main", map[string]string{"z.txt": "9\n"})
	if _, err := e.svc.SetRepository(ctx, p.ID, "me/other"); !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), "2 session(s)") {
		t.Fatalf("with open sessions: %v", err)
	}
	if now, _ := e.svc.Get(ctx, p.ID); now.GitHubRepo != "you/moved" {
		t.Fatalf("a refused change was stored: %+v", now)
	}
	for _, id := range []string{"s1", "s2"} {
		if err := e.svc.ReleaseCheckoutForce(ctx, p.ID, id); err != nil {
			t.Fatal(err)
		}
	}
	if got, err = e.svc.SetRepository(ctx, p.ID, "me/other"); err != nil || got.DefaultBranch != "main" {
		t.Fatalf("%+v %v", got, err)
	}
	dir3, _, err := e.svc.Checkout(ctx, p.ID, "s3")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir3, "z.txt")); err != nil {
		t.Error("the new session has the old code")
	}
	if old, _ := filepath.Glob(e.svc.repoDir(got) + ".before-*"); len(old) != 1 || gitT(t, old[0], "rev-parse", branch) == "" {
		t.Errorf("the old copy is gone: %v", old)
	}
	if left, _ := filepath.Glob(filepath.Join(e.svc.projectDir(got), ".relink-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	e.noTokenOnDisk()
}

// A project made without GitHub gets its first repository.
func TestSetFirstRepository(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	e.svc.FlakeLockTimeout = 0
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "Local"})
	if err != nil {
		t.Fatal(err)
	}
	bare := filepath.Join(e.gitRoot, "me/new.git")
	gitT(t, e.gitRoot, "init", "--quiet", "--bare", "--object-format=sha1", "-b", "main", bare)
	got, err := e.svc.SetRepository(ctx, p.ID, "me/new")
	if err != nil {
		t.Fatal(err)
	}
	if got.GitHubRepo != "me/new" || gitT(t, bare, "rev-parse", "main") != gitT(t, e.svc.repoDir(p), "rev-parse", "main") {
		t.Errorf("the project's history is not in the repository: %+v", got)
	}
	gitT(t, e.gitRoot, "init", "--quiet", "--bare", "--object-format=sha256", "-b", "main", filepath.Join(e.gitRoot, "me/new256.git"))
	if _, err := e.svc.SetRepository(ctx, p.ID, "me/new256"); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "sha256") {
		t.Errorf("another object format: %v", err)
	}
}

// A project that has only ever been here gets its first repository in the
// middle of the work: all of it is still there, and goes on.
func TestLinkLocalProjectWithWork(t *testing.T) {
	for _, how := range []string{"empty", "created", "copy"} {
		t.Run(how, func(t *testing.T) { testLinkWithWork(t, how) })
	}
}

func testLinkWithWork(t *testing.T, how string) {
	ctx := context.Background()
	e := newEnv(t, nil)
	e.svc.FlakeLockTimeout = 0
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "Local"})
	if err != nil {
		t.Fatal(err)
	}
	repo := e.svc.repoDir(p)
	if how == "copy" { // somebody pushed it there by hand a while ago
		gitT(t, e.gitRoot, "clone", "--quiet", "--bare", repo, "me/new.git")
	}
	checkout := func(id string) string {
		t.Helper()
		dir, _, err := e.svc.Checkout(ctx, p.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	done := checkout("done")
	for _, n := range []string{"one", "two", "three", "four"} {
		commitIn(t, done, "feat: "+n, map[string]string{n + ".txt": n + "\n"})
	}
	if _, err := e.svc.Deliver(ctx, p.ID, "done", "", "", ""); err != nil {
		t.Fatal(err)
	}
	tip := gitT(t, repo, "rev-parse", "main")
	// Work that is nowhere else yet, committed and not.
	open := checkout("open")
	mine := commitIn(t, open, "feat: mine", map[string]string{"mine.txt": "1\n"})
	if err := os.WriteFile(filepath.Join(open, "draft.txt"), []byte("not committed\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	bare := filepath.Join(e.gitRoot, "me/new.git")
	if how == "created" {
		_, err = e.svc.CreateRepository(ctx, p.ID, "me/new")
	} else {
		if how == "empty" {
			gitT(t, e.gitRoot, "init", "--quiet", "--bare", "--object-format=sha1", "-b", "main", bare)
		}
		_, err = e.svc.SetRepository(ctx, p.ID, "me/new")
	}
	if err != nil {
		t.Fatal(err)
	}

	if gitT(t, bare, "rev-parse", "main") != tip || gitT(t, repo, "rev-parse", "main") != tip {
		t.Error("the finished work is not on both sides")
	}
	if gitT(t, open, "rev-parse", "HEAD") != mine {
		t.Error("the commit of the open session")
	}
	if b, _ := os.ReadFile(filepath.Join(open, "draft.txt")); string(b) != "not committed\n" {
		t.Error("the uncommitted file")
	}
	// Its commit is still known to be only here, and closing says so.
	if st, err := e.svc.CheckoutStatus(ctx, p.ID, "open"); err != nil || st.Unpushed != 1 {
		t.Errorf("%+v %v", st, err)
	}
	if err := e.svc.ReleaseCheckout(ctx, p.ID, "open"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("closing would lose it: %v", err)
	}
	if err := e.svc.Push(ctx, p.ID, "open"); err != nil {
		t.Fatal(err)
	}
	if branch := gitT(t, open, "branch", "--show-current"); gitT(t, bare, "rev-parse", branch) != mine {
		t.Error("the branch is not on GitHub")
	}
	os.Remove(filepath.Join(open, "draft.txt"))
	if _, err := e.svc.Deliver(ctx, p.ID, "open", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if gitT(t, bare, "rev-parse", "main") != mine {
		t.Error("the open session cannot deliver to GitHub")
	}
	e.noTokenOnDisk()
}

// Finished work that only this server has is not hidden by a repository that
// is behind: it is pushed, or the change is refused.
func TestSetRepositoryBehind(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	e.svc.FlakeLockTimeout = 0
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "Local"})
	if err != nil {
		t.Fatal(err)
	}
	repo := e.svc.repoDir(p)
	for _, name := range []string{"behind", "apart"} {
		gitT(t, e.gitRoot, "clone", "--quiet", "--bare", repo, "me/"+name+".git")
	}
	apart := filepath.Join(e.gitRoot, "me/apart.git")
	theirs := e.commitTo("me/apart", "main", map[string]string{"theirs.txt": "1\n"})

	dir, _, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	commitIn(t, dir, "feat: one", map[string]string{"one.txt": "1\n"})
	commitIn(t, dir, "feat: two", map[string]string{"two.txt": "2\n"})
	if _, err := e.svc.Deliver(ctx, p.ID, "s1", "", "", ""); err != nil {
		t.Fatal(err)
	}
	tip := gitT(t, repo, "rev-parse", "main")

	_, err = e.svc.SetRepository(ctx, p.ID, "me/apart")
	if !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), `2 commits, the newest "feat: two"`) || !strings.Contains(err.Error(), `1 commit, the newest "external"`) {
		t.Errorf("both sides have commits: %v", err)
	}
	if gitT(t, apart, "rev-parse", "main") != theirs || gitT(t, repo, "rev-parse", "main") != tip || e.store.projects[p.ID].GitHubRepo != "" || gitT(t, repo, "remote") != "" {
		t.Error("the refused change left something behind")
	}

	if _, err := e.svc.SetRepository(ctx, p.ID, "me/behind"); err != nil {
		t.Fatal(err)
	}
	if gitT(t, filepath.Join(e.gitRoot, "me/behind.git"), "rev-parse", "main") != tip || gitT(t, repo, "rev-parse", "main") != tip {
		t.Error("the finished work is not on both sides")
	}
	dir2, _, err := e.svc.Checkout(ctx, p.ID, "s2")
	if err != nil || gitT(t, dir2, "rev-parse", "HEAD") != tip {
		t.Errorf("a new session does not see the finished work: %v", err)
	}
}

// A repository made with a README does not replace code that is only here.
func TestSetFirstRepositoryOtherHistory(t *testing.T) { bothFormats(t, testSetFirstRepositoryOther) }

func testSetFirstRepositoryOther(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	e.svc.FlakeLockTimeout = 0
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "Local"})
	if err != nil {
		t.Fatal(err)
	}
	tip := gitT(t, e.svc.repoDir(p), "rev-parse", "main")
	e.remote("me/readme", "main", map[string]string{"README.md": "hi\n"})
	if _, err := e.svc.SetRepository(ctx, p.ID, "me/readme"); !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), "empty repository") {
		t.Errorf("%v", err)
	}
	if gitT(t, e.svc.repoDir(p), "rev-parse", "main") != tip || e.store.projects[p.ID].GitHubRepo != "" {
		t.Error("the project changed")
	}
}

func TestCreateRepository(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	e.svc.FlakeLockTimeout = 0
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "Local"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CreateRepository(ctx, p.ID, "nonsense"); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("%v", err)
	}
	got, err := e.svc.CreateRepository(ctx, p.ID, "")
	if err != nil || got.GitHubRepo != "me/local" {
		t.Fatalf("%+v %v", got, err)
	}
	if gitT(t, filepath.Join(e.gitRoot, "me/local.git"), "rev-parse", "main") != gitT(t, e.svc.repoDir(p), "rev-parse", "main") {
		t.Error("the project is not in its new repository")
	}
	if got, err = e.svc.CreateRepository(ctx, p.ID, "acme/moved"); err != nil || got.GitHubRepo != "acme/moved" {
		t.Errorf("%+v %v", got, err)
	}

	// GitHub's choice of the object format cannot be undone here.
	e.gh.format = "sha256"
	if _, err = e.svc.CreateRepository(ctx, p.ID, "acme/sha256"); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "acme/sha256 was created") {
		t.Errorf("%v", err)
	}
	if now := e.store.projects[p.ID].GitHubRepo; now != "acme/moved" {
		t.Errorf("linked to %s", now)
	}
}

// A new project starts from an empty repository, on the branch GitHub named.
func TestCreateFromEmptyRepository(t *testing.T) { bothFormats(t, testCreateFromEmpty) }

func testCreateFromEmpty(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	e.svc.FlakeLockTimeout = 0
	bare := filepath.Join(e.gitRoot, "me/fresh.git")
	gitT(t, e.gitRoot, "init", "--quiet", "--bare", "--object-format="+e.format, "-b", "trunk", bare)
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "me/fresh"})
	if err != nil {
		t.Fatal(err)
	}
	if p.DefaultBranch != "trunk" || p.GitHubRepo != "me/fresh" || !strings.Contains(gitT(t, bare, "ls-tree", "-r", "--name-only", "trunk"), "docs/IDEA.md") {
		t.Errorf("%+v", p)
	}
	e.wantFormat(e.svc.repoDir(p))
	dir, _, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	commitIn(t, dir, "feat: one", map[string]string{"one.txt": "1\n"})
	if _, err := e.svc.Deliver(ctx, p.ID, "s1", "", "", ""); err != nil {
		t.Errorf("the first delivery: %v", err)
	}

	// Commits, but none on the default branch: that is not empty.
	odd := filepath.Join(e.gitRoot, "me/odd.git")
	gitT(t, e.gitRoot, "init", "--quiet", "--bare", "--object-format="+e.format, "-b", "main", odd)
	e.commitTo("me/odd", "side", map[string]string{"a.txt": "1\n"})
	if _, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "me/odd"}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("a repository with commits elsewhere: %v", err)
	}
}
