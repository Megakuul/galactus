package session

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func (h *harness) aside(session, id, q string) (string, string, error) {
	var text strings.Builder
	err := h.m.Aside(ctx, session, id, q, nil, func(e core.AsideEvent) {
		if e.Aside != "" {
			id = e.Aside
		}
		text.WriteString(e.Text + e.Error)
	})
	return id, text.String(), err
}

// A window of side questions stays usable over a restart, and a question
// that was cut off is told apart from one that failed, so that it is asked
// again.
func TestAsideSurvivesRestart(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:one"})
	h.waitState(s.ID, core.SessionIdle)
	id, _, err := h.aside(s.ID, "", "say:pelican")
	if err != nil {
		t.Fatal(err)
	}
	for _, first := range []bool{false, true} {
		window := id
		if first {
			window = ""
		}
		begun, ended := make(chan struct{}, 9), make(chan error, 1)
		go func() {
			ended <- h.m.Aside(context.Background(), s.ID, window, "say:begun sleep", nil, func(e core.AsideEvent) {
				if e.Text == "begun" {
					begun <- struct{}{}
				}
				if e.Error != "" || e.Done {
					t.Errorf("the window was told an end: %+v", e)
				}
			})
		}()
		<-begun
		h.stillWorking(ended)
		h.shutdown(h.m)
		if err := <-ended; !errors.Is(err, core.ErrRestarting) {
			t.Fatalf("the window heard %v", err)
		}
		h.open()
		if got, text, err := h.aside(s.ID, window, "say:again"); err != nil || text != "again" || !first && got != id {
			t.Fatalf("asked again (first %v): %q %q %v", first, got, text, err)
		}
	}
	// Windows that went with their browsers do not stand in the way.
	for range maxAsides {
		if _, _, err := h.aside(s.ID, "", "say:x"); err != nil && !strings.Contains(err.Error(), "side windows are open") {
			t.Fatal(err)
		}
	}
	h.shutdown(h.m)
	h.open()
	if _, _, err := h.aside(s.ID, "", "say:x"); err != nil {
		t.Errorf("after the restart: %v", err)
	}
	if err := h.m.Close(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.KVGet(ctx, kvNamespace, asideKey+s.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("closing left the branches: %v", err)
	}
}

// A delegate does not go on beside the session it works for: it is closed, and
// the session learns what to start again.
func TestDelegateOverRestart(t *testing.T) {
	for _, crash := range []bool{false, true} {
		t.Run(map[bool]string{false: "orderly", true: "crash"}[crash], func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			parent := h.start(core.StartSession{Prompt: "sleep"})
			h.waitEvent(parent.ID, 0, core.EventAssistant, "working")
			child, err := h.m.StartDelegate(ctx, parent.ID, core.StartSession{Prompt: "say:halfway sleep", Title: "look at it"})
			if err != nil {
				t.Fatal(err)
			}
			h.waitEvent(child.ID, 0, core.EventAssistant, "working")
			if crash {
				h.crash(child.ID)
			} else {
				h.shutdown(h.m)
				if err := h.m.Close(ctx, child.ID); !errors.Is(err, core.ErrRestarting) {
					t.Errorf("closing meanwhile: %v", err)
				}
				h.waitEvent(child.ID, 0, core.EventState, `"restart":true`)
			}
			n := h.count(child.ID, core.EventUser, "")
			h.open()
			e := h.waitEvent(parent.ID, 0, core.EventUser, "Galactus was restarted")
			if !strings.Contains(string(e.Data), "look at it") || !strings.Contains(string(e.Data), "working") {
				t.Errorf("the parent is not told: %s", e.Data)
			}
			if s := h.waitState(child.ID, core.SessionClosed); s.State != core.SessionClosed || h.count(child.ID, core.EventUser, "") != n {
				t.Errorf("the delegate went on:\n%s", h.dump(child.ID))
			}
		})
	}
}

// The agent hears which of its jobs on machines go on, and which it has to
// start again.
func TestJobsOverRestart(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	h.crash(s.ID)
	now := time.Now()
	shut := &proto.JobExit{ExitCode: -1, Reason: core.JobReasonShutdown}
	h.store.mu.Lock()
	h.store.jobs = append(h.store.jobs,
		core.Job{ID: "j-server", SessionID: s.ID, Argv: []string{"npm", "start"}, State: core.JobRunning, Detach: true},
		core.Job{ID: "j-old", SessionID: s.ID, Argv: []string{"make", "old"}, State: core.JobFailed, Exit: shut, EndedAt: now.Add(-time.Hour)},
		core.Job{ID: "j-done", SessionID: s.ID, Argv: []string{"make", "done"}, State: core.JobDone, EndedAt: now},
		core.Job{ID: "j-queued", SessionID: s.ID, Argv: []string{"make", "bench"}, State: core.JobFailed, Exit: shut, EndedAt: now},
		core.Job{ID: "j-test", SessionID: s.ID, Argv: []string{"go", "test", "./..."}, State: core.JobRunning})
	h.store.mu.Unlock()
	h.open()
	e := string(h.waitEvent(s.ID, 0, core.EventUser, "Galactus was restarted").Data)
	if !strings.Contains(e, "galactus logs j-test -f` for: `go test ./...`") || !strings.Contains(e, "- `make bench`") {
		t.Errorf("not told: %s", e)
	}
	for _, no := range []string{"j-server", "make old", "make done"} {
		if strings.Contains(e, no) {
			t.Errorf("told about %s: %s", no, e)
		}
	}
}

// A handoff that a restart cut off is made by the next galactusd, whatever
// the point: exactly one session has the work and the queue afterwards.
func TestHandoffOverRestart(t *testing.T) {
	to := core.HandoffTarget{AccountID: "claude-b"}
	check := func(t *testing.T, h *harness, old core.Session) {
		t.Helper()
		ns, err := h.m.Handoff(ctx, old.ID, to) // the browser asks again
		if err != nil {
			t.Fatal(err)
		}
		h.waitEvent(ns.ID, 0, core.EventAssistant, `"kept"`)
		h.waitState(ns.ID, core.SessionIdle)
		h.waitState(old.ID, core.SessionClosed)
		if ns.AccountID != "claude-b" || h.count(old.ID, core.EventAssistant, `"kept"`) != 0 || h.count(ns.ID, core.EventAssistant, `"kept"`) != 1 {
			t.Errorf("old:\n%s\nnew:\n%s", h.dump(old.ID), h.dump(ns.ID))
		}
		all, _ := h.store.ListSessions(ctx, "")
		if open := slices.DeleteFunc(all, func(s core.Session) bool { return s.State == core.SessionClosed }); len(open) != 1 {
			t.Errorf("%d sessions are open", len(open))
		}
	}
	begin := func(t *testing.T) (*harness, core.Session) {
		h := newHarness(t, config.Sandbox{Disabled: true})
		old := h.start(core.StartSession{Prompt: "sleep"})
		h.waitEvent(old.ID, 0, core.EventAssistant, "working")
		h.send(old.ID, "say:kept")
		return h, old
	}
	t.Run("while the old agent writes", func(t *testing.T) {
		h, old := begin(t)
		h.marker("claude-a", "fake-slow-handover") // it writes until the shutdown
		ended := make(chan error, 1)
		go func() { _, err := h.m.Handoff(ctx, old.ID, to); ended <- err }()
		h.waitEvent(old.ID, 0, core.EventState, "asking this agent to write down")
		h.shutdown(h.m)
		if err := <-ended; !errors.Is(err, core.ErrRestarting) {
			t.Fatalf("the browser heard %v", err)
		}
		h.unmark("claude-a", "fake-slow-handover")
		h.open()
		check(t, h, old)
	})
	t.Run("before the successor has the work", func(t *testing.T) {
		h, old := begin(t)
		h.crash(old.ID)
		h.m.changeMeta(ctx, old.ID, func(m *sessionMeta) { m.Handoff = &to })
		husk := old
		husk.ID, husk.HandoffFrom, husk.State, husk.CheckoutID = "husk", old.ID, core.SessionIdle, old.Checkout()
		h.store.PutSession(ctx, husk)
		h.m.saveMeta(ctx, "husk", sessionMeta{Arriving: true})
		h.open()
		check(t, h, old)
	})
	t.Run("before the old session is closed", func(t *testing.T) {
		h, old := begin(t)
		h.crash(old.ID)
		h.m.changeMeta(ctx, old.ID, func(m *sessionMeta) { m.Handoff = &to })
		q, _ := h.store.KVGet(ctx, kvNamespace, "queue/"+old.ID)
		next := old
		next.ID, next.HandoffFrom, next.State, next.AccountID, next.AgentRef, next.CheckoutID = "next", old.ID, core.SessionRunning, "claude-b", "", old.Checkout()
		h.store.PutSession(ctx, next)
		h.store.KVPut(ctx, kvNamespace, "queue/next", q)
		h.open()
		check(t, h, old)
	})
}

// A handoff whose answer the browser never got: asked for again, during it or
// after its end, it is not made twice.
func TestHandoffAskedAgain(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	to := core.HandoffTarget{AccountID: "claude-b"}
	old := h.start(core.StartSession{Prompt: "say:one"})
	h.waitState(old.ID, core.SessionIdle)
	h.marker("claude-a", "fake-slow-handover")
	type result struct {
		s   core.Session
		err error
	}
	got := make(chan result, 2)
	ask := func(c context.Context) { s, err := h.m.Handoff(c, old.ID, to); got <- result{s, err} }
	go ask(ctx)
	h.waitEvent(old.ID, 0, core.EventState, "asking this agent to write down")
	gone, leave := context.WithCancel(ctx)
	leave()
	ask(gone)
	if r := <-got; !errors.Is(r.err, context.Canceled) {
		t.Errorf("a page that left: %v", r.err)
	}
	if _, err := h.m.Handoff(ctx, old.ID, core.HandoffTarget{Model: "other"}); !errors.Is(err, core.ErrConflict) {
		t.Errorf("somewhere else meanwhile: %v", err)
	}
	go ask(ctx)
	h.unmark("claude-a", "fake-slow-handover")
	a, b := <-got, <-got
	h.shutdown(h.m)
	h.open()
	c, err := h.m.Handoff(ctx, old.ID, to)
	if a.err != nil || b.err != nil || err != nil || a.s.ID != b.s.ID || a.s.ID != c.ID {
		t.Errorf("%+v\n%+v\n%+v %v", a, b, c, err)
	}
	if _, err := h.m.Handoff(ctx, old.ID, core.HandoffTarget{Model: "other"}); !errors.Is(err, core.ErrConflict) {
		t.Errorf("somewhere else afterwards: %v", err)
	}
}

// What a CLI takes with it when it dies is started again.
func TestLostBackgroundIsStartedAgain(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "bg:60000 say:left_running"})
	h.waitEvent(s.ID, 0, core.EventState, "background work is still in flight")
	h.m.lookup(s.ID).proc.p.Kill()
	e := h.waitEvent(s.ID, 0, core.EventUser, "background work of yours was running")
	if !strings.Contains(string(e.Data), "left_running") {
		t.Errorf("the message is not named: %s", e.Data)
	}
}

// A push that a restart cut off is made afterwards, without a turn.
func TestPushOverRestart(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:one"})
	h.waitState(s.ID, core.SessionIdle)
	h.shutdown(h.m)
	h.m.changeMeta(ctx, s.ID, func(m *sessionMeta) { m.Unpushed = true })
	pp := &pushingProjects{fakeProjects: h.projects}
	pp.answer(core.PushResult{Branch: "work/x", Commits: 2}, nil)
	h.projectsDep = pp
	h.open()
	h.waitEvent(s.ID, 0, core.EventState, "pushed 2 commit(s) to work/x")
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if meta, _ := h.m.loadMeta(ctx, s.ID); !meta.Unpushed {
			break
		}
		if time.Now().After(end) {
			t.Fatal("still marked")
		}
	}
	if n := h.count(s.ID, core.EventUser, ""); n != 1 {
		t.Errorf("%d turns", n)
	}
}

// GitHub is down, and galactusd ends before the next try.
func TestFailedPushOverRestart(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	pp := &pushingProjects{fakeProjects: h.projects}
	pp.answer(core.PushResult{}, errors.New("github is down"))
	h.projectsDep = pp
	h.shutdown(h.m)
	h.open()
	s := h.start(core.StartSession{Prompt: "say:one"})
	h.waitEvent(s.ID, 0, core.EventState, "could not be pushed")
	h.shutdown(h.m)
	pp.answer(core.PushResult{Branch: "work/x", Commits: 2}, nil)
	h.open()
	h.waitEvent(s.ID, 0, core.EventState, "pushed 2 commit(s) to work/x")
}

// A request that is sent again starts and sends nothing twice, also when a
// restart was in between.
func TestRequestsSentAgain(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	bob := core.WithRequestKey(core.WithActor(ctx, "bob"), "k1")
	in := core.StartSession{ProjectID: "p1", Prompt: "say:one"}
	s, err := h.m.Start(bob, in)
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(s.ID, core.SessionIdle)
	msg := core.WithRequestKey(core.WithActor(ctx, "bob"), "k2")
	for range 2 {
		if again, err := h.m.Start(bob, in); err != nil || again.ID != s.ID {
			t.Errorf("started %q again as %q: %v", s.ID, again.ID, err)
		}
		if err := h.m.Send(msg, s.ID, "say:two"); err != nil {
			t.Fatal(err)
		}
		h.waitEvent(s.ID, 0, core.EventAssistant, `"two"`)
		h.waitState(s.ID, core.SessionIdle)
		h.shutdown(h.m)
		h.open()
	}
	if n := h.count(s.ID, core.EventUser, "say:two"); n != 1 {
		t.Errorf("sent %d times", n)
	}
	if other, err := h.m.Start(core.WithRequestKey(core.WithActor(ctx, "eve"), "k1"), in); err != nil || other.ID == s.ID {
		t.Errorf("another user got the session: %v", err)
	}
}

// What a session needs to start may come up after galactusd.
func TestResumeWaitsForWhatIsNotUp(t *testing.T) {
	defer func(w []time.Duration) { resumeWaits = w }(resumeWaits)
	resumeWaits = []time.Duration{100 * time.Millisecond, 100 * time.Millisecond, 5 * time.Second}
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	h.shutdown(h.m)
	bin := h.cfg.Agents["claude"]
	h.cfg.Agents["claude"] = bin + "-missing"
	h.open()
	time.Sleep(150 * time.Millisecond)
	if err := os.Symlink(bin, bin+"-missing"); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(s.ID, 0, core.EventUser, "Galactus was restarted")
	if n := h.count(s.ID, core.EventError, ""); n != 0 {
		t.Errorf("%d errors:\n%s", n, h.dump(s.ID))
	}
}

// The user stops a session before it has gone on after a restart: at once, or
// while what it needs is not up yet. It stays stopped.
func TestStopBeforeContinuing(t *testing.T) {
	defer func(w []time.Duration) { resumeWaits = w }(resumeWaits)
	resumeWaits = []time.Duration{300 * time.Millisecond, 5 * time.Second}
	for _, wait := range []time.Duration{0, time.Millisecond, 5 * time.Millisecond, 20 * time.Millisecond, -1} {
		t.Run(wait.String(), func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			s := h.start(core.StartSession{Prompt: "sleep"})
			h.waitEvent(s.ID, 0, core.EventAssistant, "working")
			h.shutdown(h.m)
			if err := h.m.Interrupt(ctx, s.ID); !errors.Is(err, core.ErrRestarting) {
				t.Errorf("stopped while Galactus goes down: %v", err)
			}
			mark := h.lastSeq(s.ID)
			bin := h.cfg.Agents["claude"]
			if wait < 0 {
				h.cfg.Agents["claude"] = bin + "-missing"
			}
			h.open()
			time.Sleep(max(wait, 0))
			if wait < 0 {
				time.Sleep(100 * time.Millisecond)
			}
			if err := h.m.Interrupt(ctx, s.ID); err != nil {
				t.Fatal(err)
			}
			if wait < 0 {
				os.Symlink(bin, bin+"-missing")
			}
			h.waitEvent(s.ID, mark, core.EventState, interruptedDetail)
			time.Sleep(500 * time.Millisecond)
			if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionIdle {
				t.Fatalf("it is %s:\n%s", got.State, h.dump(s.ID))
			}
			mark = h.lastSeq(s.ID)
			h.shutdown(h.m)
			h.open()
			time.Sleep(200 * time.Millisecond)
			if n := h.count(s.ID, core.EventUser, "Galactus was restarted"); n > 1 || n > 0 && wait < 0 {
				t.Errorf("went on:\n%s", h.dump(s.ID))
			}
			if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionIdle || h.lastSeq(s.ID) != mark {
				t.Errorf("went on after the next restart:\n%s", h.dump(s.ID))
			}
			h.send(s.ID, "say:hello")
			h.waitEvent(s.ID, mark, core.EventAssistant, "hello")
		})
	}
}
