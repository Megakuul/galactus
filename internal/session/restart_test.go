package session

import (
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
				meta, _ := h.store.KVGet(ctx, kvNamespace, "meta/"+s.ID)
				h.shutdown(h.m)
				if crash {
					h.store.PutSession(ctx, crashed)
					h.store.KVPut(ctx, kvNamespace, "meta/"+s.ID, meta)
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
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	for range maxContinued {
		h.shutdown(h.m)
		mark := h.lastSeq(s.ID)
		h.open()
		e := h.waitEvent(s.ID, mark, core.EventUser, "Galactus was restarted")
		if strings.Count(string(e.Data), "Galactus was restarted") != 1 {
			t.Fatalf("nested: %s", e.Data)
		}
		h.waitState(s.ID, core.SessionRunning)
		time.Sleep(100 * time.Millisecond)
	}
	h.shutdown(h.m)
	h.open()
	h.wantLeftAlone(s.ID)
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
