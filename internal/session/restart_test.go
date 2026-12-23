package session

import (
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func (h *harness) wantCutOff(id string, want bool) {
	h.t.Helper()
	if got, err := h.m.CutOff(ctx, id); err != nil || got != want {
		h.t.Fatalf("CutOff = %v, %v; want %v\n%s", got, err, want, h.dump(id))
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
				h.wantCutOff(s.ID, false)
				h.send(s.ID, "sleep")
				h.waitState(s.ID, core.SessionRunning)
				h.waitEvent(s.ID, 0, core.EventUser, "sleep")
				time.Sleep(300 * time.Millisecond)
				h.wantCutOff(s.ID, false) // it is working

				crashed, _ := h.store.GetSession(ctx, s.ID)
				meta, _ := h.store.KVGet(ctx, kvNamespace, "meta/"+s.ID)
				h.shutdown(h.m)
				if crash {
					h.store.PutSession(ctx, crashed)
					h.store.KVPut(ctx, kvNamespace, "meta/"+s.ID, meta)
				}
				h.open()
				h.wantCutOff(s.ID, true)
				mark := h.lastSeq(s.ID)
				if err := h.m.Continue(ctx, s.ID); err != nil {
					t.Fatal(err)
				}
				h.waitEvent(s.ID, mark, core.EventUser, "Galactus was restarted while you were working")
				h.wantCutOff(s.ID, false)
				if err := h.m.Continue(ctx, s.ID); err != nil {
					t.Fatal(err)
				}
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
	h.wantCutOff(stopped.ID, false)
	h.wantCutOff(done.ID, false)
}

// A turn that is cut off again and again is left alone in the end, and its
// message does not grow with every restart.
func TestContinueGivesUp(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	for range maxContinued {
		h.shutdown(h.m)
		h.open()
		h.wantCutOff(s.ID, true)
		mark := h.lastSeq(s.ID)
		if err := h.m.Continue(ctx, s.ID); err != nil {
			t.Fatal(err)
		}
		e := h.waitEvent(s.ID, mark, core.EventUser, "Galactus was restarted")
		if strings.Count(string(e.Data), "Galactus was restarted") != 1 {
			t.Fatalf("nested: %s", e.Data)
		}
		h.waitState(s.ID, core.SessionRunning)
	}
	h.shutdown(h.m)
	h.open()
	h.wantCutOff(s.ID, false)
}

// A session created while galactusd shuts down gets its message afterwards.
func TestPromptKeptOverShutdown(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:one"})
	h.waitState(s.ID, core.SessionIdle)
	h.shutdown(h.m)
	if err := h.m.keepPrompt(ctx, s.ID, "say:kept"); err != nil {
		t.Fatal(err)
	}
	h.open()
	h.waitEvent(s.ID, 0, core.EventAssistant, `"kept"`)
}
