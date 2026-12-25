package session

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func (h *harness) free(id string) string {
	h.t.Helper()
	a, err := h.m.FreeAccount(ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	if a == nil {
		return ""
	}
	return a.ID
}

// A session that waits for a short limit names the account that is free and
// goes on there at the user's word: the same session, with its queue, and the
// cut-off turn is picked up once.
func TestMoveOn(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:begun"})
	h.waitState(s.ID, core.SessionIdle)
	if h.free(s.ID) != "" {
		t.Error("offered while nothing waits")
	}
	if _, err := h.m.MoveOn(ctx, s.ID, ""); !errors.Is(err, core.ErrConflict) {
		t.Errorf("moved a session at rest: %v", err)
	}
	h.send(s.ID, "limit:3600")
	h.waitState(s.ID, core.SessionLimited)
	h.send(s.ID, "say:queued")
	time.Sleep(5 * limitPoll)
	if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionLimited || got.AccountID != "claude-a" {
		t.Fatalf("left a short limit by itself: %+v", got)
	}
	if got := h.free(s.ID); got != "claude-b" {
		t.Fatalf("free account %q", got)
	}
	if _, err := h.m.MoveOn(ctx, s.ID, "codex-a"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("moved to another provider: %v", err)
	}
	if _, err := h.m.MoveOn(ctx, s.ID, "claude-b"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.m.MoveOn(ctx, s.ID, "claude-b"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("a second press: %v", err)
	}
	h.waitEvent(s.ID, 0, core.EventState, "at the user's request")
	h.waitEvent(s.ID, 0, core.EventAssistant, `"queued"`)
	got := h.waitState(s.ID, core.SessionIdle)
	if got.AccountID != "claude-b" || got.QueuedMessages != 0 {
		t.Errorf("%+v", got)
	}
	if n := h.count(s.ID, core.EventUser, "cut off"); n != 1 {
		t.Errorf("the cut-off turn was picked up %d times", n)
	}
	if n := h.count(s.ID, core.EventUser, "queued"); n != 1 {
		t.Errorf("the queued message was delivered %d times", n)
	}
}

// Nothing is offered that the session may not use or that has no room.
func TestFreeAccountRespects(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	acc := &fakeAccess{sessions: map[string]string{}, may: map[string]bool{
		"bob project p1": true, "bob account claude-a": true, "bob account claude-b": true}}
	h.m.deps.Access = acc
	s, err := h.m.Start(core.WithActor(ctx, "bob"), core.StartSession{ProjectID: "p1", AccountID: "claude-a", Prompt: "limit:3600"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(s.ID, core.SessionLimited)
	offered := func(what, want string) {
		t.Helper()
		if got := h.free(s.ID); got != want {
			t.Errorf("%s: offered %q, want %q", what, got, want)
		}
	}
	offered("room", "claude-b")

	week := core.Usage{WindowPercent: 5, WeeklyPercent: 85, WindowResets: time.Now().Add(time.Hour), WeeklyResets: time.Now().Add(72 * time.Hour)}
	h.setUsage("claude-b", 20, week)
	offered("only what the owner keeps free", "")
	h.setUsage("claude-b", 10, week)
	offered("a little room", "claude-b")
	if a, _ := h.m.FreeAccount(ctx, s.ID); a == nil || a.Left != 5 {
		t.Errorf("what is kept free is not left: %+v", a)
	}

	h.setUsage("claude-b", 0, core.Usage{WindowPercent: -1, WeeklyPercent: 5, WeeklyResets: time.Now().Add(72 * time.Hour)})
	if a, _ := h.m.FreeAccount(ctx, s.ID); a == nil || a.Left != -1 {
		t.Errorf("half known usage is stated as known: %+v", a)
	}

	project := func(tied string, only []string) {
		h.projects.mu.Lock()
		defer h.projects.mu.Unlock()
		h.projects.tied, h.projects.only = tied, only
	}
	project("claude-a", nil)
	offered("a project tied to an account", "")
	project("", []string{"claude-a"})
	offered("an isolated project", "")
	project("", nil)

	acc.mu.Lock()
	delete(acc.may, "bob account claude-b")
	acc.mu.Unlock()
	offered("an account the user may not use", "")
	if _, err := h.m.MoveOn(ctx, s.ID, "claude-b"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("moved to an account the user may not use: %v", err)
	}
}

// With the setting off a long limit is waited for, and the account is offered.
func TestAtLimitOff(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	if set, err := h.m.AtLimit(ctx); err != nil || !set.Claude {
		t.Fatalf("%+v %v", set, err)
	}
	if err := h.m.SetAtLimit(ctx, core.AtLimit{}); err != nil {
		t.Fatal(err)
	}
	s := h.start(core.StartSession{Prompt: "limit:100000"})
	h.waitState(s.ID, core.SessionLimited)
	time.Sleep(5 * limitPoll)
	if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionLimited || got.AccountID != "claude-a" {
		t.Fatalf("moved although it is off: %+v", got)
	}
	if a, err := h.m.FreeAccount(ctx, s.ID); err != nil || a == nil || a.ID != "claude-b" || a.ByItself {
		t.Errorf("offered %+v %v", a, err)
	}
	// An automatic move that has just failed: the user can go ahead of the next.
	r := h.m.lookup(s.ID)
	r.mu.Lock()
	r.left = map[string]time.Time{"claude-a": time.Now()}
	r.mu.Unlock()
	if err := h.m.SetAtLimit(ctx, core.AtLimit{Claude: true}); err != nil {
		t.Fatal(err)
	}
	if a, err := h.m.FreeAccount(ctx, s.ID); err != nil || a == nil || a.ByItself {
		t.Errorf("no button although the move failed: %+v %v", a, err)
	}
	r.mu.Lock()
	r.left = nil
	r.mu.Unlock()
	h.waitEvent(s.ID, 0, core.EventState, "goes on with the Claude account")
	if got := h.waitState(s.ID, core.SessionIdle); got.AccountID != "claude-b" {
		t.Errorf("account %s", got.AccountID)
	}
}

// Codex and Antigravity sessions never move by themselves, however long the
// limit lasts; the user can move them.
func TestMoveOnOtherProviders(t *testing.T) {
	for _, c := range []struct {
		agent    core.AgentKind
		from, to string
	}{{core.AgentCodex, "codex-a", "codex-b"}, {core.AgentAntigravity, "agy-a", "agy-b"}} {
		t.Run(string(c.agent), func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			other := func(disabled bool) {
				h.accounts.mu.Lock()
				defer h.accounts.mu.Unlock()
				b := h.accounts.accounts[c.from]
				b.ID, b.Label, b.ConfigDir, b.Disabled = c.to, c.to, filepath.Join(t.TempDir(), "b"), disabled
				b.Usage = core.Usage{WindowPercent: -1, WeeklyPercent: -1}
				h.accounts.accounts[c.to] = b
			}
			other(true)
			s := h.start(core.StartSession{Agent: c.agent, AccountID: c.from, Prompt: "say:begun"})
			h.waitState(s.ID, core.SessionIdle)
			h.send(s.ID, "limit:100000")
			h.waitState(s.ID, core.SessionLimited)
			h.send(s.ID, "say:queued")
			if got := h.free(s.ID); got != "" {
				t.Fatalf("offered %q, which is switched off", got)
			}
			other(false)
			time.Sleep(5 * limitPoll)
			if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionLimited || got.AccountID != c.from {
				t.Fatalf("moved by itself: %+v", got)
			}
			if a, _ := h.m.FreeAccount(ctx, s.ID); a == nil || a.ID != c.to || a.ByItself {
				t.Fatalf("offered %+v", a)
			}
			if _, err := h.m.MoveOn(ctx, s.ID, c.to); err != nil {
				t.Fatal(err)
			}
			h.waitEvent(s.ID, 0, core.EventAssistant, `queued`)
			if got := h.waitState(s.ID, core.SessionIdle); got.AccountID != c.to || got.QueuedMessages != 0 {
				t.Errorf("%+v", got)
			}
			if n := h.count(s.ID, core.EventUser, "cut off"); n != 1 {
				t.Errorf("the cut-off turn was picked up %d times", n)
			}
		})
	}
}
