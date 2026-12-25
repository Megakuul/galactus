package deploy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func (w *clusterWorld) hang(step string) {
	w.rem.set(func(f *fakeRemote) { f.hang, f.hangs = step, 0 })
}

// cut restarts galactusd once the step is under way.
func (w *clusterWorld) cut(t *testing.T, step string) {
	t.Helper()
	w.cutThen(t, step, "")
}

// cutThen has the next step hang from the start on.
func (w *clusterWorld) cutThen(t *testing.T, step, next string) {
	t.Helper()
	eventually(t, step+" is under way", func() bool {
		w.rem.mu.Lock()
		defer w.rem.mu.Unlock()
		return w.rem.hangs > 0
	})
	w.svc.Close()
	w.hang(next)
	w.start()
}

// idle waits until nothing is under way for proj1.
func (w *clusterWorld) idle(t *testing.T) {
	t.Helper()
	eventually(t, "it ends", func() bool {
		w.svc.mu.Lock()
		defer w.svc.mu.Unlock()
		return len(w.svc.busy) == 0 && len(w.svc.works) == 0
	})
}

func (w *clusterWorld) reasons() (out []string) {
	w.rem.mu.Lock()
	defer w.rem.mu.Unlock()
	for _, b := range w.rem.backups {
		out = append(out, b.Reason)
	}
	return out
}

// Whatever a deployment was at, it ends live after a restart, and its backup
// is made once.
func TestDeploymentGoesOnAfterRestart(t *testing.T) {
	for _, step := range []string{"backup", "health"} {
		t.Run(step, func(t *testing.T) {
			w := newClusterWorld(t, 0, "a")
			w.up("proj1")
			before := len(w.reasons())
			commit := w.commit(map[string]string{"x": "2"}, "second")
			w.hang(step)
			d := w.begin(core.DeployRequest{})
			w.cut(t, step)
			if d = w.wait(d.ID); d.State != core.DeployLive || d.Commit != commit {
				t.Fatalf("%+v\n%s", d, w.log(d.ID))
			}
			if v, _ := w.at("web"); v.Commit != commit {
				t.Errorf("runs %s", v.Commit)
			}
			if n := len(w.reasons()) - before; n != 1 {
				t.Errorf("%d backups for one deployment", n)
			}
			if ds, _ := w.svc.List(context.Background(), "proj1", "", 0); len(ds) != 2 {
				t.Errorf("%d deployments", len(ds))
			}
		})
	}
}

// Only the last word was missing: nothing is built or started again.
func TestDeploymentWasOutBeforeRestart(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	d := w.up("proj1")
	w.svc.Close()
	var rec record
	if err := kvGetJSON(context.Background(), w.kv, nsDeployments, d.ID, &rec); err != nil {
		t.Fatal(err)
	}
	rec.State, rec.EndedAt = core.DeployActivating, time.Time{}
	if err := kvPutJSON(context.Background(), w.kv, nsDeployments, d.ID, rec); err != nil {
		t.Fatal(err)
	}
	builds := 0
	w.set(func(c *fakeCluster) { builds = len(c.builds) })
	w.start()
	if d = w.wait(d.ID); d.State != core.DeployLive {
		t.Errorf("%+v", d)
	}
	w.set(func(c *fakeCluster) {
		if len(c.builds) != builds {
			t.Error("built again")
		}
	})
}

func TestDeploymentGivesUpAfterManyRestarts(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.up("proj1")
	w.commit(map[string]string{"x": "2"}, "second")
	w.hang("health")
	d := w.begin(core.DeployRequest{})
	for range maxRestarts {
		w.cutThen(t, "health", "health")
	}
	w.cut(t, "health")
	if d = w.wait(d.ID); d.State != core.DeployFailed {
		t.Errorf("%+v", d)
	}
}

// The same request sent again, as a browser does that got no answer.
func TestDeployRequestTwice(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	ctx := core.WithRequestKey(context.Background(), "k1")
	req := core.DeployRequest{ProjectID: "proj1", Cluster: "main"}
	d, err := w.svc.Deploy(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	w.svc.Close()
	w.start()
	again, err := w.svc.Deploy(ctx, req)
	if err != nil || again.ID != d.ID {
		t.Fatalf("%+v %v", again, err)
	}
	w.wait(d.ID)
	if again, err = w.svc.Deploy(ctx, req); err != nil || again.ID != d.ID {
		t.Fatalf("after its end: %+v %v", again, err)
	}
}

func TestDeploymentWaitsForServer(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.up("proj1")
	w.svc.Close()
	w.tm.again = []time.Duration{time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond, 5 * time.Second}
	w.start()
	commit := w.commit(map[string]string{"x": "2"}, "second")
	w.set(func(c *fakeCluster) { c.down["a"] = true })
	time.AfterFunc(60*time.Millisecond, func() { w.set(func(c *fakeCluster) { c.down["a"] = false }) })
	if d := w.deploy(core.DeployRequest{}); d.State != core.DeployLive || d.Commit != commit {
		t.Errorf("%+v\n%s", d, w.log(d.ID))
	}
}

func TestMoveGoesOnAfterRestart(t *testing.T) {
	w := newClusterWorld(t, 10*time.Millisecond, "a", "b")
	w.up("proj1")
	db, on := w.at("db")
	w.set(func(c *fakeCluster) { c.data[on+"/"+db.ID] = "precious" })
	w.hang("copy")
	if err := w.svc.MoveService(context.Background(), db.ID, core.MoveRequest{MachineID: w.machine(other(on)).ID}); err != nil {
		t.Fatal(err)
	}
	w.cut(t, "copy")
	w.idle(t)
	if _, now := w.at("db"); now != other(on) {
		t.Errorf("it is on %s", now)
	}
	w.set(func(c *fakeCluster) {
		if got := c.data[other(on)+"/"+db.ID]; got != "precious" {
			t.Errorf("data: %q", got)
		}
	})
}

// A connection that breaks while the data is copied: what still runs there is
// stopped before it is copied again, and nothing is saved a second time.
func TestRestoreGoesOnAfterOutage(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.up("proj1")
	w.svc.Close()
	w.tm.again = []time.Duration{time.Millisecond, time.Millisecond}
	w.start()
	ctx := core.WithRequestKey(context.Background(), "r1")
	db, _ := w.at("db")
	snap, err := w.svc.Backup(ctx, "proj1", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	w.rem.set(func(f *fakeRemote) { f.restoreErr, f.restoreSaid = fmt.Errorf("restore: %w", errConn), "restoring x" })
	if err := w.svc.RestoreService(ctx, db.ID, snap.ID); err != nil {
		t.Fatal(err)
	}
	if r := w.restored("db"); !strings.Contains(r.Error, "connection to the server was lost") || len(w.rem.restored) != 3 || w.rem.called("stop") != 2 {
		t.Errorf("%+v, %v", r, w.rem.restored)
	}
	if got := w.reasons(); len(got) != 2 {
		t.Errorf("backups: %v", got)
	}
	// The request sent again starts no second one.
	if err := w.svc.RestoreService(ctx, db.ID, snap.ID); err != nil || len(w.rem.restored) != 3 {
		t.Errorf("%v, %v", err, w.rem.restored)
	}
}

func TestBackupGoesOnAfterRestart(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.up("proj1")
	ctx := core.WithRequestKey(context.Background(), "b1")
	w.hang("backup")
	first := make(chan error, 1)
	svc := w.svc
	go func() { _, err := svc.Backup(ctx, "proj1", "main", ""); first <- err }()
	w.cut(t, "backup")
	if err := <-first; !errors.Is(err, core.ErrRestarting) {
		t.Errorf("the request that was cut off: %v", err)
	}
	w.idle(t)
	snap, err := w.svc.Backup(ctx, "proj1", "main", "")
	if err != nil || snap.ID == "" || len(w.reasons()) != 1 {
		t.Errorf("%+v %v %v", snap, err, w.reasons())
	}
}

func TestBackupAllGoesOnAfterRestart(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.up("proj1")
	w.commit(dataDecl(`"other":{"persistent":true}`), "others")
	w.up("proj2")
	w.hang("backup")
	if err := w.svc.BackupAll(); err != nil {
		t.Fatal(err)
	}
	w.cut(t, "backup")
	eventually(t, "all are done", func() bool { return !w.svc.BackingUpAll() })
	if got := w.reasons(); len(got) != 2 {
		t.Errorf("%v", got)
	}
}

// How long a server has been silent is not forgotten, but only what was seen
// of it counts.
func TestSilenceSurvivesRestart(t *testing.T) {
	w := newClusterWorld(t, 10*time.Millisecond, "a", "b")
	w.up("proj1")
	id := w.machine("a").ID
	w.lose(t, "a")
	w.silent(id, time.Hour)
	eventually(t, "it is kept", func() bool {
		var d time.Duration
		return kvGetJSON(context.Background(), w.kv, nsSilent, id, &d) == nil && d >= time.Hour
	})
	w.svc.Close()
	w.start()
	eventually(t, "it is looked at", func() bool { _, _, down := w.svc.machineDown(id); return down })
	if _, since, _ := w.svc.machineDown(id); time.Since(since) < time.Hour {
		t.Errorf("silent since %s", since)
	}
	w.set(func(c *fakeCluster) { c.down["a"] = false })
	eventually(t, "it is forgotten", func() bool {
		var d time.Duration
		return errors.Is(kvGetJSON(context.Background(), w.kv, nsSilent, id, &d), core.ErrNotFound)
	})
}
