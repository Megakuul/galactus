//go:build linux

package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// hostInGuest is this machine as a testVM sees it: QEMU's user network.
const hostInGuest = "10.0.2.2"

// testVM is a virtual machine reached over SSH, for the tests that set up a
// whole machine. It needs KVM.
type testVM struct {
	t                        *testing.T
	disk, key, port, console string
	user                     string
}

func newTestVM(t *testing.T, user string) *testVM {
	t.Helper()
	tmp := t.TempDir()
	v := &testVM{t: t, user: user, disk: filepath.Join(tmp, "disk.qcow2"), key: filepath.Join(tmp, "key"), console: filepath.Join(tmp, "console.log")}
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", v.key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	v.port = fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
	l.Close()
	t.Cleanup(func() {
		if t.Failed() {
			b, _ := os.ReadFile(v.console)
			t.Logf("console:\n%s", b[max(0, len(b)-6000):])
		}
	})
	return v
}

// boot starts the machine from its disk. It ends when the guest reboots.
func (v *testVM) boot(extra ...string) *exec.Cmd {
	v.t.Helper()
	c := exec.Command("qemu-system-x86_64", append([]string{"-enable-kvm", "-cpu", "host", "-smp", "4", "-m", "2400",
		"-display", "none", "-serial", "file:" + v.console, "-no-reboot",
		"-drive", "file=" + v.disk + ",if=virtio,cache=unsafe",
		"-netdev", "user,id=n,hostfwd=tcp:127.0.0.1:" + v.port + "-:22", "-device", "virtio-net-pci,netdev=n"}, extra...)...)
	c.Stderr = os.Stderr
	if err := c.Start(); err != nil {
		v.t.Fatal(err)
	}
	v.t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	return c
}

// bootRescue starts the machine with an empty disk from a rescue system
// (nix/tests/rescue.nix), as a rented server is before it is installed. root
// is this repository.
func (v *testVM) bootRescue(root string) *exec.Cmd {
	v.t.Helper()
	var errOut strings.Builder
	build := exec.Command("nix", "--extra-experimental-features", "nix-command flakes", "build", "--no-link", "--print-out-paths", "--impure", "--expr",
		fmt.Sprintf(`import %s/nix/tests/rescue.nix { nixpkgs = (builtins.getFlake "path:%s").inputs.nixpkgs; }`, root, root))
	build.Stderr = &errOut
	out, err := build.Output()
	if err != nil {
		v.t.Fatalf("the rescue system: %v\n%s", err, errOut.String())
	}
	rescue := strings.TrimSpace(string(out))
	if out, err := exec.Command("qemu-img", "create", "-q", "-f", "qcow2", v.disk, "20G").CombinedOutput(); err != nil {
		v.t.Fatalf("qemu-img: %v\n%s", err, out)
	}
	cmdline, err := os.ReadFile(filepath.Join(rescue, "cmdline"))
	if err != nil {
		v.t.Fatal(err)
	}
	c := v.boot("-kernel", filepath.Join(rescue, "kernel"), "-initrd", filepath.Join(rescue, "initrd"),
		"-append", strings.TrimSpace(string(cmdline)), "-fw_cfg", "name=opt/key,file="+v.key+".pub")
	waitFor(v.t, "the rescue system", 3*time.Minute, func() bool { _, err := v.try("true"); return err == nil })
	return c
}

func (v *testVM) try(script string) (string, error) {
	out, err := exec.Command("ssh", "-i", v.key, "-p", v.port, "-o", "BatchMode=yes", "-o", "ConnectTimeout=5",
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR", v.user+"@127.0.0.1", script).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (v *testVM) in(script string) string {
	v.t.Helper()
	out, err := v.try(script)
	if err != nil {
		v.t.Fatalf("%s: %v\n%s", script, err, out)
	}
	return out
}

func waitFor(t *testing.T, what string, d time.Duration, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(d); !ok(); time.Sleep(time.Second) {
		if time.Now().After(end) {
			t.Fatalf("timed out: %s", what)
		}
	}
}

// stepper logs with the time since it was made.
func stepper(t *testing.T) func(format string, a ...any) {
	started := time.Now()
	return func(format string, a ...any) {
		t.Helper()
		t.Logf("[%3.0fs] %s", time.Since(started).Seconds(), fmt.Sprintf(format, a...))
	}
}

// syncBuffer is written by one goroutine and read by another.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
