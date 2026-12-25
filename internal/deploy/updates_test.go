package deploy

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func (w *clusterWorld) says(host string, r machineReport) {
	w.set(func(c *fakeCluster) { c.updates[host] = r })
}

func (w *clusterWorld) setups() (l []string) {
	w.set(func(c *fakeCluster) { l = slices.Clone(c.setups) })
	return l
}

// round is what the loop does, one time.
func (w *clusterWorld) round() {
	w.svc.look()
	w.svc.setUpUpdates()
}

func (w *clusterWorld) started(want ...string) {
	w.t.Helper()
	w.round()
	w.round()
	if got := w.setups(); !slices.Equal(got, want) {
		w.t.Fatalf("started on %q, not %q", got, want)
	}
}

// One server after the other, over all clusters, and by itself.
func TestUpdatesAreSetUp(t *testing.T) {
	w := newClusterWorld(t, 0, "a", "b", "off", "own", "on")
	w.create("other")
	w.join("other", "z")
	off := machineReport{update: core.SystemUpdateOff}
	for _, h := range []string{"a", "b", "z"} {
		w.says(h, off)
	}
	w.says("off", machineReport{update: core.SystemUpdateDisabled})
	w.says("own", machineReport{update: core.SystemUpdateManual})

	h := hold{w.id, "proj1"}
	if err := w.svc.acquire(h, "a deployment"); err != nil {
		t.Fatal(err)
	}
	w.set(func(c *fakeCluster) { c.down["z"] = true })
	w.started() // a deployment in the one, no answer in the other
	w.svc.release(h)
	w.set(func(c *fakeCluster) { delete(c.down, "z") })

	w.started("a false")
	if m := w.machine("a"); m.Update != core.SystemUpdateSetup {
		t.Errorf("%+v", m)
	}
	if err := w.svc.SetUpUpdates(context.Background(), w.machine("b").ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("two at a time: %v", err)
	}
	// Silent in the middle of it, also over a restart of galactusd: the others wait.
	w.set(func(c *fakeCluster) { c.down["a"] = true })
	w.started("a false")
	w.svc.Close()
	w.start()
	w.started("a false")
	w.set(func(c *fakeCluster) { delete(c.down, "a") })
	w.started("a false")

	w.says("a", machineReport{update: core.SystemUpdateOn})
	w.started("a false", "b false")
	audit, err := w.svc.Audit(context.Background(), w.id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(audit, func(e core.AuditEntry) bool { return e.Detail == "a" && e.Action == "turn on updates" }); i < 0 || audit[i].Result != "done" {
		t.Errorf("audit: %+v", audit)
	}

	// It is taken back there: no other server until it works.
	back := machineReport{update: core.SystemUpdateSetupFailed, updateDetail: "SSH does not answer", updateBack: true, updateRetry: time.Now().Add(time.Hour)}
	w.says("b", back)
	w.started("a false", "b false")
	if m := w.machine("b"); m.UpdateDetail != "SSH does not answer" || m.UpdateRetryAt.IsZero() {
		t.Errorf("%+v", m)
	}
	if m := w.viewOf("other").Machines[0]; m.Update != core.SystemUpdateOff || !strings.Contains(m.UpdateDetail, "works on b") {
		t.Errorf("%+v", m)
	}
	// By itself when it is time, or when somebody asks.
	back.updateRetry = time.Now().Add(-time.Second)
	w.says("b", back)
	w.started("a false", "b false", "b false")
	back.updateRetry = time.Now().Add(time.Hour)
	w.says("b", back)
	w.round()
	if err := w.svc.SetUpUpdates(context.Background(), w.machine("b").ID); err != nil {
		t.Fatal(err)
	}
	w.started("a false", "b false", "b false", "b true")
	// A later attempt that fails for another reason does not free the others,
	// nor does a silent server, also over a restart of galactusd.
	w.says("b", machineReport{update: core.SystemUpdateSetupFailed, updateDetail: "GitHub does not answer", updateBack: true, updateRetry: time.Now().Add(time.Hour)})
	w.started("a false", "b false", "b false", "b true")
	w.set(func(c *fakeCluster) { c.down["b"] = true })
	w.svc.Close()
	w.start()
	w.started("a false", "b false", "b false", "b true")
	if m := w.viewOf("other").Machines[0]; !strings.Contains(m.UpdateDetail, "works on b") {
		t.Errorf("%+v", m)
	}
	w.set(func(c *fakeCluster) { delete(c.down, "b") })
	w.started("a false", "b false", "b false", "b true")
	// Any other failure holds up nobody else.
	w.says("b", machineReport{update: core.SystemUpdateSetupFailed, updateDetail: "no space", updateRetry: time.Now().Add(time.Hour)})
	w.started("a false", "b false", "b false", "b true", "z false")
	w.says("z", machineReport{update: core.SystemUpdateRestart})
	w.started("a false", "b false", "b false", "b true", "z false")
	for _, name := range []string{"on", "off", "own"} {
		if err := w.svc.SetUpUpdates(context.Background(), w.machine(name).ID); !errors.Is(err, core.ErrConflict) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := w.svc.SetUpUpdates(context.Background(), "nope"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("no such machine: %v", err)
	}
}

// What a machine says, from the files that updates.sh leaves there.
func TestUpdatesReport(t *testing.T) {
	w := newSSHWorld(t)
	dir := t.TempDir()
	w.rem.cluster = clusterDirs{filepath.Join(dir, "base"), filepath.Join(dir, "units"), filepath.Join(dir, "state"), filepath.Join(dir, "update"), filepath.Join(dir, "flake"), dir}
	bin := filepath.Join(dir, "bin")
	for _, d := range []string{bin, w.rem.cluster.update, w.rem.cluster.flake} {
		os.MkdirAll(d, 0o755)
	}
	write := func(path, text string, age time.Duration) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		os.Chtimes(path, at, at)
	}
	write(filepath.Join(bin, "systemctl"), "#!/bin/sh\ncase \"$*\" in *LoadState*) cat '"+dir+"/timer' ;; *setup*) cat '"+dir+"/setup' ;; *show*) echo active ;; esac\n", 0)
	write(filepath.Join(bin, "systemd-run"), "#!/bin/sh\necho \"$*\" >> '"+dir+"/ran'\n", 0)
	write(filepath.Join(bin, "readlink"), "#!/bin/sh\necho the same kernel\n", 0)
	// Held as long as there is a file "locked".
	write(filepath.Join(bin, "flock"), "#!/bin/sh\n[ ! -e '"+dir+"/locked' ] || exit 9\n", 0)
	write(filepath.Join(w.rem.cluster.update, "setup.lock"), "", 0)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	flake := filepath.Join(w.rem.cluster.flake, "flake.nix")
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(w.rem.cluster.flake, old, old)
	tg := w.pinned(t)
	state := filepath.Join(w.rem.cluster.update, "setup.state")
	for _, c := range []struct {
		name, timer, unit, state string
		edited                   bool // the flake, since
		locked                   bool
		bad                      bool // a version was taken back
		want                     machineReport
	}{
		{name: "new", timer: "not-found", want: machineReport{update: core.SystemUpdateOff}},
		{name: "systemd restarts itself at work", locked: true, state: "running\nswitches\n0\n", want: machineReport{update: core.SystemUpdateSetup, updateDetail: "switches"}},
		{name: "systemd restarts itself", state: "running\nswitches\n0\n"},
		{name: "at work", unit: "active", state: "running\nbuilds\n0\n", want: machineReport{update: core.SystemUpdateSetup, updateDetail: "builds"}},
		{name: "at work, the timer is there already", timer: "loaded", unit: "active", state: "running\nswitches\n0\n", want: machineReport{update: core.SystemUpdateSetup, updateDetail: "switches"}},
		{name: "off", timer: "not-found", state: "disabled\n\n0\n", want: machineReport{update: core.SystemUpdateDisabled}},
		{name: "off, but not any more", timer: "not-found", state: "disabled\n\n0\n", edited: true, want: machineReport{update: core.SystemUpdateOff}},
		{name: "own", timer: "not-found", state: "own\nnot ours\n0\n", want: machineReport{update: core.SystemUpdateManual, updateDetail: "not ours"}},
		{name: "retry", timer: "not-found", state: "retry\nno space = bad\n1700000000\n", want: machineReport{update: core.SystemUpdateSetupFailed, updateDetail: "no space = bad", updateRetry: time.Unix(1700000000, 0).UTC()}},
		{name: "back", bad: true, timer: "not-found", state: "back\ntaken back\n1700000000\n", want: machineReport{update: core.SystemUpdateSetupFailed, updateDetail: "taken back", updateRetry: time.Unix(1700000000, 0).UTC(), updateBack: true}},
		{name: "back, then no network", bad: true, timer: "not-found", state: "retry\nno network\n1700000000\n", want: machineReport{update: core.SystemUpdateSetupFailed, updateDetail: "no network", updateRetry: time.Unix(1700000000, 0).UTC(), updateBack: true}},
		{name: "back, then edited", bad: true, timer: "not-found", state: "back\ntaken back\n1700000000\n", edited: true, want: machineReport{update: core.SystemUpdateOff, updateBack: true}},
		{name: "back, at work again", bad: true, unit: "active", state: "running\nbuilds\n0\n", want: machineReport{update: core.SystemUpdateSetup, updateDetail: "builds", updateBack: true}},
		{name: "done", timer: "loaded", state: "running\n\n0\n", want: machineReport{update: core.SystemUpdateOn}},
		{name: "masked", timer: "masked", want: machineReport{update: core.SystemUpdateDisabled}},
	} {
		write(filepath.Join(dir, "timer"), c.timer+"\n", 0)
		write(filepath.Join(dir, "setup"), c.unit+"\n", 0)
		os.Remove(filepath.Join(dir, "locked"))
		if c.locked {
			write(filepath.Join(dir, "locked"), "", 0)
		}
		os.Remove(state)
		os.Remove(filepath.Join(w.rem.cluster.update, "setup.failed"))
		if c.bad {
			write(filepath.Join(w.rem.cluster.update, "setup.failed"), "x\n", 0)
		}
		if c.state != "" {
			write(state, c.state, time.Hour)
		}
		age := 24 * time.Hour
		if c.edited {
			age = time.Minute
		}
		write(flake, "{}", age)
		os.Chtimes(w.rem.cluster.flake, old, old)
		got, err := w.rem.clusterSync(context.Background(), tg, syncSpec{}, io.Discard)
		got.units = nil
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, not %+v (%v)", c.name, got, c.want, err)
		}
	}
	write(filepath.Join(dir, "timer"), "not-found\n", 0)
	write(state, "running\nbuilds\n0\n", time.Minute)
	if got, err := w.rem.clusterSync(context.Background(), tg, syncSpec{}, io.Discard); err != nil || got.update != core.SystemUpdateSetupFailed || !strings.Contains(got.updateDetail, "cut off") || !got.updateRetry.After(time.Now()) {
		t.Errorf("cut off: %+v %v", got, err)
	}

	failed := filepath.Join(w.rem.cluster.update, "failed")
	write(failed, "x", 0)
	for _, again := range []bool{false, true} {
		if err := w.rem.clusterUpdates(context.Background(), tg, again); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(failed); (err == nil) == again {
			t.Errorf("again %t: the version that failed is known: %t", again, err == nil)
		}
	}
	ran, _ := os.ReadFile(filepath.Join(dir, "ran"))
	if n := strings.Count(string(ran), "--unit galactus-machine-setup"); n != 2 {
		t.Errorf("started %d times:\n%s", n, ran)
	}
	program := filepath.Join(w.rem.cluster.update, "setup.sh")
	if out, err := exec.Command("bash", "-n", program).CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
	write(filepath.Join(dir, "setup"), "active\n", 0)
	if err := w.rem.clusterUpdates(context.Background(), tg, false); err != nil {
		t.Fatal(err)
	}
	if now, _ := os.ReadFile(filepath.Join(dir, "ran")); len(now) != len(ran) {
		t.Error("started while it runs")
	}
}

// Every way updates.sh can end, with stand-ins for Nix and systemd and for the
// update program of the new version (whose own test is checks.machine-update).
func TestUpdatesScript(t *testing.T) {
	dir := t.TempDir()
	bin, m, flake, seen := filepath.Join(dir, "bin"), filepath.Join(dir, "update"), filepath.Join(dir, "flake"), filepath.Join(dir, "seen")
	for _, d := range []string{bin, m, flake} {
		os.MkdirAll(d, 0o755)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	stub := func(name, script string) { write(filepath.Join(bin, name), "#!"+bash+"\n"+script+"\n") }
	stub("flock", "true")
	stub("choom", `shift 3; exec "$@"`)
	stub("sleep", `echo sleep >> "$D/calls"; rm -f "$D/busy"; touch "$D/seen"`)
	stub("pgrep", `[ -e "$D/busy" ]`)
	stub("systemctl", `case "$*" in *LoadState*) [ -e "$D/timer" ] && echo loaded || echo not-found ;; *) echo inactive ;; esac`)
	stub("nix", `echo "$1" >> "$D/calls"
if [ "${FAIL:-}" = "$1" ]; then printf 'error:\n       … while doing it\n\n       error: %s\n' "${SAY:-it broke}" >&2; exit "${CODE:-1}"; fi
case "$1" in
flake) echo "$VERSION" > "$D/update/setup/flake/flake.lock" ;;
eval) echo "${ENABLED:-true}" ;;
build) d="$3/etc/systemd/system"; mkdir -p "$d"; echo "ExecStart=$D/program" > "$d/galactus-machine-update.service" ;;
esac`)
	write(filepath.Join(dir, "program"), "#!"+bash+`
echo "program $GALACTUS_NO_RESTART" >> "$D/calls"
case "$NIX_CONFIG" in *flakes*) ;; *) echo "error: no flakes"; exit 1 ;; esac
case "$END" in
good) touch "$D/timer" ;;
later) if [ -e "$D/waited" ]; then touch "$D/timer"; else touch "$D/waited" "$D/update/postponed"; fi ;;
back) echo 'the new version does not work here: SSH does not answer; going back'; touch "$D/update/failed"; exit 1 ;;
cut) kill -9 $PPID; exit 1 ;;
sick) echo 'the new version does not work here; going back'; exit 1 ;;
*) echo "cannot ask for a new version"; exit 1 ;;
esac
`)
	run := func(env ...string) (state []string, calls string) {
		t.Helper()
		os.Remove(filepath.Join(dir, "calls"))
		c := exec.Command(bash, "-s")
		c.Stdin = strings.NewReader("M=" + shellQuote(m) + "\nflake=" + shellQuote(flake) + "\nseen=" + shellQuote(seen) + "\n" + updatesScript)
		c.Env = append(append(os.Environ(), "D="+dir, "PATH="+bin+":"+os.Getenv("PATH"), "VERSION=one"), env...)
		cut := slices.Contains(env, "END=cut")
		if out, err := c.CombinedOutput(); err != nil != cut {
			t.Fatalf("%v: %v\n%s", env, err, out)
		}
		b, _ := os.ReadFile(filepath.Join(m, "setup.state"))
		said, _ := os.ReadFile(filepath.Join(dir, "calls"))
		if _, err := os.Stat(filepath.Join(m, "setup")); err == nil && !cut {
			t.Errorf("%v: it left its files", env)
		}
		if lock, _ := os.ReadFile(filepath.Join(flake, "flake.lock")); string(lock) != "old" && string(lock) != "" {
			t.Errorf("%v: it changed the user's flake", env)
		}
		return strings.Split(string(b), "\n"), strings.Join(strings.Fields(string(said)), " ")
	}
	check := func(word, reason, calls string, env ...string) {
		t.Helper()
		state, called := run(env...)
		if state[0] != word || len(state) > 1 && !strings.Contains(state[1], reason) || called != calls {
			t.Errorf("%v: %q after %q, not %s: %s after %q", env, state, called, word, reason, calls)
		}
		if word == "retry" || word == "back" {
			if n, _ := strconv.ParseInt(state[2], 10, 64); n < time.Now().Unix()+3000 {
				t.Errorf("%v: tried again at %q", env, state[2])
			}
		}
	}
	check("own", "not the one", "")
	write(filepath.Join(flake, "flake.nix"), "galactus.lib.clusterMachine")
	write(filepath.Join(flake, "flake.lock"), "old")
	write(seen, "")
	check("disabled", "", "flake eval", "ENABLED=false")
	check("retry", "cannot be fetched: it broke", "flake", "FAIL=flake")
	check("retry", "has no automatic updates", "flake eval", "FAIL=eval", "SAY=attribute 'autoUpdate' missing")
	check("retry", "cannot be read: it broke", "flake eval", "FAIL=eval")
	check("retry", "does not build: it broke", "flake eval build", "FAIL=build")
	check("retry", "ran out of memory while building", "flake eval build", "FAIL=build", "CODE=137")
	check("retry", "No space left on device", "flake eval build", "FAIL=build", "SAY=writing: No space left on device")
	check("retry", "cannot ask", "flake eval build program 1", "END=")
	bad := func(want bool) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(m, "setup.failed")); (err == nil) != want {
			t.Errorf("holds up the others: %t, not %t", err == nil, want)
		}
	}
	bad(false)
	check("back", "not well with the one before", "flake eval build program 1", "END=sick")
	check("back", "taken back: SSH does not answer", "flake eval build program 1", "END=back")
	check("back", "taken back: SSH does not answer", "flake", "END=back") // not the same again
	// The reason outlasts another failure, and so does the hold.
	check("retry", "cannot be fetched", "flake", "FAIL=flake")
	bad(true)
	check("back", "taken back: SSH does not answer", "flake", "END=back")
	// Somebody asks for it; that also outlasts one.
	write(filepath.Join(m, "setup.again"), "")
	check("retry", "cannot be fetched", "flake", "FAIL=flake")
	check("back", "taken back: SSH does not answer", "flake eval build program 1", "END=back")
	check("retry", "cannot ask", "flake eval build program 1", "END=", "VERSION=other")
	bad(true)
	// A server that ends in the middle of the switch holds up the others, too.
	check("disabled", "", "flake eval", "ENABLED=false", "VERSION=other")
	bad(false)
	check("running", "switches", "flake eval build program 1", "END=cut")
	bad(true)
	os.Remove(filepath.Join(m, "failed"))
	write(filepath.Join(dir, "busy"), "")
	os.Remove(seen)
	check("", "", "sleep flake eval build program 1 sleep program 1", "END=later", "VERSION=two")
	for _, left := range []string{"setup.failed", "setup.state", "postponed"} {
		if _, err := os.Stat(filepath.Join(m, left)); err == nil {
			t.Errorf("left: %s", left)
		}
	}
}
