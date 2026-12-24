package nodes

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func (m *memStore) ListSessions(context.Context, string) ([]core.Session, error) { return nil, nil }

// A deleted project's running job ends, its output goes, and the node is told
// to delete the workspace until it has, over reconnects and restarts.
func TestDropProject(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()
	r := newRigOn(t, store, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	spec := n.expectStart()
	n.send(proto.MsgJobState, spec.JobID, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	n.out(spec.JobID, 1, "secret")
	dropped := make(chan error, 1)
	go func() { dropped <- r.svc.DropProject(ctx, "p1") }()
	n.expect(proto.MsgJobCancel)
	n.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, h)
	if err := <-dropped; err != nil {
		t.Fatal(err)
	}
	if logs, _ := filepath.Glob(filepath.Join(r.svc.cfg.JobLogsDir(), spec.JobID+"*")); len(logs) > 0 {
		t.Errorf("output left: %v", logs)
	}
	asked := func(e proto.Envelope) {
		t.Helper()
		var w proto.Workspaces
		if err := jsonUnmarshal(e.Payload, &w); err != nil || !slices.Contains(w.IDs, spec.WorkspaceID) {
			t.Fatalf("asked to remove %+v (%v)", w, err)
		}
	}
	asked(n.expect(proto.MsgWorkspacesRemove))
	// It could not: it is told again when it is back.
	n.send(proto.MsgWorkspacesRemoved, "", proto.Workspaces{Error: "in use"})
	n.drop()
	eventually(t, func() bool { return slices.Equal(r.svc.OfflineRemovals(), []string{"laptop"}) })
	r.svc.Close()
	r2 := newRigOn(t, store, nil)
	if !slices.Equal(r2.svc.OfflineRemovals(), []string{"laptop"}) {
		t.Fatal("forgotten over a restart")
	}
	n.r = r2
	n = n.reconnect()
	asked(n.expect(proto.MsgWorkspacesRemove))
	n.send(proto.MsgWorkspacesRemoved, "", proto.Workspaces{IDs: []string{spec.WorkspaceID}})
	eventually(t, func() bool {
		_, err := store.KVGet(ctx, nsRemovals, n.id)
		return errors.Is(err, core.ErrNotFound)
	})
	if _, err := os.Stat(r2.svc.cfg.JobLogsDir()); err != nil {
		t.Error(err)
	}
}
