package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

var fullBrief = core.Brief{Goal: "GOAL", Expects: []string{"EXPECTS"}, Annoys: []string{"ANNOYS"}, Examples: []string{"one => two"}}

func workHarness(t *testing.T, size *core.WorkSize, since map[string]int) *harness {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.shutdown(h.m)
	h.projectsDep = withWork{h.projects, size, since}
	h.open()
	return h
}

func (h *harness) brief(id string, b core.Brief, same bool) {
	h.t.Helper()
	if err := h.m.FileBrief(ctx, id, b, same); err != nil {
		h.t.Fatal(err)
	}
}

// refuses says why the work may not be delivered; want "" means it may.
func (h *harness) refuses(id, despite, want string) {
	h.t.Helper()
	_, err := h.m.MayDeliver(ctx, id, despite)
	switch {
	case want == "" && err != nil:
		h.t.Errorf("refused: %v", err)
	case want != "" && (!errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), want)):
		h.t.Errorf("%v, want %q", err, want)
	}
}

func TestDeliveryNeedsBriefAndCheck(t *testing.T) {
	size := &core.WorkSize{}
	since := map[string]int{}
	h := workHarness(t, size, since)
	s := h.rested("say:hello")
	h.refuses(s.ID, "", "") // nothing changed: a question costs nothing
	*size = core.WorkSize{Head: "c1", Files: 1, Lines: 3}
	h.refuses(s.ID, "", "no brief")
	h.refuses(s.ID, "I want to", "only for a check")
	h.brief(s.ID, core.Brief{Goal: "a typo", Small: true}, false)
	h.refuses(s.ID, "", "")
	size.Lines = smallChange + 1
	h.refuses(s.ID, "", "no small change")

	h.brief(s.ID, fullBrief, false)
	h.waitEvent(s.ID, 0, core.EventState, "Understood as: GOAL")
	h.refuses(s.ID, "", "nobody but you")
	// A small one on top does not make it small.
	size.Lines = 5
	h.brief(s.ID, core.Brief{Goal: "a typo", Small: true}, false)
	h.refuses(s.ID, "", "nobody but you")

	size.Uncommitted = 2
	if _, err := h.m.PrepareCheck(ctx, s.ID); err == nil || !strings.Contains(err.Error(), "not committed") {
		t.Errorf("checking uncommitted work: %v", err)
	}
	size.Uncommitted = 0
	check := func(answer string, failed error) core.WorkCheck {
		t.Helper()
		time.Sleep(time.Millisecond)
		c, err := h.m.PrepareCheck(ctx, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.m.CheckDone(ctx, s.ID, c, answer, failed); err != nil {
			t.Fatal(err)
		}
		h.waitState(s.ID, core.SessionIdle)
		return c
	}
	c := check("The small account wins.\nVerdict: fix", nil)
	for _, want := range []string{"say:hello", "one => two", "c1", "origin/main"} {
		if !strings.Contains(c.Prompt, want) {
			t.Errorf("the checker is not told %q", want)
		}
	}
	for _, not := range []string{"GOAL", "EXPECTS", "ANNOYS", briefNote} {
		if strings.Contains(c.Prompt, not) {
			t.Errorf("the checker is told %q", not)
		}
	}
	// The session was at rest, so the result comes as a message.
	h.waitEvent(s.ID, 0, core.EventUser, "The small account wins.")
	h.waitState(s.ID, core.SessionIdle)
	h.refuses(s.ID, "", "The small account wins.")
	h.refuses(s.ID, "it is wrong", "objected 2 times")
	if c := check("Verdict: pass", nil); !strings.Contains(c.Prompt, "An earlier check found this") {
		t.Error("the second checker does not know what the first found")
	}
	since["c1"] = 0
	h.refuses(s.ID, "", "")
	if _, err := h.m.PrepareCheck(ctx, s.ID); err == nil || !strings.Contains(err.Error(), "passed its check") {
		t.Errorf("checked twice: %v", err)
	}
	size.Head, since["c1"] = "c2", smallChange
	h.refuses(s.ID, "", "")
	since["c1"]++
	h.refuses(s.ID, "", "no small change")

	// The user writes: what was checked can go, what is new needs a brief.
	since["c1"] = 0
	h.send(s.ID, "say:more")
	h.waitEvent(s.ID, 0, core.EventAssistant, "more")
	h.waitState(s.ID, core.SessionIdle)
	h.refuses(s.ID, "", "")
	since["c1"] = 1
	h.refuses(s.ID, "", "written since")
	h.brief(s.ID, core.Brief{}, true)
	h.refuses(s.ID, "", "")
	if b, current, err := h.m.CurrentBrief(ctx, s.ID); err != nil || !current || !b.Small {
		t.Errorf("%+v %v %v", b, current, err)
	}
	h.brief(s.ID, fullBrief, false)
	if c := check("no idea", nil); !strings.Contains(c.Prompt, "Earlier, delivered") {
		t.Errorf("%s", c.Prompt)
	}
	h.refuses(s.ID, "", "no verdict")
	h.refuses(s.ID, "nobody can check it", "")
	if open, _ := h.inbox.Open(ctx, "p1"); len(open) != 0 {
		t.Error("the user is asked about a delivery that did not take place")
	}
	h.ships(s.ID, "nobody can check it")
	open, _ := h.inbox.Open(ctx, "p1")
	if len(open) != 1 || !strings.Contains(open[0].Details, "nobody can check it") {
		t.Errorf("the user is not asked: %+v", open)
	}
}

func (h *harness) ships(id, despite string) {
	h.t.Helper()
	delivered, err := h.m.MayDeliver(ctx, id, despite)
	if err != nil {
		h.t.Fatal(err)
	}
	delivered(ctx)
}

func (h *harness) check(id, answer string, failed error) {
	h.t.Helper()
	time.Sleep(time.Millisecond)
	c, err := h.m.PrepareCheck(ctx, id)
	if err == nil {
		_, err = h.m.CheckDone(ctx, id, c, answer, failed)
	}
	if err != nil {
		h.t.Fatal(err)
	}
	h.waitState(id, core.SessionIdle)
}

// What goes on after a check that passed: an objection holds, and there is
// always a way out.
func TestWorkAfterAPassedCheck(t *testing.T) {
	size := &core.WorkSize{Head: "c1", Files: 1, Lines: 100}
	since := map[string]int{"c1": 0}
	h := workHarness(t, size, since)
	s := h.rested("say:hello")
	h.brief(s.ID, fullBrief, false)
	h.check(s.ID, "Verdict: pass", nil)
	h.refuses(s.ID, "", "")

	// 60 lines more, and nobody can check them.
	size.Head, since["c1"] = "c2", 60
	h.refuses(s.ID, "", "60 lines changed since")
	h.check(s.ID, "", errors.New("NOBODY THERE"))
	h.refuses(s.ID, "", "NOBODY THERE")
	h.refuses(s.ID, "cannot wait", "")

	// An objection holds for a few lines as well.
	since["c1"] = 5
	h.check(s.ID, "Verdict: fix", nil)
	h.refuses(s.ID, "", "found something")
	h.refuses(s.ID, "no", "objected 2 times")
	h.check(s.ID, "", errors.New("NOBODY THERE"))
	h.refuses(s.ID, "", "found something")
	h.check(s.ID, "Verdict: fix", nil)
	h.ships(s.ID, "the check is wrong")
	since["c2"] = 0
	h.refuses(s.ID, "", "")

	// The objections do not count against the next request.
	since["c2"] = 100
	h.brief(s.ID, fullBrief, false)
	h.check(s.ID, "Verdict: fix", nil)
	h.refuses(s.ID, "no", "objected 2 times")
}

// A large change does not pass in small pieces, and what was delivered does
// not count against the next request.
func TestSmallChangesAddUp(t *testing.T) {
	size := &core.WorkSize{Head: "c1", Files: 1, Lines: 30}
	since := map[string]int{"c1": 0, "c2": 0}
	h := workHarness(t, size, since)
	s := h.rested("say:hello")
	small := core.Brief{Goal: "a bit", Small: true}
	h.brief(s.ID, small, false)
	h.ships(s.ID, "")
	h.refuses(s.ID, "", "")
	size.Head, since["c1"] = "c2", 30
	h.brief(s.ID, small, false)
	h.refuses(s.ID, "", "60 changed lines are no small change")

	h.send(s.ID, "say:more")
	h.waitEvent(s.ID, 0, core.EventAssistant, "more")
	h.waitState(s.ID, core.SessionIdle)
	h.brief(s.ID, small, false)
	h.refuses(s.ID, "", "")
}

// Requests about nothing but tests or documents.
func TestWorkOnTheSide(t *testing.T) {
	size := &core.WorkSize{Head: "c1", Files: 1, Side: 300}
	h := workHarness(t, size, nil)
	s := h.rested("say:hello")
	h.refuses(s.ID, "", "no brief")
	h.brief(s.ID, core.Brief{Goal: "tests", Small: true}, false)
	h.refuses(s.ID, "", "no small change")
	h.brief(s.ID, core.Brief{Goal: "tests", Examples: []string{"a => b"}, Deviations: []string{"FALLS SHORT"}}, false)
	h.waitEvent(s.ID, 0, core.EventState, "What it will not do: FALLS SHORT")
	h.refuses(s.ID, "", "nobody but you")
	if c, err := h.m.PrepareCheck(ctx, s.ID); err != nil || !strings.Contains(c.Prompt, "FALLS SHORT") {
		t.Errorf("the checker does not know what the user is told: %v", err)
	}
	h.check(s.ID, "Verdict: pass", nil)
	size.Side = 400 // tests of the checked work
	h.refuses(s.ID, "", "")

	// Not committed is not done.
	*size = core.WorkSize{Uncommitted: 3}
	h.send(s.ID, "say:more")
	h.waitEvent(s.ID, 0, core.EventAssistant, "more")
	h.waitState(s.ID, core.SessionIdle)
	next, _ := h.m.Get(ctx, s.ID)
	meta, err := h.m.loadMeta(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if why, err := h.m.unfinished(ctx, next, meta); err != nil || !strings.Contains(why, "not committed") {
		t.Errorf("%q %v", why, err)
	}
}

// Every message reaches the agent with the reminder, and the conversation
// shows only what the user wrote.
func TestBriefNote(t *testing.T) {
	h := workHarness(t, &core.WorkSize{}, nil)
	s := h.rested("say:hello")
	r, err := h.m.active(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	due := filepath.Join(r.base, "state", "brief-due")
	if _, err := os.Stat(due); err != nil {
		t.Errorf("edits are not held back: %v", err)
	}
	h.brief(s.ID, fullBrief, false)
	if _, err := os.Stat(due); err == nil {
		t.Error("edits are held back after the brief")
	}
	if h.count(s.ID, core.EventUser, "galactus brief") != 0 {
		t.Error("the conversation shows the reminder")
	}
	for text, want := range map[string]string{"do it": briefNote + r.testNote(), "/compact": ""} {
		if got := r.briefNote(message{Text: text}); got != want {
			t.Errorf("%q: %q", text, got)
		}
	}
	if r.briefNote(message{Text: "x", Auto: true}) != "" {
		t.Error("Galactus's own prompt carries it")
	}

	// It goes with the work to the next session.
	ns, err := h.m.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: "claude-b"})
	if err != nil {
		t.Fatal(err)
	}
	if b, current, err := h.m.CurrentBrief(ctx, ns.ID); err != nil || b == nil || !current {
		t.Errorf("after a handoff: %+v %v %v", b, current, err)
	}
	h.waitState(ns.ID, core.SessionIdle)
	next, _ := h.m.Get(ctx, ns.ID)
	if words, err := h.m.userWords(ctx, next, time.Time{}); err != nil || !strings.Contains(words, "say:hello") {
		t.Errorf("the user's words after a handoff: %q %v", words, err)
	}
}

// "Done" counts only for work somebody else has checked.
func TestDoneNeedsCheck(t *testing.T) {
	size := &core.WorkSize{Head: "c1", Files: 1, Lines: 100}
	since := map[string]int{}
	h := workHarness(t, size, since)
	h.followUps()
	s := h.rested("say:hello")
	h.finds("Requirements: done")
	h.follow(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpScheduled, "it checks")
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventUser, "does not count yet: there is no brief")
	h.waitState(s.ID, core.SessionIdle)
	h.brief(s.ID, fullBrief, false)
	h.wantFollow(s.ID, core.FollowUpScheduled, "it checks")
	time.Sleep(time.Millisecond)
	c, err := h.m.PrepareCheck(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	since["c1"] = 0
	if _, err := h.m.CheckDone(ctx, s.ID, c, "**Verdict: pass**", nil); err != nil {
		t.Fatal(err)
	}
	h.waitState(s.ID, core.SessionIdle)
	h.finds("Requirements: done")
	h.follow(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpDone, "everything you asked for")
}

func TestParseWorkVerdict(t *testing.T) {
	for text, want := range map[string][2]bool{
		"All well.\nVerdict: pass": {true, true}, "**Verdict: fix**": {false, true}, "- `verdict: Pass.`": {true, true},
		"Verdict: pass\nVerdict: fix": {false, true}, "Verdict: pass or fix": {false, false}, "": {false, false},
	} {
		if passed, ok := parseWorkVerdict(text); passed != want[0] || ok != want[1] {
			t.Errorf("%q: %v %v", text, passed, ok)
		}
	}
}

type fakeTests struct {
	core.TestLog
	o core.TestOverview
}

func (f *fakeTests) Overview(context.Context, string) (core.TestOverview, error) { return f.o, nil }

// The checker goes by what ran for the work and is told what is missing.
func TestCheckKnowsTheTests(t *testing.T) {
	h := workHarness(t, &core.WorkSize{Head: "c1", Tree: "t2", Files: 1, Lines: 100}, nil)
	s := h.rested("say:hello")
	h.brief(s.ID, fullBrief, false)
	prompt := func() string {
		t.Helper()
		c, err := h.m.PrepareCheck(ctx, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		return c.Prompt
	}
	if p := prompt(); !strings.Contains(p, core.TestDepth(false)) {
		t.Error("the checker does not know how much this project tests")
	}
	run := func(job, session, command, tree string, code int) core.TestRun {
		return core.TestRun{Job: job, Session: session, Command: command, Tree: tree, Node: "beast", Ended: true, Seconds: 60, ExitCode: code}
	}
	h.m.deps.Tests = &fakeTests{o: core.TestOverview{
		Runs: []core.TestRun{
			run("j1", s.ID, "unit", "t1", 1), run("j2", s.ID, "unit", "t2", 0), run("j3", s.ID, "e2e", "t1", 0),
			run("j4", "other", "lint", "t2", 0), run("j5", "other", "e2e", "t9", 1),
		},
		Heavy: []core.HeavySuite{{Command: "e2e", Seconds: 840}},
	}}
	p := prompt()
	for _, want := range []string{
		"`unit` on beast: passed in 1m0s, on exactly the content of this commit", "logs j2",
		"`e2e` on beast: passed in 1m0s, on an earlier state; `git diff --stat t1 c1`",
		"`lint` on beast: passed in 1m0s, on exactly the content of this commit (by another session)",
		"Do not run again what passed", "`e2e` takes too long",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("the checker is not told %q:\n%s", want, p)
		}
	}
	for _, not := range []string{"logs j1", "t9"} {
		if strings.Contains(p, not) {
			t.Errorf("the checker is told %q", not)
		}
	}
}
