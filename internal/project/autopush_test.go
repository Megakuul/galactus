package project

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestAutoPush(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	remote := e.remote("acme/app", "main", map[string]string{"a.txt": "a\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil || p.AutoPush != core.AutoPushOn {
		t.Fatalf("on by default: %q %v", p.AutoPush, err)
	}
	sid := core.NewID()
	dir, branch, err := e.svc.Checkout(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	commit := func(msg string) {
		writeFile(t, filepath.Join(dir, "c.txt"), msg)
		gitT(t, dir, "add", "c.txt")
		gitT(t, dir, "commit", "--quiet", "-m", msg)
	}
	push := func(want core.PushResult) {
		t.Helper()
		if got, err := e.svc.AutoPush(ctx, p.ID, sid); err != nil || got != want {
			t.Fatalf("%+v, want %+v (%v)", got, want, err)
		}
	}
	onGitHub := func() string {
		out, _ := gitTErr(remote, "rev-parse", "--verify", "--quiet", branch)
		return strings.TrimSpace(out)
	}

	push(core.PushResult{}) // no commit, no branch on GitHub
	if onGitHub() != "" {
		t.Fatal("an empty branch was pushed")
	}
	commit("one")
	commit("two")
	push(core.PushResult{Branch: branch, Commits: 2})
	if onGitHub() != gitT(t, dir, "rev-parse", "HEAD") {
		t.Fatal("not pushed")
	}
	calls := len(e.gh.calls)
	push(core.PushResult{})
	if len(e.gh.calls) != calls {
		t.Error("GitHub was asked although nothing is new")
	}
	// A rewritten commit replaces what Galactus pushed.
	gitT(t, dir, "commit", "--quiet", "--amend", "-m", "two, reworded")
	push(core.PushResult{Branch: branch, Commits: 1})

	// What is under review only moves with `galactus pr`.
	if _, err := e.svc.OpenPR(ctx, p.ID, sid, "Add c", ""); err != nil {
		t.Fatal(err)
	}
	reviewed := onGitHub()
	commit("three")
	push(core.PushResult{Branch: branch, Commits: 1, HeldBy: 1})
	if onGitHub() != reviewed {
		t.Fatal("the branch of an open pull request moved")
	}
	e.gh.pulls[0]["state"] = "closed"
	push(core.PushResult{Branch: branch, Commits: 1})

	// Off.
	off := core.AutoPushOff
	if p, err = e.svc.Update(ctx, p.ID, core.UpdateProject{AutoPush: &off}); err != nil || p.AutoPush != off {
		t.Fatalf("%+v %v", p, err)
	}
	commit("four")
	push(core.PushResult{})
	bad := "sometimes"
	if _, err := e.svc.Update(ctx, p.ID, core.UpdateProject{AutoPush: &bad}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("bad value: %v", err)
	}
	e.noTokenOnDisk()
}

func TestAutoPushWithoutGitHub(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "local"})
	if err != nil {
		t.Fatal(err)
	}
	sid := core.NewID()
	if _, _, err := e.svc.Checkout(ctx, p.ID, sid); err != nil {
		t.Fatal(err)
	}
	if res, err := e.svc.AutoPush(ctx, p.ID, sid); err != nil || res != (core.PushResult{}) {
		t.Errorf("%+v %v", res, err)
	}
}

func TestStandIn(t *testing.T) {
	e := newEnv(t, nil)
	ctx := t.Context()
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "Stand-in", DefaultAgent: core.AgentAntigravity})
	if err != nil || p.StandIn != core.StandInAuto {
		t.Fatalf("anybody by default: %q %v", p.StandIn, err)
	}
	for _, v := range []string{"codex", core.StandInOff, core.StandInAuto} {
		if p, err = e.svc.Update(ctx, p.ID, core.UpdateProject{StandIn: &v}); err != nil || p.StandIn != v {
			t.Errorf("%s: %q %v", v, p.StandIn, err)
		}
		if got, err := e.svc.Get(ctx, p.ID); err != nil || got.StandIn != v {
			t.Errorf("%s, stored: %q %v", v, got.StandIn, err)
		}
	}
	// Its own provider does not let it, so it cannot stand in for itself.
	bad := "antigravity"
	if _, err := e.svc.Update(ctx, p.ID, core.UpdateProject{StandIn: &bad}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("antigravity: %v", err)
	}
}
