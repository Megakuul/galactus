package session

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func (h *harness) pause(id string) core.Event {
	h.t.Helper()
	mark := h.lastSeq(id)
	if err := h.m.Pause(ctx, id); err != nil {
		h.t.Fatalf("pause: %v", err)
	}
	h.waitState(id, core.SessionPaused)
	return h.waitEvent(id, mark, core.EventState, `"paused":true`)
}

// TestPauseResume: a turn with a sub-agent at work is stopped, the agent
// writes its status, nothing of the session runs any more, messages wait,
// and resuming hands everything back before the queue.
func TestPauseResume(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "subhang"})
	h.waitEvent(s.ID, 0, core.EventToolUse, `"Read"`)
	h.send(s.ID, "say:before")
	e := h.pause(s.ID)

	var d struct {
		Status string        `json:"status"`
		Agents []pausedAgent `json:"agents"`
	}
	if err := json.Unmarshal(e.Data, &d); err != nil || !strings.Contains(d.Status, "ack") {
		t.Fatalf("the agent's status is missing: %v %s", err, e.Data)
	}
	if len(d.Agents) != 1 || d.Agents[0].Description != "fake subtask" || d.Agents[0].Said != "sub-agent looking around" || d.Agents[0].Steps != 1 || !strings.Contains(d.Agents[0].Recent[0], "main.go") {
		t.Errorf("sub-agents: %+v", d.Agents)
	}
	ask := h.waitEvent(s.ID, 0, core.EventUser, "The user pauses this session")
	if !strings.Contains(string(ask.Data), "fake subtask") || !strings.Contains(string(ask.Data), `"auto":true`) {
		t.Errorf("status prompt: %s", ask.Data)
	}
	if p := h.agentProcesses(); len(p) != 0 {
		t.Errorf("processes left: %v", p)
	}
	if got := h.states(s.ID); got != "idle running paused" {
		t.Errorf("published states: %s", got)
	}

	h.send(s.ID, "say:while_paused")
	if err := h.m.SendNow(ctx, s.ID, "say:urgent"); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Pause(ctx, s.ID); err != nil {
		t.Errorf("pausing twice: %v", err)
	}
	if _, err := h.m.Attach(ctx, s.ID, 80, 24); !errors.Is(err, core.ErrConflict) {
		t.Errorf("attach while paused: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionPaused || got.QueuedMessages != 3 || h.count(s.ID, core.EventUser, "say:") != 0 {
		t.Fatalf("a paused session worked: %+v\n%s", got, h.dump(s.ID))
	}

	mark := h.lastSeq(s.ID)
	if err := h.m.Resume(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	back := h.waitEvent(s.ID, mark, core.EventUser, "The user has resumed this session")
	for _, want := range []string{"ack", "fake subtask", "sub-agent looking around"} {
		if !strings.Contains(string(back.Data), want) {
			t.Errorf("the resume prompt lacks %q: %s", want, back.Data)
		}
	}
	last := back.Seq
	for _, text := range []string{"say:urgent", "say:before", "say:while_paused"} {
		last = h.waitEvent(s.ID, last, core.EventUser, text).Seq
	}
	h.waitState(s.ID, core.SessionIdle)
	if err := h.m.Resume(ctx, s.ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("resuming a session that is not paused: %v", err)
	}
	inv := h.invocations("claude-a")
	if len(inv) != 2 || !contains(inv[1], "--resume") {
		t.Errorf("resume must continue the same conversation: %v", inv)
	}
}

// TestPauseKinds: every CLI can be paused in a turn and continues.
func TestPauseKinds(t *testing.T) {
	for _, k := range kinds {
		t.Run(string(k.kind), func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			s := h.start(core.StartSession{Agent: k.kind, Prompt: "sleep"})
			h.waitState(s.ID, core.SessionRunning)
			time.Sleep(500 * time.Millisecond)
			if e := h.pause(s.ID); !strings.Contains(string(e.Data), `"status":"ack`) {
				t.Errorf("no status: %s", e.Data)
			}
			if err := h.m.Resume(ctx, s.ID); err != nil {
				t.Fatal(err)
			}
			h.waitEvent(s.ID, 0, core.EventUser, "The user has resumed this session")
			h.waitState(s.ID, core.SessionIdle)
		})
	}
}

// TestPauseAtRest: an idle session needs no status turn, and comes back idle.
func TestPauseAtRest(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:hi"})
	h.waitState(s.ID, core.SessionIdle)
	h.pause(s.ID)
	if n := h.count(s.ID, core.EventUser, ""); n != 1 {
		t.Errorf("%d turns", n)
	}
	if err := h.m.Resume(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	h.waitState(s.ID, core.SessionIdle)
	if n := h.count(s.ID, core.EventUser, ""); n != 1 {
		t.Errorf("resuming an idle session started a turn:\n%s", h.dump(s.ID))
	}
}

// TestPauseBackground: background work that outlives its turn is stopped by
// the pause and named when the session resumes.
func TestPauseBackground(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "bg:60000"})
	h.waitEvent(s.ID, 0, core.EventState, "background work is still in flight")
	h.pause(s.ID)
	if p := h.agentProcesses(); len(p) != 0 {
		t.Errorf("processes left: %v", p)
	}
	if err := h.m.Resume(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(s.ID, 0, core.EventUser, "start again those you still need:\\n- fake background command")
	h.waitState(s.ID, core.SessionIdle)
}

// TestPauseSurvivesRestart: a paused session stays paused over a restart, as
// does one whose agent was still writing its status.
func TestPauseSurvivesRestart(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	h.pause(s.ID)
	h.send(s.ID, "say:later")

	// The second one is cut off in its status turn: the sub-agent's task
	// makes the fake hang there.
	s2 := h.start(core.StartSession{AccountID: "claude-b", Prompt: "bg:60000"})
	h.waitEvent(s2.ID, 0, core.EventState, "background work is still in flight")
	r := h.m.lookup(s2.ID)
	r.mu.Lock()
	r.meta.Pause = &pauseRecord{Since: time.Now(), Working: true}
	r.mu.Unlock()
	r.saveMeta()
	if err := h.m.Resume(ctx, s2.ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("resume while the status is being written: %v", err)
	}

	h.shutdown(h.m)
	h.open()
	time.Sleep(300 * time.Millisecond)
	for _, id := range []string{s.ID, s2.ID} {
		if got, _ := h.m.Get(ctx, id); got.State != core.SessionPaused {
			t.Fatalf("after the restart: %s\n%s", got.State, h.dump(id))
		}
	}
	if h.count(s.ID, core.EventUser, "say:later") != 0 {
		t.Fatal("a restart delivered the queue of a paused session")
	}
	for _, id := range []string{s.ID, s2.ID} {
		if err := h.m.Resume(ctx, id); err != nil {
			t.Fatal(err)
		}
		h.waitEvent(id, 0, core.EventUser, "The user has resumed this session")
	}
	h.waitEvent(s.ID, 0, core.EventAssistant, `"later"`)
	h.waitEvent(s2.ID, 0, core.EventUser, "Your own status is missing or incomplete (galactusd was restarted)")
	h.waitState(s.ID, core.SessionIdle)
	h.waitState(s2.ID, core.SessionIdle)
}

// TestPauseLimited: a limited session can be paused, does not continue by
// itself when the limit lifts, and waits for it again when resumed before.
func TestPauseLimited(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "limit:2"})
	until := h.waitState(s.ID, core.SessionLimited).LimitedUntil
	h.pause(s.ID)
	if err := h.m.Resume(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionLimited || !got.LimitedUntil.Equal(until) {
		t.Fatalf("resumed before the limit lifted: %+v", got)
	}
	h.pause(s.ID)
	time.Sleep(time.Until(until) + time.Second)
	if h.count(s.ID, core.EventUser, "cut off") != 0 {
		t.Fatal("a paused session continued by itself when the limit lifted")
	}
	if err := h.m.Resume(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(s.ID, 0, core.EventUser, "Your last turn was cut off")
	h.waitState(s.ID, core.SessionIdle)
}

// TestPauseCloseAndHandoff: a paused session can be closed, and handing it
// off passes its status on.
func TestPauseCloseAndHandoff(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	h.pause(s.ID)
	ns, err := h.m.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: "claude-b"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitEvent(ns.ID, 0, core.EventUser, "the status its agent wrote down for the pause")
	h.waitState(s.ID, core.SessionClosed)
	h.waitState(ns.ID, core.SessionIdle)
	h.pause(ns.ID)
	if err := h.m.Close(ctx, ns.ID); err != nil {
		t.Fatal(err)
	}
	h.waitState(ns.ID, core.SessionClosed)
}
