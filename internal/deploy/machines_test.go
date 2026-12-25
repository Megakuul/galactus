package deploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

const testFingerprint = "SHA256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU"

// fakeInstaller stands in for nix/install-machine.sh: it writes down how it
// was called and does what the host is called.
const fakeInstaller = `#!/bin/sh
printf '%s\n' "$@" >>"$0.args"
echo "agent=$SSH_AUTH_SOCK token=$GALACTUS_ENROL_TOKEN" >>"$0.env"
case "$*" in
*--look*)
	case $1 in *@closed) echo "ssh: no route" >&2; echo "install-fleet-machine: cannot log in to $1" >&2; exit 1 ;; esac
	echo '{"system":"x86_64-linux","name":"rescue","host_key":"` + testFingerprint + `","disks":[{"path":"/dev/sda","size":"20GB","model":"X"}]}' ;;
*)
	echo "using $GALACTUS_ENROL_TOKEN"
	while [ ! -e "$0.go" ] && [ ! -e "$0.go-${1#*@}" ]; do [ -e "$0" ] || exit 1; sleep 0.05; done
	case $1 in *@bad) echo "install-fleet-machine: it broke" >&2; exit 1 ;; esac
	echo connected ;;
esac
`

func machineWorld(t *testing.T) (w *world, prog string, key core.SSHKey) {
	t.Helper()
	w = newWorld(t)
	w.svc.Close()
	w.cfg.NodeURL = "https://galactus.example.org:8421"
	w.cfg.NodeHelperFlake = "github:megakuul/galactus"
	w.start()
	prog = filepath.Join(t.TempDir(), "installer")
	if err := os.WriteFile(prog, []byte(fakeInstaller), 0o755); err != nil {
		t.Fatal(err)
	}
	w.svc.installer = prog
	key, err := w.svc.GenerateKey(context.Background(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	return w, prog, key
}

func TestMachineInstall(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/run/agent")
	w, prog, key := machineWorld(t)
	ctx := context.Background()
	login := core.MachineLogin{Host: "192.0.2.7", KeyID: key.ID}

	f, err := w.svc.LookAtMachine(ctx, login)
	if err != nil || f.Name != "rescue" || f.HostKey != testFingerprint || len(f.Disks) != 1 || f.Disks[0].Path != "/dev/sda" {
		t.Fatalf("%+v %v", f, err)
	}
	if _, err := w.svc.LookAtMachine(ctx, core.MachineLogin{Host: "closed", KeyID: key.ID}); !errors.Is(err, core.ErrInvalid) || err.Error() != "cannot log in to root@closed" {
		t.Errorf("a machine that refuses: %v", err)
	}

	req := core.MachineInstallRequest{MachineLogin: login, Name: "box", Disk: "/dev/sda", HostKey: f.HostKey, EnrolToken: "secret-token", AuthorizedKey: key.PublicKey}
	m, err := w.svc.InstallMachine(ctx, req)
	if err != nil || m.State != core.MachineInstalling {
		t.Fatalf("%+v %v", m, err)
	}
	if _, err := w.svc.InstallMachine(ctx, req); !errors.Is(err, core.ErrConflict) {
		t.Errorf("a second one at the same time: %v", err)
	}
	if err := w.svc.DeleteKey(ctx, key.ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("the key can be deleted meanwhile: %v", err)
	}
	os.WriteFile(prog+".go", nil, 0o600)
	var log bytes.Buffer
	if err := w.svc.MachineLog(ctx, m.ID, &log, true); err != nil {
		t.Fatal(err)
	}
	if s := log.String(); !strings.Contains(s, "connected") || !strings.Contains(s, "box is a node") || strings.Contains(s, "secret-token") {
		t.Errorf("log:\n%s", s)
	}
	all, err := w.svc.MachineInstalls(ctx)
	if err != nil || len(all) != 1 || all[0].State != core.MachineInstalled || all[0].EndedAt.IsZero() {
		t.Errorf("%+v %v", all, err)
	}
	args, _ := os.ReadFile(prog + ".args")
	env, _ := os.ReadFile(prog + ".env")
	for _, want := range []string{"root@192.0.2.7\n--port\n22\n", "--name\nbox\n--disk\n/dev/sda\n--host-key\n" + testFingerprint + "\n--yes\n--url\nhttps://galactus.example.org:8421\n", "--\n--build-on\nremote\n"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("arguments lack %q:\n%s", want, args)
		}
	}
	if strings.Contains(string(args), "secret-token") || !strings.Contains(string(env), "agent= token=secret-token") {
		t.Errorf("the token belongs into the environment only: %s", env)
	}
	if a := installAudit(w.svc, "192.0.2.7"); len(a) != 1 || a[0].Result != "installed" || !strings.Contains(a[0].Detail, "erase /dev/sda on 192.0.2.7") {
		t.Errorf("audit: %+v", a)
	}

	req.Host = "bad"
	if m, err = w.svc.InstallMachine(ctx, req); err != nil {
		t.Fatal(err)
	}
	w.svc.MachineLog(ctx, m.ID, &log, true)
	if all, _ := w.svc.MachineInstalls(ctx); all[0].State != core.MachineFailed || all[0].Error != "it broke" {
		t.Errorf("a failed one: %+v", all[0])
	}
}

type tokenNodes struct {
	core.Nodes
	made atomic.Int32
}

func (n *tokenNodes) NewEnrolToken(context.Context, time.Duration) (string, error) {
	return fmt.Sprintf("fresh-token-%d", n.made.Add(1)), nil
}

// Several at once: as many as the memory carries run, the others wait their
// turn, and one that waits can be taken back.
func TestMachineInstallsSideBySide(t *testing.T) {
	w, prog, key := machineWorld(t)
	nodes := &tokenNodes{}
	w.svc.nodes = nodes
	w.svc.freeMemory = func() int { return 2*machineMemoryMB + 100 }
	ctx := context.Background()
	install := func(host, name string) (core.MachineInstall, error) {
		return w.svc.InstallMachine(ctx, core.MachineInstallRequest{MachineLogin: core.MachineLogin{Host: host, KeyID: key.ID}, Name: name, Disk: "/dev/sda", HostKey: testFingerprint})
	}
	ids := map[string]string{}
	for i, want := range []core.MachineInstallState{core.MachineInstalling, core.MachineInstalling, core.MachineQueued, core.MachineQueued} {
		name := string(rune('a' + i))
		m, err := install("host-"+name, name)
		if err != nil || m.State != want {
			t.Fatalf("%s: %+v %v, want %s", name, m, err, want)
		}
		ids[name] = m.ID
	}
	if _, err := install("host-a", "other"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("the same machine twice: %v", err)
	}
	if _, err := install("elsewhere", "C"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("the name of one that waits: %v", err)
	}
	if err := w.svc.RemoveMachineInstall(ctx, ids["a"]); !errors.Is(err, core.ErrConflict) {
		t.Errorf("a running one was removed: %v", err)
	}
	if err := w.svc.RemoveMachineInstall(ctx, ids["c"]); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.RemoveMachineInstall(ctx, ids["c"]); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("removed twice: %v", err)
	}
	if a := installAudit(w.svc, "host-c"); len(a) != 1 || !strings.Contains(a[0].Result, "nothing was changed") {
		t.Errorf("audit: %+v", a)
	}

	// When one ends, the next one starts by itself.
	os.WriteFile(prog+".go-host-a", nil, 0o600)
	os.WriteFile(prog+".go-host-d", nil, 0o600)
	var log bytes.Buffer
	if err := w.svc.MachineLog(ctx, ids["d"], &log, true); err != nil {
		t.Fatal(err)
	}
	if s := log.String(); !strings.Contains(s, "waiting: ") || !strings.Contains(s, "d is a node") || strings.Contains(s, "fresh-token") {
		t.Errorf("log:\n%s", s)
	}
	all, err := w.svc.MachineInstalls(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]core.MachineInstallState{}
	for _, m := range all {
		got[m.Name] = m.State
	}
	if want := map[string]core.MachineInstallState{"a": core.MachineInstalled, "b": core.MachineInstalling, "d": core.MachineInstalled}; !maps.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	os.WriteFile(prog+".go", nil, 0o600)
	w.svc.MachineLog(ctx, ids["b"], &log, true)
	if n := nodes.made.Load(); n != 3 {
		t.Errorf("%d tokens for three installations", n)
	}
	if args, _ := os.ReadFile(prog + ".args"); strings.Contains(string(args), "host-c") {
		t.Error("the one that was taken back was installed")
	}
	if err := w.svc.RemoveMachineInstall(ctx, ids["a"]); err != nil {
		t.Errorf("forgetting one that ended: %v", err)
	}
	w.bus.mu.Lock()
	last := w.bus.msgs[len(w.bus.msgs)-1]
	w.bus.mu.Unlock()
	if list, ok := last.Payload.([]core.MachineInstall); !ok || last.Topic != core.TopicMachines || len(list) != 2 {
		t.Errorf("last event: %+v", last)
	}
}

func TestMachineInstallRefuses(t *testing.T) {
	w, prog, key := machineWorld(t)
	good := core.MachineInstallRequest{MachineLogin: core.MachineLogin{Host: "h", KeyID: key.ID}, Name: "box", Disk: "/dev/sda", HostKey: testFingerprint, EnrolToken: "t"}
	for name, change := range map[string]func(*core.MachineInstallRequest){
		"option as host": func(r *core.MachineInstallRequest) { r.Host = "-oProxyCommand=x" },
		"user":           func(r *core.MachineInstallRequest) { r.User = "a b" },
		"port":           func(r *core.MachineInstallRequest) { r.Port = 70000 },
		"key path":       func(r *core.MachineInstallRequest) { r.KeyID = "../../etc/shadow" },
		"name":           func(r *core.MachineInstallRequest) { r.Name = `x"; y` },
		"disk":           func(r *core.MachineInstallRequest) { r.Disk = "/etc/passwd" },
		"no host key":    func(r *core.MachineInstallRequest) { r.HostKey = "" },
		"second key":     func(r *core.MachineInstallRequest) { r.AuthorizedKey = key.PublicKey + "\n" + key.PublicKey },
	} {
		r := good
		change(&r)
		if _, err := w.svc.InstallMachine(context.Background(), r); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	r := good
	r.KeyID = "nosuchkey"
	if _, err := w.svc.InstallMachine(context.Background(), r); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown key: %v", err)
	}
	if _, err := os.Stat(prog + ".args"); err == nil {
		t.Error("the installer ran")
	}
	w.svc.installer = filepath.Join(t.TempDir(), "missing")
	if err := w.svc.MachinesReady(core.MachineFleet); err == nil {
		t.Error("ready without an installer")
	}
}

// stopInstaller ends what a test left running, before its directory goes.
func stopInstaller(t *testing.T, w *world) {
	t.Cleanup(func() {
		all, _ := filepath.Glob(string(w.svc.installDir("*")))
		for _, p := range all {
			d := installDir(p)
			if l, _ := d.lock(false); l != nil {
				l.Close()
				continue
			}
			signalRunner(t, d, syscall.SIGTERM)
			if l, err := d.lock(true); err == nil {
				l.Close()
			}
		}
	})
}

func signalRunner(t *testing.T, d installDir, sig syscall.Signal) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(string(d), "lock"))
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid < 2 {
		t.Fatalf("no runner: %q %v", b, err)
	}
	if err := syscall.Kill(pid, sig); err != nil {
		t.Fatal(err)
	}
}

func beginInstall(t *testing.T, w *world, prog string, key core.SSHKey, role core.MachineRole, cluster ...string) core.MachineInstall {
	t.Helper()
	stopInstaller(t, w)
	m, err := w.svc.InstallMachine(context.Background(), core.MachineInstallRequest{ClusterID: strings.Join(cluster, ""), MachineLogin: core.MachineLogin{Host: "192.0.2.9", KeyID: key.ID, Role: role}, Name: "One", Disk: "/dev/sda", HostKey: testFingerprint, EnrolToken: "secret-token"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the installer runs", func() bool { _, err := os.Stat(prog + ".env"); return err == nil })
	return m
}

// installAudit is what the audit log says about installations on host.
func installAudit(s *Service, host string) []core.AuditEntry {
	all, _ := s.Audit(context.Background(), "", 0)
	return slices.DeleteFunc(all, func(e core.AuditEntry) bool {
		return e.Action != "install machine" || !strings.Contains(e.Detail, " on "+host+",")
	})
}

func endOf(t *testing.T, w *world, id string) (core.MachineInstall, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var log bytes.Buffer
	if err := w.svc.MachineLog(ctx, id, &log, true); err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	all, err := w.svc.MachineInstalls(ctx)
	if err != nil || len(all) != 1 || all[0].ID != id {
		t.Fatalf("%+v %v", all, err)
	}
	return all[0], log.String()
}

// clusterInstallWorld is an empty cluster with the fake installer.
func clusterInstallWorld(t *testing.T) (*clusterWorld, string) {
	w := newClusterWorld(t, 0)
	prog := filepath.Join(t.TempDir(), "installer")
	if err := os.WriteFile(prog, []byte(fakeInstaller), 0o755); err != nil {
		t.Fatal(err)
	}
	w.svc.installer = prog
	return w, prog
}

// The point of the runner: galactusd goes away in the middle and comes back,
// before or after the installer is done, and the server joins the cluster.
func TestMachineInstallSurvivesRestart(t *testing.T) {
	for _, while := range []string{"running", "away"} {
		t.Run(while, func(t *testing.T) {
			w, prog := clusterInstallWorld(t)
			m := beginInstall(t, w.world, prog, w.key, core.MachineCluster, w.id)
			w.svc.Close()
			if while == "away" {
				os.WriteFile(prog+".go", nil, 0o600)
				l, err := w.svc.installDir(m.ID).lock(true)
				if err != nil {
					t.Fatal(err)
				}
				l.Close()
			}
			w.start()
			w.svc.installer = prog
			if while == "running" {
				if all, _ := w.svc.MachineInstalls(context.Background()); all[0].State != core.MachineInstalling {
					t.Fatalf("after the restart: %+v", all[0])
				}
				if err := w.svc.DeleteKey(context.Background(), w.key.ID); !errors.Is(err, core.ErrConflict) {
					t.Errorf("its key can be deleted: %v", err)
				}
				os.WriteFile(prog+".go", nil, 0o600)
			}
			got, log := endOf(t, w.world, m.ID)
			if got.State != core.MachineInstalled {
				t.Fatalf("%+v\n%s", got, log)
			}
			if strings.Contains(log, "secret-token") || !strings.Contains(log, "connected\n") || !strings.Contains(log, "One is a machine of the cluster") {
				t.Errorf("log:\n%s", log)
			}
			if ms := w.view().Machines; len(ms) != 1 || ms[0].Name != "one" || ms[0].Host != "192.0.2.9" {
				t.Errorf("%+v", ms)
			}
			if n := strings.Count(mustRead(t, prog+".env"), "\n"); n != 1 {
				t.Errorf("the installer ran %d times", n)
			}
			if a := installAudit(w.svc, "192.0.2.9"); len(a) != 1 || a[0].Result != "installed" {
				t.Errorf("audit: %+v", a)
			}

			// galactusd died after the join, before it wrote that down.
			w.svc.Close()
			got.State, got.EndedAt = core.MachineInstalling, time.Time{}
			kvPutJSON(context.Background(), w.kv, nsMachines, m.ID, got)
			d := w.svc.installDir(m.ID)
			mkPrivateDir(string(d))
			writeJSONFile(d.result(), installResult{})
			w.start()
			if got, log := endOf(t, w.world, m.ID); got.State != core.MachineInstalled {
				t.Errorf("joined twice: %+v\n%s", got, log)
			}
		})
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMachineInstallSurvivesRestartFleet(t *testing.T) {
	w, prog, key := machineWorld(t)
	m := beginInstall(t, w, prog, key, core.MachineFleet)
	if _, err := os.Stat(w.svc.installDir(m.ID).request()); err == nil {
		t.Error("the token is still on the disk")
	}
	w.svc.Close()
	w.start()
	os.WriteFile(prog+".go", nil, 0o600)
	if got, log := endOf(t, w, m.ID); got.State != core.MachineInstalled || strings.Contains(log, "secret-token") {
		t.Errorf("%+v\n%s", got, log)
	}
}

// This server goes down with everything on it.
func TestMachineInstallInterrupted(t *testing.T) {
	w, prog, key := machineWorld(t)
	m := beginInstall(t, w, prog, key, core.MachineFleet)
	w.svc.Close()
	signalRunner(t, w.svc.installDir(m.ID), syscall.SIGKILL)
	var rec machineRecord
	kvGetJSON(context.Background(), w.kv, nsMachines, m.ID, &rec)
	rec.BootID = "the boot before"
	kvPutJSON(context.Background(), w.kv, nsMachines, m.ID, rec)
	w.start()
	got, log := endOf(t, w, m.ID)
	if got.State != core.MachineInterrupted || !strings.Contains(got.Error, "runs Galactus restarted or crashed") || got.EndedAt.IsZero() || !strings.Contains(log, "INTERRUPTED: ") {
		t.Errorf("%+v\n%s", got, log)
	}
	os.Remove(prog) // ends the orphaned stand-in
}

// It went down when the system was on the disk and only starting.
func TestMachineInstallInterruptedAtBoot(t *testing.T) {
	w, prog := clusterInstallWorld(t)
	m := beginInstall(t, w.world, prog, w.key, core.MachineCluster, w.id)
	w.svc.Close()
	signalRunner(t, w.svc.installDir(m.ID), syscall.SIGKILL)
	w.svc.appendLog(m.ID, "x\nwaiting for One to start")
	w.start()
	if got, log := endOf(t, w.world, m.ID); got.State != core.MachineInstalled || len(w.view().Machines) != 1 {
		t.Errorf("%+v\n%s", got, log)
	}
	os.Remove(prog)
}

// The unit that should run the installer does not start; then it does.
func TestMachineInstallUnit(t *testing.T) {
	w, prog, key := machineWorld(t)
	w.svc.cfg.InstallUnit = true
	w.svc.tm.installStart = 300 * time.Millisecond
	req := core.MachineInstallRequest{MachineLogin: core.MachineLogin{Host: "h", KeyID: key.ID}, Name: "box", Disk: "/dev/sda", HostKey: testFingerprint, EnrolToken: "t"}
	m, err := w.svc.InstallMachine(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := endOf(t, w, m.ID); got.State != core.MachineFailed || !strings.Contains(got.Error, "nothing was changed") {
		t.Errorf("%+v", got)
	}
	if _, err := os.Stat(w.svc.installDir(m.ID).request()); err == nil {
		t.Error("the request is left for a later start of the unit")
	}
	os.WriteFile(prog+".go", nil, 0o600)
	if m, err = w.svc.InstallMachine(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the request", func() bool { _, err := os.Stat(w.svc.installDir(m.ID).request()); return err == nil })
	if err := runInstalls(context.Background(), w.cfg.DataDir); err != nil {
		t.Fatal(err)
	}
	w.svc.MachineLog(context.Background(), m.ID, io.Discard, true)
	if all, _ := w.svc.MachineInstalls(context.Background()); all[0].State != core.MachineInstalled {
		t.Errorf("%+v", all[0])
	}
}

// Where the installer would end with galactusd, a stop waits for it.
func TestAwaitInstall(t *testing.T) {
	w, prog, key := machineWorld(t)
	m := beginInstall(t, w, prog, key, core.MachineFleet)
	ctx := context.Background()
	w.svc.AwaitInstalls(ctx, func(string) { t.Error("waits although it survives") })
	w.svc.installSurvives = false
	said, done := make(chan string, 9), make(chan struct{})
	go func() {
		defer close(done)
		w.svc.AwaitInstalls(ctx, func(what string) { said <- what })
	}()
	if what := <-said; what != "the installation of One" {
		t.Errorf("waits for %q", what)
	}
	select {
	case <-done:
		t.Fatal("did not wait")
	case <-time.After(300 * time.Millisecond):
	}
	if all, _ := w.svc.MachineInstalls(ctx); !all[0].HoldsRestart {
		t.Errorf("not said: %+v", all[0])
	}
	os.WriteFile(prog+".go", nil, 0o600)
	<-done
	if got, _ := endOf(t, w, m.ID); got.State != core.MachineInstalled {
		t.Errorf("%+v", got)
	}
	if _, err := w.svc.InstallMachine(ctx, core.MachineInstallRequest{MachineLogin: core.MachineLogin{Host: "h", KeyID: key.ID}, Name: "box", Disk: "/dev/sda", HostKey: testFingerprint, EnrolToken: "t"}); !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), "about to restart") {
		t.Errorf("a new one while stopping: %v", err)
	}
}

// Several at once, one of them waiting: a restart takes up those that run, and
// the one that waits gets its turn.
func TestMachineInstallsSurviveRestart(t *testing.T) {
	w, prog, key := machineWorld(t)
	stopInstaller(t, w)
	w.nodes = &tokenNodes{}
	next := filepath.Join(t.TempDir(), installerName(core.MachineFleet))
	if err := os.WriteFile(next, []byte(fakeInstaller), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(next)+":"+os.Getenv("PATH"))
	ids := map[string]string{}
	add := func(name string, free int) {
		w.svc.freeMemory = func() int { return free }
		m, err := w.svc.InstallMachine(context.Background(), core.MachineInstallRequest{MachineLogin: core.MachineLogin{Host: "host-" + name, KeyID: key.ID}, Name: name, Disk: "/dev/sda", HostKey: testFingerprint, EnrolToken: "t"})
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = m.ID
	}
	add("a", 1<<20)
	add("b", 1<<20)
	add("c", 0)
	eventually(t, "both installers run", func() bool {
		b, _ := os.ReadFile(prog + ".env")
		return strings.Count(string(b), "\n") == 2
	})
	w.svc.Close()
	os.WriteFile(prog+".go-host-a", nil, 0o600)
	w.start()
	w.svc.MachineLog(context.Background(), ids["a"], io.Discard, true)
	state := func(name string) core.MachineInstall {
		var m core.MachineInstall
		kvGetJSON(context.Background(), w.kv, nsMachines, ids[name], &m)
		return m
	}
	if a, b, c := state("a"), state("b"), state("c"); a.State != core.MachineInstalled || b.State != core.MachineInstalling || machineEnded(c) {
		t.Errorf("%+v\n%+v\n%+v", a, b, c)
	}
	os.WriteFile(next+".go", nil, 0o600)
	w.svc.MachineLog(context.Background(), ids["c"], io.Discard, true)
	if c := state("c"); c.State != core.MachineInstalled {
		t.Errorf("%+v", c)
	}
	if args, _ := os.ReadFile(next + ".args"); !strings.Contains(string(args), "root@host-c\n") || strings.Contains(string(args), "host-a") {
		t.Errorf("installed: %s", args)
	}
	os.WriteFile(prog+".go", nil, 0o600)
	w.svc.MachineLog(context.Background(), ids["b"], io.Discard, true)
	if b := state("b"); b.State != core.MachineInstalled {
		t.Errorf("%+v", b)
	}
	if left, _ := filepath.Glob(string(w.svc.installDir("*"))); len(left) > 0 {
		t.Errorf("left: %v", left)
	}
}

// The unit is one process for all, also for what comes while it is at work.
func TestRunInstalls(t *testing.T) {
	w, prog, _ := machineWorld(t)
	put := func(id string) {
		if err := w.svc.installDir(id).put(installRequest{Program: prog, Args: []string{"root@" + id}, BootID: bootID()}); err != nil {
			t.Fatal(err)
		}
	}
	put("one")
	done := make(chan error)
	go func() { done <- runInstalls(context.Background(), w.cfg.DataDir) }()
	eventually(t, "the first is taken", func() bool { p, _, _ := w.svc.installDir("one").look(); return p == installRunning })
	put("two")
	os.WriteFile(prog+".go-two", nil, 0o600)
	eventually(t, "the second ends", func() bool { p, _, _ := w.svc.installDir("two").look(); return p == installEnded })
	if p, _, _ := w.svc.installDir("one").look(); p != installRunning {
		t.Errorf("the first: %v", p)
	}
	os.WriteFile(prog+".go-one", nil, 0o600)
	if err := <-done; err != nil {
		t.Error(err)
	}
	if p, res, _ := w.svc.installDir("one").look(); p != installEnded || res.Error != "" {
		t.Errorf("%v %+v", p, res)
	}
}
