//go:build linux

package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/node/nodetest"
	"github.com/megakuul/galactus/internal/proto"
)

// TestGetScript pastes the control panel's command for Linux into a fresh
// Debian (or another distribution with cloud-init): packaging/get.sh, the
// installer and `setup`, against files built here instead of a release. The
// node then has to run a job in a container, stay awake and come back after
// a reboot.
//
// It needs KVM, QEMU, network access, 3 GB of memory and a cloud image:
//
//	GALACTUS_TEST_CLOUD_IMAGE=debian-13-genericcloud-amd64.qcow2 \
//	  go test -v -timeout 30m -run TestGetScript ./cmd/galactus-node
func TestGetScript(t *testing.T) {
	image := os.Getenv("GALACTUS_TEST_CLOUD_IMAGE")
	if image == "" {
		t.Skip("sets up a virtual machine: set GALACTUS_TEST_CLOUD_IMAGE to a qcow2 image")
	}
	step := stepper(t)
	files := t.TempDir()
	if out, err := exec.Command("../../packaging/node-assets.sh", files, "test").CombinedOutput(); err != nil {
		t.Fatalf("node-assets.sh: %v\n%s", err, out)
	}
	script, err := os.ReadFile("../../packaging/get.sh")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(files, "get.sh"), script, 0o644)
	step("built the release")

	vm := newTestVM(t, "dev")
	if out, err := exec.Command("qemu-img", "create", "-q", "-f", "qcow2", "-F", "qcow2", "-b", image, vm.disk, "12G").CombinedOutput(); err != nil {
		t.Fatalf("qemu-img: %v\n%s", err, out)
	}
	pub, err := os.ReadFile(vm.key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(files, "seed")
	os.Mkdir(seed, 0o755)
	os.WriteFile(filepath.Join(seed, "meta-data"), []byte("instance-id: test\nlocal-hostname: fresh\n"), 0o644)
	os.WriteFile(filepath.Join(seed, "vendor-data"), nil, 0o644)
	os.WriteFile(filepath.Join(seed, "user-data"), fmt.Appendf(nil, `#cloud-config
users:
  - name: dev
    shell: /bin/bash
    sudo: ALL=(ALL) NOPASSWD:ALL
    ssh_authorized_keys: [%q]
`, strings.TrimSpace(string(pub))), 0o644)
	web := httptest.NewServer(http.FileServer(http.Dir(files)))
	defer web.Close()
	base := strings.Replace(web.URL, "127.0.0.1", hostInGuest, 1)
	seedArg := []string{"-smbios", "type=1,serial=ds=nocloud;s=" + base + "/seed/"}

	booted := vm.boot(seedArg...)
	up := func() bool { _, err := vm.try("true"); return err == nil }
	waitFor(t, "the fresh machine", 4*time.Minute, up)
	step("the fresh machine is up")
	// What the guide asks for first. Only containers need it.
	vm.in("cloud-init status --wait >/dev/null; sudo apt-get -qq update && sudo DEBIAN_FRONTEND=noninteractive apt-get -qq install -y podman uidmap passt curl >/dev/null")
	step("podman is installed")

	cp := nodetest.NewWith(t, nodetest.Options{IPs: []net.IP{net.ParseIP(hostInGuest)}})
	cp.Limits = proto.Limits{Cores: 2, MemoryBytes: 1 << 30}
	line := core.NewEnrolCommand("", strings.Replace(cp.Srv.URL, "127.0.0.1", hostInGuest, 1), cp.NewToken()).Script
	const published = "https://raw.githubusercontent.com/megakuul/galactus/main/packaging/get.sh | sh"
	if !strings.Contains(line, published) {
		t.Fatalf("the command has changed, adapt this test: %s", line)
	}
	line = strings.Replace(line, published, base+"/get.sh | GALACTUS_RELEASE="+base+" sh", 1)
	out, err := vm.try(line + " --require-isolation")
	t.Logf("%s\n%s", line, out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "is connected to the control plane as node fresh") {
		t.Error("setup does not say that the node is connected")
	}
	conn := cp.Conn(t, time.Minute)
	step("the node is connected")

	job := func(conn *nodetest.Conn, id string) {
		t.Helper()
		src := filepath.Join(cp.Src, "ws")
		os.MkdirAll(src, 0o755)
		os.WriteFile(filepath.Join(src, "file.txt"), []byte("synced\n"), 0o644)
		conn.Send(proto.MsgJobStart, id, proto.JobSpec{JobID: id, WorkspaceID: "ws", Toolchain: proto.ToolchainNone,
			Argv: []string{"sh", "-c", "cat file.txt; test ! -e /home/dev/.local/state/galactus-node/status.json && echo isolated"}})
		if r := conn.Job(t, id, 2*time.Minute); r.Exit.ExitCode != 0 || !strings.Contains(r.Stdout, "synced") || !strings.Contains(r.Stdout, "isolated") {
			t.Errorf("job: %+v", r)
		}
	}
	job(conn, "first")
	awake := func() {
		t.Helper()
		if out, _ := vm.try("systemd-inhibit --list --no-legend; systemd-analyze cat-config systemd/logind.conf | grep ^HandleLidSwitch="); !strings.Contains(out, "alactus") || !strings.Contains(out, "HandleLidSwitch=ignore") {
			t.Errorf("the machine may sleep:\n%s", out)
		}
	}
	awake()
	step("a job ran in a container, and the machine stays awake")

	// Without options it updates, and stays the same node.
	if out, err := vm.try("curl -fsSL " + base + "/get.sh | GALACTUS_RELEASE=" + base + " sh"); err != nil || !strings.Contains(out, "is connected to the control plane as node fresh") {
		t.Errorf("running it again: %v\n%s", err, out)
	}
	cp.Conn(t, time.Minute)
	step("ran it again")

	vm.try("sudo reboot")
	booted.Wait()
	vm.boot(seedArg...)
	conn = cp.Conn(t, 3*time.Minute) // before anyone logs in
	step("connected again after a reboot")
	job(conn, "second")
	waitFor(t, "SSH", time.Minute, up)
	awake()
}
