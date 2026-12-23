package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func TestClusterList(t *testing.T) {
	ctx := context.Background()
	w := newClusterWorld(t, 0, "a")
	other := w.create("lab")
	for _, name := range []string{"main", other} {
		if _, err := w.svc.CreateCluster(ctx, name); !errors.Is(err, core.ErrConflict) {
			t.Errorf("a second cluster %q: %v", name, err)
		}
	}
	if _, err := w.svc.RenameCluster(ctx, other, "main"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("renamed to a taken name: %v", err)
	}
	if _, err := w.svc.RenameCluster(ctx, "nope", "x"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("renamed nothing: %v", err)
	}
	w.up("proj1")
	if c, err := w.svc.RenameCluster(ctx, w.id, "production"); err != nil || c.ID != w.id || c.Name != "production" {
		t.Fatalf("%+v %v", c, err)
	}
	// What runs there is found under the new name and the old ID.
	for _, name := range []string{"production", w.id} {
		if v := w.viewOf(name); len(v.Services) != 2 || len(v.Machines) != 1 {
			t.Errorf("%s: %+v", name, v)
		}
	}
	if err := w.svc.DeleteCluster(ctx, w.id); !errors.Is(err, core.ErrConflict) {
		t.Errorf("deleted with a machine in it: %v", err)
	}
	if err := w.svc.DeleteCluster(ctx, other); err != nil {
		t.Fatal(err)
	}
	if vs, _ := w.svc.Clusters(ctx); len(vs) != 1 || vs[0].Name != "production" {
		t.Errorf("left: %+v", vs)
	}
	w.bus.mu.Lock()
	defer w.bus.mu.Unlock()
	if last := w.bus.msgs[len(w.bus.msgs)-1]; last.Topic != core.TopicClusters || len(last.Payload.([]core.ClusterView)) != 1 {
		t.Errorf("last event: %+v", last)
	}
}

// The same project in two clusters: neither knows of the other.
func TestTwoClusters(t *testing.T) {
	ctx := context.Background()
	w := newClusterWorld(t, 0, "a", "b")
	lab := w.create("lab")
	w.join("lab", "x")
	if _, err := w.svc.JoinCluster(ctx, core.ClusterJoin{ClusterID: lab, Name: "other", MachineLogin: core.MachineLogin{Host: "a", KeyID: w.key.ID}}); !errors.Is(err, core.ErrConflict) {
		t.Errorf("a machine in two clusters: %v", err)
	}
	first := w.up("proj1")
	second := w.commit(map[string]string{"x": "2"}, "second")
	if d := w.deploy(core.DeployRequest{Cluster: "lab"}); d.State != core.DeployLive || d.ClusterID != lab {
		t.Fatalf("%+v\n%s", d, w.log(d.ID))
	}
	web, _ := w.at("web")
	labWeb, on := w.atIn("lab", "web")
	if web.Commit != first.Commit || labWeb.Commit != second || on != "x" || web.ID == labWeb.ID {
		t.Errorf("main %+v\nlab %+v on %s", web, labWeb, on)
	}
	w.set(func(c *fakeCluster) {
		// Networks of their own, so both begin with the same address.
		if a, x := w.machine("a").Address, w.viewOf("lab").Machines[0].Address; a != x {
			t.Errorf("addresses %s and %s", a, x)
		}
		if n := strings.Count(c.specs["x"].Peers, "AllowedIPs"); n != 0 {
			t.Errorf("x knows %d machines of the other cluster", n)
		}
		if n := strings.Count(c.specs["a"].Peers, "AllowedIPs"); n != 1 {
			t.Errorf("a knows %d machines", n)
		}
		if n := strings.Count(c.specs["x"].Proxy, "reverse_proxy"); n != 1 {
			t.Errorf("x passes requests to %d services", n)
		}
	})
	// The first version is what main would be built from again.
	if _, err := os.Stat(w.svc.sourcePath("proj1", first.Commit)); err != nil {
		t.Error("the source of what runs in main is gone")
	}
	if _, err := w.svc.Rollback(ctx, "proj1", "lab", ""); !errors.Is(err, core.ErrConflict) {
		t.Errorf("lab goes back to what only main had: %v", err)
	}
	if l, _ := w.svc.List(ctx, "", lab, 0); len(l) != 1 {
		t.Errorf("deployments of lab: %+v", l)
	}
	if _, err := w.svc.Backup(ctx, "proj1", "lab", ""); err != nil {
		t.Fatal(err)
	}
	if l, err := w.svc.Snapshots(ctx, "proj1", "main"); err != nil || len(l) != 0 {
		t.Errorf("main lists the backups of lab: %+v %v", l, err)
	}
	// To another cluster nothing moves.
	db, _ := w.at("db")
	if err := w.svc.MoveService(ctx, db.ID, core.MoveRequest{MachineID: w.viewOf("lab").Machines[0].ID}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("moved to another cluster: %v", err)
	}
}

// A deployment that takes long in one cluster holds up no other, not even of
// the same project, and its source is not cleaned up under it.
func TestClustersWorkSideBySide(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.create("lab")
	w.join("lab", "x")
	block := make(chan struct{})
	w.set(func(c *fakeCluster) { c.block = block })
	slow := w.begin(core.DeployRequest{})
	eventually(t, "building", func() bool { return w.record(slow.ID).State == core.DeployBuilding })
	w.set(func(c *fakeCluster) { c.block = nil })
	for _, x := range []string{"2", "3", "4"} {
		w.commit(map[string]string{"x": x}, x)
		if d := w.deploy(core.DeployRequest{Cluster: "lab"}); d.State != core.DeployLive {
			t.Fatalf("%+v\n%s", d, w.log(d.ID))
		}
	}
	unlock, err := w.svc.lockCluster(context.Background(), w.id)
	if err != nil {
		t.Fatal(err)
	}
	if d := w.deploy(core.DeployRequest{Cluster: "lab"}); d.State != core.DeployLive {
		t.Errorf("while main is locked: %+v", d)
	}
	unlock()
	close(block)
	if d := w.wait(slow.ID); d.State != core.DeployLive {
		t.Errorf("%+v\n%s", d, w.log(d.ID))
	}
}

// One cluster is silent as a whole: nothing moves there. In the other one a
// machine is gone, and that is dealt with.
func TestClusterFailoverSeparate(t *testing.T) {
	w := newClusterWorld(t, 10*time.Millisecond, "a", "b")
	w.create("lab")
	w.join("lab", "x")
	w.join("lab", "y")
	w.up("proj1")
	if d := w.deploy(core.DeployRequest{Cluster: "lab"}); d.State != core.DeployLive {
		t.Fatal(w.log(d.ID))
	}
	_, webOn := w.at("web")
	_, labOn := w.atIn("lab", "web")
	left := map[string]string{"x": "y", "y": "x"}[labOn]
	w.set(func(c *fakeCluster) { c.down["a"], c.down["b"], c.down[labOn] = true, true, true })
	eventually(t, "web moves in lab", func() bool { _, on := w.atIn("lab", "web"); return on == left })
	time.Sleep(50 * time.Millisecond)
	if _, on := w.at("web"); on != webOn {
		t.Errorf("web moved to %s although no machine of main answers", on)
	}
}

// oldRecords makes the store what it was when there was one cluster, without
// a name, beside single servers.
func (w *clusterWorld) oldRecords() {
	w.t.Helper()
	w.kv.mu.Lock()
	defer w.kv.mu.Unlock()
	delete(w.kv.m, nsClusters)
	for _, ns := range []string{nsClusterMachines, nsClusterServices, nsDeployments, nsAudit} {
		for key, raw := range w.kv.m[ns] {
			var rec map[string]any
			if err := json.Unmarshal(raw, &rec); err != nil {
				w.t.Fatal(err)
			}
			delete(rec, "cluster_id")
			if ns == nsDeployments || ns == nsAudit {
				rec["target_id"] = firstClusterID
			}
			w.kv.m[ns][key], _ = json.Marshal(rec)
		}
	}
	// The snapshots of that cluster have its ID.
	for i := range w.rem.snaps {
		for j, tag := range w.rem.snaps[i].Tags {
			if strings.HasPrefix(tag, "target=") {
				w.rem.snaps[i].Tags[j] = "target=" + firstClusterID
			}
		}
	}
	w.kv.m[nsDeployments]["01old"] = []byte(`{"id":"01old","project_id":"proj1","target_id":"srv1","flake_attr":"prod","system":"/nix/store/x","commit":"abc","state":"activating","started_at":"2026-01-01T00:00:00Z"}`)
	w.kv.m["deploy.targets"] = map[string][]byte{"srv1": []byte(`{"id":"srv1","name":"prod"}`)}
}

func TestMigration(t *testing.T) {
	ctx := context.Background()
	w := newClusterWorld(t, 0, "a", "b")
	first := w.up("proj1")
	w.commit(map[string]string{"x": "2"}, "second")
	second := w.up("proj1") // backs db up before
	before, dbOn := w.at("db")
	w.svc.Close()
	w.oldRecords()
	w.start()

	vs, err := w.svc.Clusters(ctx)
	if err != nil || len(vs) != 1 || vs[0].ID != "cluster" || vs[0].Name != "hetzer" || len(vs[0].Machines) != 2 || len(vs[0].Services) != 2 || vs[0].CreatedAt.IsZero() {
		t.Fatalf("%+v %v", vs, err)
	}
	if v, on := w.atIn("hetzer", "db"); on != dbOn || v.ID != before.ID || v.Port != before.Port || v.StorePath != before.StorePath {
		t.Errorf("db was %+v on %s, is %+v on %s", before, dbOn, v, on)
	}
	l, err := w.svc.List(ctx, "", "cluster", 0)
	if err != nil || len(l) != 2 || l[0].ID != second.ID {
		t.Errorf("history: %+v %v", l, err)
	}
	if all, _ := w.svc.List(ctx, "", "", 0); len(all) != 2 {
		t.Errorf("what was deployed to a single server is listed: %+v", all)
	}
	if a, _ := w.svc.Audit(ctx, "cluster", 0); len(a) == 0 {
		t.Error("the audit log is empty")
	}
	if s, err := w.svc.Snapshots(ctx, "proj1", "hetzer"); err != nil || len(s) != 1 || s[0].Commit != first.Commit {
		t.Errorf("backups: %+v %v", s, err)
	}
	r, err := w.svc.Rollback(ctx, "proj1", "hetzer", "")
	if err != nil {
		t.Fatal(err)
	}
	if r = w.wait(r.ID); r.State != core.DeployRolledBack || r.Commit != first.Commit {
		t.Errorf("%+v\n%s", r, w.log(r.ID))
	}
	// Records only gain a field: an older version reads them.
	if raw, _ := w.kv.KVGet(ctx, nsDeployments, first.ID); !strings.Contains(string(raw), `"target_id":"cluster"`) {
		t.Errorf("%s", raw)
	}

	// It happens once: another name stays, and so does the end of it.
	if _, err := w.svc.RenameCluster(ctx, "cluster", "main"); err != nil {
		t.Fatal(err)
	}
	w.svc.Close()
	w.start()
	if vs, _ := w.svc.Clusters(ctx); len(vs) != 1 || vs[0].Name != "main" {
		t.Errorf("after a restart: %+v", vs)
	}
	for _, v := range w.view().Services {
		if err := w.svc.RemoveService(ctx, v.ID); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range w.view().Machines {
		if err := w.svc.RemoveMachine(ctx, m.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.svc.DeleteCluster(ctx, "cluster"); err != nil {
		t.Fatal(err)
	}
	w.svc.Close()
	w.start()
	if vs, _ := w.svc.Clusters(ctx); len(vs) != 0 {
		t.Errorf("a deleted cluster is back: %+v", vs)
	}
}

// Cut off in the middle, it is done again.
func TestMigrationInterrupted(t *testing.T) {
	w := newClusterWorld(t, 0, "a", "b")
	w.up("proj1")
	w.svc.Close()
	w.oldRecords()
	for key, raw := range w.kv.m[nsClusterMachines] {
		w.kv.m[nsClusterMachines][key] = append([]byte(`{"cluster_id":"cluster",`), raw[1:]...)
		break
	}
	w.start()
	if v := w.viewOf("hetzer"); len(v.Machines) != 2 || len(v.Services) != 2 {
		t.Errorf("%+v", v)
	}
}

// An instance that never had a cluster gets none.
func TestMigrationNothing(t *testing.T) {
	w := newWorld(t)
	if vs, err := w.svc.Clusters(context.Background()); err != nil || len(vs) != 0 {
		t.Errorf("%+v %v", vs, err)
	}
}
