package session

import (
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// A disk that fills during a turn: the turn is stopped, what comes meanwhile
// waits, and everything goes on by itself.
func TestDiskFillsDuringTurn(t *testing.T) {
	every := releaseEvery
	releaseEvery = 10 * time.Millisecond
	defer func() { releaseEvery = every }()
	h := newHarness(t, config.Sandbox{Disabled: true})
	a, b := h.start(core.StartSession{Prompt: "sleep"}), h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(a.ID, 0, core.EventAssistant, "working")
	h.waitEvent(b.ID, 0, core.EventAssistant, "working")
	p := core.DiskPressure{DiskSpace: core.DiskSpace{FreeBytes: 2 << 30}, Hold: core.DiskHoldFiles}
	h.m.HoldDisk(p)
	for _, id := range []string{a.ID, b.ID} {
		h.waitEvent(id, 0, core.EventState, "held: the server's disk has only 2.0 GB left")
		h.waitRoom(id, true)
	}
	h.send(a.ID, "say:later")
	if err := h.m.SendNow(ctx, b.ID, "say:insist"); err != nil {
		t.Fatal(err)
	}
	h.m.HoldDisk(p)
	time.Sleep(50 * time.Millisecond)
	if h.count(a.ID, core.EventUser, "later") != 0 || h.count(b.ID, core.EventUser, "insist") != 0 {
		t.Error("a held session worked on")
	}
	// A held session stands still, so its files can go to another disk.
	extra := h.addDisk()
	if err := h.m.WhileResting(ctx, []string{b.ID}, 5*time.Second, func() error {
		m, err := h.m.disks.Begin(ctx, h.base(b.ID), extra, 0)
		if err != nil {
			return err
		}
		defer m.End(ctx)
		return m.Swap(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	if !h.isLink(h.base(b.ID)) {
		t.Error("it was not moved")
	}
	h.waitRoom(b.ID, true)
	p.Hold = core.DiskHoldNone
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				h.m.HoldDisk(p)
			}
		}
	}()
	for _, id := range []string{a.ID, b.ID} {
		h.waitEvent(id, 0, core.EventUser, "Galactus stopped you because")
	}
	// It picked up the "sleep" it was cut off in.
	if err := h.m.Interrupt(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(a.ID, 0, core.EventAssistant, `"later"`)
	h.waitRoom(a.ID, false)
}
