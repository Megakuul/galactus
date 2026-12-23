package deploy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	while [ ! -e "$0.go" ]; do [ -e "$0" ] || exit 1; sleep 0.05; done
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
	if a, _ := w.svc.Audit(ctx, m.ID, 0); len(a) != 1 || a[0].Result != "installed" || !strings.Contains(a[0].Detail, "erase /dev/sda on 192.0.2.7") {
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
		d := w.svc.installDir()
		if l, _ := d.lock(false); l != nil {
			l.Close()
			return
		}
		signalRunner(t, w, syscall.SIGTERM)
		if l, err := d.lock(true); err == nil {
			l.Close()
		}
	})
}

func signalRunner(t *testing.T, w *world, sig syscall.Signal) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(string(w.svc.installDir()), "lock"))
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid < 2 {
		t.Fatalf("no runner: %q %v", b, err)
	}
	if err := syscall.Kill(pid, sig); err != nil {
		t.Fatal(err)
	}
}

func beginInstall(t *testing.T, w *world, prog string, key core.SSHKey, role core.MachineRole) core.MachineInstall {
	t.Helper()
	stopInstaller(t, w)
	m, err := w.svc.InstallMachine(context.Background(), core.MachineInstallRequest{MachineLogin: core.MachineLogin{Host: "192.0.2.9", KeyID: key.ID, Role: role}, Name: "One", Disk: "/dev/sda", HostKey: testFingerprint, EnrolToken: "secret-token"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the installer runs", func() bool { _, err := os.Stat(prog + ".env"); return err == nil })
	return m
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
			m := beginInstall(t, w.world, prog, w.key, core.MachineCluster)
			w.svc.Close()
			if while == "away" {
				os.WriteFile(prog+".go", nil, 0o600)
				l, err := w.svc.installDir().lock(true)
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
			if a, _ := w.svc.Audit(context.Background(), m.ID, 0); len(a) != 1 || a[0].Result != "installed" {
				t.Errorf("audit: %+v", a)
			}

			// galactusd died after the join, before it wrote that down.
			w.svc.Close()
			got.State, got.EndedAt = core.MachineInstalling, time.Time{}
			kvPutJSON(context.Background(), w.kv, nsMachines, m.ID, got)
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
	if _, err := os.Stat(w.svc.installDir().request()); err == nil {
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
	signalRunner(t, w, syscall.SIGKILL)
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
	m := beginInstall(t, w.world, prog, w.key, core.MachineCluster)
	w.svc.Close()
	signalRunner(t, w.world, syscall.SIGKILL)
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
	if _, err := os.Stat(w.svc.installDir().request()); err == nil {
		t.Error("the request is left for a later start of the unit")
	}
	os.WriteFile(prog+".go", nil, 0o600)
	if m, err = w.svc.InstallMachine(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if err := runInstall(context.Background(), w.cfg.DataDir); err != nil {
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
	w.svc.AwaitInstall(ctx, func(string) { t.Error("waits although it survives") })
	w.svc.installSurvives = false
	said, done := make(chan string, 9), make(chan struct{})
	go func() {
		defer close(done)
		w.svc.AwaitInstall(ctx, func(what string) { said <- what })
	}()
	if what := <-said; what != "the installation of One (192.0.2.9)" || w.svc.RestartWaits() != what {
		t.Errorf("waits for %q, says %q", what, w.svc.RestartWaits())
	}
	select {
	case <-done:
		t.Fatal("did not wait")
	case <-time.After(300 * time.Millisecond):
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
