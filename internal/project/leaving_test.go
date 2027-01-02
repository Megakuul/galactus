package project

import (
	"context"
	"errors"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// closedGate lets nothing out, and keeps what it was asked about.
type closedGate struct {
	shut  bool
	asked []core.Leaving
}

func (g *closedGate) Leave(_ context.Context, l core.Leaving) error {
	g.asked = append(g.asked, l)
	if g.shut {
		return core.ErrApproval
	}
	return nil
}
func (g *closedGate) Look(ctx context.Context, l core.Leaving) error { return g.Leave(ctx, l) }
func (g *closedGate) ByHand(context.Context, string) error {
	if g.shut {
		return core.ErrApproval
	}
	return nil
}

// Every way from a session to GitHub asks the gate, and changes nothing there
// when it says no.
func TestNothingLeavesThroughAShutGate(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	g := &closedGate{}
	e.svc.Gate = g
	remote := e.remote("acme/app", "main", map[string]string{"a.txt": "a\n"})
	e.remote("acme/other", "main", map[string]string{"a.txt": "a\n"})
	first := gitT(t, remote, "rev-parse", "main")
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	e.commitTo("acme/app", "main", map[string]string{"a.txt": "b\n"})
	dir, _, err := e.svc.Checkout(ctx, p.ID, "sess0001")
	if err != nil {
		t.Fatal(err)
	}
	head := commitIn(t, dir, "Add b", map[string]string{"b.txt": "b\n"})
	before := gitT(t, remote, "for-each-ref")
	tip := gitT(t, remote, "rev-parse", "main")

	g.shut = true
	mode := func(m string) {
		if _, err := e.svc.Update(ctx, p.ID, core.UpdateProject{Delivery: &m}); err != nil {
			t.Fatal(err)
		}
	}
	for name, try := range map[string]func() error{
		"ship":         func() error { _, err := e.svc.Deliver(ctx, p.ID, "sess0001", "sess0001", "", ""); return err },
		"push":         func() error { return e.svc.Push(ctx, p.ID, "sess0001") },
		"pull request": func() error { _, err := e.svc.OpenPR(ctx, p.ID, "sess0001", "Add b", ""); return err },
		"go back":      func() error { _, err := e.svc.GoBack(ctx, p.ID, first, tip); return err },
		"relink":       func() error { _, err := e.svc.SetRepository(ctx, p.ID, "acme/other"); return err },
		"new repo":     func() error { _, err := e.svc.CreateRepository(ctx, p.ID, "acme/fresh"); return err },
		"second owner": func() error { _, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "ACME/app"}); return err },
		"PR mode, ship": func() error {
			mode(core.DeliveryPullRequest)
			defer mode(core.DeliveryPush)
			_, err := e.svc.Deliver(ctx, p.ID, "sess0001", "sess0001", "Add b", "")
			return err
		},
	} {
		if err := try(); !errors.Is(err, core.ErrApproval) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The push after a turn is no delivery: it just does not happen.
	if r, err := e.svc.AutoPush(ctx, p.ID, "sess0001"); err != nil {
		t.Errorf("automatic push: %+v %v", r, err)
	}
	if after := gitT(t, remote, "for-each-ref"); after != before || len(e.gh.pulls) != 0 {
		t.Fatalf("something reached GitHub:\n%s\n%s\n%+v", before, after, e.gh.pulls)
	}
	g.shut = false
	if d, err := e.svc.Deliver(ctx, p.ID, "sess0001", "sess0001", "", ""); err != nil || d.Commit == "" || d.Commit != head && gitT(t, remote, "rev-parse", "main") != d.Commit {
		t.Errorf("open again: %+v %v", d, err)
	}
}

// What an approval covers: that commit, and what git makes of it by itself.
func TestSameAsApproved(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	e.remote("acme/app", "main", map[string]string{"a.txt": "1\n2\n3\n4\n5\n6\n7\n8\n9\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	dir, _, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	approved := commitIn(t, dir, "Work", map[string]string{"a.txt": "one\n2\n3\n4\n5\n6\n7\n8\n9\n"})
	e.commitTo("acme/app", "main", map[string]string{"a.txt": "1\n2\n3\n4\n5\n6\n7\n8\nnine\n"})
	if _, err := e.svc.SyncCheckout(ctx, p.ID, "s1"); err != nil {
		t.Fatal(err)
	}
	same := func(name string, want bool) {
		t.Helper()
		// As a delivery does, it has to be in repo.git to be looked at.
		head := gitT(t, dir, "rev-parse", "HEAD")
		gitT(t, e.svc.repoDir(p), "fetch", "-q", dir, head)
		w, _, err := e.svc.LeavingWork(ctx, p.ID, "s1", head)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := w.SameAs(ctx, approved); err != nil || got != want {
			t.Errorf("%s: %v %v, want %v", name, got, err, want)
		}
	}
	gitT(t, e.svc.repoDir(p), "fetch", "-q", dir, approved)
	same("the commit itself", true)
	gitT(t, dir, "merge", "-q", "--no-edit", "origin/main")
	same("a clean merge", true)
	commitIn(t, dir, "More", map[string]string{"c.txt": "c\n"})
	same("one more commit", false)
	gitT(t, dir, "reset", "-q", "--hard", approved)
	gitT(t, dir, "merge", "-q", "--no-commit", "--no-ff", "origin/main")
	writeFile(t, dir+"/evil.txt", "x\n")
	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "-q", "--no-edit")
	same("something slipped into the merge", false)
	gitT(t, dir, "reset", "-q", "--hard", approved)
	gitT(t, dir, "rebase", "-q", "origin/main")
	same("a clean rebase", true)
	gitT(t, dir, "commit", "-q", "--amend", "-m", "Another text")
	same("another text", false)
}

// Commits of another session inside this one are found.
func TestWithOtherSessions(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	e.remote("acme/app", "main", map[string]string{"a.txt": "a\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	theirs, branch, err := e.svc.Checkout(ctx, p.ID, "s2")
	if err != nil {
		t.Fatal(err)
	}
	bad := commitIn(t, theirs, "Theirs", map[string]string{"t.txt": "t\n"})
	dir, _, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	commitIn(t, dir, "Mine", map[string]string{"m.txt": "m\n"})
	repo := e.svc.repoDir(p)
	gitT(t, repo, "fetch", "-q", theirs, "+HEAD:refs/heads/"+branch)
	with := func() []string {
		t.Helper()
		head := gitT(t, dir, "rev-parse", "HEAD")
		gitT(t, repo, "fetch", "-q", dir, head)
		w, _, err := e.svc.LeavingWork(ctx, p.ID, "s1", head)
		if err != nil {
			t.Fatal(err)
		}
		out, err := w.With(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := with(); len(got) != 0 {
		t.Errorf("its own work: %v", got)
	}
	// Theirs goes on, and another tree of the owner takes only its first commit.
	part, _, err := e.svc.Checkout(ctx, p.ID, "s3")
	if err != nil {
		t.Fatal(err)
	}
	commitIn(t, theirs, "More of theirs", map[string]string{"t2.txt": "t\n"})
	gitT(t, repo, "fetch", "-q", theirs, "+HEAD:refs/heads/"+branch)
	gitT(t, part, "fetch", "-q", repo, bad)
	gitT(t, part, "merge", "-q", "--ff-only", bad)
	w, _, err := e.svc.LeavingWork(ctx, p.ID, "s3", bad)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := w.With(ctx); err != nil || len(got) != 1 || got[0] != branch {
		t.Errorf("the first of two commits: %v %v, want %s", got, err, branch)
	}
	gitT(t, dir, "fetch", "-q", repo, bad)
	gitT(t, dir, "merge", "-q", "--no-edit", bad)
	if got := with(); len(got) != 1 || got[0] != branch {
		t.Errorf("merged: %v, want %s", got, branch)
	}
}
