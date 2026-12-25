package deploy

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// The page did not hear the answer and asks again, a galactusd later: each
// thing is there once, and nobody hears of a conflict with themselves.
func TestAskedAgainAfterRestart(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	ctx := core.WithRequestKey(core.WithActor(context.Background(), "u1"), "k")
	do := func(what string, ask func() (string, error)) {
		t.Helper()
		first, err := ask()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		w.svc.Close()
		w.start()
		if again, err := ask(); err != nil || again != first {
			t.Errorf("%s again: %q, not %q: %v", what, again, first, err)
		}
	}
	do("key", func() (string, error) { k, err := w.svc.GenerateKey(ctx, "mine"); return k.ID, err })
	do("cluster", func() (string, error) { c, err := w.svc.CreateCluster(ctx, "second"); return c.ID, err })
	do("machine", func() (string, error) {
		m, err := w.svc.JoinCluster(ctx, core.ClusterJoin{ClusterID: w.id, Name: "b", MachineLogin: core.MachineLogin{Host: "b", KeyID: w.key.ID}})
		return m.ID, err
	})
	other := core.WithRequestKey(ctx, "k2")
	if _, err := w.svc.CreateCluster(other, "second"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("another request for the same name: %v", err)
	}
	if ms := w.view().Machines; len(ms) != 2 {
		t.Errorf("%d machines", len(ms))
	}
}

func TestInstallAskedAgain(t *testing.T) {
	w, prog, key := machineWorld(t)
	first := beginInstall(t, w, prog, key, core.MachineFleet)
	ctx := core.WithRequestKey(context.Background(), "k")
	req := core.MachineInstallRequest{MachineLogin: core.MachineLogin{Host: "192.0.2.77", KeyID: key.ID}, Name: "Two", Disk: "/dev/sda", HostKey: testFingerprint, EnrolToken: "t"}
	m, err := w.svc.InstallMachine(ctx, req)
	if err != nil || m.ID == first.ID {
		t.Fatal(m, err)
	}
	w.svc.Close()
	w.start()
	if again, err := w.svc.InstallMachine(ctx, req); err != nil || again.ID != m.ID {
		t.Errorf("again: %+v %v", again, err)
	}
	if all, _ := w.svc.MachineInstalls(ctx); len(all) != 2 {
		t.Errorf("%d installations", len(all))
	}
}

// "Set up updates" goes over SSH and may take a while. Galactus restarts before
// it has begun, or after.
func TestSetUpUpdatesAskedAgain(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.says("a", machineReport{update: core.SystemUpdateSetupFailed, updateDetail: "no space", updateRetry: time.Now().Add(time.Hour)})
	id := w.machine("a").ID
	ctx := core.WithRequestKey(context.Background(), "k")
	w.svc.Close()
	w.start()
	if err := w.svc.SetUpUpdates(ctx, id); !errors.Is(err, core.ErrRestarting) || errors.Is(err, core.ErrConflict) {
		t.Errorf("before the first look: %v", err) // the page waits
	}
	w.svc.look()
	if err := w.svc.SetUpUpdates(ctx, id); err != nil {
		t.Fatal(err)
	}
	w.svc.Close()
	w.start()
	for range 2 {
		if err := w.svc.SetUpUpdates(ctx, id); err != nil {
			t.Errorf("again: %v", err)
		}
		w.svc.look()
	}
	if got := w.setups(); len(got) != 1 {
		t.Errorf("started %q", got)
	}
	if err := w.svc.SetUpUpdates(core.WithRequestKey(ctx, "k2"), id); !errors.Is(err, core.ErrConflict) {
		t.Errorf("another click meanwhile: %v", err)
	}
}
