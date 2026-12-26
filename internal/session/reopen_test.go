package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// checkedDone brings a session to where its check said that all is done.
func (h *harness) checkedDone(prompt string) core.Session {
	h.t.Helper()
	h.followUps()
	s := h.rested(prompt)
	h.finds("Requirements: done")
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventAssistant, "Requirements")
	h.waitState(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpDone, "everything you asked for")
	return s
}

// A session whose check says done closes ten minutes later, whoever started
// it and also if the user took part, but never with work that is only there.
func TestCleanupConfirmed(t *testing.T) {
	for _, handed := range []bool{true, false} {
		h := newHarness(t, config.Sandbox{Disabled: true})
		h.followUps()
		s := h.rested("say:hello")
		h.send(s.ID, "say:more")
		h.waitEvent(s.ID, 0, core.EventAssistant, "more")
		h.waitState(s.ID, core.SessionIdle)
		if handed {
			h.deliver(s.ID)
		}
		h.finds("Requirements: done")
		h.follow(s.ID, core.SessionIdle)
		h.waitEvent(s.ID, 0, core.EventAssistant, "Requirements")
		h.waitState(s.ID, core.SessionIdle)
		h.sweep()
		h.wantOpen(s.ID, "its check only just ended")
		if got := h.standing(s.ID); got.State != core.CleanupScheduled || time.Until(got.At) > 10*time.Minute {
			t.Errorf("standing %+v", got)
		}
		h.age(s.ID, 11*time.Minute)
		q := h.inbox.ask(s.ID)
		h.wantKept(s.ID, "question")
		h.inbox.mu.Lock()
		delete(h.inbox.qs, q)
		h.inbox.mu.Unlock()
		h.projects.mu.Lock()
		h.projects.unsaved[s.ID] = true
		h.projects.mu.Unlock()
		h.sweep()
		h.wantOpen(s.ID, "it has undelivered work")
		h.projects.mu.Lock()
		h.projects.unsaved = map[string]bool{}
		h.projects.mu.Unlock()
		h.m.cleanup.mu.Lock()
		h.m.cleanup.found = map[string]finding{} // as if the time to look again had come
		h.m.cleanup.mu.Unlock()
		h.m.forgetFollowPast(s.ID)
		h.sweep()
		if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionClosed {
			t.Errorf("handed=%v: not closed: %+v", handed, h.standing(s.ID))
		}
	}
}

// Without a check of its own the long times stay.
func TestCleanupUnconfirmed(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.rested("say:hello")
	h.deliver(s.ID)
	h.age(s.ID, 2*24*time.Hour)
	h.sweep()
	h.wantOpen(s.ID, "nobody said that it is done")
}

// A closed session goes on in its conversation when the user writes to it.
func TestWriteToClosedSession(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.checkedDone("say:hello")
	h.age(s.ID, time.Hour)
	h.sweep()
	h.wantClosed(s.ID)
	before, _ := h.m.Get(ctx, s.ID)
	h.send(s.ID, "say:again")
	h.waitEvent(s.ID, 0, core.EventAssistant, "again")
	got := h.waitState(s.ID, core.SessionIdle)
	if got.AgentRef != before.AgentRef {
		t.Errorf("a new conversation %q, was %q", got.AgentRef, before.AgentRef)
	}
	// It is checked and closed again like any other.
	h.wantFollow(s.ID, core.FollowUpScheduled, "it checks")

	// Closed by hand, and first a file.
	if err := h.m.Close(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.m.AddFile(ctx, s.ID, "spec.txt", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	h.send(s.ID, "say:third")
	h.waitEvent(s.ID, 0, core.EventAssistant, "third")
	h.waitState(s.ID, core.SessionIdle)
}

func (h *harness) wantClosed(id string) {
	h.t.Helper()
	if s, err := h.m.Get(ctx, id); err != nil || s.State != core.SessionClosed {
		h.t.Fatalf("session %q: %v\n%s", s.State, err, h.dump(id))
	}
}

// Once its files are deleted the agent gets Galactus's record of the
// conversation.
func TestWriteToSessionWithoutFiles(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.checkedDone("say:hello")
	before, _ := h.m.Get(ctx, s.ID)
	h.age(s.ID, time.Hour)
	h.sweep()
	h.wantClosed(s.ID)
	h.age(s.ID, 8*24*time.Hour)
	h.sweep()
	h.wantNoFiles(h.base(s.ID))
	h.send(s.ID, "say:again")
	h.waitEvent(s.ID, 0, core.EventAssistant, "again")
	h.waitEvent(s.ID, 0, core.EventState, "in a new one with Galactus's record")
	if got := h.waitState(s.ID, core.SessionIdle); got.AgentRef == before.AgentRef {
		t.Error("the deleted conversation was to be opened")
	}
	b, err := os.ReadFile(filepath.Join(h.base(s.ID), "ro", handoverFile))
	if err != nil || !strings.Contains(string(b), "say:hello") {
		t.Errorf("the record: %q, %v", b, err)
	}
}

// What was handed over goes on in its successor only.
func TestWriteToHandedOverSession(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.rested("say:hello")
	next, err := h.m.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: "claude-b"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.m.Send(ctx, s.ID, "x"); !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), next.ID) {
		t.Errorf("a message to the session before: %v", err)
	}
	h.wantClosed(s.ID)
}

// An account that is gone does not end the session.
func TestWriteToClosedSessionWithoutItsAccount(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.rested("say:hello")
	if err := h.m.Close(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	h.accounts.mu.Lock()
	a := h.accounts.accounts[s.AccountID]
	a.Disabled = true
	h.accounts.accounts[s.AccountID] = a
	h.accounts.mu.Unlock()
	h.send(s.ID, "say:again")
	h.waitEvent(s.ID, 0, core.EventAssistant, "again")
	if got := h.waitState(s.ID, core.SessionIdle); got.AccountID == s.AccountID {
		t.Error("still on the account that is switched off")
	}
}

func (h *harness) stuck(id string) string {
	h.t.Helper()
	s, err := h.m.Get(ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	why, err := h.m.Stuck(ctx, s)
	if err != nil {
		h.t.Fatal(err)
	}
	st, err := h.m.FollowUpStatus(ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, f := range st.Sessions {
		if f.SessionID == id && f.NeedsUser != (why != "") {
			h.t.Errorf("listed as %+v, stuck: %q", f, why)
		}
	}
	return why
}

// Only what Galactus cannot get going again needs the user.
func TestStuck(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	failed := h.start(core.StartSession{Prompt: "say:begun fail"})
	h.waitState(failed.ID, core.SessionFailed)
	if why := h.stuck(failed.ID); why != "" {
		t.Errorf("it is tried again, but: %s", why)
	}
	change := func(f func(a *core.Account)) {
		h.accounts.mu.Lock()
		defer h.accounts.mu.Unlock()
		a := h.accounts.accounts[failed.AccountID]
		f(&a)
		h.accounts.accounts[failed.AccountID] = a
	}
	change(func(a *core.Account) { a.Disabled = true })
	if why := h.stuck(failed.ID); !strings.Contains(why, "disabled") {
		t.Errorf("its account is disabled: %q", why)
	}
	change(func(a *core.Account) { a.Disabled, a.NeedsLogin = false, true })
	if why := h.stuck(failed.ID); !strings.Contains(why, "login") {
		t.Errorf("its account has no login: %q", why)
	}
	change(func(a *core.Account) { a.NeedsLogin = false })
	if err := h.m.ConfigureFollowUps(context.Background(), core.FollowUpSettings{}); err != nil {
		t.Fatal(err)
	}
	if why := h.stuck(failed.ID); !strings.Contains(why, "switched off") {
		t.Errorf("nobody tells it to go on: %q", why)
	}

	limited := h.start(core.StartSession{Prompt: "limit:100000"})
	h.waitState(limited.ID, core.SessionLimited)
	if why := h.stuck(limited.ID); why != "" {
		t.Errorf("the limit lifts, but: %s", why)
	}
	if err := h.m.SetAutoResume(ctx, limited.ID, false); err != nil {
		t.Fatal(err)
	}
	if why := h.stuck(limited.ID); why == "" {
		t.Error("it does not go on by itself")
	}
}

// A decision the agent only wrote down is filed also with the checks off.
func TestQuestionInTextWithoutChecks(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	if err := h.m.ConfigureFollowUps(ctx, core.FollowUpSettings{}); err != nil {
		t.Fatal(err)
	}
	asks, built := h.rested("say:Which_one?"), h.rested("say:Built.")
	h.follow(asks.ID, core.SessionIdle)
	h.follow(built.ID, core.SessionIdle)
	open, _ := h.inbox.Open(ctx, "p1")
	if len(open) != 1 || open[0].SessionID != asks.ID || !strings.Contains(open[0].Details, "Which one?") {
		t.Errorf("questions: %+v", open)
	}
	if h.checks(asks.ID)+h.checks(built.ID) != 0 {
		t.Error("checked although that is off")
	}
}

func (h *harness) changeAccount(id string, f func(a *core.Account)) {
	h.accounts.mu.Lock()
	defer h.accounts.mu.Unlock()
	a := h.accounts.accounts[id]
	f(&a)
	h.accounts.accounts[id] = a
}

func (h *harness) followOf(id string) core.FollowUp {
	h.t.Helper()
	st, err := h.m.FollowUpStatus(ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, f := range st.Sessions {
		if f.SessionID == id {
			return f
		}
	}
	return core.FollowUp{}
}

// wantAsked checks that exactly the question the session wrote down is open.
func (h *harness) wantAsked(id, text string) core.Question {
	h.t.Helper()
	open, _ := h.inbox.Open(ctx, "p1")
	if len(open) != 1 || open[0].SessionID != id || !strings.Contains(open[0].Text, "a question to you") || !strings.Contains(open[0].Details, text) {
		h.t.Fatalf("questions: %+v\n%s", open, h.dump(id))
	}
	return open[0]
}

// A check that says "done" below a question does not lose the question.
func TestQuestionBesideDone(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.rested("say:hello")
	h.finds("Built both. Which logo should go live?\n\n- A\n- B\n\nRequirements: done")
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventAssistant, "Which logo")
	h.waitState(s.ID, core.SessionIdle)
	h.deliver(s.ID)
	h.age(s.ID, month)
	h.m.forgetFollowPast(s.ID)
	h.wantKept(s.ID, "still checked")
	h.follow(s.ID, core.SessionIdle)
	h.follow(s.ID, core.SessionIdle)
	q := h.wantAsked(s.ID, "Which logo should go live?")
	h.age(s.ID, month)
	h.sweep()
	if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionIdle {
		t.Errorf("closed with an open question: %s", got.State)
	}
	h.finds("Requirements: done")
	h.inbox.answer(q.ID, true)
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventUser, "Answer: that one")
}

// Nor does an account that is switched off or at a limit for days.
func TestQuestionWithoutAnAbleAccount(t *testing.T) {
	for name, change := range map[string]func(a *core.Account){
		"disabled": func(a *core.Account) { a.Disabled = true },
		"login":    func(a *core.Account) { a.NeedsLogin = true },
		"weekly":   func(a *core.Account) { a.Usage.LimitedUntil = time.Now().Add(5 * 24 * time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			h.followUps()
			s := h.rested("say:Tell_me_which_logo.")
			h.changeAccount(s.AccountID, change)
			h.follow(s.ID, core.SessionIdle)
			h.follow(s.ID, core.SessionIdle)
			q := h.wantAsked(s.ID, "which logo")
			if h.checks(s.ID) != 0 {
				t.Error("checked")
			}
			if f := h.followOf(s.ID); f.NeedsUser {
				t.Errorf("listed beside its question: %+v", f)
			}
			if name != "disabled" {
				return
			}
			// The answer cannot reach it: that is the user's to settle.
			h.inbox.answer(q.ID, true)
			if f := h.followOf(s.ID); !f.NeedsUser || !strings.Contains(f.Reason, "disabled, so your answer") {
				t.Errorf("stands at %+v", f)
			}
			h.deliver(s.ID)
			h.age(s.ID, month)
			h.wantKept(s.ID, "still checked")
			h.changeAccount(s.AccountID, func(a *core.Account) { a.Disabled = false })
			h.follow(s.ID, core.SessionIdle)
			h.waitEvent(s.ID, 0, core.EventUser, "Answer: that one")
		})
	}
}

// A session at rest on an account that is switched off is listed only when
// something is left to do.
func TestStuckAtRest(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.rested("say:Built.")
	h.changeAccount(s.AccountID, func(a *core.Account) { a.Disabled = true })
	if f := h.followOf(s.ID); f.State != core.FollowUpOff || f.NeedsUser {
		t.Errorf("nothing is left, but: %+v", f)
	}
	h.m.forgetFollowPast(s.ID)
	h.projects.mu.Lock()
	h.projects.unsaved[s.ID] = true
	h.projects.mu.Unlock()
	if f := h.followOf(s.ID); !f.NeedsUser || !strings.Contains(f.Reason, "not delivered") {
		t.Errorf("its work is not delivered: %+v", f)
	}
}

func TestAskedIn(t *testing.T) {
	const sure, likely, maybe, perhaps, no = askingSure, askingLikely, askingMaybe, askingHint, askingNot
	for text, want := range map[string]asking{
		"Which one?":                             sure,
		"Both work.\n\nA or B?\n\n1. A\n2. B":    sure,
		"Both work. A or B?\n- A\n- B":           sure,
		"A or B?\n**Requirements: done**":        sure,
		"A or B?\r\n\r\nRequirements: open - x?": sure,
		"Which logo goes live, A or B?\n\nI would take A.\n\nRequirements: done": sure,
		"Which logo goes live? I'd take A.":                                      sure,
		"Built. Tell me which one goes live.":                                    sure,
		"I need a decision on which goes live.":                                  sure,
		"Both are there. That is for you to decide.":                             sure,
		"Sag mir, welches Logo es wird.":                                         sure,
		"Du musst noch entscheiden, welches Logo live geht.":                     sure,

		"Which logo should go live, A or B?\n\nBoth are in docs/logos.\n\n| A | round |":           likely,
		"Shall I remove the old one?\n\nIt is still used by one page.\n\nShipped.":                 likely,
		"Welches Logo soll live gehen?\n\nA ist rund.\n\nB ist eckig.":                             likely,
		"Shipped.\n\n**Should this be a cron job or a timer?**\n\nA timer, it survives a restart.": likely,
		"## Is SQLite or Postgres faster here?\n\nSQLite, for reads.":                              likely,
		"How do you use it or change it?\n\nRun make.":                                             maybe,

		"There you choose the colour. Shipped.":           perhaps,
		"The page has a menu to pick the logo. Shipped.":  perhaps,
		"Why was it slow? An index was missing. Shipped.": maybe,
		"What changed?\n\n- the button\n- the text":       maybe,
		"What changed?\n\nThe button is blue.":            maybe,
		"The decision is in DECISIONS.md.":                perhaps,

		"Built.": no,
		"Built. Let me know if anything is wrong.": no,
		"See http://x.test/a?b=c or `a ? b : c`.":  no,
		"Run it:\n```\nwhich one?\n```\nBuilt.":    no,
		"Requirements: done":                       no,
		"":                                         no,
	} {
		if asked, got := askedIn(text); got != want {
			t.Errorf("%q: %d (%q), want %d", text, got, asked, want)
		}
	}
}

// What only may be a question is never put to the user, but "done" does not
// count until the agent was asked about it, and it is kept until then.
func TestPerhapsAQuestion(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	for _, said := range []string{"There you choose the colour. Shipped.", "Shipped.\n\n**Should this be a cron job or a timer?**\n\nA timer, it survives a restart."} {
		s := h.rested("say:hello")
		h.finds(said + "\n\nRequirements: done")
		h.follow(s.ID, core.SessionIdle)
		h.waitEvent(s.ID, 0, core.EventAssistant, "Shipped")
		h.waitState(s.ID, core.SessionIdle)
		h.deliver(s.ID)
		h.age(s.ID, month)
		h.m.forgetFollowPast(s.ID)
		h.wantKept(s.ID, "still checked")
		h.follow(s.ID, core.SessionIdle)
		h.waitEvent(s.ID, 0, core.EventUser, "seems to ask the user something")
		h.waitState(s.ID, core.SessionIdle)
		h.follow(s.ID, core.SessionIdle)
		h.wantFollow(s.ID, core.FollowUpDone, "everything")
		if n := h.checks(s.ID); n != 2 {
			t.Errorf("%d checks", n)
		}
		h.age(s.ID, month)
		h.sweep()
		if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionClosed {
			t.Errorf("not closed: %+v", h.standing(s.ID))
		}
	}

	off := h.rested("say:There_you_choose_the_colour.")
	h.changeAccount(off.AccountID, func(a *core.Account) { a.Disabled = true })
	h.follow(off.ID, core.SessionIdle)
	h.deliver(off.ID)
	h.age(off.ID, month)
	h.wantKept(off.ID, "still checked")
	if open, _ := h.inbox.Open(ctx, "p1"); len(open) != 0 {
		t.Errorf("questions nobody asked: %+v", open)
	}
}

// Where no check will ever ask the agent, a question in its last message goes
// to the user even if it may be a figure of speech.
func TestPerhapsAQuestionNobodyChecks(t *testing.T) {
	for name, agent := range map[string]core.AgentKind{"antigravity": core.AgentAntigravity, "switched off": core.AgentClaude, "account": core.AgentClaude} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			if agent == core.AgentAntigravity {
				h.projects.standIn = core.StandInOff
			}
			set := core.FollowUpSettings{Enabled: name != "switched off"}
			if err := h.m.ConfigureFollowUps(ctx, set); err != nil {
				t.Fatal(err)
			}
			s := h.start(core.StartSession{Agent: agent, Prompt: "say:Which_logo?_Both_are_there."})
			h.waitEvent(s.ID, 0, core.EventAssistant, "logo")
			s = h.waitState(s.ID, core.SessionIdle)
			if name == "account" {
				h.changeAccount(s.AccountID, func(a *core.Account) { a.Disabled = true })
			}
			h.follow(s.ID, core.SessionIdle)
			h.follow(s.ID, core.SessionIdle)
			h.wantAsked(s.ID, "Which logo?")
		})
	}
}

func TestLikelyAQuestionAtAWeeklyLimit(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.rested("say:hello")
	h.finds("Which logo should go live, A or B?\n\nBoth are in docs.\n\nRequirements: done")
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventAssistant, "Which logo")
	h.waitState(s.ID, core.SessionIdle)
	h.changeAccount(s.AccountID, func(a *core.Account) { a.Usage.LimitedUntil = time.Now().Add(5 * 24 * time.Hour) })
	h.follow(s.ID, core.SessionIdle)
	h.wantAsked(s.ID, "Which logo should go live")
}

// The usual wait between checks is no reason to put to the user what the agent
// can still say itself, whatever check it is that says "done".
func TestPerhapsAQuestionAtTheSecondCheck(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.rested("say:hello")
	h.finds("Requirements: open - the tests still run")
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventAssistant, "still run")
	h.waitState(s.ID, core.SessionIdle)
	h.finds("Shipped.\n\n**Should this be a cron job or a timer?**\n\nA timer.\n\nRequirements: done")
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventAssistant, "Shipped")
	h.waitState(s.ID, core.SessionIdle)
	h.deliver(s.ID)
	if err := h.m.ConfigureFollowUps(ctx, core.FollowUpSettings{Enabled: true, WaitMinutes: 10}); err != nil {
		t.Fatal(err)
	}
	f := h.followOf(s.ID)
	if in := time.Until(f.At); f.State != core.FollowUpScheduled || !strings.Contains(f.Reason, "it checks") || in < 5*time.Minute || in > 10*time.Minute {
		t.Errorf("stands at %+v", f)
	}
	h.followUps()
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventUser, "seems to ask the user something")
	h.waitState(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpDone, "everything")
	if open, _ := h.inbox.Open(ctx, "p1"); len(open) != 0 {
		t.Errorf("questions nobody asked: %+v", open)
	}
}

// A session another agent looked at closes like one that checked itself, and
// keeps a question neither of them filed.
func TestCleanupAfterStandIn(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	h.finds("Requirements: done")
	done, asks := h.antigravity("say:Built."), h.antigravity("say:Which_logo?")
	// It answers its own question, which the one who looked could see.
	itself := h.antigravity("say:Should_this_be_a_cron_job_or_a_timer?_A_timer.")
	for _, s := range []core.Session{done, asks, itself} {
		h.deliver(s.ID)
		h.lookedAt(s.ID)
	}
	h.follow(asks.ID, core.SessionIdle)
	h.wantFollow(itself.ID, core.FollowUpDone, "checked that everything")
	h.wantFollow(done.ID, core.FollowUpDone, "checked that everything")
	h.wantAsked(asks.ID, "Which logo?")
	h.age(done.ID, time.Hour)
	h.age(asks.ID, time.Hour)
	h.sweep()
	h.wantClosed(done.ID)
	if got, _ := h.m.Get(ctx, asks.ID); got.State != core.SessionIdle {
		t.Errorf("closed with an open question: %s", got.State)
	}
}

// Being told settles only what the agent was told about, and the last of the
// usual checks is no reason to drop a question that comes up in it.
func TestLikelyAQuestionComesUpLate(t *testing.T) {
	const logo = "Built both logos.\n\nWhich logo should go live, A or B?\n\nBoth are in docs/logos, the page shows A for now."
	const timer = "Shipped.\n\n**Should this be a cron job or a timer?**\n\nA timer, it survives a restart."
	for _, c := range []struct {
		name, prompt string
		before       []string // what the checks before say
	}{
		{"told about something else", "say:There_you_pick_the_colour.", nil},
		{"third check", "say:hello", []string{"Requirements: open - tests", "Requirements: open - tests"}},
	} {
		for i, said := range []string{logo, timer,
			"Built both logos.\n\nYou still have to pick the logo that goes live.\n\nBoth are in docs/logos.",
			"Built both logos. The logo that goes live is your decision; the page shows A for now.",
			"Built both logos. The one that goes live is still to be decided.",
			"I built both logos. The one that goes live is still to be decided.",
			"I built both logos and shipped the page with A. Which of them stays is an open decision.",
			"We still need a decision on which logo goes live. Both are in docs/logos.",
			"I picked the font. Which logo goes live is still open.",
			"Ich habe beide Logos gebaut. Welches live geht, muss noch entschieden werden.",
		} {
			t.Run(fmt.Sprint(c.name, i), func(t *testing.T) {
				h := newHarness(t, config.Sandbox{Disabled: true})
				h.followUps()
				s := h.rested(c.prompt)
				check := func(says string) {
					t.Helper()
					n := h.checks(s.ID)
					h.finds(says)
					h.follow(s.ID, core.SessionIdle)
					if h.checks(s.ID) != n+1 {
						t.Fatalf("not checked: %+v\n%s", h.followOf(s.ID), h.dump(s.ID))
					}
					h.waitState(s.ID, core.SessionIdle)
				}
				h.deliver(s.ID)
				for _, says := range c.before {
					check(says)
				}
				check(said + "\n\nRequirements: done")
				check(said + "\n\nRequirements: done") // named to it now; it stays with it
				h.wantFollow(s.ID, core.FollowUpDone, "everything")
				asked := strings.TrimSpace(strings.SplitN(said, "\n\n", 3)[min(1, strings.Count(said, "\n\n"))])
				if h.count(s.ID, core.EventUser, asked) == 0 {
					t.Errorf("never asked about it\n%s", h.dump(s.ID))
				}
			})
		}
	}
}

func TestOwnChoice(t *testing.T) {
	for text, want := range map[string]bool{
		"I picked the font. It fits.":                   true,
		"We have finally decided on a timer.":           true,
		"Ich habe die blaue Farbe gewählt.":             true,
		"Entschieden habe ich mich für A.":              true,
		"I built both. One is to be decided.":           false,
		"I picked the font; you pick the logo.":         false,
		"I decided nothing. The decision is still due.": false,
		"I chose A for you to confirm.":                 false,
	} {
		if ownChoice(text) != want {
			t.Errorf("%q: %v", text, !want)
		}
	}
	for _, text := range []string{"Welches live geht, muss noch entschieden werden.", "Which one stays is still open.", "Das ist noch offen.", "The name is to be agreed."} {
		if !mayAsk(text) {
			t.Errorf("%q says nothing is left to decide", text)
		}
	}
}

// What the agent answers about its own choice needs no further check.
func TestOwnChoiceSettles(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.rested("say:There_you_pick_the_colour.")
	h.finds("That described the page. I picked the font myself.\n\nRequirements: done")
	h.follow(s.ID, core.SessionIdle)
	h.waitState(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpDone, "everything")
	if n := h.checks(s.ID); n != 1 {
		t.Errorf("%d checks", n)
	}
}

// An agent that writes another question into every check does not go on forever.
func TestNewQuestionInEveryCheck(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.rested("say:hello")
	for _, what := range []string{"logo", "font", "icon", "name", "size"} {
		h.finds("Which " + what + " goes live?\n\nBoth are there.\n\nRequirements: done")
		h.follow(s.ID, core.SessionIdle)
		h.waitState(s.ID, core.SessionIdle)
	}
	h.wantAsked(s.ID, "Which name goes live")
	if n := h.checks(s.ID); n != 1+maxTells {
		t.Errorf("%d checks", n)
	}
}
