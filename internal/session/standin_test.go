package session

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// lookedAt makes the sweeps that have another agent look at the session, and
// waits until it has answered.
func (h *harness) lookedAt(id string) {
	h.t.Helper()
	if err := h.m.followSweep(ctx, time.Now()); err != nil {
		h.t.Fatal(err)
	}
	for deadline := time.Now().Add(waitFor); h.m.looking(id); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			h.t.Fatalf("still being looked at\n%s", h.dump(id))
		}
	}
}

func (h *harness) antigravity(prompt string) core.Session {
	h.t.Helper()
	s := h.start(core.StartSession{Agent: core.AgentAntigravity, Prompt: prompt})
	h.waitEvent(s.ID, 0, core.EventAssistant, "")
	return h.waitState(s.ID, core.SessionIdle)
}

func (h *harness) wantUntouched(id string) {
	h.t.Helper()
	if n := h.count(id, core.EventUser, ""); n != 1 {
		h.t.Errorf("its own agent was asked: %d messages\n%s", n, h.dump(id))
	}
}

// An agent that may not be told to go on is never asked: another one looks,
// and nothing more happens when all is done.
func TestStandInFindsItDone(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	h.projects.standIn = string(core.AgentCodex)
	s := h.antigravity("say:Built.")
	h.wantFollow(s.ID, core.FollowUpScheduled, "Codex checks whether everything")
	h.finds("All there.\nRequirements: done")
	h.lookedAt(s.ID)
	h.wantFollow(s.ID, core.FollowUpDone, "Codex checked that everything")
	h.lookedAt(s.ID)
	h.wantUntouched(s.ID)
	if all, _ := h.m.List(ctx, "p1"); len(all) != 1 {
		t.Errorf("%d sessions", len(all))
	}
	// The next message of the user starts it again.
	h.send(s.ID, "say:more")
	h.waitEvent(s.ID, 0, core.EventAssistant, "more")
	h.waitState(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpScheduled, "Codex checks whether everything")
}

// What is left is finished by the account that found it, in the same tree.
func TestStandInTakesOver(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.antigravity("say:Built.")
	h.projects.mu.Lock()
	h.projects.unsaved[s.ID] = true
	h.projects.mu.Unlock()
	h.finds("Requirements: open - the commits are not on main")
	h.lookedAt(s.ID)
	h.waitState(s.ID, core.SessionClosed)
	h.wantUntouched(s.ID)
	all, _ := h.m.List(ctx, "p1")
	i := slices.IndexFunc(all, func(x core.Session) bool { return x.HandoffFrom == s.ID })
	if i < 0 {
		t.Fatalf("nobody took over: %+v\n%s", all, h.dump(s.ID))
	}
	next := all[i]
	if next.Agent != core.AgentClaude && next.Agent != core.AgentCodex || next.Checkout() != s.Checkout() || !strings.Contains(next.AccountWhy, "stands in") {
		t.Errorf("taken over by %+v", next)
	}
	h.waitEvent(next.ID, 0, core.EventUser, "the commits are not on main")
	h.waitEvent(next.ID, 0, core.EventState, "Work that starts by itself")
	h.waitState(next.ID, core.SessionIdle)
	if open, _ := h.inbox.Open(ctx, "p1"); len(open) != 0 {
		t.Errorf("the user was asked: %+v", open)
	}
}

// What only the user can decide reaches them as a question.
func TestStandInFindsAQuestion(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.antigravity("say:Red_or_blue?")
	h.finds("Requirements: waiting for the user - Should the button be red or blue?")
	h.lookedAt(s.ID)
	h.follow(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpAsked, "waits for your answer")
	h.wantUntouched(s.ID)
	open, _ := h.inbox.Open(ctx, "p1")
	if len(open) != 1 || !strings.Contains(open[0].Details, "red or blue?") {
		t.Errorf("questions: %+v", open)
	}
}

// Without a verdict it is tried a few times, then the user hears of it.
func TestStandInWithoutVerdict(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.antigravity("say:Which_one?")
	h.finds("I do not know.")
	for range maxLooks {
		h.lookedAt(s.ID)
	}
	h.follow(s.ID, core.SessionIdle)
	h.wantUntouched(s.ID)
	open, _ := h.inbox.Open(ctx, "p1")
	if len(open) != 1 || !strings.Contains(open[0].Details, "Which one?") {
		t.Errorf("questions: %+v", open)
	}
}

// A project limited to its Google account gives nothing to another one, and
// an account without allowance is waited for.
func TestStandInAccounts(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.antigravity("say:Built.")
	h.projects.only = []string{"agy-a"}
	h.wantFollow(s.ID, core.FollowUpOff, "limited to other accounts")
	h.projects.only = []string{"agy-a", "codex-a"}
	h.wantFollow(s.ID, core.FollowUpScheduled, "Codex checks whether")
	until := time.Now().Add(time.Hour)
	h.accounts.mu.Lock()
	a := h.accounts.accounts["codex-a"]
	a.Usage.LimitedUntil = until
	h.accounts.accounts["codex-a"] = a
	h.accounts.mu.Unlock()
	st, err := h.m.FollowUpStatus(ctx)
	if err != nil || len(st.Sessions) != 1 || !st.Sessions[0].At.Equal(until) {
		t.Errorf("%+v, %v, want it at %s", st.Sessions, err, until)
	}
	// Nothing was sent, so nothing may be interrupted by a takeover either.
	h.lookedAt(s.ID)
	h.wantUntouched(s.ID)
}

// A message the user writes meanwhile comes first.
func TestStandInGivesWay(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.antigravity("say:Built.")
	h.send(s.ID, "sleep")
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	if _, err := h.m.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: "claude-a", Check: "something"}); err == nil {
		t.Fatal("taken over in the middle of a turn")
	}
	h.waitState(s.ID, core.SessionRunning)
	if err := h.m.Interrupt(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	h.waitState(s.ID, core.SessionIdle)
}
