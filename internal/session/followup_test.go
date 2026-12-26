package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// followUps switches the check on, without a wait.
func (h *harness) followUps() {
	h.t.Helper()
	if err := h.m.ConfigureFollowUps(ctx, core.FollowUpSettings{Enabled: true}); err != nil {
		h.t.Fatal(err)
	}
}

// finds sets what the agent says at the end of a check.
func (h *harness) finds(text string) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.root, "markers", "requirements"), []byte(text), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) follow(id string, want core.SessionState) {
	h.t.Helper()
	if err := h.m.followSweep(ctx, time.Now()); err != nil {
		h.t.Fatal(err)
	}
	h.waitState(id, want)
}

func (h *harness) wantFollow(id string, state core.FollowUpState, reason string) {
	h.t.Helper()
	st, err := h.m.FollowUpStatus(ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, f := range st.Sessions {
		if f.SessionID == id {
			if f.State != state || !strings.Contains(f.Reason, reason) {
				h.t.Errorf("stands at %+v, want %s: %s\n%s", f, state, reason, h.dump(id))
			}
			return
		}
	}
	h.t.Errorf("not listed, want %s: %s", state, reason)
}

func (h *harness) checks(id string) int { return h.count(id, core.EventUser, "Automatic check") }

func (h *harness) rested(prompt string) core.Session {
	h.t.Helper()
	s := h.start(core.StartSession{Prompt: prompt})
	h.waitEvent(s.ID, 0, core.EventAssistant, "")
	return h.waitState(s.ID, core.SessionIdle)
}

// An answer reaches a session that ended its turn after asking, once, also
// with the checks off, after a restart, and not if the agent read it itself.
func TestFollowUpAnswer(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.rested("say:asked")
	q := h.inbox.ask(s.ID)
	h.follow(s.ID, core.SessionIdle)
	if n := h.count(s.ID, core.EventUser, ""); n != 1 {
		t.Fatalf("%d messages before the answer", n)
	}
	h.inbox.answer(q, true)
	h.shutdown(h.m)
	h.open()
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventUser, "Answer: that one")
	h.waitState(s.ID, core.SessionIdle)
	h.follow(s.ID, core.SessionIdle)
	if n := h.count(s.ID, core.EventUser, "that one"); n != 1 {
		t.Errorf("sent %d times\n%s", n, h.dump(s.ID))
	}

	q = h.inbox.ask(s.ID)
	h.inbox.answer(q, true)
	if err := h.m.AnswerRead(ctx, s.ID, q); err != nil {
		t.Fatal(err)
	}
	h.follow(s.ID, core.SessionIdle)
	if n := h.count(s.ID, core.EventUser, "that one"); n != 1 {
		t.Errorf("an answer the agent had read was sent\n%s", h.dump(s.ID))
	}
	if h.checks(s.ID) != 0 {
		t.Error("checked although that is off")
	}
}

// What a session asked before a handoff is answered to the one that goes on.
func TestFollowUpAnswerAfterHandoff(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.rested("say:asked")
	q := h.inbox.ask(s.ID)
	ns, err := h.m.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: "claude-b"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(ns.ID, core.SessionIdle)
	h.inbox.answer(q, true)
	h.follow(ns.ID, core.SessionIdle)
	h.waitEvent(ns.ID, 0, core.EventUser, "Answer: that one")
}

// A session at its limit gets the answer when that lifts, also where it would
// not continue by itself.
func TestFollowUpAnswerAfterLimit(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:asked limit:2"})
	h.waitState(s.ID, core.SessionLimited)
	if err := h.m.SetAutoResume(ctx, s.ID, false); err != nil {
		t.Fatal(err)
	}
	q := h.inbox.ask(s.ID)
	h.inbox.mu.Lock()
	it := h.inbox.qs[q]
	it.Options, it.Images = []string{"this one", "that one"}, []core.Attachment{{Name: "a.png"}, {Name: "b.png"}}
	h.inbox.qs[q] = it
	h.inbox.mu.Unlock()
	h.inbox.answer(q, true)
	h.follow(s.ID, core.SessionLimited)
	h.waitState(s.ID, core.SessionIdle)
	time.Sleep(time.Second) // the account's limit is known to the second
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventUser, "picture 2 of the question (b.png)")
}

func TestFollowUpDone(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.rested("say:hello")
	h.finds("All there.\n\n**Requirements: done**")
	if err := h.m.ConfigureFollowUps(ctx, core.FollowUpSettings{Enabled: true, WaitMinutes: 10}); err != nil {
		t.Fatal(err)
	}
	h.follow(s.ID, core.SessionIdle)
	if h.checks(s.ID) != 0 {
		t.Fatal("checked before its time")
	}
	h.wantFollow(s.ID, core.FollowUpScheduled, "it checks")
	// Not closed before it was checked, however long it is due.
	h.deliver(s.ID)
	h.age(s.ID, month)
	h.wantKept(s.ID, "still checked")

	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventAssistant, "Requirements")
	h.waitState(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpDone, "everything you asked for")
	h.follow(s.ID, core.SessionIdle)
	if n := h.checks(s.ID); n != 1 {
		t.Errorf("checked %d times", n)
	}
	// The user's next message starts it over.
	h.send(s.ID, "say:more")
	h.waitEvent(s.ID, 0, core.EventAssistant, "more")
	h.waitState(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpScheduled, "it checks")
	h.finds("Requirements: done")
	h.age(s.ID, month)
	h.follow(s.ID, core.SessionIdle)
	h.age(s.ID, month)
	h.sweep()
	if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionClosed {
		t.Errorf("not closed after the check: %+v", h.standing(s.ID))
	}
}

// "done" is not taken at its word while commits are undelivered: the session is
// told once more, and if it stays with it, the status names what is there.
func TestFollowUpDoneButNotDelivered(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.rested("say:hello")
	h.projects.mu.Lock()
	h.projects.unsaved[s.ID] = true
	h.projects.mu.Unlock()
	h.finds("Requirements: done")
	for want := 1; want <= 2; want++ {
		h.follow(s.ID, core.SessionIdle)
		h.waitState(s.ID, core.SessionIdle)
		for end := time.Now().Add(10 * time.Second); h.count(s.ID, core.EventAssistant, "Requirements") < want; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("no check %d\n%s", want, h.dump(s.ID))
			}
		}
		h.waitState(s.ID, core.SessionIdle)
	}
	h.wantFollow(s.ID, core.FollowUpDone, "not delivered: 2 commits")
	h.follow(s.ID, core.SessionIdle)
	if n := h.checks(s.ID); n != 2 {
		t.Errorf("checked %d times", n)
	}
}

// Work left running that says nothing for long does not keep a session from
// being checked.
func TestFollowUpBesideEndlessWork(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.start(core.StartSession{Prompt: "bg:20000"})
	h.waitEvent(s.ID, 0, core.EventState, "background work is still in flight")
	h.finds("Requirements: done")
	if err := h.m.followSweep(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if h.checks(s.ID) != 0 {
		t.Fatal("checked while its work may still report")
	}
	h.wantFollow(s.ID, core.FollowUpScheduled, "it checks")
	if err := h.m.followSweep(ctx, time.Now().Add(backgroundQuiet+time.Minute)); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(s.ID, 0, core.EventUser, "Automatic check")
}

// What stays open after three checks becomes a question to the user.
func TestFollowUpAsksTheUser(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.rested("say:hello")
	h.finds("Requirements: open - the API key is missing")
	rounds := func(total int) core.Question {
		t.Helper()
		for range maxFollowUps + 2 {
			h.follow(s.ID, core.SessionIdle)
		}
		if n := h.checks(s.ID); n != total {
			t.Fatalf("%d checks, want %d\n%s", n, total, h.dump(s.ID))
		}
		open, _ := h.inbox.Open(ctx, "p1")
		if len(open) != 1 || !strings.Contains(open[0].Details, "the API key is missing") || open[0].SessionID != s.ID {
			t.Fatalf("questions: %+v", open)
		}
		h.wantFollow(s.ID, core.FollowUpAsked, "waits for your answer")
		return open[0]
	}
	answer := func(q core.Question, text string) {
		h.inbox.mu.Lock()
		defer h.inbox.mu.Unlock()
		q.Answered, q.Answer, q.AnsweredAt = true, text, time.Now()
		h.inbox.qs[q.ID] = q
	}
	answer(rounds(maxFollowUps), "it is in the vault")
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventUser, "it is in the vault")
	h.waitState(s.ID, core.SessionIdle)
	answer(rounds(2*maxFollowUps), followLeave)
	h.follow(s.ID, core.SessionIdle)
	h.follow(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpDone, "you left it")
	if h.count(s.ID, core.EventUser, followLeave) != 0 || h.checks(s.ID) != 2*maxFollowUps {
		t.Errorf("not left alone\n%s", h.dump(s.ID))
	}
}

// Waiting for the user counts only with a question the user can see.
func TestFollowUpWaiting(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.rested("say:hello")
	h.finds("Requirements: waiting for the user")
	h.follow(s.ID, core.SessionIdle)
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventUser, "but no question of yours is open")
	h.waitState(s.ID, core.SessionIdle)
	h.inbox.ask(s.ID)
	h.follow(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpAsked, "waits for your answer")
	if n := h.checks(s.ID); n != 2 {
		t.Errorf("%d checks", n)
	}
}

func TestFollowUpFailure(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.start(core.StartSession{Prompt: "say:begun fail"})
	h.waitState(s.ID, core.SessionFailed)
	h.wantFollow(s.ID, core.FollowUpScheduled, "after the failure")
	h.finds("Requirements: done")
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventUser, "Your last turn ended with an error")
	h.wantFollow(s.ID, core.FollowUpDone, "")
}

// What is down is waited for without a word to the user, for a day; then they
// hear of it. A check in between that gets further starts the tries again.
func TestFollowUpDown(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.rested("say:hello")
	h.finds("Requirements: down - the laptop is offline, the VM test waits for it")
	quiet := func(n int) {
		t.Helper()
		for range n {
			h.follow(s.ID, core.SessionIdle)
			if open, _ := h.inbox.Open(ctx, "p1"); len(open) != 0 {
				t.Fatalf("asked the user: %+v", open)
			}
			h.wantFollow(s.ID, core.FollowUpScheduled, "")
		}
	}
	quiet(maxFollowUps + 2)
	h.wantFollow(s.ID, core.FollowUpScheduled, "up again: the laptop is offline")
	h.finds("Requirements: open - half of it")
	quiet(1)
	h.finds("Requirements: down - the laptop is offline")
	quiet(maxRetries)
	h.follow(s.ID, core.SessionIdle)
	h.follow(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpAsked, "waits for your answer")
	if open, _ := h.inbox.Open(ctx, "p1"); len(open) != 1 || !strings.Contains(open[0].Details, "the laptop is offline") {
		t.Errorf("questions: %+v", open)
	}
}

func TestFollowUpLeavesAlone(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	stopped := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(stopped.ID, 0, core.EventAssistant, "working")
	if err := h.m.Interrupt(ctx, stopped.ID); err != nil {
		t.Fatal(err)
	}
	h.waitState(stopped.ID, core.SessionIdle)
	empty := h.start(core.StartSession{})
	h.follow(stopped.ID, core.SessionIdle)
	h.follow(empty.ID, core.SessionIdle)
	h.wantFollow(stopped.ID, core.FollowUpOff, "was stopped")
	if h.checks(stopped.ID)+h.count(empty.ID, core.EventUser, "") != 0 {
		t.Error("checked")
	}

	// An account at its limit is asked nothing until that lifts.
	s := h.rested("say:hello")
	h.accounts.mu.Lock()
	a := h.accounts.accounts[s.AccountID]
	a.Usage.LimitedUntil = time.Now().Add(time.Hour)
	h.accounts.accounts[s.AccountID] = a
	h.accounts.mu.Unlock()
	h.follow(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpScheduled, "it checks")
	if h.checks(s.ID) != 0 {
		t.Error("checked on a limited account")
	}
}

// Nothing goes on by itself for a user who is blocked, and it does again once
// they are not.
func TestFollowUpBlockedUser(t *testing.T) {
	h, g, _ := guarded(t, func(asked) string { return sayOK })
	h.followUps()
	s, err := h.m.Start(core.WithActor(ctx, "bob"), core.StartSession{ProjectID: "p1", Prompt: "say:asked"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitEvent(s.ID, 0, core.EventAssistant, "asked")
	h.waitState(s.ID, core.SessionIdle)
	q := h.inbox.ask(s.ID)
	h.inbox.answer(q, true)
	block := func(on bool) {
		g.mu.Lock()
		g.blocked["bob"] = on
		g.mu.Unlock()
	}
	block(true)
	h.follow(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpOff, "blocked")
	if n := h.count(s.ID, core.EventUser, ""); n != 1 {
		t.Fatalf("%d messages while its user is blocked\n%s", n, h.dump(s.ID))
	}
	block(false)
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventUser, "Answer: that one")
}

// Antigravity gets no turn nobody asked for; a question its agent only wrote
// down is filed for it.
func TestFollowUpWithoutBackgroundUse(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.projects.standIn = core.StandInOff
	h.followUps()
	var ids []string
	for _, prompt := range []string{"say:Which_one?", "say:Built."} {
		s := h.start(core.StartSession{Agent: core.AgentAntigravity, Prompt: prompt})
		h.waitEvent(s.ID, 0, core.EventAssistant, "")
		h.waitState(s.ID, core.SessionIdle)
		ids = append(ids, s.ID)
	}
	h.follow(ids[0], core.SessionIdle)
	h.follow(ids[1], core.SessionIdle)
	h.wantFollow(ids[0], core.FollowUpAsked, "waits for your answer")
	h.wantFollow(ids[1], core.FollowUpOff, "Work that starts by itself")
	open, _ := h.inbox.Open(ctx, "p1")
	if len(open) != 1 || open[0].SessionID != ids[0] || !strings.Contains(open[0].Details, "Which one?") || h.checks(ids[0]) != 0 {
		t.Errorf("questions: %+v", open)
	}
}

// Nor may it be told to go on: the user hears that its work was not delivered.
func TestFollowUpUndeliveredWithoutBackgroundUse(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.projects.standIn = core.StandInOff
	h.followUps()
	s := h.start(core.StartSession{Agent: core.AgentAntigravity})
	h.projects.mu.Lock()
	h.projects.unsaved[s.ID] = true
	h.projects.mu.Unlock()
	h.send(s.ID, "say:Built.")
	h.waitEvent(s.ID, 0, core.EventAssistant, "Built")
	h.waitState(s.ID, core.SessionIdle)
	h.follow(s.ID, core.SessionIdle)
	open, _ := h.inbox.Open(ctx, "p1")
	if len(open) != 1 || !strings.Contains(open[0].Details, "It stopped by itself; its work is not delivered: 2 commits") || h.checks(s.ID) != 0 {
		t.Errorf("questions: %+v", open)
	}
}

// The first message of a session that could not start is delivered later.
func TestFollowUpFailedStart(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	bin := h.m.cfg.GalactusBin
	h.m.cfg.GalactusBin = filepath.Join(h.root, "missing")
	s, err := h.m.Start(ctx, core.StartSession{ProjectID: "p1", Prompt: "say:kept"})
	if err == nil || s.ID == "" {
		t.Fatalf("started: %v", err)
	}
	h.m.cfg.GalactusBin = bin
	if err := h.m.followSweep(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(s.ID, 0, core.EventAssistant, "kept")
	h.waitState(s.ID, core.SessionIdle)
}

func TestParseVerdict(t *testing.T) {
	for text, want := range map[string]followVerdict{
		"Requirements: done": verdictDone, "x\n> **requirements:** Done.": verdictDone,
		"Requirements: open - a\nRequirements: waiting for the user": verdictWaiting,
		"- `Requirements: open - the key`":                           verdictOpen,
		"Requirements: down - the laptop":                            verdictDown,
		"The requirements: done":                                     "", "Requirements: all of them": "",
	} {
		if v, _, _ := parseVerdict(text); v != want {
			t.Errorf("%q: %q, want %q", text, v, want)
		}
	}
	if _, left, _ := parseVerdict("Requirements: open - the key"); left != "the key" {
		t.Errorf("left %q", left)
	}
}

// A dev server the agent left running may never end: the answer must not wait
// for it, as a typed message does not.
func TestFollowUpAnswerDuringBackground(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "bg:20000"})
	h.waitEvent(s.ID, 0, core.EventState, "background work is still in flight")
	h.inbox.answer(h.inbox.ask(s.ID), true)
	h.follow(s.ID, core.SessionRunning)
	h.waitEvent(s.ID, 0, core.EventUser, "Answer: that one")
	for range 3 {
		if err := h.m.followSweep(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := h.count(s.ID, core.EventUser, "that one"); n != 1 {
		t.Errorf("the answer was sent %d times", n)
	}
}

// The agent got the answer and ran into its limit before it could act: the
// session that takes over has to know it.
func TestHandoffKeepsAnswer(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.rested("say:asked")
	q := h.inbox.ask(s.ID)
	h.inbox.mu.Lock()
	it := h.inbox.qs[q]
	it.Text = "limit"
	h.inbox.qs[q] = it
	h.inbox.mu.Unlock()
	h.inbox.answer(q, true)
	h.follow(s.ID, core.SessionLimited)
	ns, err := h.m.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: "claude-b"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(ns.ID, core.SessionIdle)
	if text := h.handover(ns.ID); !strings.Contains(text, "Answer: that one") {
		t.Errorf("the handover does not name the answer:\n%s", text)
	}
}

func TestLostAgents(t *testing.T) {
	ev := func(kind core.EventKind, data string) core.Event {
		return core.Event{Kind: kind, Data: json.RawMessage(data)}
	}
	agentCall := func(id string) core.Event {
		return ev(core.EventToolUse, `{"id":"`+id+`","name":"Agent","input":{"description":"`+id+`","prompt":"p"}}`)
	}
	task := func(id, status string) core.Event {
		return ev(core.EventState, `{"state":"running","task":{"id":"t`+id+`","status":"`+status+`","tool_use_id":"`+id+`"}}`)
	}
	launched := func(id string) core.Event {
		return ev(core.EventToolResult, `{"id":"`+id+`","output":"Async agent launched"}`)
	}
	user := ev(core.EventUser, `{"text":"go on"}`)
	events := []core.Event{
		user, agentCall("old"), task("old", "started"), launched("old"), ev(core.EventState, `{"state":"limited"}`),
		user, agentCall("done"), task("done", "started"), launched("done"), task("done", "completed"),
		agentCall("bg"), task("bg", "started"), launched("bg"), user, agentCall("fg"),
		ev(core.EventState, `{"state":"idle"}`),
	}
	var got []string
	for _, a := range agentsAtWork(events, nil, true) {
		got = append(got, a.ID)
	}
	if strings.Join(got, " ") != "bg fg" {
		t.Errorf("sub-agents cut off: %v", got)
	}
}
