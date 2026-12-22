//go:build linux

package main

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/node/nodetest"
	"github.com/megakuul/galactus/internal/proto"
)

// TestRollout installs a fleet machine for real: a virtual machine with an
// empty disk is booted into a rescue system, install-fleet-machine turns it
// into a node over SSH, and the node then updates itself, waits for a job to
// end, and takes a broken version back. The control plane is a stand-in.
//
// It needs KVM, QEMU, Nix with network access, 4 GB of memory, 10 GB of disk
// and about five minutes, so it runs only where it is asked for:
//
//	GALACTUS_TEST_ROLLOUT=1 go test -v -timeout 30m -run TestRollout ./cmd/galactus-node
func TestRollout(t *testing.T) {
	if os.Getenv("GALACTUS_TEST_ROLLOUT") == "" {
		t.Skip("installs a virtual machine: set GALACTUS_TEST_ROLLOUT=1")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	step := stepper(t)
	cmd := func(name string, args ...string) string {
		t.Helper()
		var errOut bytes.Buffer
		c := exec.Command(name, args...)
		c.Stderr = &errOut
		out, err := c.Output()
		if err != nil {
			t.Fatalf("%s: %v\n%s\n%s", name, err, out, errOut.String())
		}
		return strings.TrimSpace(string(out))
	}
	nix := func(args ...string) string {
		t.Helper()
		return cmd("nix", append([]string{"--extra-experimental-features", "nix-command flakes"}, args...)...)
	}

	// Two later versions of this repository. A comment in the helper would
	// not change the binary, so both change what it prints.
	version := func(name, from, to string) string {
		dir := filepath.Join(tmp, name)
		cmd("cp", "-r", root, dir)
		p := filepath.Join(dir, "cmd/galactus-node/main.go")
		b, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(b), from) {
			t.Fatalf("main.go has changed, adapt this test: %v", err)
		}
		if err := os.WriteFile(p, []byte(strings.Replace(string(b), from, to, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	const usageLine = "galactus-node lends this machine's compute"
	good := version("good", usageLine, "GOOD "+usageLine)
	bad := version("bad", "func cmdRun(args []string) error {\n", "func cmdRun(args []string) error {\n\tif len(args) >= 0 {\n\t\treturn errors.New(\"broken on purpose\")\n\t}\n")

	step("building the rescue system")
	rescue := nix("build", "--no-link", "--print-out-paths", "--impure", "--expr",
		fmt.Sprintf(`import %s/nix/tests/rescue.nix { nixpkgs = (builtins.getFlake "path:%s").inputs.nixpkgs; }`, root, root))
	installer := nix("build", "--no-link", "--print-out-paths", "path:"+root+"#install-fleet-machine")

	vm := newTestVM(t, "root")
	cmd("qemu-img", "create", "-q", "-f", "qcow2", vm.disk, "20G")
	key, port, try, in := vm.key, vm.port, vm.try, vm.in

	cmdline, err := os.ReadFile(filepath.Join(rescue, "cmdline"))
	if err != nil {
		t.Fatal(err)
	}
	booted := vm.boot("-kernel", filepath.Join(rescue, "kernel"), "-initrd", filepath.Join(rescue, "initrd"),
		"-append", strings.TrimSpace(string(cmdline)), "-fw_cfg", "name=opt/key,file="+key+".pub")
	waitFor(t, "the rescue system", 3*time.Minute, func() bool { _, err := try("true"); return err == nil })
	step("the rescue system is up")

	cp := nodetest.NewWith(t, nodetest.Options{IPs: []net.IP{net.ParseIP(hostInGuest)}})
	cp.Limits = proto.Limits{Cores: 2, MemoryBytes: 1 << 30}
	nodeURL := strings.Replace(cp.Srv.URL, "127.0.0.1", hostInGuest, 1)

	// The installer ends by waiting for the installed system on port 22,
	// which this test has not got on 127.0.0.1; it reboots instead, and QEMU
	// ends with the reboot.
	install := exec.Command(filepath.Join(installer, "bin/install-fleet-machine"), "root@127.0.0.1", "--port", port, "--ssh-key", key,
		"--url", nodeURL, "--token", cp.NewToken(), "--name", "rolled-out", "--flake-url", "path:"+root, "--save", filepath.Join(tmp, "saved"), "--yes")
	var log bytes.Buffer
	// Shown as it happens: this is the part that takes minutes.
	install.Stdout = io.MultiWriter(&log, os.Stderr)
	install.Stderr = install.Stdout
	if err := install.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { install.Process.Kill(); install.Wait() })
	gone := make(chan struct{})
	go func() { booted.Wait(); close(gone) }()
	select {
	case <-gone:
	case <-time.After(15 * time.Minute):
		t.Fatalf("the installation does not end:\n%s", log.String())
	}
	waitFor(t, "the installer to notice the reboot", 2*time.Minute, func() bool {
		_, err := os.Stat(filepath.Join(tmp, "saved/hardware-configuration.nix"))
		return err == nil
	})
	step("installed")
	install.Process.Kill()
	install.Wait()
	if s := log.String(); !strings.Contains(s, "will be called rolled-out") || !strings.Contains(s, "to erase   /dev/") {
		t.Errorf("the installer does not say what it is about to do:\n%s", s)
	}
	vm.boot()
	waitFor(t, "the installed system", 3*time.Minute, func() bool { out, err := try("hostname"); return err == nil && out == "rolled-out" })
	step("the installed system is up")

	conn := cp.Conn(t, 2*time.Minute)
	step("the node is connected")
	if out, err := try("ls /var/lib/galactus-node-enrolment"); err != nil || out != "" {
		t.Errorf("the token is still there: %q %v", out, err)
	}
	src := filepath.Join(cp.Src, "ws")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "file.txt"), []byte("synced\n"), 0o644)
	spec := func(id, script string) proto.JobSpec {
		return proto.JobSpec{JobID: id, WorkspaceID: "ws", Toolchain: proto.ToolchainNone, Argv: []string{"sh", "-c", script}}
	}
	conn.Send(proto.MsgJobStart, "first", spec("first", "cat file.txt; test ! -e /var/lib/galactus-node/.local/state/galactus-node/status.json && echo isolated"))
	if r := conn.Job(t, "first", 2*time.Minute); r.Exit.ExitCode != 0 || !strings.Contains(r.Stdout, "synced") || !strings.Contains(r.Stdout, "isolated") {
		t.Errorf("job on the new node: %+v", r)
	}
	if out, _ := try("systemctl is-enabled sleep.target; systemd-analyze cat-config systemd/logind.conf | grep ^HandleLidSwitch="); !strings.Contains(out, "masked") || !strings.Contains(out, "HandleLidSwitch=ignore") {
		t.Errorf("the machine may sleep: %s", out)
	}

	// From here on the machine follows a repository, as in real life, except
	// that it is a file on this machine and the timer is not waited for.
	in("systemctl stop galactus-machine-update.timer")
	var archive string
	repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, archive) }))
	defer repo.Close()
	repoURL := strings.Replace(repo.URL, "127.0.0.1", hostInGuest, 1) + "/galactus.tar.gz"
	conf := filepath.Join(tmp, "saved")
	publish := func(dir string) {
		t.Helper()
		a := dir + ".tar.gz"
		cmd("tar", "-C", filepath.Dir(dir), "-czf", a, filepath.Base(dir))
		// Built here and copied, only to save the virtual machine the
		// compiling; it evaluates and finds the result in its store.
		system := nix("build", "--no-link", "--print-out-paths", "--no-write-lock-file", "--override-input", "galactus", "path:"+dir,
			"path:"+conf+"#nixosConfigurations.machine.config.system.build.toplevel")
		c := exec.Command("nix", "--extra-experimental-features", "nix-command", "copy", "--no-check-sigs", "--to", "ssh://root@127.0.0.1", system)
		c.Env = append(os.Environ(), "NIX_SSHOPTS=-i "+key+" -p "+port+" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("nix copy: %v\n%s", err, out)
		}
		archive = a
	}
	update := func() string {
		out, _ := try("since=$(date +%s); systemctl start galactus-machine-update; systemctl show -P Result galactus-machine-update; journalctl -u galactus-machine-update -o cat --since @$since")
		return out
	}
	helper := func() string {
		out, _ := try("$(systemctl --user -M galactus-node@ show -P ExecStart galactus-node | sed 's/.*path=\\([^ ]*\\) .*/\\1/') help 2>&1 | head -1")
		return out
	}
	system := func() string { return in("readlink -f /run/current-system") }

	// A broken version is given up after a minute instead of five.
	patience := "sed -i 's/^}$/  galactus.machine.autoUpdate.healthSeconds = 60;\\n}/' "
	cmd("sh", "-c", patience+conf+"/machine.nix")
	in(patience + "/etc/nixos/machine.nix")
	publish(good)
	in("sed -i 's|\"path:[^\"]*\"|\"" + repoURL + "\"|' /etc/nixos/flake.nix && rm /etc/nixos/flake.lock")
	conn.Send(proto.MsgJobStart, "long", spec("long", "echo started; sleep 1000"))
	waitFor(t, "the job to run", time.Minute, func() bool {
		out, _ := try("cat /var/lib/galactus-node/.local/state/galactus-node/status.json")
		return strings.Contains(out, `"running_jobs":1`)
	})
	before := system()
	if out := update(); !strings.Contains(out, "updating later") || system() != before {
		t.Fatalf("an update during a job:\n%s", out)
	}
	step("the update waits for the job")
	conn.Send(proto.MsgJobCancel, "long", nil)
	conn.Job(t, "long", time.Minute)
	waitFor(t, "the job to end", time.Minute, func() bool {
		out, _ := try("cat /var/lib/galactus-node/.local/state/galactus-node/status.json")
		return strings.Contains(out, `"running_jobs":0`)
	})
	if out := update(); !strings.HasPrefix(out, "success") || system() == before || !strings.HasPrefix(helper(), "GOOD") {
		t.Fatalf("the update (helper: %q):\n%s", helper(), out)
	}
	conn = cp.Conn(t, time.Minute)
	step("updated, and the new helper is connected")
	if out := update(); !strings.HasPrefix(out, "success") || strings.Contains(out, "updating") {
		t.Errorf("an update with nothing new:\n%s", out)
	}

	updated := system()
	publish(bad)
	in("sed -i 's|galactus.tar.gz|galactus.tar.gz?bad|' /etc/nixos/flake.nix")
	out := update()
	if !strings.Contains(out, "going back") || system() != updated || !strings.HasPrefix(helper(), "GOOD") {
		t.Fatalf("a broken version (helper: %q):\n%s", helper(), out)
	}
	cp.Conn(t, time.Minute)
	step("a broken version was taken back, and the node is connected")
	if boots := in("readlink -f /nix/var/nix/profiles/system"); boots != updated {
		t.Errorf("the next boot starts %s", boots)
	}
	if out := update(); !strings.Contains(out, "failed before") {
		t.Errorf("the broken version is tried again:\n%s", out)
	}
}
