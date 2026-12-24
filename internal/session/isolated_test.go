package session

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// Whatever starts or moves work, an isolated project stays on its accounts.
func TestIsolatedProjectAccounts(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.projects.only = []string{"claude-b"}
	s := h.start(core.StartSession{Prompt: "say:x"})
	if s.AccountID != "claude-b" {
		t.Fatalf("started on %s", s.AccountID)
	}
	h.waitState(s.ID, core.SessionIdle)
	if _, err := h.m.Start(ctx, core.StartSession{ProjectID: "p1", AccountID: "claude-a", Prompt: "say:x"}); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("started on a named account that is not on the list: %v", err)
	}
	if _, err := h.m.Start(ctx, core.StartSession{ProjectID: "p1", Agent: core.AgentCodex, Prompt: "say:x"}); !errors.Is(err, core.ErrNoAccount) {
		t.Errorf("started on an agent without an account of the project: %v", err)
	}
	if _, err := h.m.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: "claude-a"}); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("handed off: %v", err)
	}
	if _, err := h.ask(ctx, "say:answer"); err != nil {
		t.Fatal(err)
	}
	if rec, err := h.m.loadChat(ctx, chatKey("p1", "installation")); err != nil || rec.AccountID != "claude-b" {
		t.Errorf("the chat answered on %+v", rec)
	}

	// The list changed under the session: it does not go on.
	h.projects.only = []string{"claude-a"}
	if err := h.m.mayContinue(ctx, s); err == nil {
		t.Error("would continue on an account taken off the list")
	}
}

func TestLostLoginStaysInIsolatedProject(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.projects.only = []string{"claude-b"}
	h.login("claude-b", "tb")
	h.revoke("tb")
	s := h.start(core.StartSession{Prompt: "say:x"})
	if got := h.waitState(s.ID, core.SessionFailed); got.AccountID != "claude-b" {
		t.Fatalf("moved to %s", got.AccountID)
	}
}

// What the CLI keeps per conversation goes to the session's directory
// although its $HOME is the account's.
func TestAntigravityPrivateDirs(t *testing.T) {
	h := newHarness(t, config.Sandbox{})
	s := h.start(core.StartSession{Agent: core.AgentAntigravity, Prompt: "say:x"})
	h.waitState(s.ID, core.SessionIdle)
	r, err := h.m.active(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	binds := r.binds
	r.mu.Unlock()
	if len(binds) == 0 {
		t.Fatal("no private directories")
	}
	for _, b := range binds {
		if rel, err := filepath.Rel(h.m.cfg.SessionsDir(), b.Source); err != nil || !filepath.IsLocal(rel) {
			t.Errorf("%s is not in the sessions' directory", b.Source)
		}
	}
}
