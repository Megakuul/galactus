package deploy

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func (w *world) cancel(id string) core.Deployment {
	w.t.Helper()
	d, err := w.svc.Cancel(context.Background(), id)
	if err != nil {
		w.t.Fatalf("Cancel: %v\n%s", err, w.log(id))
	}
	if !d.Canceling || terminal(d.State) {
		w.t.Errorf("Cancel returned %+v", d)
	}
	return w.wait(id)
}

func wantCanceled(t *testing.T, d core.Deployment, outcome string, parts ...string) {
	t.Helper()
	if d.State != core.DeployCanceled || d.Outcome != outcome || d.Canceling || d.EndedAt.IsZero() {
		t.Errorf("%+v, want canceled and %s", d, outcome)
	}
	for _, p := range parts {
		if !strings.Contains(d.Error, p) {
			t.Errorf("error %q lacks %q", d.Error, p)
		}
	}
}

func TestCancelBuild(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.set(func(c *fakeCluster) { c.block = make(chan struct{}) })
	d := w.begin(core.DeployRequest{})
	eventually(t, "building", func() bool { return w.record(d.ID).State == core.DeployBuilding })
	wantCanceled(t, w.cancel(d.ID), outcomeUnchanged, "canceled while building", "nothing was changed")
	if len(w.view().Services) != 0 {
		t.Errorf("recorded: %+v", w.view().Services)
	}
	if _, err := w.svc.Cancel(context.Background(), d.ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("canceling an ended deployment: %v", err)
	}
	if _, err := w.svc.Cancel(context.Background(), "nope"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("canceling nothing: %v", err)
	}
	audit, _ := w.svc.Audit(context.Background(), w.id, 0)
	if audit[0].Action != "cancel" || !strings.HasPrefix(audit[1].Result, "canceled") {
		t.Errorf("audit: %+v", audit[:2])
	}
	w.set(func(c *fakeCluster) { c.block = nil })
	if d := w.deploy(core.DeployRequest{}); d.State != core.DeployLive {
		t.Errorf("the cluster is not usable afterwards: %+v", d)
	}
}

func TestCancelSaysWhatItCouldNotStop(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.rem.set(func(f *fakeRemote) { f.stopErr = errConn })
	w.set(func(c *fakeCluster) { c.block = make(chan struct{}) })
	d := w.begin(core.DeployRequest{})
	eventually(t, "building", func() bool { return w.record(d.ID).State == core.DeployBuilding })
	wantCanceled(t, w.cancel(d.ID), outcomeUnchanged, "may still be running on a")
}

// Once the new version is recorded it is too late, and until then it is not:
// whatever the moment, the answer of Cancel and the end of the deployment
// agree.
func TestCancelAnyMoment(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.up("proj1")
	ends := map[core.DeploymentState]int{}
	for i := range 40 {
		before, _ := w.at("web")
		commit := w.commit(map[string]string{"n": strings.Repeat("x", i+1)}, "next")
		d := w.begin(core.DeployRequest{})
		time.Sleep(time.Duration(i) * 500 * time.Microsecond)
		_, err := w.svc.Cancel(context.Background(), d.ID)
		got := w.wait(d.ID)
		ends[got.State]++
		now, _ := w.at("web")
		switch {
		case err == nil && got.State == core.DeployCanceled && now.Commit == before.Commit:
		case errors.Is(err, core.ErrConflict) && got.State == core.DeployLive && now.Commit == commit:
		default:
			t.Fatalf("Cancel said %v, but it ended %+v with %s\n%s", err, got, now.Commit, w.log(d.ID))
		}
	}
	t.Log(ends)
}

func TestCancelThenRestart(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.set(func(c *fakeCluster) { c.block = make(chan struct{}) })
	d := w.begin(core.DeployRequest{})
	eventually(t, "building", func() bool { return w.record(d.ID).State == core.DeployBuilding })
	w.svc.Close()
	rec := w.record(d.ID)
	rec.Canceling = true
	if err := kvPutJSON(context.Background(), w.kv, nsDeployments, d.ID, &rec); err != nil {
		t.Fatal(err)
	}
	w.start()
	wantCanceled(t, w.wait(d.ID), outcomeUnchanged, "canceled", "galactusd restarted")
}

// The click arrives, the answer does not: it is sent again to the next one.
func TestCancelAskedAgain(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.set(func(c *fakeCluster) { c.block = make(chan struct{}) })
	d := w.begin(core.DeployRequest{})
	eventually(t, "building", func() bool { return w.record(d.ID).State == core.DeployBuilding })
	ctx := core.WithRequestKey(context.Background(), "k")
	w.svc.Close() // before the click
	w.start()
	eventually(t, "building again", func() bool { return w.record(d.ID).State == core.DeployBuilding })
	if _, err := w.svc.Cancel(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	w.svc.Close() // right after it
	w.start()
	if _, err := w.svc.Cancel(ctx, d.ID); err != nil {
		t.Errorf("again: %v", err)
	}
	if got := w.wait(d.ID); got.State != core.DeployCanceled {
		t.Errorf("%+v", got)
	}
	if _, err := w.svc.Cancel(ctx, d.ID); err != nil {
		t.Errorf("when it is over: %v", err)
	}
}

func TestCancelCluster(t *testing.T) {
	w := newClusterWorld(t, 0, "a", "b")
	w.up("proj1")
	before := w.view().Services
	same := func() {
		t.Helper()
		for i, v := range w.view().Services {
			if v.StorePath != before[i].StorePath || v.Commit != before[i].Commit {
				t.Errorf("recorded: %+v", v)
			}
		}
	}
	w.commit(map[string]string{"x": "2"}, "second")
	w.set(func(c *fakeCluster) { c.block = make(chan struct{}) })
	d := w.begin(core.DeployRequest{})
	eventually(t, "building", func() bool { return w.record(d.ID).State == core.DeployBuilding })
	wantCanceled(t, w.cancel(d.ID), outcomeUnchanged, "canceled while building")
	if w.rem.called("stop") != 2 {
		t.Errorf("stopped on %d machines", w.rem.called("stop"))
	}
	same()

	commit := w.commit(map[string]string{"x": "3"}, "third")
	w.set(func(c *fakeCluster) { c.block = nil; c.slow = fakePackage("web", commit) })
	d = w.begin(core.DeployRequest{})
	eventually(t, "the health check", func() bool {
		w.rem.cluster.mu.Lock()
		defer w.rem.cluster.mu.Unlock()
		return w.rem.cluster.checking
	})
	wantCanceled(t, w.cancel(d.ID), outcomeReverted, "canceled; what ran before runs again")
	same()
	w.set(func(c *fakeCluster) {
		for h, spec := range c.specs {
			for _, u := range spec.Units {
				if strings.Contains(u, commit[:6]) {
					t.Errorf("%s still runs the canceled version", h)
				}
			}
		}
	})
}

// The real scripts over the real ssh client: the command a cut connection
// leaves behind is found and ended, its script cleans up, and nothing else is
// touched.
func TestStopShell(t *testing.T) {
	if _, err := os.Stat("/proc/self/environ"); err != nil {
		t.Skip("no /proc")
	}
	w := newSSHWorld(t)
	tg := w.pinned(t)
	dir := t.TempDir()
	path := func(n string) string { return filepath.Join(dir, n) }
	other := exec.Command("sleep", "60")
	other.Env = append(os.Environ(), markVar+"=dep12")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { other.Process.Kill(); other.Wait() }()

	ctx, cancel := context.WithCancel(withMark(context.Background(), "dep1"))
	done := make(chan error, 1)
	go func() {
		done <- w.rem.script(ctx, tg, "work", `set -e
trap 'echo x > '`+shellQuote(path("cleaned"))+` EXIT
echo x > `+shellQuote(path("started"))+`
setsid -w sleep 60
echo x > `+shellQuote(path("went-on"))+`
`, false, nil, io.Discard, io.Discard)
	}()
	exists := func(n string) bool { _, err := os.Stat(path(n)); return err == nil }
	eventually(t, "the start", func() bool { return exists("started") })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if exists("cleaned") {
		t.Error("the command ended with the connection: this test shows nothing")
	}
	// A move and a restore stop what a try before left under their own mark.
	if err := w.rem.stop(withMark(context.Background(), "dep1"), tg, "dep1", io.Discard); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the clean-up", func() bool { return exists("cleaned") })
	if exists("went-on") {
		t.Error("the script went on")
	}
	if err := other.Process.Signal(syscall.Signal(0)); err != nil {
		t.Errorf("a command of another deployment was ended: %v", err)
	}
}
