package session

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func TestDiskFull(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	idle := h.start(core.StartSession{Prompt: "say:done"})
	h.waitEvent(idle.ID, 0, core.EventAssistant, "done")
	h.waitState(idle.ID, core.SessionIdle)
	busy := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(busy.ID, 0, core.EventUser, "sleep")

	full := true
	h.m.deps.DiskFull = func(context.Context) error {
		if full {
			return core.ErrNoSpace
		}
		return nil
	}
	if _, err := h.m.Start(ctx, core.StartSession{ProjectID: "p1", Prompt: "say:no"}); !errors.Is(err, core.ErrNoSpace) {
		t.Errorf("a session started: %v", err)
	}
	if _, err := h.m.StartDelegate(ctx, busy.ID, core.StartSession{Title: "x", Prompt: "say:no"}); !errors.Is(err, core.ErrNoSpace) {
		t.Errorf("a delegate started: %v", err)
	}
	if _, err := h.m.Handoff(ctx, busy.ID, core.HandoffTarget{AccountID: "claude-b"}); !errors.Is(err, core.ErrNoSpace) {
		t.Errorf("a handoff started: %v", err)
	}
	if s, _ := h.m.Get(ctx, busy.ID); s.State != core.SessionRunning {
		t.Errorf("the refused handoff disturbed the session: %s", s.State)
	}

	h.m.TellDiskFull(core.DiskSpace{FreeBytes: 1 << 30})
	h.waitEvent(busy.ID, 0, core.EventState, "nearly full (1.0 GB free)")
	if err := h.m.Interrupt(ctx, busy.ID); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(busy.ID, 0, core.EventUser, "Note from Galactus: the disk")
	for _, e := range h.events(idle.ID) {
		if strings.Contains(string(e.Data), "nearly full") {
			t.Error("a session at rest was woken")
		}
	}

	full = false
	h.start(core.StartSession{Prompt: "say:yes"})
}

// A further disk concerns the sessions with files on it and no others.
func TestFurtherDiskFull(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	other := h.start(core.StartSession{ProjectID: "p2", Prompt: "sleep"})
	h.waitEvent(other.ID, 0, core.EventUser, "sleep")
	disk := h.addDisk()
	on := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(on.ID, 0, core.EventUser, "sleep")
	if h.m.disks.On(h.base(on.ID)) != disk {
		t.Fatal("the session is not on the further disk")
	}
	h.m.TellDiskFull(core.DiskSpace{Dir: disk, Name: "/dev/sdb", FreeBytes: 1 << 30})
	h.waitEvent(on.ID, 0, core.EventState, "(/dev/sdb) is nearly full (1.0 GB free)")
	if err := h.m.Interrupt(ctx, on.ID); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(on.ID, 0, core.EventUser, "the disk with your files on the server (/dev/sdb)")
	for _, e := range h.events(other.ID) {
		if strings.Contains(string(e.Data), "nearly full") {
			t.Error("a session on another disk was told")
		}
	}
}
