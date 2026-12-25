package session

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func (h *harness) wantLeftAlone(id string) {
	h.t.Helper()
	seq := h.lastSeq(id)
	if h.m.Continuing(id) {
		h.t.Fatal("the session is continued")
	}
	time.Sleep(300 * time.Millisecond)
	if h.lastSeq(id) != seq {
		h.t.Fatalf("something happened in the session:\n%s", h.dump(id))
	}
}

// crash ends galactusd without the record of an orderly shutdown.
func (h *harness) crash(id string) {
	h.t.Helper()
	s, err := h.store.GetSession(ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	meta, err := h.store.KVGet(ctx, kvNamespace, "meta/"+id)
	if err != nil {
		h.t.Fatal(err)
	}
	h.shutdown(h.m)
	if err := errors.Join(h.store.PutSession(ctx, s), h.store.KVPut(ctx, kvNamespace, "meta/"+id, meta)); err != nil {
		h.t.Fatal(err)
	}
}

func TestContinueAfterRestart(t *testing.T) {
	for _, k := range kinds {
		for _, crash := range []bool{false, true} {
			name := string(k.kind) + "/orderly"
			if crash {
				name = string(k.kind) + "/crash"
			}
			t.Run(name, func(t *testing.T) {
				h := newHarness(t, config.Sandbox{Disabled: true})
				s := h.start(core.StartSession{Agent: k.kind, Prompt: "say:one"})
				h.waitState(s.ID, core.SessionIdle)
				h.send(s.ID, "sleep")
				h.waitState(s.ID, core.SessionRunning)
				h.waitEvent(s.ID, 0, core.EventUser, "sleep")
				time.Sleep(300 * time.Millisecond)

				crashed, _ := h.store.GetSession(ctx, s.ID)
				if crash {
					h.crash(s.ID)
				} else {
					h.shutdown(h.m)
				}
				mark := h.lastSeq(s.ID)
				h.open()
				h.waitEvent(s.ID, mark, core.EventUser, "Galactus was restarted while you were working")
				if n := h.count(s.ID, core.EventUser, "Galactus was restarted"); n != 1 {
					t.Errorf("continued %d times", n)
				}
				if got := h.waitState(s.ID, core.SessionRunning); got.AgentRef != crashed.AgentRef {
					t.Errorf("conversation changed from %q to %q", crashed.AgentRef, got.AgentRef)
				}
			})
		}
	}
}

// What the user stopped, and what ended, stays ended over a restart.
func TestNothingToContinue(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	stopped := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(stopped.ID, 0, core.EventAssistant, "working")
	if err := h.m.Interrupt(ctx, stopped.ID); err != nil {
		t.Fatal(err)
	}
	h.waitState(stopped.ID, core.SessionIdle)
	done := h.start(core.StartSession{Prompt: "say:one"})
	h.waitState(done.ID, core.SessionIdle)
	h.shutdown(h.m)
	h.open()
	h.wantLeftAlone(stopped.ID)
	h.wantLeftAlone(done.ID)
}

// A turn that is cut off again and again is left alone in the end, and its
// message does not grow with every restart.
func TestContinueGivesUp(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	for range maxContinued {
		h.crash(s.ID)
		mark := h.lastSeq(s.ID)
		h.open()
		e := h.waitEvent(s.ID, mark, core.EventUser, "Galactus was restarted")
		if strings.Count(string(e.Data), "Galactus was restarted") != 1 {
			t.Fatalf("nested: %s", e.Data)
		}
		h.waitState(s.ID, core.SessionRunning)
		time.Sleep(100 * time.Millisecond)
	}
	h.crash(s.ID)
	h.open()
	h.wantLeftAlone(s.ID)
	// Nobody is asked: it goes on later, and the count is a new one.
	h.wantFollow(s.ID, core.FollowUpScheduled, "after the failure")
	h.finds("Requirements: done")
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventUser, "Galactus went down while you were working")
	h.waitState(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpDone, "")
	if meta, err := h.m.loadMeta(ctx, s.ID); err != nil || meta.Continued != 0 {
		t.Errorf("continued %d (%v)", meta.Continued, err)
	}
}

// Restarts of galactusd that are not the turn's doing never use it up, however
// many there are while it works, and neither do they a check.
func TestContinueAfterManyRestarts(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.rested("say:hello")
	h.finds("Requirements: open - sleep") // which the next check repeats, and hangs on
	h.follow(s.ID, core.SessionIdle)
	mark := h.lastSeq(s.ID)
	if err := h.m.followSweep(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(s.ID, mark, core.EventAssistant, "working")
	for range maxContinued + 2 {
		h.waitState(s.ID, core.SessionRunning)
		time.Sleep(100 * time.Millisecond)
		h.shutdown(h.m)
		mark := h.lastSeq(s.ID)
		h.open()
		h.waitEvent(s.ID, mark, core.EventUser, "Galactus was restarted")
	}
	h.waitState(s.ID, core.SessionRunning)
	meta, err := h.m.loadMeta(ctx, s.ID)
	if err != nil || meta.Follow == nil || meta.Follow.Rounds != 2 || meta.Follow.Retries != 0 {
		t.Errorf("rounds: %+v (%v)", meta.Follow, err)
	}
	if open, _ := h.inbox.Open(ctx, "p1"); len(open) != 0 {
		t.Errorf("asked the user: %+v", open)
	}
}

// A session created while galactusd shuts down gets its message afterwards.
func TestPromptKeptOverShutdown(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:one"})
	h.waitState(s.ID, core.SessionIdle)
	h.shutdown(h.m)
	if err := h.m.keepPrompt(ctx, s.ID, message{Text: "say:kept"}); err != nil {
		t.Fatal(err)
	}
	h.open()
	h.waitEvent(s.ID, 0, core.EventAssistant, `"kept"`)
}

// A session that a galactusd without the record of turns stopped.
func TestContinueWithoutRecord(t *testing.T) {
	for name, old := range map[string]bool{"recent": false, "old": true} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			s := h.start(core.StartSession{Prompt: "sleep"})
			h.waitEvent(s.ID, 0, core.EventAssistant, "working")
			h.shutdown(h.m)
			meta, _ := h.m.loadMeta(ctx, s.ID)
			meta.Turn = ""
			h.m.saveMeta(ctx, s.ID, meta)
			if old {
				h.store.mu.Lock()
				evs := h.store.events[s.ID]
				evs[len(evs)-1].Time = time.Now().Add(-2 * unrecordedMaxAge)
				h.store.mu.Unlock()
			}
			mark := h.lastSeq(s.ID)
			h.open()
			if old {
				h.wantLeftAlone(s.ID)
				return
			}
			e := h.waitEvent(s.ID, mark, core.EventUser, "Galactus was restarted")
			if !strings.Contains(string(e.Data), `was:\n\nsleep"`) {
				t.Errorf("the message is not named: %s", e.Data)
			}
		})
	}
}

func TestNotContinuedWithoutPermission(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	h.shutdown(h.m)
	a := h.accounts.accounts[s.AccountID]
	a.Disabled = true
	h.accounts.accounts[s.AccountID] = a
	h.open()
	h.wantLeftAlone(s.ID)
}
