//go:build linux

package winvm

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The tests below run the real programs. They need the runtime from
// nix/winvm.nix (run the tests under its galactus-winvm-env) and are skipped
// without it. None of them boots Windows: the VM has an empty disk and sits
// in the firmware, which is enough to exercise everything on the host side.

func requireRuntime(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH: run under galactus-winvm-env from nix/winvm.nix", tool)
		}
	}
	for _, env := range []string{EnvOVMFCode, EnvOVMFVars, EnvVirtioWin} {
		if os.Getenv(env) == "" {
			t.Skipf("%s not set: run under galactus-winvm-env from nix/winvm.nix", env)
		}
	}
}

// emptyVMConfig describes a VM whose "Windows ISO" and "helper" are dummy
// files.
func emptyVMConfig(t *testing.T, name string) Config {
	t.Helper()
	dir := t.TempDir()
	iso := filepath.Join(dir, "not-windows.iso")
	if err := os.WriteFile(iso, make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(dir, "galactus-node.exe")
	if err := os.WriteFile(helper, []byte("MZ this is not a real helper"), 0o600); err != nil {
		t.Fatal(err)
	}
	accel := AccelKVM
	if err := checkKVM(); err != nil {
		t.Logf("falling back to TCG: %v", err)
		accel = AccelTCG
	}
	// Lets the fallback itself be tested on a machine that has KVM.
	if os.Getenv("GALACTUS_WINVM_TEST_ACCEL") == AccelTCG {
		accel = AccelTCG
	}
	return Config{
		Name:        name,
		StateDir:    filepath.Join(dir, "vm"),
		InstallISO:  iso,
		DiskBytes:   16 << 30,
		CPUs:        1,
		MaxCPUs:     3,
		MemoryBytes: 1 << 30,
		Accel:       accel,
		Guest:       Guest{AcceptEULA: true, DriverDir: "w11", ImageName: "Windows 11 Pro"},
		Helper:      Helper{BinaryPath: helper, ControlPlaneURL: "https://cp.example", EnrolToken: "secret-token-123"},
	}
}

func TestConfigDriveContents(t *testing.T) {
	requireRuntime(t, "xorriso")
	cfg := emptyVMConfig(t, "cfgdrive")
	v, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := v.Config()
	c.Guest.Password = "Secret-pw-1"
	if err := os.MkdirAll(c.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	iso := filepath.Join(c.StateDir, "config.iso")
	if err := buildConfigDrive(context.Background(), c, iso); err != nil {
		t.Fatal(err)
	}

	// Read the image back with a separate xorriso run, asking for the Joliet
	// tree, which is the one Windows reads.
	out := filepath.Join(t.TempDir(), "extracted")
	// The extracted tree comes out without write permission.
	t.Cleanup(func() {
		filepath.WalkDir(out, func(p string, _ os.DirEntry, _ error) error { os.Chmod(p, 0o700); return nil })
	})
	cmd := exec.Command("xorriso", "-rockridge", "off", "-joliet", "on", "-osirrox", "on", "-indev", iso, "-extract", "/", out)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("xorriso extract: %v\n%s", err, b)
	}
	pvd, err := exec.Command("xorriso", "-indev", iso, "-pvd_info").CombinedOutput()
	if err != nil || !bytes.Contains(pvd, []byte("Volume Id    : GALACTUS")) {
		t.Errorf("volume label is not GALACTUS: %v\n%s", err, pvd)
	}

	read := func(rel string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(out, rel))
		if err != nil {
			t.Fatalf("config drive lacks %s: %v", rel, err)
		}
		return b
	}
	wantUnattend, _ := renderUnattend(c)
	if !bytes.Equal(read("autounattend.xml"), wantUnattend) {
		t.Error("autounattend.xml on the drive differs from the rendered one")
	}
	wantScript, _ := renderFirstBoot(c)
	if !bytes.Equal(read("galactus/firstboot.ps1"), wantScript) {
		t.Error("firstboot.ps1 on the drive differs from the rendered one")
	}
	if string(read("galactus/enrol-token")) != "secret-token-123" {
		t.Error("enrolment token wrong")
	}
	if !bytes.HasPrefix(read("galactus/galactus-node.exe"), []byte("MZ")) {
		t.Error("helper binary wrong")
	}
	if !bytes.Contains(read("galactus/enrol.json"), []byte("https://cp.example")) {
		t.Error("enrol.json lacks the control plane URL")
	}
	for _, f := range []string{"drivers/viostor/viostor.inf", "drivers/viostor/viostor.sys", "drivers/viostor/viostor.cat", "drivers/NetKVM/netkvm.inf", "drivers/Balloon/balloon.inf", "drivers/Balloon/blnsvr.exe"} {
		want, err := os.ReadFile(filepath.Join(c.VirtioWinDir, strings.Replace(strings.TrimPrefix(f, "drivers/"), "/", "/w11/amd64/", 1)))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(read(f), want) {
			t.Errorf("%s differs from virtio-win", f)
		}
	}
	if m, _ := filepath.Glob(filepath.Join(out, "drivers/*/*.pdb")); len(m) != 0 {
		t.Errorf("debug symbols on the config drive: %v", m)
	}
	// The staging directory held the token; it must be gone.
	if m, _ := filepath.Glob(filepath.Join(c.StateDir, "config-drive-*")); len(m) != 0 {
		t.Errorf("staging directory left behind: %v", m)
	}
	if fi, _ := os.Stat(iso); fi.Mode().Perm() != 0o600 {
		t.Errorf("config drive is readable by others: %v", fi.Mode())
	}

	c.Guest.DriverDir = "w95"
	if err := buildConfigDrive(context.Background(), c, iso); err == nil || !strings.Contains(err.Error(), "check guest.driver_dir") {
		t.Errorf("unknown Windows version: got %v", err)
	}
}

func TestLifecycleEmptyVM(t *testing.T) {
	for _, mode := range []string{CgroupNone, CgroupSystemd} {
		for _, tpm := range []bool{false, true} {
			name := mode
			if tpm {
				name += "-tpm"
			}
			t.Run(name, func(t *testing.T) { lifecycle(t, "t-"+name, mode, tpm) })
		}
	}
}

func lifecycle(t *testing.T, name, mode string, tpm bool) {
	requireRuntime(t, "qemu-system-x86_64", "qemu-img", "xorriso")
	if tpm {
		requireRuntime(t, "swtpm")
	}
	if mode == CgroupSystemd {
		requireRuntime(t, "systemd-run", "systemctl")
		if err := checkCgroupControllers(); err != nil {
			t.Skip(err)
		}
	}
	cfg := emptyVMConfig(t, name)
	cfg.Cgroup, cfg.TPM, cfg.SecureBoot = mode, tpm, tpm
	v, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	v.bootKeyWindow = 0
	c := v.Config()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	t.Cleanup(func() { v.Destroy(context.Background()) })

	if _, err := v.Status(ctx); !errors.Is(err, ErrNotCreated) {
		t.Fatalf("Status before Create: %v", err)
	}
	if err := v.Start(ctx); !errors.Is(err, ErrNotCreated) {
		t.Fatalf("Start before Create: %v", err)
	}
	if err := v.Create(ctx); err != nil {
		t.Fatal(err)
	}
	if err := v.Create(ctx); !errors.Is(err, ErrExists) {
		t.Fatalf("second Create: %v", err)
	}
	st, err := v.Status(ctx)
	if err != nil || st.Running || st.Phase != PhaseCreated {
		t.Fatalf("Status after Create: %+v, %v", st, err)
	}
	if err := v.SetCPUs(ctx, 1); !errors.Is(err, ErrNotRunning) {
		t.Errorf("SetCPUs on a stopped VM: %v", err)
	}
	info, err := exec.Command("qemu-img", "info", c.path(fileDisk)).CombinedOutput()
	if err != nil || !bytes.Contains(info, []byte("virtual size: 16 GiB")) {
		t.Errorf("disk: %v\n%s", err, info)
	}

	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx); !errors.Is(err, ErrRunning) {
		t.Errorf("second Start: %v", err)
	}
	st, err = v.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Running || st.RunState != "running" || st.CPUs != 1 || st.MemoryBytes != 1<<30 || st.Phase != PhaseInstalling {
		t.Fatalf("Status after Start: %+v", st)
	}

	cgroupFile := func(file string) string {
		t.Helper()
		b, err := os.ReadFile("/proc/" + strconv.Itoa(st.PID) + "/cgroup")
		if err != nil {
			t.Fatal(err)
		}
		_, rel, _ := strings.Cut(strings.TrimSpace(string(b)), "::")
		if !strings.HasSuffix(rel, "/"+c.unit()) {
			t.Fatalf("QEMU is not in its own unit's cgroup: %s", rel)
		}
		out, err := os.ReadFile(filepath.Join("/sys/fs/cgroup", rel, file))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	if mode == CgroupSystemd {
		if st.Unit != c.unit() {
			t.Errorf("unit %q", st.Unit)
		}
		if got := cgroupFile("cpu.max"); got != "100000 100000" {
			t.Errorf("cpu.max = %q, want one core", got)
		}
		if got := cgroupFile("memory.max"); got != strconv.Itoa(1<<30+qemuOverheadBytes) {
			t.Errorf("memory.max = %q", got)
		}
	}

	// The key press Start uses on the first boot.
	if q, err := DialQMP(ctx, c.path(fileQMP)); err != nil {
		t.Errorf("dial QMP: %v", err)
	} else {
		if err := q.SendKey(ctx, "ret"); err != nil {
			t.Errorf("SendKey: %v", err)
		}
		q.Close()
	}

	// Growing the share adds vCPUs; shrinking only lowers the quota.
	if err := v.SetCPUs(ctx, 2.5); err != nil {
		t.Fatal(err)
	}
	if st2, _ := v.Status(ctx); st2.CPUs != 3 {
		t.Errorf("vCPUs after SetCPUs(2.5): %d, want 3", st2.CPUs)
	}
	if mode == CgroupSystemd {
		if got := cgroupFile("cpu.max"); got != "250000 100000" {
			t.Errorf("cpu.max = %q, want 2.5 cores", got)
		}
	}
	if err := v.SetCPUs(ctx, 0.5); err != nil {
		t.Fatal(err)
	}
	if st2, _ := v.Status(ctx); st2.CPUs != 3 {
		t.Errorf("vCPUs after lowering the share: %d, want 3 (they cannot be removed)", st2.CPUs)
	}
	if mode == CgroupSystemd {
		if got := cgroupFile("cpu.max"); got != "50000 100000" {
			t.Errorf("cpu.max = %q, want half a core", got)
		}
	}
	if err := v.SetCPUs(ctx, 4); !errors.Is(err, ErrNeedsRestart) {
		t.Errorf("SetCPUs above max_cpus: %v", err)
	}

	// Nothing in this VM answers the balloon, so shrinking must time out
	// and leave the limit alone.
	if err := v.SetMemory(ctx, 2<<30, time.Second); !errors.Is(err, ErrNeedsRestart) {
		t.Errorf("SetMemory above the guest's RAM: %v", err)
	}
	if err := v.SetMemory(ctx, 1<<30, time.Second); err != nil {
		t.Errorf("SetMemory to the current size: %v", err)
	}
	if mode == CgroupSystemd {
		before := cgroupFile("memory.max")
		// Not below 1 GiB, so use a VM-sized request that is merely refused.
		err := v.balloonShrinkForTest(ctx, 512<<20)
		if !errors.Is(err, ErrGuestUnresponsive) {
			t.Errorf("shrinking without a guest: %v", err)
		}
		if after := cgroupFile("memory.max"); after != before {
			t.Errorf("memory.max changed from %s to %s although the guest did not comply", before, after)
		}
	}

	if got, _ := os.ReadFile(c.path(fileSerial)); got == nil {
		t.Error("no serial log")
	}

	// The firmware ignores the power button, so this exercises the whole
	// escalation: powerdown, timeout, quit.
	start := time.Now()
	if err := v.Stop(ctx, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 2*time.Second {
		t.Errorf("Stop returned after %v, before the grace period ended", d)
	}
	st, err = v.Status(ctx)
	if err != nil || st.Running {
		t.Fatalf("Status after Stop: %+v, %v", st, err)
	}
	if _, err := os.Stat("/proc/" + strconv.Itoa(st.PID)); st.PID != 0 && err == nil {
		t.Error("QEMU still alive")
	}
	if tpm {
		// swtpm must have gone with QEMU.
		deadline := time.Now().Add(5 * time.Second)
		for {
			out, _ := exec.Command("pgrep", "-f", c.path(fileTPMSock)).Output()
			if len(bytes.TrimSpace(out)) == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Errorf("swtpm still running: %s", out)
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	if err := v.Stop(ctx, 0); err != nil {
		t.Errorf("Stop of a stopped VM: %v", err)
	}

	// The guest reports through the serial port. Simulate its last line
	// and check that the VM leaves the installation phase for good.
	if err := os.WriteFile(c.path(fileSerial), []byte("noise\r\n"+serialMarker+" firstboot-start\r\n"+serialMarker+" firstboot-done\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err = v.Status(ctx)
	if err != nil || st.Phase != PhaseInstalled || len(st.GuestLog) != 2 {
		t.Fatalf("Status after the guest reported: %+v, %v", st, err)
	}
	if _, err := os.Stat(c.path(fileConfigISO)); err == nil {
		t.Error("config drive with the enrolment token kept after installation")
	}
	// An installed VM starts without the ISO and without the helper binary.
	os.Remove(c.InstallISO)
	os.Remove(c.Helper.BinaryPath)
	if err := v.Start(ctx); err != nil {
		t.Fatalf("Start of an installed VM: %v", err)
	}
	st, _ = v.Status(ctx)
	cmdline, _ := os.ReadFile("/proc/" + strconv.Itoa(st.PID) + "/cmdline")
	if bytes.Contains(cmdline, []byte("media=cdrom")) {
		t.Error("installed VM started with installation media attached")
	}

	// Destroy must cope with a running VM and remove the directory.
	keep := filepath.Join(c.StateDir, "owner-notes.txt")
	if err := os.WriteFile(keep, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := v.Destroy(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("/proc/" + strconv.Itoa(st.PID)); err == nil {
		t.Error("QEMU survived Destroy")
	}
	left, _ := os.ReadDir(c.StateDir)
	if len(left) != 1 || left[0].Name() != "owner-notes.txt" {
		var names []string
		for _, e := range left {
			names = append(names, e.Name())
		}
		t.Errorf("after Destroy the state directory holds %v, want only the foreign file", names)
	}
	os.Remove(keep)
	if err := v.Destroy(ctx); err != nil {
		t.Errorf("second Destroy: %v", err)
	}
}

// balloonShrinkForTest asks for less memory than SetMemory accepts for a
// real guest, which is fine for a VM without one.
func (v *VM) balloonShrinkForTest(ctx context.Context, bytes uint64) error {
	q, err := DialQMP(ctx, v.cfg.path(fileQMP))
	if err != nil {
		return err
	}
	defer q.Close()
	return v.balloonTo(ctx, q, bytes, time.Second)
}

func TestStartFailureIsReported(t *testing.T) {
	requireRuntime(t, "qemu-system-x86_64", "qemu-img", "xorriso")
	cfg := emptyVMConfig(t, "t-broken")
	cfg.Cgroup = CgroupNone
	v, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	v.bootKeyWindow = 0
	ctx := context.Background()
	t.Cleanup(func() { v.Destroy(ctx) })
	if err := v.Create(ctx); err != nil {
		t.Fatal(err)
	}
	// A disk QEMU cannot open: the error must say so, not time out.
	if err := os.WriteFile(v.Config().path(fileDisk), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = v.Start(ctx)
	if err == nil || !strings.Contains(err.Error(), "disk.qcow2") {
		t.Fatalf("Start with a broken disk: %v", err)
	}
	if st, _ := v.Status(ctx); st.Running {
		t.Error("VM reported running after a failed start")
	}
}

func TestCheckKVMErrors(t *testing.T) {
	old := kvmDevice
	t.Cleanup(func() { kvmDevice = old })

	kvmDevice = filepath.Join(t.TempDir(), "kvm")
	err := checkKVM()
	if !errors.Is(err, ErrNoKVM) || !strings.Contains(err.Error(), "Enable virtualisation") {
		t.Errorf("missing device: %v", err)
	}

	if os.Geteuid() != 0 {
		if err := os.WriteFile(kvmDevice, nil, 0); err != nil {
			t.Fatal(err)
		}
		err = checkKVM()
		if !errors.Is(err, ErrNoKVM) || !strings.Contains(err.Error(), "kvm group") {
			t.Errorf("unreadable device: %v", err)
		}
	}

	// Start must refuse before it launches anything.
	requireRuntime(t, "qemu-img", "xorriso")
	cfg := emptyVMConfig(t, "t-nokvm")
	cfg.Accel, cfg.Cgroup = AccelKVM, CgroupNone
	v, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	t.Cleanup(func() { v.Destroy(ctx) })
	if err := v.Create(ctx); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx); !errors.Is(err, ErrNoKVM) {
		t.Errorf("Start without KVM: %v", err)
	}
}
