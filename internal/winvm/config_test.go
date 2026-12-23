package winvm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigDefaults(t *testing.T) {
	// The state directory is relative to the working directory and has to
	// stay short enough for unix sockets, wherever the checkout is.
	t.Chdir("/")
	t.Setenv(EnvOVMFCode, "/fw/code")
	t.Setenv(EnvOVMFVars, "/fw/vars")
	t.Setenv(EnvVirtioWin, "/virtio")
	c, err := Config{Name: "ci-win", StateDir: "state", CPUs: 2, MemoryBytes: 4 << 30, DiskBytes: 64 << 30}.withDefaults()
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(c.StateDir) {
		t.Errorf("state dir not absolute: %s", c.StateDir)
	}
	for name, got := range map[string][2]string{
		"accel":    {c.Accel, AccelKVM},
		"cgroup":   {c.Cgroup, CgroupSystemd},
		"code":     {c.OVMFCode, "/fw/code"},
		"vars":     {c.OVMFVars, "/fw/vars"},
		"virtio":   {c.VirtioWinDir, "/virtio"},
		"computer": {c.Guest.ComputerName, "ci-win"},
		"user":     {c.Guest.Username, "galactus"},
		"node":     {c.Helper.NodeName, "ci-win"},
		"start":    {c.Helper.Start, HelperStartTask},
		"unit":     {c.unit(), "galactus-winvm-ci-win.service"},
	} {
		if got[0] != got[1] {
			t.Errorf("%s: got %q, want %q", name, got[0], got[1])
		}
	}
	if c.MaxCPUs != 2 {
		t.Errorf("max cpus: got %d, want 2", c.MaxCPUs)
	}
}

func TestConfigValidation(t *testing.T) {
	base := func() Config {
		return Config{Name: "win", StateDir: "/s", CPUs: 2, MemoryBytes: 4 << 30, DiskBytes: 64 << 30, OVMFCode: "/c", OVMFVars: "/v"}
	}
	for name, tc := range map[string]struct {
		mod  func(*Config)
		want string
	}{
		"name too long":      {func(c *Config) { c.Name = "a-very-long-name-indeed" }, "name"},
		"name upper case":    {func(c *Config) { c.Name = "Win" }, "name"},
		"no state dir":       {func(c *Config) { c.StateDir = "" }, "state_dir is required"},
		"comma in state dir": {func(c *Config) { c.StateDir = "/a,b" }, "commas"},
		"long state dir":     {func(c *Config) { c.StateDir = "/" + strings.Repeat("x", 100) }, "too long"},
		"no cpus":            {func(c *Config) { c.CPUs = 0 }, "cpus must be"},
		"max below cpus":     {func(c *Config) { c.MaxCPUs = 1 }, "max_cpus"},
		"little memory":      {func(c *Config) { c.MemoryBytes = 512 << 20 }, "at least 1 GiB"},
		"odd memory":         {func(c *Config) { c.MemoryBytes = 4<<30 + 1 }, "multiple of 1 MiB"},
		"small disk":         {func(c *Config) { c.DiskBytes = 1 << 30 }, "disk_bytes"},
		"bad accel":          {func(c *Config) { c.Accel = "xen" }, "accel"},
		"bad cgroup":         {func(c *Config) { c.Cgroup = "docker" }, "cgroup"},
		"no firmware":        {func(c *Config) { c.OVMFCode = "" }, "UEFI firmware not configured"},
		"bad helper start":   {func(c *Config) { c.Helper.Start = "cron" }, "helper.start"},
		"image name and idx": {func(c *Config) { c.Guest.ImageName, c.Guest.ImageIndex = "x", 1 }, "mutually exclusive"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(EnvOVMFCode, "")
			c := base()
			tc.mod(&c)
			if _, err := New(c); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got error %v, want one containing %q", err, tc.want)
			}
		})
	}
	if _, err := New(base()); err != nil {
		t.Errorf("base config rejected: %v", err)
	}
}

func TestValidateForInstallReportsEverything(t *testing.T) {
	t.Setenv(EnvVirtioWin, "")
	c, err := Config{Name: "win", StateDir: "/s", CPUs: 2, MemoryBytes: 4 << 30, DiskBytes: 64 << 30, OVMFCode: "/c", OVMFVars: "/v"}.withDefaults()
	if err != nil {
		t.Fatal(err)
	}
	err = c.validateForInstall()
	if err == nil {
		t.Fatal("empty install configuration accepted")
	}
	for _, want := range []string{"accept_eula", "install_iso is required", "galactus does not download one", "virtio-win", "driver_dir", "binary_path", "control_plane_url", "enrol_token"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q:\n%v", want, err)
		}
	}

	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c.InstallISO, c.VirtioWinDir, c.Helper.BinaryPath = file, dir, file
	c.Guest.AcceptEULA, c.Guest.DriverDir = true, "w11"
	c.Helper.ControlPlaneURL, c.Helper.EnrolToken = "https://cp", "tok"
	if err := c.validateForInstall(); err != nil {
		t.Errorf("complete install configuration rejected: %v", err)
	}
	c.Guest.DriverDir = `..\w11`
	if err := c.validateForInstall(); err == nil {
		t.Error("driver_dir with path separators accepted")
	}
}
