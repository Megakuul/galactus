package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func dataDecl(services string) map[string]string {
	return map[string]string{DeclarationFile: `{"version":1,"cluster":{"services":{` + services + `}}}`}
}

func (w *clusterWorld) dataOf(host, id string) (v string) {
	w.set(func(c *fakeCluster) { v = c.data[host+"/"+id] })
	return v
}

func (w *clusterWorld) refused(what string, req core.DeployRequest, want string) {
	w.t.Helper()
	req.ProjectID, req.Cluster = "proj1", "main"
	if _, err := w.svc.Deploy(context.Background(), req); err == nil || !strings.Contains(err.Error(), want) {
		w.t.Errorf("%s: %v", what, err)
	}
}

// An agent renames a service that keeps data, or forgets it.
func TestRenamedServiceKeepsItsData(t *testing.T) {
	ctx := context.Background()
	w := newClusterWorld(t, 0, "a", "b")
	w.kv.sessions["s"] = core.Session{ID: "s", ProjectID: "proj1"}
	w.projects.sessions["s"] = [2]string{w.work, "main"}
	w.commit(dataDecl(`"db":{"persistent":true}`), "db")
	w.up("proj1")
	db, on := w.at("db")
	w.set(func(c *fakeCluster) { c.data[on+"/"+db.ID] = "precious" })

	w.commit(dataDecl(`"database":{"persistent":true}`), "renamed")
	w.refused("renamed by a session", core.DeployRequest{SessionID: "s"}, `Keep "db" with "persistent": true`)
	w.commit(dataDecl(`"db":{}`), "no data")
	w.refused("without its data by a session", core.DeployRequest{SessionID: "s"}, `does not declare db as "persistent"`)
	if v, _ := w.at("db"); v.ID != db.ID || len(w.view().Leftovers) != 0 {
		t.Fatalf("a refusal changed something: %+v", w.view())
	}

	// The user may, and the way back leads to the data.
	w.commit(dataDecl(`"database":{"persistent":true}`), "renamed again")
	d := w.up("proj1")
	if d.State != core.DeployLive || !strings.Contains(w.log(d.ID), "A persistent service named db gets it back") {
		t.Fatalf("%s\n%s", d.State, w.log(d.ID))
	}
	left := w.view().Leftovers
	if len(left) != 1 || left[0].ID != db.ID || left[0].Name != "db" || left[0].MachineID != db.MachineID || left[0].RemovedAt.IsZero() {
		t.Fatalf("%+v", left)
	}
	database, _ := w.at("database")
	back, err := w.svc.Rollback(ctx, "proj1", "main", "s")
	if err != nil {
		t.Fatal(err)
	}
	if back = w.wait(back.ID); back.State != core.DeployRolledBack || !strings.Contains(w.log(back.ID), "db has the data again that it left on "+on) {
		t.Fatalf("%s\n%s", back.State, w.log(back.ID))
	}
	if v, now := w.at("db"); v.ID != db.ID || now != on || w.dataOf(now, v.ID) != "precious" || v.Port != db.Port {
		t.Errorf("%+v on %s", v, now)
	}
	if left := w.view().Leftovers; len(left) != 1 || left[0].ID != database.ID {
		t.Errorf("%+v", left)
	}

	// Without "persistent" and with it again, by the user.
	w.commit(dataDecl(`"db":{}`), "stateless")
	w.up("proj1")
	if v, _ := w.at("db"); v.ID == db.ID || v.ID == "" {
		t.Errorf("%+v", v)
	}
	n := len(w.rem.backups)
	w.commit(dataDecl(`"db":{"persistent":true}`), "stateful")
	w.up("proj1")
	if v, now := w.at("db"); v.ID != db.ID || w.dataOf(now, v.ID) != "precious" {
		t.Errorf("%+v", v)
	}
	if len(w.rem.backups) != n+1 || w.rem.backups[n].ServiceID != db.ID {
		t.Errorf("not backed up before a new version gets it: %+v", w.rem.backups[n:])
	}
	if vs := w.view().Services; len(vs) != 1 {
		t.Errorf("%+v", vs)
	}
}

// What the user removed in the console: a session may go on without it, or
// bring it back.
func TestRemovedServiceLeavesItsData(t *testing.T) {
	ctx := context.Background()
	w := newClusterWorld(t, 0, "a", "b")
	w.kv.sessions["s"] = core.Session{ID: "s", ProjectID: "proj1"}
	w.projects.sessions["s"] = [2]string{w.work, "main"}
	w.up("proj1")
	db, on := w.at("db")
	web, _ := w.at("web")
	w.set(func(c *fakeCluster) { c.data[on+"/"+db.ID] = "precious" })
	remove := func(id string) {
		t.Helper()
		if err := w.svc.RemoveService(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	remove(db.ID)
	remove(web.ID)
	if left := w.view().Leftovers; len(left) != 1 || left[0].ID != db.ID {
		t.Fatalf("only what has data is kept: %+v", left)
	}
	if err := w.svc.MayDropProject(ctx, "proj1"); !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), "db") {
		t.Errorf("the project can go although there is data: %v", err)
	}

	// Not while its server is away: it would start empty.
	w.svc.mu.Lock()
	w.svc.clusterSeen[db.MachineID] = machineSeen{looked: true, err: "no answer"}
	w.svc.mu.Unlock()
	w.refused("data out of reach", core.DeployRequest{}, "has data from before on "+on+", which cannot be reached")
	if err := w.svc.DeleteLeftover(ctx, db.ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("deleted on a server that is away: %v", err)
	}
	w.svc.saw(db.MachineID, machineReport{}, nil)

	// Its port may be taken by now.
	w.commit(dataDecl(`"x":{},"y":{}`), "others")
	w.deploy(core.DeployRequest{ProjectID: "proj2"})
	w.commit(map[string]string{DeclarationFile: testDecl}, "back")
	if d := w.deploy(core.DeployRequest{SessionID: "s"}); d.State != core.DeployLive {
		t.Fatal(w.log(d.ID))
	}
	v, now := w.at("db")
	if v.ID != db.ID || now != on || w.dataOf(now, v.ID) != "precious" || len(w.view().Leftovers) != 0 {
		t.Errorf("%+v on %s", v, now)
	}
	ports := map[int]bool{}
	for _, o := range w.view().Services {
		if ports[o.Port] {
			t.Errorf("port %d twice", o.Port)
		}
		ports[o.Port] = true
	}

	// Deleted for good, it is a new service.
	if err := w.svc.DeleteLeftover(ctx, db.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("the data of a service that runs: %v", err)
	}
	remove(v.ID)
	if err := w.svc.DeleteLeftover(ctx, db.ID); err != nil {
		t.Fatal(err)
	}
	if w.dataOf(on, db.ID) != "" || len(w.view().Leftovers) != 0 {
		t.Error("it is still there")
	}
	w.up("proj1")
	if v, _ := w.at("db"); v.ID == db.ID || v.ID == "" {
		t.Errorf("%+v", v)
	}
	if e, _ := w.svc.Audit(ctx, w.id, 0); !slices.ContainsFunc(e, func(e core.AuditEntry) bool { return e.Action == "delete data" && e.Result == "deleted" }) {
		t.Error("not in the audit log")
	}
}

// Its server has left the cluster: the backups are found by the ID.
func TestLeftoverOfRemovedServer(t *testing.T) {
	ctx := context.Background()
	w := newClusterWorld(t, 0, "a")
	w.up("proj1")
	db, _ := w.at("db")
	if _, err := w.svc.Backup(ctx, "proj1", "main", ""); err != nil {
		t.Fatal(err)
	}
	for _, v := range w.view().Services {
		if err := w.svc.RemoveService(ctx, v.ID); err != nil {
			t.Fatal(err)
		}
	}
	w.join("main", "b")
	if err := w.svc.RemoveMachine(ctx, w.machine("a").ID); err != nil {
		t.Fatal(err)
	}
	d := w.up("proj1")
	v, on := w.at("db")
	if v.ID != db.ID || on != "b" || !strings.Contains(w.log(d.ID), "Its backups can be restored") {
		t.Fatalf("%+v on %s\n%s", v, on, w.log(d.ID))
	}
	if snaps, err := w.svc.ServiceSnapshots(ctx, v.ID); err != nil || len(snaps) != 1 {
		t.Errorf("%v %v", snaps, err)
	}
	// And once more, to the end.
	if err := w.svc.RemoveService(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.DeleteLeftover(ctx, v.ID); err != nil {
		t.Error(err)
	}
}
