package session

import (
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func (h *harness) setUsage(id string, headroom int, u core.Usage) {
	h.accounts.mu.Lock()
	defer h.accounts.mu.Unlock()
	a := h.accounts.accounts[id]
	a.Headroom, a.Usage = headroom, u
	h.accounts.pinned = true
	h.accounts.accounts[id] = a
}

// TestHeadroomStopsTurn: a turn that comes to what the owner keeps free is
// stopped, waits for the reset, and goes on when less is kept.
func TestHeadroomStopsTurn(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	resets := time.Now().Add(time.Hour)
	at := func(pct float64) core.Usage {
		return core.Usage{WindowPercent: pct, WeeklyPercent: 10, WindowResets: resets, WeeklyResets: resets.Add(48 * time.Hour)}
	}
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	h.setUsage("claude-a", 20, at(79))
	time.Sleep(5 * limitPoll)
	if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionRunning {
		t.Fatalf("stopped before the headroom: %+v", got)
	}
	h.setUsage("claude-a", 20, at(80))
	got := h.waitState(s.ID, core.SessionLimited)
	if !got.LimitedUntil.Equal(resets) {
		t.Errorf("waits until %s, want %s", got.LimitedUntil, resets)
	}
	h.waitEvent(s.ID, 0, core.EventState, "its owner keeps free")
	if u := h.accounts.usage("claude-a"); !u.LimitedUntil.IsZero() {
		t.Errorf("the provider reported no limit: %+v", u)
	}
	h.send(s.ID, "say:later")
	time.Sleep(5 * limitPoll)
	if h.count(s.ID, core.EventUser, "later") != 0 {
		t.Error("delivered on the headroom")
	}
	// The owner keeps less.
	h.setUsage("claude-a", 10, at(80))
	h.waitEvent(s.ID, 0, core.EventUser, "cut off")
	h.waitEvent(s.ID, 0, core.EventAssistant, `"later"`)
	h.waitState(s.ID, core.SessionIdle)
}

// TestHeadroomMovesOn: when only what the owner keeps free is left of the
// week, the session goes on with another account, once and without repeating it.
func TestHeadroomMovesOn(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	h.setUsage("claude-a", 20, core.Usage{WindowPercent: 10, WeeklyPercent: 85, WindowResets: time.Now().Add(time.Hour), WeeklyResets: time.Now().Add(72 * time.Hour)})
	h.waitEvent(s.ID, 0, core.EventState, "keeps free until")
	cont := h.waitEvent(s.ID, 0, core.EventUser, "cut off")
	h.waitEvent(s.ID, cont.Seq, core.EventAssistant, "")
	h.send(s.ID, "say:more")
	h.waitEvent(s.ID, cont.Seq, core.EventAssistant, `"more"`)
	if got := h.waitState(s.ID, core.SessionIdle); got.AccountID != "claude-b" {
		t.Errorf("account %s", got.AccountID)
	}
	time.Sleep(5 * limitPoll)
	if n := h.count(s.ID, core.EventState, "keeps free until"); n != 1 {
		t.Errorf("said %d times that it goes on", n)
	}
}

// TestHeadroomInsist: a message waits, sent now it is delivered and the
// session keeps working until the reset; another limit stops it again.
func TestHeadroomInsist(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:hello"})
	h.waitState(s.ID, core.SessionIdle)
	resets := time.Now().Add(time.Hour)
	week := resets.Add(48 * time.Hour)
	reached := func(weekly float64) {
		h.setUsage("claude-a", 20, core.Usage{WindowPercent: 90, WeeklyPercent: weekly, WindowResets: resets, WeeklyResets: week})
	}
	reached(10)
	h.send(s.ID, "say:waiting")
	h.waitState(s.ID, core.SessionLimited)
	if err := h.m.SendNow(ctx, s.ID, "say:insist"); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(s.ID, 0, core.EventAssistant, "insist")
	h.waitEvent(s.ID, 0, core.EventAssistant, `"waiting"`)
	h.waitState(s.ID, core.SessionIdle)
	mark := h.lastSeq(s.ID)
	h.send(s.ID, "sleep")
	h.waitEvent(s.ID, mark, core.EventAssistant, "working")
	time.Sleep(5 * limitPoll)
	if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionRunning {
		t.Fatalf("the user let this session go on: %+v", got)
	}
	reached(85)
	if got := h.waitState(s.ID, core.SessionLimited); !got.LimitedUntil.Equal(week) {
		t.Errorf("waits until %s, want %s", got.LimitedUntil, week)
	}
	// "Try now" picks the turn up at once.
	if err := h.m.Resume(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(s.ID, mark, core.EventUser, "cut off")
	h.waitState(s.ID, core.SessionIdle)
}
