package session

import (
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// A used-up model stops the sessions on it, not the account.
func TestLimitOfAModel(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.projects.mu.Lock()
	h.projects.tied = "claude-a"
	h.projects.mu.Unlock()
	start := func(model, prompt string) core.Session {
		return h.start(core.StartSession{Model: model, Prompt: prompt, AccountID: "claude-a"})
	}
	opus := start("opus", "limit-model:100000")
	h.waitEvent(opus.ID, 0, core.EventState, "reached its usage limit for Opus")
	h.waitState(opus.ID, core.SessionLimited)
	if u := h.accounts.usage("claude-a"); !u.LimitedUntil.IsZero() || u.WeeklyPercent != 42 || len(u.Models) != 1 || u.Models[0].LimitedUntil.IsZero() {
		t.Fatalf("the account's usage: %+v", u)
	}
	sonnet := start("sonnet", "say:hello")
	h.waitEvent(sonnet.ID, 0, core.EventAssistant, "hello")
	h.waitState(sonnet.ID, core.SessionIdle)
	// The one that waits is not woken by it, nor does it try again.
	time.Sleep(5 * limitPoll)
	if got, _ := h.m.Get(ctx, opus.ID); got.State != core.SessionLimited || time.Until(got.LimitedUntil) < 20*time.Hour {
		t.Errorf("does not wait: %+v", got)
	}
	// Another one on the model waits from the start.
	second := start("opus", "say:hi")
	if got := h.waitState(second.ID, core.SessionLimited); time.Until(got.LimitedUntil) < 20*time.Hour {
		t.Errorf("%+v", got)
	}
}

// With another account that has room for the model the session goes on there.
func TestLimitOfAModelMovesOn(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Model: "opus", Prompt: "say:begun"})
	h.waitState(s.ID, core.SessionIdle)
	h.send(s.ID, "limit-model:100000")
	h.waitEvent(s.ID, 0, core.EventState, "The session goes on with the Claude account")
	if got := h.waitState(s.ID, core.SessionIdle); got.AccountID != "claude-b" {
		t.Errorf("account %s", got.AccountID)
	}
	// The first account still takes work, except for that model.
	for model, want := range map[string]string{"sonnet": "claude-a", "opus": "claude-b"} {
		x := h.start(core.StartSession{Model: model, Prompt: "say:hi"})
		if got := h.waitState(x.ID, core.SessionIdle); got.AccountID != want {
			t.Errorf("%s on %s, want %s", model, got.AccountID, want)
		}
	}
}
