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
