package winvm

import (
	"regexp"
	"testing"
)

func TestQEMUArgsGolden(t *testing.T) {
	c := testConfig(t)
	mac := macFor(c.Name)

	t.Run("windows 11 install under systemd", func(t *testing.T) {
		golden(t, "qemu-win11-install.args", argLines(qemuArgs(c, mac, true, false)))
	})
	t.Run("windows 11 installed", func(t *testing.T) {
		golden(t, "qemu-win11-installed.args", argLines(qemuArgs(c, mac, false, false)))
	})
	t.Run("server without tpm, daemonized, tcg", func(t *testing.T) {
		c := c
		c.TPM, c.SecureBoot, c.Accel, c.MaxCPUs = false, false, AccelTCG, c.CPUs
		golden(t, "qemu-server-tcg-daemon.args", argLines(qemuArgs(c, mac, false, true)))
	})
}

func TestHelperCommandLinesGolden(t *testing.T) {
	c := testConfig(t)
	golden(t, "swtpm.args", argLines(swtpmArgs(c, false)))
	golden(t, "swtpm-daemon.args", argLines(swtpmArgs(c, true)))
	golden(t, "xorriso.args", argLines(xorrisoArgs("/tmp/stage", "/tmp/config.iso")))
	golden(t, "systemd-run.args", argLines(systemdRunArgs(true, c.unit(), "Galactus Windows VM win11",
		c.path(fileQEMULog), cgroupProps(float64(c.CPUs), c.MemoryBytes), []string{"/bin/qemu-system-x86_64", "-name", "x"})))
	golden(t, "systemd-run-system.args", argLines(systemdRunArgs(false, c.tpmUnit(), "TPM", c.path(fileTPMLog), nil, []string{"/bin/swtpm"})))
}

func TestCgroupProps(t *testing.T) {
	got := cgroupProps(2.5, 4<<30)
	want := []string{"CPUQuota=250%", "MemoryMax=4831838208"} // 4 GiB + 512 MiB
	if got[0] != want[0] || got[1] != want[1] {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestMACIsStableAndLocal(t *testing.T) {
	a, b := macFor("win11"), macFor("server")
	if a != macFor("win11") || a == b {
		t.Errorf("MAC must depend on the name only: %s %s", a, b)
	}
	if !regexp.MustCompile(`^52:54:00(:[0-9a-f]{2}){3}$`).MatchString(a) {
		t.Errorf("unexpected MAC %s", a)
	}
}
