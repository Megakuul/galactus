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
// whole machine. Without KVM it is emulated, which takes many times as long.
type testVM struct {
	t                        *testing.T
	disk, key, port, console string
	user                     string
	memory                   int
	// rescuePort leads to port 2222, where the server of bootServer listens.
	rescuePort string
}

func haveKVM() bool {
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err == nil {
		f.Close()
	}
	return err == nil
}

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
}

func newTestVM(t *testing.T, user string) *testVM {
	t.Helper()
	tmp := t.TempDir()
	v := &testVM{t: t, user: user, memory: 2400, port: freePort(t), rescuePort: freePort(t), disk: filepath.Join(tmp, "disk.qcow2"), key: filepath.Join(tmp, "key"), console: filepath.Join(tmp, "console.log")}
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", v.key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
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
	machine := []string{"-accel", "kvm", "-cpu", "host", "-smp", "4"}
	if !haveKVM() {
		machine = []string{"-accel", "tcg,thread=multi", "-cpu", "max", "-smp", "8"}
	}
	c := exec.Command("qemu-system-x86_64", append(append(machine, "-m", fmt.Sprint(v.memory),
		"-display", "none", "-serial", "file:"+v.console, "-no-reboot",
		"-drive", "file="+v.disk+",if=virtio,cache=unsafe",
		"-netdev", "user,id=n,hostfwd=tcp:127.0.0.1:"+v.port+"-:22,hostfwd=tcp:127.0.0.1:"+v.rescuePort+"-:2222", "-device", "virtio-net-pci,netdev=n"), extra...)...)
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
	return v.bootImage(root, false)
}

// bootServer is bootRescue with a system that is no installer, listens on
// rescuePort and has its keys in an unusual place.
func (v *testVM) bootServer(root string) *exec.Cmd {
	v.t.Helper()
	v.memory = 6144 // it unpacks the installer into its root, which is memory
	return v.bootImage(root, true)
}

func (v *testVM) bootImage(root string, server bool) *exec.Cmd {
	v.t.Helper()
	var errOut strings.Builder
	build := exec.Command("nix", "--extra-experimental-features", "nix-command flakes", "build", "--no-link", "--print-out-paths", "--impure", "--expr",
		fmt.Sprintf(`import %s/nix/tests/rescue.nix { nixpkgs = (builtins.getFlake "path:%s").inputs.nixpkgs; server = %t; }`, root, root, server))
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
	said := ""
	waitFor(v.t, "the rescue system", 3*time.Minute, func() bool {
		port := v.port
		if server {
			port = v.rescuePort
		}
		out, err := v.tryPort(port, "true")
		if err != nil && out != said {
			said = out
			v.t.Logf("not yet: %s", said)
		}
		return err == nil
	})
	return c
}

func (v *testVM) try(script string) (string, error) { return v.tryPort(v.port, script) }

func (v *testVM) tryPort(port, script string) (string, error) {
	out, err := exec.Command("ssh", "-i", v.key, "-p", port, "-o", "BatchMode=yes", "-o", "ConnectTimeout=5",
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
	if !haveKVM() {
		d *= 6
	}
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
