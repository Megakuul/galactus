package nodes

import (
	"context"
	"errors"
	"testing"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func TestRename(t *testing.T) {
	r := newRig(t, nil)
	ctx := context.Background()
	n := r.enrol("WIN-OIOSS9S2S9U")
	other := r.enrol("tower")
	n.connect(testCaps())

	for _, bad := range []string{"", "two words", "-x", "büro", "a/b"} {
		if err := r.svc.Rename(ctx, n.id, bad); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("name %q: %v", bad, err)
		}
	}
	// Another node's name in any case, and its ID, are taken.
	for _, taken := range []string{"tower", "TOWER", other.id} {
		if err := r.svc.Rename(ctx, n.id, taken); !errors.Is(err, core.ErrConflict) {
			t.Errorf("name %q: %v", taken, err)
		}
	}
	if err := r.svc.Rename(ctx, "nope", "x"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown node: %v", err)
	}

	if err := r.svc.Rename(ctx, n.id, "laptop"); err != nil {
		t.Fatal(err)
	}
	if got, err := r.svc.Get(ctx, "laptop"); err != nil || got.ID != n.id || !got.Online {
		t.Fatalf("by the new name: %+v, %v", got, err)
	}
	if _, err := r.svc.Get(ctx, "WIN-OIOSS9S2S9U"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("by the old name: %v", err)
	}
	if st, _ := r.store.GetNode(ctx, n.id); st.Name != "laptop" {
		t.Fatalf("stored name %q", st.Name)
	}
	if pub := r.bus.nodes(n.id); pub[len(pub)-1].Name != "laptop" {
		t.Fatal("the new name was not published")
	}
	// Only the case changes; and the old name is free again.
	if err := r.svc.Rename(ctx, n.id, "Laptop"); err != nil {
		t.Fatal(err)
	}
	r.enrol("WIN-OIOSS9S2S9U")

	// The helper does not know its name here: it reconnects as before.
	r.svc.Close()
	r2 := newRigOn(t, r.store, nil)
	n.r = r2
	n.connect(testCaps())
	if got, _ := r2.svc.Get(ctx, n.id); got.Name != "Laptop" || !got.Online {
		t.Fatalf("after a restart: %+v", got)
	}
}

// A waiting job that asked for a node by name still means that machine.
func TestRenameKeepsPinnedJobs(t *testing.T) {
	r := newRig(t, nil)
	ctx := context.Background()
	a := r.enrol("atlas")
	a.connect(testCaps())
	b := r.enrol("forge")
	b.connect(testCaps())
	if err := r.svc.SetLimits(ctx, a.id, proto.Limits{Paused: true}); err != nil {
		t.Fatal(err)
	}
	req := basicReq()
	req.Needs.Node = "Atlas"
	res := r.runAsync(ctx, req)
	eventually(t, func() bool {
		jobs, _ := r.svc.Jobs(ctx, req.SessionID)
		return len(jobs) == 1
	})
	// The other machine even takes the name the job asked for.
	if err := r.svc.Rename(ctx, a.id, "olympus"); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Rename(ctx, b.id, "atlas"); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.SetLimits(ctx, a.id, proto.Limits{}); err != nil {
		t.Fatal(err)
	}
	a.expect(proto.MsgLimits) // paused
	a.expect(proto.MsgLimits)
	a.expectStart()
	if got := <-res; got.err != nil {
		t.Fatal(got.err)
	}
}
