package nixgc

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCollect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script")
	}
	dir := t.TempDir()
	script := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "nix-store"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	nix := filepath.Join(dir, "nix")
	script(`echo "deleting garbage..." >&2; echo "called with $*"`)
	if got, err := Collect(t.Context(), nix, 1000); err != nil || got != "called with --gc --max-freed 1000" {
		t.Fatalf("%q %v", got, err)
	}
	script(`echo "error: cannot connect to the daemon" >&2; exit 1`)
	if _, err := Collect(t.Context(), nix, 0); err == nil || !strings.Contains(err.Error(), "cannot connect") {
		t.Fatalf("%v", err)
	}
}

func TestFreed(t *testing.T) {
	for in, want := range map[string]uint64{
		"1 store paths deleted, 0.0 KiB freed":     0,
		"5013 store paths deleted, 1.5 GiB freed":  3 << 29,
		"12 store paths deleted, 512.00 MiB freed": 512 << 20,
		"3 store paths deleted, 17 B freed":        17,
	} {
		if got, ok := Freed(in); !ok || got != want {
			t.Errorf("%q: %d %v, want %d", in, got, ok, want)
		}
	}
	if _, ok := Freed("note: hard linking is currently saving 1.0 MiB"); ok {
		t.Error("a line without a result was read as one")
	}
}
