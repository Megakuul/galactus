// Package nixgc has Nix collect the garbage in a machine's own /nix/store, for
// the helper on machines (D133) and for galactusd on its server (D208).
// Nix removes only what no root (system, profile, dev shell, `result` link) and
// no running process uses, and the daemon does it for any user it serves.
package nixgc

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const StoreDir = "/nix/store"

// Collect has nix delete garbage until most bytes are freed (0: all of it)
// and returns nix's own summary. nix is the path of any of its programs.
func Collect(ctx context.Context, nix string, most uint64) (string, error) {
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

// Garbage counts the store paths Collect could delete.
func Garbage(ctx context.Context, nix string) (int, error) {
	out, err := nixStore(ctx, nix, "--gc", "--print-dead").Output()
	if err != nil {
		return 0, fmt.Errorf("nix-store --gc --print-dead: %w", err)
	}
	return bytes.Count(out, []byte(StoreDir+"/")), nil
}

var freedRE = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?) ([KMGT]?)i?B freed`)

// Freed reads from nix's summary how many bytes a collection freed.
func Freed(summary string) (uint64, bool) {
	m := freedRE.FindStringSubmatch(summary)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}
	unit := map[string]float64{"": 1, "K": 1 << 10, "M": 1 << 20, "G": 1 << 30, "T": 1 << 40}[m[2]]
	return uint64(n * unit), true
}

func nixStore(ctx context.Context, nix string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, filepath.Join(filepath.Dir(nix), "nix-store"), args...)
}

func lastLine(out []byte) string {
	s := strings.TrimSpace(string(out))
	return s[strings.LastIndexByte(s, '\n')+1:]
}
