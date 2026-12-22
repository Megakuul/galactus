package winvm

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

// golden compares got with testdata/<name>. Run `go test -update` after an
// intended change and review the diff.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(got) {
		t.Errorf("%s differs from golden file.\n--- got ---\n%s\n--- want ---\n%s", name, got, want)
	}
}

// argLines renders an argument vector one argument per line, so a golden
// diff shows exactly which argument changed.
func argLines(args []string) []byte { return []byte(strings.Join(args, "\n") + "\n") }

// testConfig is a complete Windows 11 configuration with fixed paths.
func testConfig(t *testing.T) Config {
	t.Helper()
	c, err := Config{
		Name:         "win11",
		StateDir:     "/var/lib/galactus/winvm/win11",
		InstallISO:   "/srv/iso/Win11_24H2_English_x64.iso",
		DiskBytes:    80 << 30,
		CPUs:         4,
		MaxCPUs:      8,
		MemoryBytes:  8 << 30,
		TPM:          true,
		SecureBoot:   true,
		OVMFCode:     "/nix/store/x-OVMF-fd/FV/OVMF_CODE.ms.fd",
		OVMFVars:     "/nix/store/x-OVMF-fd/FV/OVMF_VARS.ms.fd",
		VirtioWinDir: "/nix/store/x-virtio-win",
		Guest: Guest{
			AcceptEULA: true,
			ProductKey: "AAAAA-BBBBB-CCCCC-DDDDD-EEEEE",
			ImageName:  "Windows 11 Pro",
			DriverDir:  "w11",
			Password:   `p&ss<w>rd"1`,
			Locale:     "de-CH",
			Keyboard:   "0807:00000807",
			TimeZone:   "W. Europe Standard Time",
		},
		Helper: Helper{
			BinaryPath:      "/srv/galactus-node.exe",
			ControlPlaneURL: "https://galactus.example.org",
			EnrolToken:      "one-time-token",
		},
	}.withDefaults()
	if err != nil {
		t.Fatal(err)
	}
	return c
}
