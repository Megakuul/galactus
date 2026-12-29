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
	"github.com/megakuul/galactus/internal/storage"
)

func (p *fakeProjects) Disposable(context.Context, string, string) (temp, assets int64, err error) {
	return 0, 0, nil
}
func (p *fakeProjects) Dispose(context.Context, string, string, bool) (int64, error) { return 0, nil }
func (p *fakeProjects) TreeDirs(_ context.Context, _, checkout string) (string, string) {
	return p.dir(checkout), filepath.Join(p.root, "no-snapshot")
}

// A working session is packed and started again, also after a restart in
// between: its files are as they were, its queue is delivered.
func TestPackSession(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:done"})
	h.waitState(s.ID, core.SessionIdle)
	mine := filepath.Join(h.projects.dir(s.Checkout()), "work.txt")
	note := filepath.Join(h.base(s.ID), "home", "note")
	for _, p := range []string{mine, note} {
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte("half done"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	state := func(want core.PackState) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); h.m.rescue.state(s.ID) != want; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%q, not %q: %v", h.m.rescue.state(s.ID), want, h.m.rescue.errors)
			}
		}
	}
	if _, err := h.m.StorageDo(ctx, s.ID, core.StoragePack); err != nil {
		t.Fatal(err)
	}
	state(core.PackPacked)
	for _, p := range []string{mine, note, h.base(s.ID)} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", p, err)
		}
	}
	h.shutdown(h.m)
	h.open()
	if got, err := h.m.Get(ctx, s.ID); err != nil || !got.Packed || got.State != core.SessionPaused {
		t.Errorf("after a restart: %+v, %v", got, err)
	}
	if err := h.m.Send(ctx, s.ID, "say:more"); !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), "packed") {
		t.Errorf("a message: %v", err)
	}
	if err := h.m.Close(ctx, s.ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("closing: %v", err)
	}
	h.m.sweepPacks(ctx)
	if err := h.m.Resume(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	state(core.PackNone)
	for _, p := range []string{mine, note} {
		if b, err := os.ReadFile(p); err != nil || string(b) != "half done" {
			t.Errorf("%s: %q, %v", p, b, err)
		}
	}
	if left, _ := os.ReadDir(filepath.Join(h.cfg.DataDir, "packed")); len(left) > 0 {
		t.Errorf("the archive is left: %v", left)
	}
	h.waitState(s.ID, core.SessionIdle)
	h.send(s.ID, "say:more")
	h.waitEvent(s.ID, 0, core.EventAssistant, "more")

	if r, err := h.m.SessionRoom(ctx, s.ID); err != nil || r.PackBytes == 0 || r.ArchiveBytes >= r.PackBytes || r.Pack != core.PackNone {
		t.Errorf("%+v, %v", r, err)
	}

	// Its archive is all there is of its work: gone only with a yes, and at once.
	h.waitState(s.ID, core.SessionIdle)
	if _, err := h.m.StorageDo(ctx, s.ID, core.StoragePack); err != nil {
		t.Fatal(err)
	}
	state(core.PackPacked)
	if err := h.m.DeleteFiles(ctx, s.ID, false); !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), "packed") {
		t.Errorf("not refused: %v", err)
	}
	if storage.Check(h.m.packDir(s.ID)) != nil {
		t.Error("the archive is gone although it was refused")
	}
	if err := h.m.DeleteFiles(ctx, s.ID, true); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(filepath.Join(h.cfg.DataDir, "packed")); len(left) > 0 {
		t.Errorf("the archive is left: %v", left)
	}
	h.send(s.ID, "say:afresh")
	h.waitEvent(s.ID, 0, core.EventAssistant, "afresh")
}
