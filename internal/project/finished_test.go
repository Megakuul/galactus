package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func TestReleaseFinished(t *testing.T) { bothFormats(t, testReleaseFinished) }

func testReleaseFinished(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	remote := e.remote("acme/app", "main", map[string]string{"a.txt": "a\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	checkout := func(id string) (dir, branch string) {
		t.Helper()
		dir, branch, err := e.svc.Checkout(ctx, p.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		return dir, branch
	}
	kept := func(id, dir, why string) {
		t.Helper()
		if left, err := e.svc.Unfinished(ctx, p.ID, id); err != nil || !strings.Contains(left, why) {
			t.Errorf("left %q %v, want %q", left, err, why)
		}
		if err := e.svc.ReleaseFinished(ctx, p.ID, id); !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), why) {
			t.Errorf("release: %v, want %q", err, why)
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
			t.Fatalf("the checkout is damaged: %v", err)
		}
	}
	released := func(id, dir string) {
		t.Helper()
		if left, err := e.svc.Unfinished(ctx, p.ID, id); err != nil || left != "" {
			t.Fatalf("left %q %v", left, err)
		}
		if left, err := e.svc.Unsaved(ctx, p.ID, id); err != nil {
			t.Errorf("%s: unsaved: %q %v", id, left, err)
		}
		if err := e.svc.ReleaseFinished(ctx, p.ID, id); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("still there: %v", err)
		}
	}

	// Never touched, with a read-only directory as a module cache has them.
	dir, _ := checkout("sess0000")
	writeFile(t, filepath.Join(dir, ".git", "cache", "x"), "x")
	os.Chmod(filepath.Join(dir, ".git", "cache"), 0o555)
	released("sess0000", dir)
	released("sess0000", dir) // again: nothing to do

	// Uncommitted, committed, pushed on its own, delivered.
	dir, branch := checkout("sess0001")
	writeFile(t, filepath.Join(dir, "b.txt"), "b\n")
	kept("sess0001", dir, "1 uncommitted file(s) (b.txt)")
	commitIn(t, dir, "Add b", map[string]string{"b.txt": "b\n"})
	kept("sess0001", dir, "1 commit(s) not on GitHub")
	if left, err := e.svc.Unsaved(ctx, p.ID, "sess0001"); err != nil || !strings.Contains(left, "1 commit(s) not on GitHub") {
		t.Errorf("unsaved: %q %v", left, err)
	}
	if _, err := e.svc.AutoPush(ctx, p.ID, "sess0001"); err != nil {
		t.Fatal(err)
	}
	kept("sess0001", dir, "1 commit on ")
	// A branch that is not checked out counts too.
	gitT(t, dir, "checkout", "--quiet", "--detach", "origin/main")
	kept("sess0001", dir, "1 commit on "+branch)
	gitT(t, dir, "checkout", "--quiet", branch)
	if ok, err := e.svc.Handed(ctx, p.ID, "sess0001"); ok || err != nil {
		t.Errorf("handed before the delivery: %v %v", ok, err)
	}
	if _, err := e.svc.Deliver(ctx, p.ID, "sess0001", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if ok, err := e.svc.Handed(ctx, p.ID, "x", "sess0001"); !ok || err != nil {
		t.Errorf("handed: %v %v", ok, err)
	}
	released("sess0001", dir)

	// A pull request: open, with newer commits, closed, merged by squashing.
	dir, branch = checkout("sess0002")
	commitIn(t, dir, "Add c", map[string]string{"c.txt": "c\n"})
	if _, err := e.svc.OpenPR(ctx, p.ID, "sess0002", "Add c", ""); err != nil {
		t.Fatal(err)
	}
	if left, err := e.svc.Unfinished(ctx, p.ID, "sess0002"); err != nil || left != "" {
		t.Errorf("an open pull request: %q %v", left, err)
	}
	commitIn(t, dir, "Add d", map[string]string{"d.txt": "d\n"})
	kept("sess0002", dir, "commit(s) not on GitHub")
	gitT(t, dir, "reset", "--quiet", "--hard", "HEAD~1")
	e.gh.pulls[0]["state"] = "closed"
	kept("sess0002", dir, "pull request #1, which was closed without being merged")
	e.gh.pulls[0]["merged_at"] = "2026-12-23T10:00:00Z"
	gitT(t, remote, "branch", "-D", branch)
	now := e.svc.now
	e.svc.now = func() time.Time { return now().Add(time.Hour) }
	released("sess0002", dir)

	if ids, err := e.svc.Checkouts(ctx, p.ID); err != nil || len(ids) != 0 {
		t.Errorf("checkouts %v %v", ids, err)
	}
	e.noTokenOnDisk()
}

// A project without GitHub: work in repo.git that is not on the default
// branch was not delivered.
func TestReleaseFinishedWithoutGitHub(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "local"})
	if err != nil {
		t.Fatal(err)
	}
	dir, _, err := e.svc.Checkout(ctx, p.ID, "sess0001")
	if err != nil {
		t.Fatal(err)
	}
	commitIn(t, dir, "Add b", map[string]string{"b.txt": "b\n"})
	if left, err := e.svc.Unfinished(ctx, p.ID, "sess0001"); err != nil || left == "" {
		t.Errorf("left %q %v", left, err)
	}
	if _, err := e.svc.Deliver(ctx, p.ID, "sess0001", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ReleaseFinished(ctx, p.ID, "sess0001"); err != nil {
		t.Error(err)
	}
}

func TestSweepCheckouts(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "local"})
	if err != nil {
		t.Fatal(err)
	}
	dir, _, err := e.svc.Checkout(ctx, p.ID, "sess0001")
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Dir(dir)
	for _, d := range []string{removingPrefix + "sess0002", ".tmp-sess0003-1", ".tmp-sess0004-1"} {
		writeFile(t, filepath.Join(parent, d, "f"), "x")
	}
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(filepath.Join(parent, ".tmp-sess0003-1"), old, old)
	if err := e.svc.SweepCheckouts(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(parent)
	var names []string
	for _, en := range entries {
		names = append(names, en.Name())
	}
	if got := strings.Join(names, " "); got != ".tmp-sess0004-1 sess0001" {
		t.Errorf("left %q", got)
	}
}
