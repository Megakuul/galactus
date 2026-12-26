package session

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/megakuul/galactus/internal/agent"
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

// Sessions from before Antigravity had a config directory for each go on with
// their conversation: their own directories were mounted over the account's,
// and $HOME/.gemini led there.
func TestAntigravityOldSession(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.login("agy-a", "ta")
	s := h.start(core.StartSession{Agent: core.AgentAntigravity, Prompt: "say:x"})
	h.waitState(s.ID, core.SessionIdle)
	got, _ := h.m.Get(ctx, s.ID)
	h.shutdown(h.m)

	acc, base := h.account("agy-a"), filepath.Join(h.cfg.SessionsDir(), s.ID)
	agy := filepath.Join(".gemini", "antigravity-cli")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(base, "private", "log"), 0o700))
	must(os.WriteFile(filepath.Join(base, "private", "log", "old.log"), []byte("x"), 0o600))
	must(os.RemoveAll(filepath.Join(base, "home", ".gemini")))
	must(os.Symlink(filepath.Join(acc.ConfigDir, ".gemini"), filepath.Join(base, "home", ".gemini")))

	h.open()
	seq := h.lastSeq(s.ID)
	h.send(s.ID, "again")
	h.waitEvent(s.ID, seq, core.EventAssistant, "ack 2: again")
	if now := h.waitState(s.ID, core.SessionIdle); now.AgentRef != got.AgentRef {
		t.Errorf("another conversation: %s, was %s", now.AgentRef, got.AgentRef)
	}
	if b, err := os.ReadFile(filepath.Join(base, "config", agy, "log", "old.log")); err != nil || string(b) != "x" {
		t.Errorf("its own directories did not move: %q %v", b, err)
	}
	if _, err := os.Lstat(filepath.Join(base, "private")); err == nil {
		t.Error("the old directory is still there")
	}
	if to, err := os.Readlink(filepath.Join(base, "home", ".gemini")); err != nil || to != filepath.Join(base, "config", ".gemini") {
		t.Errorf("its home leads to %q %v", to, err)
	}
	entries, _ := os.ReadDir(filepath.Join(acc.ConfigDir, agy))
	for _, e := range entries {
		if e.Name() != filepath.Base(agent.Antigravity{}.CredentialFile()) {
			t.Errorf("a session left %s with the account", e.Name())
		}
	}
}
