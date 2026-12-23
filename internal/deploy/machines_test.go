package deploy

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
	while [ ! -e "$0.go" ]; do sleep 0.05; done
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

// A restart ends the installer, and the next start says so.
func TestMachineInstallInterrupted(t *testing.T) {
	w, _, key := machineWorld(t)
	m, err := w.svc.InstallMachine(context.Background(), core.MachineInstallRequest{MachineLogin: core.MachineLogin{Host: "h", KeyID: key.ID}, Name: "box", Disk: "/dev/sda", HostKey: testFingerprint, EnrolToken: "t"})
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	w.svc.Close()
	if d := time.Since(began); d > 8*time.Second {
		t.Errorf("stopping took %s", d)
	}
	w.start()
	all, err := w.svc.MachineInstalls(context.Background())
	if err != nil || len(all) != 1 || all[0].ID != m.ID || all[0].State != core.MachineFailed || !strings.Contains(all[0].Error, "restarted") {
		t.Errorf("%+v %v", all, err)
	}
}
