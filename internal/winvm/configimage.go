package winvm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// stageConfigDrive writes the contents of the config drive into dir:
//
//	autounattend.xml            answer file, found by Windows Setup in the root
//	galactus/firstboot.ps1      run at the first logon
//	galactus/galactus-node.exe  the helper
//	galactus/enrol-token        one-time enrolment token
//	galactus/enrol.json         control plane URL and node name, for people
//	drivers/<name>/...          virtio drivers for this Windows version
func stageConfigDrive(c Config, dir string) error {
	unattend, err := renderUnattend(c)
	if err != nil {
		return err
	}
	firstboot, err := renderFirstBoot(c)
	if err != nil {
		return err
	}
	info, err := json.MarshalIndent(map[string]string{
		"control_plane_url": c.Helper.ControlPlaneURL,
		"node_name":         c.Helper.NodeName,
	}, "", "  ")
	if err != nil {
		return err
	}

	g := filepath.Join(dir, "galactus")
	if err := os.MkdirAll(g, 0o700); err != nil {
		return err
	}
	for name, data := range map[string][]byte{
		filepath.Join(dir, "autounattend.xml"): unattend,
		filepath.Join(g, "firstboot.ps1"):      firstboot,
		filepath.Join(g, "enrol-token"):        []byte(c.Helper.EnrolToken),
		filepath.Join(g, "enrol.json"):         info,
	} {
		if err := os.WriteFile(name, data, 0o600); err != nil {
			return err
		}
	}
	if err := copyFile(c.Helper.BinaryPath, filepath.Join(g, "galactus-node.exe")); err != nil {
		return fmt.Errorf("copy helper binary: %w", err)
	}

	for _, d := range guestDrivers {
		src := filepath.Join(c.VirtioWinDir, d, c.Guest.DriverDir, "amd64")
		if _, err := os.Stat(src); err != nil {
			// Setup cannot see the disk without the storage driver;
			// the others are conveniences a version may lack.
			if d == "viostor" || d == "NetKVM" {
				return fmt.Errorf("virtio-win has no %s driver for %q (looked in %s): check guest.driver_dir", d, c.Guest.DriverDir, src)
			}
			continue
		}
		if err := copyDrivers(src, filepath.Join(dir, "drivers", d)); err != nil {
			return fmt.Errorf("copy %s driver: %w", d, err)
		}
	}
	return nil
}

// copyDrivers copies a driver directory without the debug symbols, which
// make up most of its size.
func copyDrivers(src, dst string) error {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	return fs.WalkDir(os.DirFS(src), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == "." {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, p), 0o700)
		}
		if strings.EqualFold(filepath.Ext(p), ".pdb") {
			return nil
		}
		return copyFile(filepath.Join(src, p), filepath.Join(dst, p))
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	// Sources in the Nix store are read-only; the copy must stay removable.
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// buildConfigDrive stages the config drive and packs it into an ISO 9660
// image with Joliet names, which Windows Setup reads without drivers.
func buildConfigDrive(ctx context.Context, c Config, out string) error {
	stage, err := os.MkdirTemp(c.StateDir, "config-drive-")
	if err != nil {
		return err
	}
	// The staging directory holds the enrolment token.
	defer os.RemoveAll(stage)

	if err := stageConfigDrive(c, stage); err != nil {
		return err
	}
	tmp := out + ".tmp"
	os.Remove(tmp)
	if _, err := run(ctx, "xorriso", xorrisoArgs(stage, tmp)...); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("build config drive: %w", err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, out)
}

// run executes a helper program and returns its standard output. On failure
// the error carries what the program printed, which is usually the only
// explanation there is.
func run(ctx context.Context, name string, args ...string) ([]byte, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return nil, fmt.Errorf("%s not found on PATH: the winvm runtime from nix/winvm.nix provides it: %w", name, err)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(string(out))
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) && msg != "" {
			return out, fmt.Errorf("%s: %w: %s", name, err, msg)
		}
		return out, fmt.Errorf("%s: %w", name, err)
	}
	return out, nil
}
