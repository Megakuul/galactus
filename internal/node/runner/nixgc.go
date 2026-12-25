package runner

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/megakuul/galactus/internal/proto"
)

// Nix garbage
//
// Everything a job has nix build or download lands in the machine's own
// /nix/store, outside the workspace. Its dev shell is kept by a root in the
// workspace; the rest, and the dev shell once the workspace is gone, is
// garbage that nix keeps until somebody collects it. Nobody did, and the
// machines ran full of it. Nix's own collector removes only what no root
// (system, profile, dev shell, `result` link) and no running process uses.

const nixStoreDir = "/nix/store"

// Nix is the nix binary jobs use; empty where there is none.
func (r *Runner) Nix() string { return r.nix }

// NixDisk is what is free on the disk that holds the Nix store.
func NixDisk() (free, total uint64, ok bool) { return diskSpace(nixStoreDir) }

// NixGarbageDue is how much garbage to collect with this much free: nothing
// while three times the reserve is free (at most 30 GiB), else enough for
// five times, so that it is not due again at once.
func NixGarbageDue(free, total uint64) uint64 {
	keep := proto.DiskReserve(total)
	if free >= 3*keep {
		return 0
	}
	return 5*keep - free
}

// CollectNix has nix delete garbage until most bytes are freed (0: all of
// it) and returns nix's own summary.
func CollectNix(ctx context.Context, nix string, most uint64) (string, error) {
	args := []string{"--gc"}
	if most > 0 {
		args = append(args, "--max-freed", strconv.FormatUint(most, 10))
	}
	// Both streams: which one has the summary depends on nix's version.
	out, err := nixStore(ctx, nix, args...).CombinedOutput()
	summary := lastLine(out)
	if err != nil {
		return "", fmt.Errorf("nix-store --gc: %w: %s", err, summary)
	}
	return summary, nil
}

// NixGarbage counts the store paths CollectNix could delete.
func NixGarbage(ctx context.Context, nix string) (int, error) {
	out, err := nixStore(ctx, nix, "--gc", "--print-dead").Output()
	if err != nil {
		return 0, fmt.Errorf("nix-store --gc --print-dead: %w", err)
	}
	return bytes.Count(out, []byte(nixStoreDir+"/")), nil
}

func nixStore(ctx context.Context, nix string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, filepath.Join(filepath.Dir(nix), "nix-store"), args...)
}

func lastLine(out []byte) string {
	s := strings.TrimSpace(string(out))
	return s[strings.LastIndexByte(s, '\n')+1:]
}
