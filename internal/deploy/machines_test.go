package deploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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
	while [ ! -e "$0.go" ] && [ ! -e "$0.go-${1#*@}" ]; do sleep 0.05; done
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
	if a, _ := w.svc.Audit(ctx, ids["c"], 0); len(a) != 1 || !strings.Contains(a[0].Result, "nothing was changed") {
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

// A restart ends the installer, and the next start says so.
func TestMachineInstallInterrupted(t *testing.T) {
	w, _, key := machineWorld(t)
	m, err := w.svc.InstallMachine(context.Background(), core.MachineInstallRequest{MachineLogin: core.MachineLogin{Host: "h", KeyID: key.ID}, Name: "box", Disk: "/dev/sda", HostKey: testFingerprint, EnrolToken: "t"})
	if err != nil {
		t.Fatal(err)
	}
	w.svc.freeMemory = func() int { return 0 }
	waits, err := w.svc.InstallMachine(context.Background(), core.MachineInstallRequest{MachineLogin: core.MachineLogin{Host: "h2", KeyID: key.ID}, Name: "box2", Disk: "/dev/sda", HostKey: testFingerprint, EnrolToken: "t"})
	if err != nil || waits.State != core.MachineQueued {
		t.Fatalf("%+v %v", waits, err)
	}
	began := time.Now()
	w.svc.Close()
	if d := time.Since(began); d > 8*time.Second {
		t.Errorf("stopping took %s", d)
	}
	w.start()
	all, err := w.svc.MachineInstalls(context.Background())
	if err != nil || len(all) != 2 {
		t.Fatalf("%+v %v", all, err)
	}
	for _, got := range all {
		want := "restarted during"
		if got.ID == waits.ID {
			want = "Nothing was changed"
		} else if got.ID != m.ID {
			t.Errorf("unknown: %+v", got)
		}
		if got.State != core.MachineFailed || !strings.Contains(got.Error, want) {
			t.Errorf("%+v, want %q", got, want)
		}
	}
}
