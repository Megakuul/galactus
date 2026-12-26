package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/clusteragent"
	"github.com/megakuul/galactus/internal/core"
)

// Galactus with the real agents of the servers. Their clock runs faster, so
// that the minutes of a failover pass in seconds.
const agentSpeed = 60

// readyLoss is what may be lost in minutes: seconds here, in which a disk may
// stand still for a while.
const readyLoss = 15

type agentWorld struct {
	*clusterWorld
	started time.Time

	mu    sync.Mutex
	cut   map[string]bool // host: the others do not reach it, nor it them
	twice string          // when db ran in two places
}

// fakeAgent is a server with its agent, and the systemd below it.
type fakeAgent struct {
	*clusteragent.Node
	w    *agentWorld
	host string
	dirs clusteragent.Dirs

	mu     sync.Mutex
	runs   map[string]bool
	off    bool
	cancel context.CancelFunc
	done   sync.WaitGroup
	reader http.Handler
}

func newAgentWorld(t *testing.T, hosts ...string) *agentWorld {
	t.Helper()
	w := &agentWorld{started: time.Now(), cut: map[string]bool{}}
	w.clusterWorld = newClusterWorld(t, 25*time.Millisecond)
	w.svc.Close()
	// What the agents take for minutes.
	lease := clusteragent.DefaultTiming()
	w.tm.agent = clusteragent.Timing{Beat: lease.Beat / agentSpeed, Lease: lease.Lease / agentSpeed, Stop: lease.Stop / agentSpeed}
	w.tm.clusterGone = 180 * time.Second / agentSpeed
	w.tm.vouch, w.tm.takeover = 100*time.Millisecond, 20*time.Second
	w.rem.agents = map[string]*fakeAgent{}
	for _, h := range hosts {
		root := filepath.Join(t.TempDir(), h)
		a := &fakeAgent{w: w, host: h, runs: map[string]bool{}, dirs: clusteragent.Dirs{Agent: root + "/agent", Run: root + "/run", Units: root + "/units",
			State: root + "/state", Proxy: root + "/Caddyfile", Backups: root + "/backups", Secrets: root + "/secrets", Root: root}}
		for _, d := range []string{a.dirs.Units, a.dirs.State} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		w.rem.agents[h] = a
	}
	w.start()
	for _, h := range hosts {
		w.rem.agents[h].boot()
		w.join("main", h)
	}
	t.Cleanup(func() {
		if t.Failed() {
			for _, name := range []string{"db", "web"} {
				v, m := w.at(name)
				t.Logf("%s: on %s, runs on %q, %+v", name, m, w.runsOn(v.ID), v)
			}
		}
		for h, a := range w.rem.agents {
			if t.Failed() {
				r, err := a.Tell(clusteragent.Tell{})
				t.Logf("%s: %+v %v", h, r, err)
			}
			a.crash()
		}
		if w.twice != "" {
			t.Error(w.twice)
		}
	})
	return w
}

func (a *fakeAgent) boot() {
	w := a.w
	at := func() time.Duration { return time.Hour + time.Since(w.started)*agentSpeed }
	n, err := clusteragent.New(a.dirs, a, a, clusteragent.DefaultTiming(), at, func() time.Time { return w.started.Add(at() - time.Hour) }, slog.New(slog.DiscardHandler))
	if err != nil {
		w.t.Fatal(err)
	}
	n.Room = func(string) (int64, int64, error) { return 100 << 30, 200 << 30, nil }

	ctx, cancel := context.WithCancel(context.Background())
	a.mu.Lock()
	a.Node, a.off, a.cancel, a.reader = n, false, cancel, n.Handler()
	a.mu.Unlock()
	units, _ := filepath.Glob(filepath.Join(a.dirs.Units, clusterPrefix+"*.service"))
	for _, u := range units {
		_ = a.Start(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(u), clusterPrefix), ".service"))
	}
	every := func(d time.Duration, f func()) {
		a.done.Go(func() {
			for ctx.Err() == nil {
				f()
				time.Sleep(d / agentSpeed)
			}
		})
	}
	every(5*time.Second, func() { n.Tick(ctx) })
	every(2*time.Second, func() { n.Copy(ctx) })
	every(2*time.Second, a.write)
	a.w.set(func(c *fakeCluster) { c.down[a.host] = false })
}

// crash is a power cut.
func (a *fakeAgent) crash() {
	a.w.set(func(c *fakeCluster) { c.down[a.host] = true })
	a.mu.Lock()
	a.off, a.runs = true, map[string]bool{}
	cancel := a.cancel
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	a.done.Wait()
	_ = os.RemoveAll(a.dirs.Run)
}

func (a *fakeAgent) data(id string) string { return filepath.Join(a.dirs.State, clusterPrefix+id) }

// write is what db does all the time.
func (a *fakeAgent) write() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, on := range a.runs {
		f := filepath.Join(a.data(id), "count")
		if b, err := os.ReadFile(f); on && err == nil {
			n, _ := strconv.Atoi(string(b))
			_ = os.WriteFile(f, []byte(strconv.Itoa(n+1)), 0o600)
		}
	}
}

func (a *fakeAgent) count(id string) int {
	b, _ := os.ReadFile(filepath.Join(a.data(id), "count"))
	n, _ := strconv.Atoi(string(b))
	return n
}

func (a *fakeAgent) Active(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.runs[id]
}

func (a *fakeAgent) unit(id string) string {
	return filepath.Join(a.dirs.Units, clusterPrefix+id+".service")
}

func (a *fakeAgent) Start(id string) error {
	unit, err := os.ReadFile(a.unit(id))
	if err != nil {
		return err
	}
	may := true
	if b, err := os.ReadFile(a.unit(id) + ".d/lease.conf"); err == nil {
		_, cond, _ := strings.Cut(strings.TrimSpace(string(b)), "ConditionPathExists=")
		path, not := strings.CutPrefix(cond, "!")
		_, err := os.Stat(path)
		may = (err == nil) != not
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.off {
		return errors.New("it is off")
	}
	a.runs[id] = may
	if may && strings.Contains(string(unit), "StateDirectory=") {
		_ = os.MkdirAll(a.data(id), 0o700)
		if _, err := os.Stat(filepath.Join(a.data(id), "count")); err != nil {
			_ = os.WriteFile(filepath.Join(a.data(id), "count"), []byte("0"), 0o600)
		}
		for _, o := range a.w.rem.agents {
			if o != a && o.Active(id) {
				a.w.mu.Lock()
				a.w.twice = id + " was started on " + a.host + " while it ran on " + o.host
				a.w.mu.Unlock()
			}
		}
	}
	return nil
}

func (a *fakeAgent) Stop(id string, _ time.Duration) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.runs[id] = false
	return nil
}
func (a *fakeAgent) Freeze(string) error { return nil }
func (a *fakeAgent) Thaw(string) error   { return nil }
func (a *fakeAgent) Reload() error       { return nil }
func (a *fakeAgent) ReloadProxy() error  { return nil }

func (a *fakeAgent) ask(m clusteragent.Machine, path string, body io.Reader) ([]byte, error) {
	a.w.mu.Lock()
	cut := a.w.cut[a.host] || a.w.cut[m.Name]
	a.w.mu.Unlock()
	to := a.w.rem.agents[m.Name]
	a.mu.Lock()
	off := a.off
	a.mu.Unlock()
	to.mu.Lock()
	off = off || to.off
	h := to.reader
	to.mu.Unlock()
	if cut || off {
		return nil, errors.New("no route to host")
	}
	r := httptest.NewRecorder()
	h.ServeHTTP(r, httptest.NewRequest("POST", path, body))
	if r.Code != 200 {
		return nil, errors.New(r.Body.String())
	}
	return r.Body.Bytes(), nil
}

func (a *fakeAgent) Call(_ context.Context, m clusteragent.Machine, what string, in, out any) error {
	b, _ := json.Marshal(in)
	b, err := a.ask(m, "/"+what, bytes.NewReader(b))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (a *fakeAgent) Send(_ context.Context, m clusteragent.Machine, from, id string, epoch int64, body io.Reader) error {
	_, err := a.ask(m, "/copy?"+url.Values{"from": {from}, "service": {id}, "epoch": {strconv.FormatInt(epoch, 10)}}.Encode(), body)
	return err
}

func (f *fakeRemote) clusterTell(_ context.Context, t clusterMachine, tell clusteragent.Tell) (clusteragent.Status, error) {
	f.cluster.mu.Lock()
	err := f.cluster.reach(t)
	f.cluster.mu.Unlock()
	a := f.agents[t.Host]
	switch {
	case err != nil:
		return clusteragent.Status{}, err
	case a == nil:
		return clusteragent.Status{}, errNoAgent
	}
	return a.Tell(tell)
}

// sync is the script of clusterSync on the files of this server.
func (a *fakeAgent) sync(spec syncSpec) map[string]unitStatus {
	_ = os.WriteFile(a.dirs.Proxy, []byte(spec.Proxy), 0o644)
	units, _ := filepath.Glob(a.unit("*"))
	for _, u := range units {
		id := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(u), clusterPrefix), ".service")
		b, _ := os.ReadFile(filepath.Join(a.dirs.Agent, "taken", id))
		taken, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		if spec.Units[id] == "" && taken <= spec.Known[id] {
			_ = a.Stop(id, 0)
			_ = os.Remove(u)
			_ = os.RemoveAll(u + ".d")
		}
	}
	_ = os.MkdirAll(a.dirs.Secrets, 0o700)
	files, _ := filepath.Glob(a.dirs.Secrets + "/*.env")
	for _, f := range files {
		id := strings.TrimSuffix(filepath.Base(f), ".env")
		b, _ := os.ReadFile(filepath.Join(a.dirs.Agent, "taken", id))
		taken, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		if spec.Secrets[id] == "" && taken <= spec.Known[id] {
			_ = os.Remove(f)
		}
	}
	for id, env := range spec.Secrets {
		_ = os.WriteFile(filepath.Join(a.dirs.Secrets, id+".env"), []byte(env), 0o600)
	}
	st := map[string]unitStatus{}
	for id, unit := range spec.Units {
		old, _ := os.ReadFile(a.unit(id))
		if string(old) != unit {
			_ = os.WriteFile(a.unit(id), []byte(unit), 0o644)
		}
		if string(old) != unit || !a.Active(id) {
			_ = a.Start(id)
		}
		st[id] = unitStatus{Active: map[bool]string{true: "active", false: "inactive"}[a.Active(id)]}
	}
	return st
}

// ------------------------------------------------------------------- tests

func (w *agentWorld) lost(name string) core.IfLost {
	v, _ := w.at(name)
	if v.IfLost == nil {
		return core.IfLost{}
	}
	return *v.IfLost
}

// ready deploys and waits until db would go on elsewhere with a copy.
func (w *agentWorld) ready(t *testing.T) (db core.ClusterService, on string) {
	t.Helper()
	w.up("proj1")
	db, _ = w.at("db")
	if err := w.svc.SetFailover(context.Background(), db.ID, core.Failover{LossMinutes: readyLoss}); err != nil {
		t.Fatal(err)
	}
	w.isReady(t)
	return w.at("db")
}

func (w *agentWorld) isReady(t *testing.T) {
	t.Helper()
	// For a moment: a server that has just come back changes who votes.
	good := 0
	defer func() {
		if t.Failed() {
			t.Logf("db: %+v, web: %+v", w.lost("db"), w.lost("web"))
		}
	}()
	eventually(t, "db has a copy", func() bool {
		if good++; w.lost("db").Does != core.LostCopy || w.lost("web").Does != core.LostMoves {
			good = 0
		}
		return good > 40
	})
}

func (w *agentWorld) runsOn(id string) string {
	on := ""
	for h, a := range w.rem.agents {
		if a.Active(id) {
			on += h
		}
	}
	return on
}

func (w *agentWorld) hostOf(machineID string) string {
	return machineByID(w.view().Machines, machineID)
}

// A server dies while Galactus is away, and comes back while it still is.
func TestGuardWithoutGalactus(t *testing.T) {
	w := newAgentWorld(t, "a", "b", "c")
	db, on := w.ready(t)
	web, _ := w.at("web")
	if l := w.lost("db"); l.NeedsGalactus || l.LossMinutes != readyLoss || !strings.Contains(l.Text, "works without Galactus") {
		t.Errorf("%+v", l)
	}
	to := w.hostOf(w.lost("db").MachineID)
	// A new secret is with the one that would go on, and with nobody else.
	w.enter("proj1", map[string]string{"STRIPE_KEY": "sk live"})
	knows := func(h string) bool {
		b, _ := os.ReadFile(filepath.Join(w.rem.agents[h].dirs.Agent, "config.json"))
		var c clusteragent.Config
		_ = json.Unmarshal(b, &c)
		return slices.ContainsFunc(c.Services, func(s clusteragent.Service) bool {
			return s.ID == db.ID && strings.Contains(s.Env, "sk live") && strings.Contains(s.Unit, "EnvironmentFile=")
		})
	}
	eventually(t, "the secret is there", func() bool { return knows(to) })
	for h := range w.rem.agents {
		if h != to && knows(h) {
			t.Errorf("%s has the secrets of db for nothing", h)
		}
	}
	secrets := filepath.Join(w.rem.agents[to].dirs.Secrets, db.ID+".env")
	w.isReady(t)
	w.svc.Close()
	eventually(t, "db writes", func() bool { return w.rem.agents[on].count(db.ID) > 5 })
	w.rem.agents[on].crash()
	had := w.rem.agents[on].count(db.ID)
	eventually(t, "db goes on", func() bool { return w.runsOn(db.ID) == to && w.runsOn(web.ID) != "" })
	if got := w.rem.agents[to].count(db.ID); got == 0 || got > had+1000 {
		t.Errorf("it goes on with %d of %d", got, had)
	}
	if b, err := os.ReadFile(secrets); string(b) != "STRIPE_KEY=\"sk live\"\n" {
		t.Errorf("it runs without its secrets: %q %v", b, err)
	} else if fi, err := os.Stat(secrets); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("others can read them: %v %v", fi.Mode(), err)
	}
	w.rem.agents[on].boot()
	time.Sleep(time.Second)
	if got := w.runsOn(db.ID); got != to {
		t.Fatalf("after the return of its old server db runs on %q", got)
	}
	unit, _ := os.ReadFile(w.rem.agents[to].unit(db.ID))

	// Galactus is back: it records what has happened, and restarts nothing.
	w.start()
	eventually(t, "it is recorded", func() bool { v, m := w.at("db"); return m == to && v.Restored != nil })
	v, _ := w.at("db")
	if r := v.Restored; !r.Copy || r.Machine != on || r.Backup.IsZero() || v.Waiting {
		t.Errorf("%+v", r)
	}
	if now, _ := os.ReadFile(w.rem.agents[to].unit(db.ID)); string(now) != string(unit) {
		t.Errorf("the unit changed, which restarts it:\n%s\n%s", unit, now)
	}
	if b, _ := os.ReadFile(secrets); len(b) == 0 {
		t.Error("its secrets are gone")
	}
	eventually(t, "backups follow", func() bool { return w.scheduled(to, db.ID) })
	w.isReady(t)
	if w.runsOn(db.ID) != to || len(w.rem.restored) != 0 {
		t.Errorf("runs on %s, restored %v", w.runsOn(db.ID), w.rem.restored)
	}
	// And once more, with Galactus there.
	w.rem.agents[to].crash()
	eventually(t, "db goes on again", func() bool { v, m := w.at("db"); return m != to && !v.Waiting && w.runsOn(db.ID) == m })
}

// The servers stay ready to go on, whenever Galactus ends: also in the middle of
// a look, and while it chooses anew.
func TestGuardStaysArmed(t *testing.T) {
	w := newAgentWorld(t, "a", "b", "c")
	db, on := w.ready(t)
	armed := func(id string) bool {
		st, err := w.rem.agents[on].Tell(clusteragent.Tell{})
		return err == nil && st.Services[id].Epoch > 0 && st.Services[id].Closed < st.Services[id].Epoch
	}
	for i := range 40 {
		if i%4 == 3 {
			// A change makes it choose anew.
			if err := w.svc.SetFailover(context.Background(), db.ID, core.Failover{LossMinutes: readyLoss + i%8}); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(time.Duration(i) * 3 * time.Millisecond)
		w.svc.Close()
		if !armed(db.ID) {
			t.Fatalf("round %d: nobody would go on with db", i)
		}
		w.start()
	}
}

// A server that dies between two questions of a look is not one with nothing to
// go on with.
func TestGuardDiesDuringALook(t *testing.T) {
	w := newAgentWorld(t, "a", "b", "c")
	db, on := w.ready(t)
	ctx := context.Background()
	w.svc.Close()
	w.rem.agents[on].crash()
	g, err := w.svc.guards(ctx, db.ClusterID)
	if err != nil || !g[db.ID].live() {
		t.Fatalf("%+v %v", g[db.ID], err)
	}
	ms, svcs, err := w.svc.clusterRecords(ctx, db.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	// It has answered, and then was not there to be told what it runs.
	w.svc.arm(ctx, db.ClusterID, ms, slices.DeleteFunc(slices.Clone(ms), func(m clusterMachine) bool { return m.Host == on }), svcs)
	if now, err := w.svc.guards(ctx, db.ClusterID); err != nil || now[db.ID].Epoch != g[db.ID].Epoch || now[db.ID].State != guardOn {
		t.Errorf("%+v became %+v, %v", g[db.ID], now[db.ID], err)
	}
}

// Nor does a moment in which Galactus does not reach the others end that.
func TestGuardSilentForAMoment(t *testing.T) {
	w := newAgentWorld(t, "a", "b")
	db, on := w.ready(t)
	epoch := func() int64 {
		g, err := w.svc.guards(context.Background(), db.ClusterID)
		if err != nil || !g[db.ID].live() {
			t.Fatalf("%+v %v", g[db.ID], err)
		}
		return g[db.ID].Epoch
	}
	was := epoch()
	w.set(func(c *fakeCluster) { c.down[other(on)] = true })
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if now := epoch(); now != was {
			t.Fatalf("epoch %d became %d", was, now)
		}
	}
	w.set(func(c *fakeCluster) { c.down[other(on)] = false })
	w.isReady(t)
	if now := epoch(); now != was {
		t.Errorf("epoch %d became %d", was, now)
	}
}

// With two servers Galactus decides with them.
func TestGuardOfTwo(t *testing.T) {
	w := newAgentWorld(t, "a", "b")
	db, on := w.ready(t)
	if l := w.lost("db"); !l.NeedsGalactus || !strings.Contains(l.Text, "needs Galactus") {
		t.Errorf("%+v", l)
	}
	// It goes on for longer than a lease, also while something else holds the
	// cluster.
	unlock, err := w.svc.lockCluster(context.Background(), db.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	w.rem.agents[other(on)].crash()
	time.Sleep(3 * time.Second)
	if w.runsOn(db.ID) != on {
		t.Error("it stopped although Galactus is there")
	}
	w.rem.agents[other(on)].boot()
	unlock()
	w.isReady(t)
	w.rem.agents[on].crash()
	eventually(t, "db goes on", func() bool { v, m := w.at("db"); return m == other(on) && !v.Waiting && w.runsOn(db.ID) == m })
	w.rem.agents[on].boot()
	w.isReady(t)
	if w.runsOn(db.ID) != other(on) {
		t.Error("the old server took it back")
	}
}

// A server that is only cut off from the others stops what one of them runs.
func TestGuardCutOff(t *testing.T) {
	w := newAgentWorld(t, "a", "b", "c")
	db, on := w.ready(t)
	w.mu.Lock()
	w.cut[on] = true
	w.mu.Unlock()
	why := ""
	eventually(t, "db goes on", func() bool {
		v, m := w.at("db")
		if v.Halted != "" && v.IfLost == nil && m == on {
			why = v.Halted
		}
		return m != on && w.runsOn(db.ID) == m && v.Halted == ""
	})
	// Nobody should look for the fault in the app meanwhile.
	if !strings.Contains(why, "does not reach enough of the other servers") {
		t.Errorf("why it stopped there: %q", why)
	}
}

// Whatever Galactus does with a service, no server takes it over meanwhile, and
// the agent does not start again what Galactus stopped.
func TestGuardAndChanges(t *testing.T) {
	ctx := context.Background()
	w := newAgentWorld(t, "a", "b", "c")
	db, on := w.ready(t)
	w.commit(map[string]string{"again": "x"}, "again")
	if d := w.up("proj1"); d.State != core.DeployLive {
		t.Fatal(w.log(d.ID))
	}
	w.isReady(t)
	had := w.rem.agents[on].count(db.ID)
	if err := w.svc.MoveService(ctx, db.ID, core.MoveRequest{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "db moves", func() bool { v, m := w.at("db"); return m != on && !v.Moving })
	v, to := w.at("db")
	if v.MoveError != "" || v.Restored != nil || w.rem.agents[to].count(db.ID) < had {
		t.Errorf("%+v, %d of %d", v, w.rem.agents[to].count(db.ID), had)
	}
	w.isReady(t)
	if w.runsOn(db.ID) != to {
		t.Errorf("runs on %q", w.runsOn(db.ID))
	}
	if err := w.svc.SetFailover(ctx, db.ID, core.Failover{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "it waits", func() bool { return w.lost("db").Does == core.LostWaits })
	time.Sleep(2500 * time.Millisecond)
	if w.runsOn(db.ID) != to {
		t.Error("it stopped although nobody watches it any more")
	}
	w.rem.agents[to].crash()
	eventually(t, "it is lost", func() bool { v, _ := w.at("db"); return v.Waiting })
	time.Sleep(3 * time.Second)
	if got := w.runsOn(db.ID); got != "" {
		t.Errorf("it was to wait and runs on %q", got)
	}
	w.rem.agents[to].boot()
	eventually(t, "it is back", func() bool { return w.runsOn(db.ID) == to })
	if err := w.svc.RemoveService(ctx, db.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if got := w.runsOn(db.ID); got != "" {
		t.Errorf("removed, and runs on %q", got)
	}
}

// While its standby cannot be asked whether it has it, a service is not moved,
// unless so many others refuse the standby that it cannot have it.
func TestGuardUnknown(t *testing.T) {
	ctx := context.Background()
	w := newAgentWorld(t, "a", "b", "c")
	db, on := w.ready(t)
	gs, err := w.svc.guards(ctx, db.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	standby := w.hostOf(gs[db.ID].Standby)
	third := strings.Trim("abc", on+standby)
	if third = strings.NewReplacer(on, "", standby, "").Replace("abc"); len(third) != 1 {
		t.Fatal(on, standby)
	}
	ms, svcs, err := w.svc.clusterRecords(ctx, db.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := w.svc.lockCluster(ctx, db.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	w.set(func(c *fakeCluster) { c.down[standby], c.down[third] = true, true })
	if err := w.svc.suspend(ctx, ms, svcs, db.ID); !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), "cannot be asked") {
		t.Errorf("nobody can be asked: %v", err)
	}
	w.set(func(c *fakeCluster) { c.down[third] = false })
	if err := w.svc.suspend(ctx, ms, svcs, db.ID); err != nil {
		t.Errorf("the third refuses it: %v", err)
	}
	unlock()
	w.set(func(c *fakeCluster) { c.down[standby] = false })
	w.isReady(t)
}

// What the page says when nothing goes on by itself.
func TestIfLost(t *testing.T) {
	ctx := context.Background()
	w := newAgentWorld(t, "a")
	w.up("proj1")
	db, _ := w.at("db")
	if err := w.svc.SetFailover(ctx, db.ID, core.Failover{LossMinutes: 1}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"db", "web"} {
		if l := w.lost(n); l.Does != core.LostWaits || !strings.Contains(l.Text, "no other server") {
			t.Errorf("%s alone: %+v", n, l)
		}
	}
	for _, f := range []core.Failover{{Minutes: 5, LossMinutes: 5}, {LossMinutes: -1}, {LossMinutes: 5000}} {
		if err := w.svc.SetFailover(ctx, db.ID, f); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v: %v", f, err)
		}
	}
	// Without agents things are as they were.
	o := newClusterWorld(t, 10*time.Millisecond, "a", "b")
	o.up("proj1")
	at := func(name string) core.IfLost { v, _ := o.at(name); return *v.IfLost }
	if l := at("web"); l.Does != core.LostMoves || !l.NeedsGalactus {
		t.Errorf("%+v", l)
	}
	if l := at("db"); l.Does != core.LostWaits {
		t.Errorf("%+v", l)
	}
	db, _ = o.at("db")
	if err := o.svc.SetFailover(ctx, db.ID, core.Failover{Minutes: 15}); err != nil {
		t.Fatal(err)
	}
	if l := at("db"); l.Does != core.LostWaits || !strings.Contains(l.Text, "no backup") {
		t.Errorf("%+v", l)
	}
	if _, err := o.svc.Backup(ctx, "proj1", "main", ""); err != nil {
		t.Fatal(err)
	}
	if l := at("db"); l.Does != core.LostBackup || l.AfterMinutes != 15 {
		t.Errorf("%+v", l)
	}
}
