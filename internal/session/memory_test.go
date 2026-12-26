package session

import (
	"errors"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func TestWriteMemory(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.projects.mu.Lock()
	h.projects.memory = core.Memory{Decisions: "ours", Status: " \n"}
	h.projects.mu.Unlock()
	s, started, err := h.m.WriteMemory(ctx, "p1")
	if err != nil || !started {
		t.Fatalf("started %v, %v", started, err)
	}
	e := h.waitEvent(s.ID, 0, core.EventUser, memoryOpening)
	missing, _, _ := strings.Cut(string(e.Data), "They let anybody")
	for path, want := range map[string]bool{"docs/IDEA.md": true, "docs/REQUIREMENTS.md": true, "docs/STATUS.md": true, "docs/DECISIONS.md": false} {
		if strings.Contains(missing, "- "+path) != want {
			t.Errorf("%s named: %v; %s", path, !want, missing)
		}
	}
	h.waitState(s.ID, core.SessionIdle)
	if !h.m.MemoryOnly(ctx, s.ID) {
		t.Error("it may deliver anything")
	}
	ns, err := h.m.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: "claude-b"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(ns.ID, core.SessionIdle)
	if !h.m.MemoryOnly(ctx, ns.ID) {
		t.Error("its successor may deliver anything")
	}
	// One at a time; what the user writes to it is another task.
	h.send(ns.ID, "say:hello limit:20")
	h.waitState(ns.ID, core.SessionLimited)
	if h.m.MemoryOnly(ctx, ns.ID) {
		t.Error("it cannot deliver what the user asked for")
	}

	h.projects.mu.Lock()
	h.projects.memory = core.Memory{Idea: "a", Requirements: "b", Status: "c", Decisions: "d"}
	h.projects.mu.Unlock()
	if _, _, err := h.m.WriteMemory(ctx, "p1"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("nothing is missing: %v", err)
	}
}
