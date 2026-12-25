package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNixGarbageDue(t *testing.T) {
	const gib = 1 << 30
	for _, c := range []struct{ free, total, want uint64 }{
		{31 * gib, 500 * gib, 0},
		{26 * gib, 500 * gib, 24 * gib},
		{0, 500 * gib, 50 * gib},
		{16 * gib, 100 * gib, 0}, // a small disk: 5 GiB of reserve
		{10 * gib, 100 * gib, 15 * gib},
		{0, 0, 0},
	} {
		if got := NixGarbageDue(c.free, c.total); got != c.want {
			t.Errorf("%d of %d GiB free: %d, want %d", c.free/gib, c.total/gib, got, c.want)
		}
	}
}

func TestCollectNix(t *testing.T) {
	skipWindows(t)
	dir := t.TempDir()
	script := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "nix-store"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	nix := filepath.Join(dir, "nix")
	script(`echo "deleting garbage..." >&2; echo "called with $*"`)
	if got, err := CollectNix(t.Context(), nix, 1000); err != nil || got != "called with --gc --max-freed 1000" {
		t.Fatalf("%q %v", got, err)
	}
	script(`echo "error: cannot connect to the daemon" >&2; exit 1`)
	if _, err := CollectNix(t.Context(), nix, 0); err == nil || !strings.Contains(err.Error(), "cannot connect") {
		t.Fatalf("%v", err)
	}
}
