package deploy

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// fakeCluster models machines by host name: the units each runs, and data.
// *fakeRemote answers for it.
type fakeCluster struct {
	mu      sync.Mutex
	down    map[string]bool
	specs   map[string]syncSpec
	stopped map[string]bool   // host/service
	data    map[string]string // host/service -> content
	builds  []string          // host/package@commit
	sick    map[string]bool   // package paths whose health check fails
	memory  int
	hostKey string
	// block, if set, holds builds until it is closed.
	block chan struct{}
	// slow is a package whose health check lasts until ctx ends.
	slow     string
	checking bool
	// updates is what machines say about theirs, if it is not that they are
	// on; setups are the hosts where turning them on was started.
	updates map[string]machineReport
	setups  []string
	// cut, if set, is closed when galactusd stops, and holds what starts the
	// updates until then: calling says that it is held. late: the machine got
	// it all the same.
	cut     chan struct{}
	calling chan struct{}
	late    bool
}

func (c *fakeCluster) reach(t clusterMachine) error {
	if c.down[t.Host] {
		return fmt.Errorf("%w: no route to host", errConn)
	}
	return nil
}

func fakePackage(pkg, commit string) string {
	return fakeSystem(commit[:6]) + "-" + pkg
}

func (f *fakeRemote) clusterJoin(_ context.Context, t clusterMachine) (joinInfo, error) {
	c := &f.cluster
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.reach(t); err != nil {
		return joinInfo{}, err
	}
	key := strings.Repeat("A", 43-len(t.Host)) + strings.ReplaceAll(t.Host, ".", "/") + "="
	return joinInfo{NetKey: key, System: "x86_64-linux", MemoryMB: c.memory}, nil
}

func (f *fakeRemote) clusterSync(_ context.Context, t clusterMachine, spec syncSpec, _ io.Writer) (machineReport, error) {
	c := &f.cluster
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.reach(t); err != nil {
		return machineReport{}, err
	}
	c.specs[t.Host] = spec
	if a := f.agents[t.Host]; a != nil {
		return machineReport{units: a.sync(spec), update: core.SystemUpdateOn}, nil
	}
	if spec.Final {
		f.mu.Lock()
		maps.DeleteFunc(f.scheduled, func(k string, _ bool) bool {
			host, id, _ := strings.Cut(k, "/")
			return host == t.Host && spec.Units[id] == ""
		})
		f.mu.Unlock()
	}
	st := map[string]unitStatus{}
	for id := range spec.Units {
		delete(c.stopped, t.Host+"/"+id)
		if _, ok := c.data[t.Host+"/"+id]; !ok && strings.Contains(spec.Units[id], "StateDirectory=") {
			c.data[t.Host+"/"+id] = "new"
		}
		st[id] = unitStatus{Active: "active", Sub: "running"}
	}
	if rep, ok := c.updates[t.Host]; ok {
		rep.units = st
		return rep, nil
	}
	return machineReport{units: st, update: core.SystemUpdateOn}, nil
}

func (f *fakeRemote) clusterUpdates(_ context.Context, t clusterMachine, again bool) error {
	c := &f.cluster
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.reach(t); err != nil {
		return err
	}
	lost := error(nil)
	if cut := c.cut; cut != nil {
		close(c.calling)
		c.mu.Unlock()
		<-cut
		c.mu.Lock()
		lost = fmt.Errorf("%w: EOF", errConn)
		if !c.late {
			return lost
		}
	}
	c.setups = append(c.setups, fmt.Sprintf("%s %t", t.Host, again))
	c.updates[t.Host] = machineReport{update: core.SystemUpdateSetup, updateBack: c.updates[t.Host].updateBack}
	return lost
}

func (f *fakeRemote) clusterBuild(ctx context.Context, t clusterMachine, _, commit, _, pkg string, log io.Writer) (string, error) {
	c := &f.cluster
	c.mu.Lock()
	block := c.block
	c.builds = append(c.builds, t.Host+"/"+pkg+"@"+commit)
	err := c.reach(t)
	c.mu.Unlock()
	if err != nil {
		return "", err
	}
	if a := f.agents[t.Host]; a != nil {
		_ = os.MkdirAll(a.dirs.Root+fakePackage(pkg, commit), 0o755)
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return fakePackage(pkg, commit), nil
}

func (f *fakeRemote) clusterTidy(context.Context, clusterMachine, string, string) {}

func (f *fakeRemote) clusterHealth(ctx context.Context, t clusterMachine, p healthProbe, log io.Writer) error {
	if err := f.pause(ctx, "health"); err != nil {
		return err
	}
	c := &f.cluster
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.reach(t); err != nil {
		return err
	}
	unit := c.specs[t.Host].Units[p.ServiceID]
	if c.slow != "" && strings.Contains(unit, c.slow) {
		c.checking = true
		c.mu.Unlock()
		<-ctx.Done()
		c.mu.Lock()
		return ctx.Err()
	}
	for bad := range c.sick {
		if strings.Contains(unit, bad) {
			fmt.Fprintln(log, "panic: broken")
			fmt.Fprint(log, c.specs[t.Host].Secrets[p.ServiceID])
			return &exitError{what: "health check", code: 1}
		}
	}
	if unit == "" {
		return errors.New("no such unit")
	}
	return nil
}

func (f *fakeRemote) clusterStop(_ context.Context, t clusterMachine, id string, _ io.Writer) error {
	c := &f.cluster
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopped[t.Host+"/"+id] = true
	if a := f.agents[t.Host]; a != nil && c.reach(t) == nil {
		_ = a.Stop(id, 0)
	}
	return c.reach(t)
}

func (f *fakeRemote) clusterCopyState(ctx context.Context, from, to clusterMachine, id string, _ io.Writer) error {
	if err := f.pause(ctx, "copy"); err != nil {
		return err
	}
	c := &f.cluster
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.stopped[from.Host+"/"+id] {
		return errors.New("copied while it runs")
	}
	c.data[to.Host+"/"+id] = c.data[from.Host+"/"+id]
	if a, b := f.agents[from.Host], f.agents[to.Host]; a != nil {
		_ = os.RemoveAll(b.data(id))
		return os.CopyFS(b.data(id), os.DirFS(a.data(id)))
	}
	return nil
}

func (f *fakeRemote) clusterDeleteState(_ context.Context, t clusterMachine, id string, _ io.Writer) error {
	c := &f.cluster
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.specs[t.Host].Units[id] != "" {
		return errors.New("deleted while it runs")
	}
	delete(c.data, t.Host+"/"+id)
	return c.reach(t)
}

func (f *fakeRemote) clusterLogs(_ context.Context, t clusterMachine, id string, _ int, w io.Writer) error {
	// A service that prints what it was given.
	_, err := io.WriteString(w, "log of "+id+"\n"+f.cluster.specs[t.Host].Secrets[id])
	return err
}

// ------------------------------------------------------------------- world

// clusterWorld is a world with a cluster called "main".
type clusterWorld struct {
	*world
	key core.SSHKey
	id  string
}

func newClusterWorld(t *testing.T, tick time.Duration, hosts ...string) *clusterWorld {
	t.Helper()
	return newClusterWorldFormat(t, "sha1", tick, hosts...)
}

func newClusterWorldFormat(t *testing.T, format string, tick time.Duration, hosts ...string) *clusterWorld {
	t.Helper()
	w := newWorldFormat(t, format)
	w.svc.Close()
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("prod-password"), 0o600)
	w.cfg.BackupProduction.Repository, w.cfg.BackupProduction.PasswordFile = "/repo", pw
	w.tm.clusterTick, w.tm.clusterGone = tick, 100*time.Millisecond
	w.projects.projects["proj2"] = core.Project{ID: "proj2", Slug: "demo", DefaultBranch: "main"}
	w.rem.cluster.hostKey = testHostKey(t)
	w.start()
	c := &clusterWorld{world: w}
	var err error
	if c.key, err = w.svc.GenerateKey(context.Background(), "cluster"); err != nil {
		t.Fatal(err)
	}
	c.id = c.create("main")
	for _, h := range hosts {
		c.join("main", h)
	}
	return c
}

func (w *clusterWorld) create(name string) string {
	w.t.Helper()
	c, err := w.svc.CreateCluster(context.Background(), name)
	if err != nil {
		w.t.Fatal(err)
	}
	return c.ID
}

// join adds a machine to a cluster; its name is its host.
func (w *clusterWorld) join(cluster, host string) {
	w.t.Helper()
	v, err := w.svc.Cluster(context.Background(), cluster)
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.svc.JoinCluster(context.Background(), core.ClusterJoin{ClusterID: v.ID, Name: host, MachineLogin: core.MachineLogin{Host: host, KeyID: w.key.ID}}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *clusterWorld) view() core.ClusterView {
	w.t.Helper()
	return w.viewOf("main")
}

func (w *clusterWorld) viewOf(cluster string) core.ClusterView {
	w.t.Helper()
	v, err := w.svc.Cluster(context.Background(), cluster)
	if err != nil {
		w.t.Fatal(err)
	}
	return v
}

// at returns a service and the name of its machine.
func (w *clusterWorld) at(name string) (core.ClusterService, string) {
	w.t.Helper()
	return w.atIn("main", name)
}

func (w *clusterWorld) atIn(cluster, name string) (core.ClusterService, string) {
	w.t.Helper()
	v := w.viewOf(cluster)
	for _, s := range v.Services {
		if s.Name == name {
			for _, m := range v.Machines {
				if m.ID == s.MachineID {
					return s, m.Name
				}
			}
		}
	}
	return core.ClusterService{}, ""
}

func (w *clusterWorld) machine(name string) core.ClusterMachine {
	for _, m := range w.view().Machines {
		if m.Name == name {
			return m
		}
	}
	w.t.Fatalf("no machine %s", name)
	return core.ClusterMachine{}
}

func (w *clusterWorld) set(f func(c *fakeCluster)) {
	w.rem.cluster.mu.Lock()
	defer w.rem.cluster.mu.Unlock()
	f(&w.rem.cluster)
}

func (w *clusterWorld) up(project string) core.Deployment {
	w.t.Helper()
	return w.deploy(core.DeployRequest{ProjectID: project})
}

// deploy deploys the project "proj1" to "main" unless req says otherwise.
func (w *clusterWorld) deploy(req core.DeployRequest) core.Deployment {
	w.t.Helper()
	return w.wait(w.begin(req).ID)
}

func (w *clusterWorld) begin(req core.DeployRequest) core.Deployment {
	w.t.Helper()
	req.ProjectID, req.Cluster = cmp.Or(req.ProjectID, "proj1"), cmp.Or(req.Cluster, "main")
	d, err := w.svc.Deploy(context.Background(), req)
	if err != nil {
		w.t.Fatal(err)
	}
	return d
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("never: %s", what)
}

func other(name string) string {
	if name == "a" {
		return "b"
	}
	return "a"
}

// ------------------------------------------------------------------- tests

func TestClusterDeploy(t *testing.T) {
	w := newClusterWorld(t, 0, "a", "b")
	d := w.up("proj1")
	if d.State != core.DeployLive || d.ClusterID != w.id {
		t.Fatalf("%+v\n%s", d, w.log(d.ID))
	}
	web, webOn := w.at("web")
	db, dbOn := w.at("db")
	if webOn == dbOn {
		t.Errorf("both on %s: the load is not spread", webOn)
	}
	if web.Port == db.Port || web.Commit != d.Commit || web.State != core.ServiceRunning {
		t.Errorf("%+v", web)
	}
	w.set(func(c *fakeCluster) {
		unit := c.specs[webOn].Units[web.ID]
		for _, want := range []string{
			"ExecStart=" + web.StorePath + "/bin/web\n", "MemoryMax=300M", `Environment="GREETING=50%% \"off\""`,
			fmt.Sprintf(`"PORT=%d"`, web.Port), `"HOST=` + w.machine(webOn).Address + `"`,
			fmt.Sprintf(`"GALACTUS_DB_ADDR=%s:%d"`, w.machine(dbOn).Address, db.Port),
		} {
			if !strings.Contains(unit, want) {
				t.Errorf("web's unit lacks %s:\n%s", want, unit)
			}
		}
		if unit := c.specs[dbOn].Units[db.ID]; !strings.Contains(unit, `/bin/dbd "--cost" "$$5"`) || !strings.Contains(unit, "StateDirectory="+clusterPrefix+db.ID) {
			t.Errorf("db's unit:\n%s", unit)
		}
		if len(c.specs[webOn].Units) != 1 || len(c.specs[dbOn].Units) != 1 {
			t.Error("a machine runs what is not placed on it")
		}
		// Every machine takes requests for every domain.
		for _, h := range []string{"a", "b"} {
			if p := c.specs[h].Proxy; !strings.Contains(p, "\napp.example.org {") || !strings.Contains(p, "domain=app.example.org") ||
				!strings.Contains(p, fmt.Sprintf("reverse_proxy %s:%d", w.machine(webOn).Address, web.Port)) {
				t.Errorf("proxy of %s:\n%s", h, p)
			}
			if p := c.specs[h].Peers; !strings.Contains(p, "AllowedIPs = "+w.machine(other(h)).Address+"/32") || strings.Contains(p, w.machine(h).Address) {
				t.Errorf("peers of %s:\n%s", h, p)
			}
		}
	})
	if n := len(w.rem.installed); n != 1 || w.rem.installed[0].ServiceID != db.ID || w.rem.installed[0].ClusterID != w.id || w.rem.installed[0].Dir != clusterStateDir(db.ID) {
		t.Errorf("scheduled backups: %+v", w.rem.installed)
	}

	// The next version stays where it is, keeps its ports, and is backed up first.
	w.commit(map[string]string{"x": "2"}, "second")
	if d = w.up("proj1"); d.State != core.DeployLive {
		t.Fatalf("%+v\n%s", d, w.log(d.ID))
	}
	web2, on := w.at("web")
	if on != webOn || web2.Port != web.Port || web2.ID != web.ID || web2.StorePath == web.StorePath {
		t.Errorf("%+v on %s", web2, on)
	}
	if len(w.rem.backups) != 1 || w.rem.backups[0].ServiceID != db.ID || w.rem.backups[0].Reason != "pre-deploy" {
		t.Errorf("backups: %+v", w.rem.backups)
	}

	// Back to the first, and not further.
	r, err := w.svc.Rollback(core.WithActor(context.Background(), "u1"), "proj1", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if r = w.wait(r.ID); r.State != core.DeployRolledBack || r.StartedBy != "u1" {
		t.Fatalf("%+v\n%s", r, w.log(r.ID))
	}
	if v, _ := w.at("web"); v.StorePath != web.StorePath {
		t.Errorf("rolled back to %s", v.StorePath)
	}
	if _, err := w.svc.Rollback(context.Background(), "proj1", "main", ""); !errors.Is(err, core.ErrConflict) {
		t.Errorf("a second rollback: %v", err)
	}

	// What is not declared any more stops.
	w.commit(map[string]string{DeclarationFile: `{"version":1,"cluster":{"services":{"web":{"domains":["app.example.org"]}}}}`}, "no db")
	if d = w.up("proj1"); d.State != core.DeployLive {
		t.Fatal(w.log(d.ID))
	}
	if _, on := w.at("db"); on != "" {
		t.Error("db is still there")
	}
	w.set(func(c *fakeCluster) {
		if len(c.specs[dbOn].Units) != 0 {
			t.Error("db still runs")
		}
	})
	if !slices.Contains(w.rem.removed, db.ID) {
		t.Errorf("its backup credentials stay: %v", w.rem.removed)
	}
}

// A version that does not work is never recorded nor routed to.
func TestClusterDeployBroken(t *testing.T) {
	w := newClusterWorld(t, 0, "a", "b")
	w.up("proj1")
	before := w.view().Services
	commit := w.commit(map[string]string{"x": "bad"}, "bad")
	w.set(func(c *fakeCluster) { c.sick[fakePackage("web", commit)] = true })
	d := w.up("proj1")
	if d.State != core.DeployFailed || d.Outcome != outcomeReverted || !strings.Contains(d.Error, "web does not work") || !strings.Contains(w.log(d.ID), "panic: broken") {
		t.Fatalf("%+v\n%s", d, w.log(d.ID))
	}
	for i, v := range w.view().Services {
		if v.StorePath != before[i].StorePath || v.Commit != before[i].Commit {
			t.Errorf("recorded: %+v", v)
		}
	}
	w.set(func(c *fakeCluster) {
		for h, spec := range c.specs {
			for _, u := range spec.Units {
				if strings.Contains(u, commit[:6]) {
					t.Errorf("%s still runs the broken version", h)
				}
			}
		}
	})
}

func TestClusterRefuses(t *testing.T) {
	ctx := context.Background()
	w := newClusterWorld(t, 0)
	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: "main"}); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "main has no machines") {
		t.Errorf("no machine yet: %v", err)
	}
	// Nor is an agent asked to make the project fit for it.
	w.commit(map[string]string{DeclarationFile: `{"version":1}`}, "undeclared")
	var u *core.UndeclaredError
	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: "main"}); errors.As(err, &u) || err == nil || !strings.Contains(err.Error(), "main has no machines") {
		t.Errorf("no machine and no declaration: %v", err)
	}
	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: "elsewhere"}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("no such cluster: %v", err)
	}
	w = newClusterWorld(t, 0, "a")
	w.up("proj1")
	for name, c := range map[string]struct {
		decl, want string
	}{
		"domain taken": {`{"version":1,"cluster":{"services":{"site":{"domains":["app.example.org"]}}}}`, "another project's service web"},
		"too big":      {`{"version":1,"cluster":{"services":{"site":{"memory_mb":90000}}}}`, "no machine of the cluster can take site"},
		"nothing":      {`{"version":1,"targets":{}}`, "not supported any more"},
	} {
		w.commit(map[string]string{DeclarationFile: c.decl}, name)
		if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj2", Cluster: "main"}); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", SessionID: "s", SkipBackup: true, Cluster: "main"}); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("a session skips the backup: %v", err)
	}
	if _, err := w.svc.JoinCluster(ctx, core.ClusterJoin{ClusterID: w.id, Name: "a", MachineLogin: core.MachineLogin{Host: "z", KeyID: w.key.ID}}); !errors.Is(err, core.ErrConflict) {
		t.Errorf("a name twice: %v", err)
	}
	if err := w.svc.RemoveMachine(ctx, w.machine("a").ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("a machine in use is removed: %v", err)
	}
	if err := w.svc.DeleteKey(ctx, w.key.ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("its key is deleted: %v", err)
	}
}

// What the owner is told about a machine is what is known about it.
func TestClusterMachineReport(t *testing.T) {
	w := newClusterWorld(t, 0, "a", "b")
	w.up("proj1")
	db, on := w.at("db")
	id := w.machine(on).ID
	w.svc.saw(id, machineReport{}, &exitError{what: "updating the machine", code: 1})
	if m := w.machine(on); !m.Reachable || !strings.Contains(m.Error, "could not be set up") {
		t.Errorf("a machine whose proxy does not start: %+v", m)
	}
	w.svc.mu.Lock()
	w.svc.clusterSeen[id] = machineSeen{ok: time.Now()} // as after a restart
	w.svc.mu.Unlock()
	err := w.svc.MoveService(context.Background(), db.ID, core.MoveRequest{FromBackup: true})
	if !errors.Is(err, core.ErrRestarting) || strings.Contains(err.Error(), "can move with its current data") {
		t.Errorf("from a backup before the first look: %v", err)
	}
}

func TestClusterMove(t *testing.T) {
	ctx := context.Background()
	w := newClusterWorld(t, 0, "a", "b")
	w.up("proj1")
	db, from := w.at("db")
	w.set(func(c *fakeCluster) { c.data[from+"/"+db.ID] = "precious" })
	if err := w.svc.MoveService(ctx, db.ID, core.MoveRequest{MachineID: db.MachineID}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("to where it is: %v", err)
	}
	if err := w.svc.MoveService(ctx, db.ID, core.MoveRequest{FromBackup: true}); !errors.Is(err, core.ErrConflict) {
		t.Errorf("from a backup although its machine answers: %v", err)
	}
	if err := w.svc.MoveService(ctx, db.ID, core.MoveRequest{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "db moves", func() bool { v, on := w.at("db"); return on == other(from) && !v.Moving })
	w.set(func(c *fakeCluster) {
		if c.data[other(from)+"/"+db.ID] != "precious" {
			t.Error("the data did not come along")
		}
		if _, ok := c.specs[from].Units[db.ID]; ok {
			t.Error("it still runs where it was")
		}
		// web learned where db is now.
		web, on := w.at("web")
		if u := c.specs[on].Units[web.ID]; !strings.Contains(u, "GALACTUS_DB_ADDR="+w.machine(other(from)).Address+":") {
			t.Errorf("web looks for db at the old place:\n%s", u)
		}
	})

	// A move that fails leaves it running, with its data, and says why.
	w.set(func(c *fakeCluster) { c.sick["/bin/dbd"] = true })
	if err := w.svc.MoveService(ctx, db.ID, core.MoveRequest{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the move fails", func() bool { v, _ := w.at("db"); return v.MoveError != "" && !v.Moving })
	if v, on := w.at("db"); on != other(from) || !strings.Contains(v.MoveError, "db does not work on "+from) {
		t.Errorf("%s: %+v", on, v)
	}
	w.set(func(c *fakeCluster) {
		if _, ok := c.specs[from].Units[db.ID]; ok || c.stopped[other(from)+"/"+db.ID] {
			t.Error("it was not put back")
		}
	})
}

// A machine that is gone: what has no data starts elsewhere by itself; data
// waits for the owner.
func TestClusterFailover(t *testing.T) {
	ctx := context.Background()
	w := newClusterWorld(t, 10*time.Millisecond, "a")
	w.up("proj1")
	if _, err := w.svc.JoinCluster(ctx, core.ClusterJoin{ClusterID: w.id, Name: "b", MachineLogin: core.MachineLogin{Host: "b", KeyID: w.key.ID}}); err != nil {
		t.Fatal(err)
	}
	db, _ := w.at("db")
	if _, err := w.svc.Backup(ctx, "proj1", "main", ""); err != nil {
		t.Fatal(err)
	}
	w.set(func(c *fakeCluster) { c.down["a"], c.down["b"] = true, true })
	time.Sleep(200 * time.Millisecond)
	if _, on := w.at("web"); on != "a" {
		t.Fatal("moved while no machine answered")
	}
	// Nothing moves by itself then, so all of it waits.
	waiting := func(name string) bool { v, _ := w.at(name); return v.Waiting }
	if !w.machine("a").Gone || !waiting("web") || !waiting("db") {
		t.Errorf("no machine answers: %+v", w.view())
	}
	w.set(func(c *fakeCluster) { c.down["b"] = false })
	eventually(t, "web moves", func() bool { _, on := w.at("web"); return on == "b" })
	time.Sleep(50 * time.Millisecond)
	if v, on := w.at("db"); on != "a" || v.State != core.ServiceDown {
		t.Fatalf("db is on %s, %s", on, v.State)
	}
	if lost := core.LostServers([]core.ClusterView{w.view()}); waiting("web") || len(lost) != 1 || lost[0].Machine.Name != "a" || len(lost[0].Services) != 1 || lost[0].Services[0].Name != "db" {
		t.Errorf("only db waits: %+v", lost)
	}
	if err := w.svc.MoveService(ctx, db.ID, core.MoveRequest{}); !errors.Is(err, core.ErrConflict) {
		t.Errorf("without its data: %v", err)
	}
	if err := w.svc.MoveService(ctx, db.ID, core.MoveRequest{FromBackup: true}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "db moves", func() bool { v, on := w.at("db"); return on == "b" && !v.Moving })
	if len(core.LostServers([]core.ClusterView{w.view()})) != 0 || !core.ServerSettled([]core.ClusterView{w.view()}, w.machine("a").ID) {
		t.Error("the decision was made, but a still counts as lost")
	}
	if len(w.rem.restored) != 1 || !strings.HasPrefix(w.rem.restored[0], "b/") {
		t.Errorf("restored: %v", w.rem.restored)
	}
	// It comes back and is told that nothing of it is needed any more.
	w.set(func(c *fakeCluster) { c.down["a"] = false })
	eventually(t, "a is empty", func() bool {
		empty := false
		w.set(func(c *fakeCluster) { empty = len(c.specs["a"].Units) == 0 })
		return empty && w.machine("a").Reachable
	})
}

// A service without data for which there is no room elsewhere waits as well.
func TestClusterFailoverWithoutRoom(t *testing.T) {
	w := newClusterWorld(t, 10*time.Millisecond, "a", "b")
	w.up("proj1")
	web, on := w.at("web")
	drained := w.machine(other(on)).ID
	if err := w.svc.DrainMachine(context.Background(), drained, true); err != nil {
		t.Fatal(err)
	}
	eventually(t, "all is on one machine", func() bool { v, m := w.at("db"); return m == on && !v.Moving })
	if web, _ = w.at("web"); web.Waiting {
		t.Error("it waits although its machine answers")
	}
	w.set(func(c *fakeCluster) { c.down[on] = true })
	eventually(t, "web waits", func() bool { v, _ := w.at("web"); return v.Waiting })
	if err := w.svc.DrainMachine(context.Background(), drained, false); err != nil {
		t.Fatal(err)
	}
	w.set(func(c *fakeCluster) { c.down[on] = false })
	eventually(t, "it is back", func() bool { v, _ := w.at("web"); return !v.Waiting })
}

// Two servers that are too full to stand in for each other.
func TestStranded(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	decl := func(web, db int) {
		w.commit(dataDecl(fmt.Sprintf(`"web":{"memory_mb":%d},"db":{"memory_mb":%d,"persistent":true}`, web, db)), "sizes")
	}
	decl(1996, 1000)
	w.up("proj1")
	if m := w.machine("a"); len(m.Stranded) != 0 {
		t.Errorf("a server alone: %v", m.Stranded)
	}
	w.join("main", "b")
	if m := w.machine("a"); len(m.Stranded) != 0 {
		t.Errorf("b is empty: %v", m.Stranded)
	}
	w.commit(dataDecl(`"other":{"memory_mb":1996}`), "other")
	d := w.up("proj2")
	if !strings.Contains(w.log(d.ID), "if a is lost, the other servers have no room for web") {
		t.Errorf("not said:\n%s", w.log(d.ID))
	}
	// What has no data goes first, and leaves less for what does not fit.
	if m := w.machine("a"); !slices.Equal(m.Stranded, []string{"web"}) {
		t.Errorf("a: %v", m.Stranded)
	}
	if m := w.machine("b"); !slices.Equal(m.Stranded, []string{"other"}) {
		t.Errorf("b: %v", m.Stranded)
	}
}

func TestClusterDrain(t *testing.T) {
	ctx := context.Background()
	w := newClusterWorld(t, 0, "a", "b")
	w.up("proj1")
	a := w.machine("a")
	if err := w.svc.DrainMachine(ctx, a.ID, true); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a is empty", func() bool {
		_, web := w.at("web")
		_, db := w.at("db")
		return web == "b" && db == "b"
	})
	w.commit(map[string]string{"x": "2"}, "second")
	if d := w.up("proj1"); d.State != core.DeployLive {
		t.Fatal(w.log(d.ID))
	}
	eventually(t, "a can go", func() bool { return w.svc.RemoveMachine(ctx, a.ID) == nil })
	if len(w.view().Machines) != 1 {
		t.Error("it is still there")
	}
}

// What was cut off by a restart goes back to what is recorded.
// A deployment that a restart cuts off in the middle goes on.
func TestClusterRestart(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.up("proj1")
	commit := w.commit(map[string]string{"x": "2"}, "second")
	block := make(chan struct{})
	w.set(func(c *fakeCluster) { c.block = block })
	d, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Cluster: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Cluster: "main"}); !errors.Is(err, core.ErrConflict) {
		t.Errorf("two at once: %v", err)
	}
	eventually(t, "the build starts", func() bool {
		n := 0
		w.set(func(c *fakeCluster) { n = len(c.builds) })
		return n == 3
	})
	w.svc.Close()
	w.set(func(c *fakeCluster) { c.block = nil })
	w.start()
	if d = w.wait(d.ID); d.State != core.DeployLive || d.Error != "" || d.Commit != commit {
		t.Errorf("%+v\n%s", d, w.log(d.ID))
	}
	if v, _ := w.at("web"); v.Commit != commit || v.DeploymentID != d.ID {
		t.Errorf("recorded: %+v", v)
	}
	if s := w.log(d.ID); !strings.Contains(s, "it goes on") || strings.Contains(s, "FAILED") {
		t.Error(s)
	}
	if d := w.up("proj1"); d.State != core.DeployLive {
		t.Error(w.log(d.ID))
	}
}

func TestClusterDeclaration(t *testing.T) {
	d, err := ParseDeclaration([]byte(testDecl))
	if err != nil {
		t.Fatal(err)
	}
	if w := d.Services["web"]; w.Package != "web" || w.Command[0] != "bin/web" || w.HealthSeconds != defaultHealthSeconds {
		t.Errorf("defaults: %+v", w)
	}
	for bad, want := range map[string]string{
		`{}`:                    "cluster.services: is required",
		`{"services":{}}`:       "cluster.services: is required",
		`{"services":{"A":{}}}`: "lowercase",
		`{"services":{"a":{"command":["../x"]}}}`:                            "not a path inside the package",
		`{"services":{"a":{"command":["/bin/sh"]}}}`:                         "not a path inside the package",
		`{"services":{"a":{"domains":["localhost"]}}}`:                       "fully qualified",
		`{"services":{"a":{"health_path":"x"}}}`:                             "must be a path",
		`{"services":{"a":{"env":{"PORT":"1"}}}}`:                            "set by Galactus",
		`{"services":{"a":{"env":{"A":"1\n2"}}}}`:                            "one line",
		`{"services":{"a":{"memory":5}}}`:                                    "unknown field",
		`{"services":{"a":{"domains":["x.org"]},"b":{"domains":["x.org"]}}}`: "also a domain of a",
	} {
		if _, err := ParseDeclaration([]byte(`{"version":1,"cluster":` + bad + `}`)); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestClusterInstall(t *testing.T) {
	w := newClusterWorld(t, 0)
	prog := filepath.Join(t.TempDir(), "installer")
	os.WriteFile(prog, []byte(fakeInstaller), 0o755)
	os.WriteFile(prog+".go", nil, 0o600)
	w.svc.installer = prog
	ctx := context.Background()
	req := core.MachineInstallRequest{ClusterID: w.id, MachineLogin: core.MachineLogin{Host: "192.0.2.9", KeyID: w.key.ID, Role: core.MachineCluster}, Name: "one", Disk: "/dev/sda", HostKey: testFingerprint}
	m, err := w.svc.InstallMachine(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	w.svc.MachineLog(ctx, m.ID, &log, true)
	if all, _ := w.svc.MachineInstalls(ctx); all[0].State != core.MachineInstalled {
		t.Fatalf("%+v\n%s", all[0], log.String())
	}
	if ms := w.view().Machines; len(ms) != 1 || ms[0].Name != "one" || ms[0].Host != "192.0.2.9" {
		t.Errorf("%+v", ms)
	}
	if args, _ := os.ReadFile(prog + ".args"); strings.Contains(string(args), "--url") {
		t.Errorf("a cluster machine is no node:\n%s", args)
	}
	if _, err := w.svc.InstallMachine(ctx, req); !errors.Is(err, core.ErrConflict) {
		t.Errorf("erased although it is in the cluster: %v", err)
	}
}

// The real scripts, run by the in-process SSH server with stand-ins for the
// programs that would change this machine.
func TestClusterShell(t *testing.T) {
	w := newSSHWorld(t)
	dir := t.TempDir()
	w.rem.cluster = clusterDirs{filepath.Join(dir, "base"), filepath.Join(dir, "units"), filepath.Join(dir, "state"), filepath.Join(dir, "update"), filepath.Join(dir, "flake"), dir}
	bin, calls := filepath.Join(dir, "bin"), filepath.Join(dir, "calls")
	os.Mkdir(bin, 0o755)
	stub := func(name, script string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stub("systemctl", `case "$1 $4" in
"show galactus-machine-setup.service") cat '`+dir+`/setup' 2>/dev/null || echo inactive; exit ;;
esac
case "$1" in
show) case "$3" in LoadState) cat '`+dir+`/timer' ;; NRestarts) echo 0 ;; SubState) echo running ;; *) echo active ;; esac; exit ;;
esac
echo "$*" >> '`+calls+`'
[ ! -e '`+dir+`/fail' ]
`)
	stub("nix", `echo "nix is run as root" >&2; exit 1`)
	stub("systemd-run", `echo "$*" > '`+dir+`/build'; tar -t -f - > '`+dir+`/source'; cat '`+dir+`/built'`)
	stub("readlink", `echo the same kernel`)
	stub("nix-store", `ln -sfn "$2" "$4"`)
	stub("sync", `echo "$*" >> '`+dir+`/synced'`)
	stub("curl", "printf 404")
	stub("journalctl", "echo it said this")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	tg := w.pinned(t)
	ctx := context.Background()
	took := func() string {
		b, _ := os.ReadFile(calls)
		os.Remove(calls)
		return string(b)
	}

	spec := syncSpec{Net: "ADDRESS=10.0.0.1/24", Peers: "[Interface]", Proxy: "{\n}\n", Units: map[string]string{"one": "$(touch /tmp/no) `id` 'x'", "two": "2"}}
	os.WriteFile(filepath.Join(dir, "timer"), []byte("not-found\n"), 0o600)
	st, err := w.rem.clusterSync(ctx, tg, spec, io.Discard)
	if err != nil || st.units["one"].Active != "active" || st.units["two"].Sub != "running" || st.update != core.SystemUpdateOff {
		t.Fatalf("%+v %v", st, err)
	}
	seen := filepath.Join(w.rem.cluster.base, "seen")
	if err := os.Remove(seen); err != nil {
		t.Errorf("the machine cannot tell that it was looked at: %v", err)
	}
	got := took()
	for _, want := range []string{"restart galactus-cluster-net.service\n", "daemon-reload\n", "restart galactus-app-one.service\n", "restart galactus-app-two.service\n", "reload-or-restart galactus-cluster-proxy.service\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("the first sync lacks %q:\n%s", want, got)
		}
	}
	unit := filepath.Join(w.rem.cluster.units, "galactus-app-one.service")
	if b, _ := os.ReadFile(unit); string(b) != spec.Units["one"]+"\n" {
		t.Errorf("the unit was changed on its way: %q", b)
	}
	if l, err := os.Stat(filepath.Join(w.rem.cluster.units, "multi-user.target.wants", "galactus-app-one.service")); err != nil || l.IsDir() {
		t.Errorf("it does not start at boot: %v", err)
	}
	if _, err := w.rem.clusterSync(ctx, tg, spec, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := took(); got != "" {
		t.Errorf("nothing changed, and yet:\n%s", got)
	}
	os.WriteFile(filepath.Join(dir, "timer"), []byte("loaded\n"), 0o600)
	if st, err := w.rem.clusterSync(ctx, tg, spec, io.Discard); err != nil || st.update != core.SystemUpdateOn {
		t.Errorf("a machine that updates itself: %+v %v", st, err)
	}
	os.MkdirAll(w.rem.cluster.update, 0o755)
	os.WriteFile(filepath.Join(w.rem.cluster.update, "failed-build"), nil, 0o600)
	if st, err := w.rem.clusterSync(ctx, tg, spec, io.Discard); err != nil || st.update != core.SystemUpdateFailed {
		t.Errorf("a machine whose update failed: %+v %v", st, err)
	}
	os.Remove(seen)

	// The proxy refuses its new configuration: said, and tried again.
	spec.Proxy = "new"
	os.WriteFile(filepath.Join(dir, "fail"), nil, 0o600)
	if _, err := w.rem.clusterSync(ctx, tg, spec, io.Discard); exitCode(err) != 1 {
		t.Errorf("a failed reload: %v", err)
	}
	if _, err := os.Stat(seen); err == nil {
		t.Error("a machine that could not be set up counts as well")
	}
	os.Remove(filepath.Join(dir, "fail"))
	took()
	delete(spec.Units, "two")
	spec.Units["one"] = "1b"
	if _, err := w.rem.clusterSync(ctx, tg, spec, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := took(); !strings.Contains(got, "stop galactus-app-two.service\n") || !strings.Contains(got, "restart galactus-app-one.service\n") || !strings.Contains(got, "reload-or-restart galactus-cluster-proxy") || strings.Contains(got, "cluster-net") {
		t.Errorf("the change:\n%s", got)
	}
	if left, _ := filepath.Glob(filepath.Join(w.rem.cluster.units, "*two*")); len(left) > 0 {
		t.Errorf("left: %v", left)
	}

	// One that may start elsewhere waits after a boot. That restarts nothing.
	dropin := unit + ".d/late.conf"
	spec.Late = map[string]bool{"one": true}
	for _, late := range []bool{true, false} {
		if !late {
			spec.Late = nil
		}
		if _, err := w.rem.clusterSync(ctx, tg, spec, io.Discard); err != nil {
			t.Fatal(err)
		}
		if got := took(); got != "daemon-reload\n" {
			t.Errorf("late %v:\n%s", late, got)
		}
		if b, _ := os.ReadFile(dropin); strings.Contains(string(b), "\nExecStartPre=-/bin/sh -c \"") != late || strings.Contains(string(b), "=+") {
			t.Errorf("late %v: %q", late, b)
		}
	}
	os.Remove(filepath.Join(dir, "galactus-cluster-told"))
	wait := exec.Command("sh", "-c", lateWait(dir+toldFile))
	if err := wait.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- wait.Wait() }()
	select {
	case <-ended:
		t.Error("it did not wait")
	case <-time.After(1500 * time.Millisecond):
	}
	if _, err := w.rem.clusterSync(ctx, tg, spec, io.Discard); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Error("it waits on")
	}

	// What the agent of this machine has just taken over stays, with the file
	// of the agent, until the records know of it.
	taken := filepath.Join(w.rem.cluster.base, "agent", "taken")
	os.MkdirAll(taken, 0o755)
	os.WriteFile(filepath.Join(taken, "three"), []byte("7\n"), 0o644)
	three := filepath.Join(w.rem.cluster.units, "galactus-app-three.service")
	os.WriteFile(three, []byte("[Service]\n"), 0o644)
	os.MkdirAll(unit+".d", 0o755)
	os.WriteFile(unit+".d/lease.conf", nil, 0o644)
	os.MkdirAll(filepath.Join(w.rem.base, "projects", "three"), 0o755)
	os.WriteFile(filepath.Join(w.rem.base, "projects", "three", "backup.env"), nil, 0o600)
	needs := filepath.Join(w.rem.cluster.base, "secrets", "three.env")
	os.MkdirAll(filepath.Dir(needs), 0o700)
	os.WriteFile(needs, []byte("KEY=\"x\"\n"), 0o600)
	spec.Final = true
	for epoch, stays := range map[int64]bool{0: true, 6: true} {
		spec.Known = map[string]int64{"three": epoch, "one": 9}
		if _, err := w.rem.clusterSync(ctx, tg, spec, io.Discard); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(three); (err == nil) != stays {
			t.Errorf("known until %d: %v", epoch, err)
		}
	}
	if _, err := os.Stat(filepath.Join(w.rem.base, "projects", "three", "backup.env")); err != nil {
		t.Error("its backups ended")
	}
	if _, err := os.Stat(needs); err != nil {
		t.Error("its secrets are gone")
	}
	spec.Known = map[string]int64{"three": 7}
	if _, err := w.rem.clusterSync(ctx, tg, spec, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(three); err == nil {
		t.Error("it runs on although it was moved on since")
	}
	if _, err := os.Stat(needs); err == nil {
		t.Error("its secrets are still here")
	}
	if _, err := os.Stat(unit + ".d/lease.conf"); err != nil {
		t.Error("the file of the agent is gone")
	}
	os.RemoveAll(unit + ".d")
	spec.Final, spec.Known = false, nil
	took()

	// The scheduled backup of a service that left goes, but not halfway
	// through a change.
	saves := func(id string) string { return filepath.Join(w.rem.base, "projects", id, "backup.env") }
	for _, id := range []string{"one", "two"} {
		os.MkdirAll(filepath.Dir(saves(id)), 0o755)
		os.WriteFile(saves(id), nil, 0o600)
	}
	for _, final := range []bool{false, true} {
		spec.Final = final
		if _, err := w.rem.clusterSync(ctx, tg, spec, io.Discard); err != nil {
			t.Fatal(err)
		}
		_, one := os.Stat(saves("one"))
		if _, two := os.Stat(saves("two")); one != nil || (two != nil) != final {
			t.Errorf("final %v: %v, %v", final, one, two)
		}
	}
	took()

	// Certificates are there before the proxy hears of them, for it alone,
	// and go when it does without them.
	certs := filepath.Join(w.rem.cluster.state, clusterProxyDir, "certs")
	files := func() string {
		all, _ := filepath.Glob(filepath.Join(certs, "*"))
		for i, f := range all {
			if fi, err := os.Stat(f); err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("%s: %v %v", f, fi.Mode(), err)
			}
			b, _ := os.ReadFile(f)
			all[i] = filepath.Base(f) + "=" + strings.TrimSpace(string(b))
		}
		return strings.Join(all, " ")
	}
	sync := func(proxy string, want map[string]string) error {
		spec.Proxy, spec.Certs = proxy, want
		_, err := w.rem.clusterSync(ctx, tg, spec, io.Discard)
		return err
	}
	for range 2 {
		if err := sync("with certs", map[string]string{"a.x-1.pem": "key $a", "b.x-1.pem": "key b\n"}); err != nil || files() != "a.x-1.pem=key $a b.x-1.pem=key b" {
			t.Errorf("%v: %q", err, files())
		}
	}
	if !w.rem.certsOn[tg.ID]["a.x-1.pem"] {
		t.Error("they are sent every time")
	}
	os.Remove(filepath.Join(certs, "a.x-1.pem"))
	if err := sync("with certs", spec.Certs); err == nil {
		t.Error("a lost certificate was not noticed")
	}
	if err := sync("with certs", spec.Certs); err != nil || !strings.HasPrefix(files(), "a.x-1.pem=") {
		t.Errorf("not sent again: %v, %q", err, files())
	}
	os.WriteFile(filepath.Join(dir, "fail"), nil, 0o600)
	if err := sync("renewed", map[string]string{"a.x-2.pem": "new"}); err == nil || strings.Count(files(), "=") != 3 {
		t.Errorf("the proxy still uses the old ones: %v, %q", err, files())
	}
	os.Remove(filepath.Join(dir, "fail"))
	if err := sync("renewed", spec.Certs); err != nil || files() != "a.x-2.pem=new" {
		t.Errorf("%v: %q", err, files())
	}
	if err := sync("none", nil); err != nil || files() != "" {
		t.Errorf("%v: %q", err, files())
	}

	commit := strings.Repeat("c", 40)
	src := filepath.Join(dir, "src")
	os.Mkdir(src, 0o700)
	os.WriteFile(filepath.Join(src, "flake.nix"), nil, 0o600)
	built := func(s string) { os.WriteFile(filepath.Join(dir, "built"), []byte(s+"\n"), 0o600) }
	built("/nix/store/" + strings.Repeat("a", 32) + "-web")
	if p, err := w.rem.clusterBuild(withMark(ctx, "dep1"), tg, "one", commit, src, "web", io.Discard); err != nil || !strings.HasSuffix(p, "-web") {
		t.Errorf("build: %q %v", p, err)
	}
	// Not as root, without a view of what is root's, and stoppable.
	args, _ := os.ReadFile(filepath.Join(dir, "build"))
	for _, want := range []string{"DynamicUser=yes", "InaccessiblePaths=-" + w.rem.cluster.base + " -" + w.rem.base + " ", "-E " + markVar + "=dep1 "} {
		if !strings.Contains(string(args), want) {
			t.Errorf("the build lacks %q:\n%s", want, args)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "synced")); err != nil {
		t.Error("a power cut would leave the build broken")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "source")); !strings.Contains(string(b), "flake.nix") {
		t.Errorf("the source did not arrive: %q", b)
	}
	for _, bad := range []string{"", "/tmp/out", "/nix/store/x; id"} {
		built(bad)
		if p, err := w.rem.clusterBuild(ctx, tg, "bad", commit, src, "web", io.Discard); err == nil {
			t.Errorf("%q counts as a build: %q", bad, p)
		}
	}
	root := filepath.Join(w.rem.cluster.base, "roots", "one", commit)
	w.rem.clusterTidy(ctx, tg, "one", commit)
	if _, err := os.Lstat(root); err != nil {
		t.Error(err)
	}
	w.rem.clusterTidy(ctx, tg, "one", strings.Repeat("d", 40))
	if _, err := os.Lstat(root); err == nil {
		t.Error("an old build is kept")
	}

	var log bytes.Buffer
	if err := w.rem.clusterHealth(ctx, tg, healthProbe{ServiceID: "one", URL: "http://x/", Seconds: 5}, &log); err != nil {
		t.Errorf("a 404 without a health_path is an answer: %v", err)
	}
	if err := w.rem.clusterHealth(ctx, tg, healthProbe{ServiceID: "one", URL: "http://x/", Strict: true, Seconds: 1}, &log); err == nil || !strings.Contains(log.String(), "status 404") || !strings.Contains(log.String(), "it said this") {
		t.Errorf("%v\n%s", err, log.String())
	}

	// Data is copied whole or not at all. Both ends are this directory, so
	// the copy also shows that the old data is set aside.
	data := filepath.Join(w.rem.cluster.state, "galactus-app-one")
	if err := w.rem.clusterCopyState(ctx, tg, tg, "one", io.Discard); err != nil {
		t.Errorf("no data yet: %v", err)
	}
	os.MkdirAll(filepath.Join(data, "sub"), 0o700)
	os.WriteFile(filepath.Join(data, "sub", "f"), bytes.Repeat([]byte("x"), 1<<20), 0o640)
	os.Chmod(filepath.Join(data, "sub", "f"), 0o640)
	if err := w.rem.clusterCopyState(ctx, tg, tg, "one", io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{data, data + ".replaced"} {
		if fi, err := os.Stat(filepath.Join(d, "sub", "f")); err != nil || fi.Size() != 1<<20 || fi.Mode().Perm() != 0o640 {
			t.Errorf("%s: %v", d, err)
		}
	}
	if _, err := os.Stat(data + ".incoming"); err == nil {
		t.Error("the unpacked copy is left over")
	}

	// It is deleted with all copies, but not under a service that runs.
	if err := w.rem.clusterDeleteState(ctx, tg, "one", &log); err == nil {
		t.Error("deleted although the service is placed here")
	}
	if _, err := os.Stat(filepath.Join(data, "sub", "f")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "galactus-app-one")
	os.Symlink(data, link)
	os.MkdirAll(data+"2", 0o700)
	os.Remove(unit)
	if err := w.rem.clusterDeleteState(ctx, tg, "one", &log); err != nil {
		t.Errorf("%v\n%s", err, log.String())
	}
	for path, want := range map[string]bool{data: false, data + ".replaced": false, link: false, data + "2": true} {
		if _, err := os.Lstat(path); (err == nil) != want {
			t.Errorf("%s: %v", path, err)
		}
	}
}
