//go:build linux

package winvm

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const fileLock = "lock"

// ErrNoKVM is returned when the host cannot run hardware-accelerated guests.
var ErrNoKVM = errors.New("winvm: KVM is not usable")

var kvmDevice = "/dev/kvm"

// checkKVM opens /dev/kvm the way QEMU will, so the owner gets the reason
// up front instead of a QEMU failure in a log file.
func checkKVM() error {
	f, err := os.OpenFile(kvmDevice, os.O_RDWR, 0)
	switch {
	case err == nil:
		f.Close()
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: /dev/kvm does not exist. Enable virtualisation (VT-x/AMD-V) in the firmware and load the kvm_intel or kvm_amd module; inside a VM, nested virtualisation must be enabled on the outer host", ErrNoKVM)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("%w: no permission to open /dev/kvm. Add the user running galactus-node to the kvm group", ErrNoKVM)
	default:
		return fmt.Errorf("%w: %v", ErrNoKVM, err)
	}
}

// checkCgroupControllers verifies that the systemd instance the VM will run
// under may limit CPU and memory. Distributions differ in what they delegate
// to user managers, and a missing controller makes systemd ignore the limit
// without failing.
func checkCgroupControllers() error {
	if !userManager() {
		return nil
	}
	uid := strconv.Itoa(os.Getuid())
	path := filepath.Join("/sys/fs/cgroup/user.slice", "user-"+uid+".slice", "user@"+uid+".service", "cgroup.controllers")
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("winvm: cannot limit the VM: no systemd user session with cgroup v2 found (%v). Run under a user session, or set cgroup to %q to run without limits", err, CgroupNone)
	}
	have := strings.Fields(string(b))
	for _, want := range []string{"cpu", "memory"} {
		found := false
		for _, h := range have {
			found = found || h == want
		}
		if !found {
			return fmt.Errorf("winvm: cannot limit the VM: the %s cgroup controller is not delegated to user sessions (have: %s). Add Delegate=cpu cpuset io memory pids to user@.service, or set cgroup to %q to run without limits", want, strings.Join(have, " "), CgroupNone)
		}
	}
	return nil
}

// lockDir takes an exclusive lock on the state directory so that two
// processes do not start or destroy the same VM at once.
func lockDir(dir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(dir, fileLock), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("winvm: lock %s: %w", dir, err)
	}
	return func() { f.Close() }, nil
}

func pidCommandContains(pid int, needle string) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	return err == nil && strings.Contains(string(b), needle)
}

func killPID(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) }

func lookPath(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("winvm: %s not found on PATH: the winvm runtime from nix/winvm.nix provides it: %w", name, err)
	}
	// systemd resolves relative paths against its own directory.
	return filepath.Abs(p)
}
