package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func workspace(t *testing.T, root, id string, unused time.Duration) {
	t.Helper()
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	stamp := filepath.Join(dir, "last-used")
	if err := os.WriteFile(stamp, make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-unused)
	os.Chtimes(stamp, when, when)
}

// TestCleaner: old workspaces go by themselves; Nix garbage goes when the
// disk gets short, not under running jobs unless it is nearly full, and a
// collection is not repeated at once unless a workspace went.
func TestCleaner(t *testing.T) {
	root := t.TempDir()
	workspace(t, root, "old", 8*24*time.Hour)
	workspace(t, root, "older", 9*24*time.Hour)
	workspace(t, root, "week", 6*24*time.Hour)
	workspace(t, root, "new", time.Hour)

	var due, missing uint64
	var asked []uint64
	idle := true
	fail := error(nil)
	start := time.Now()
	c := &cleaner{
		workDir: root, budget: 1 << 30, maxAge: defaultWorkspaceAge, logf: t.Logf,
		idle:    func() bool { return idle },
		missing: func() uint64 { return missing },
		nixDue:  func() uint64 { return due },
		collectNix: func(_ context.Context, most uint64) (string, error) {
			asked = append(asked, most)
			return "ok", fail
		},
		nextNix: start.Add(nixGCDelay),
	}
	step := func(at time.Duration, workspaces string, collections ...uint64) {
		t.Helper()
		asked = nil
		c.step(t.Context(), start.Add(at))
		ents, _ := os.ReadDir(root)
		var left []string
		for _, e := range ents {
			if !strings.HasPrefix(e.Name(), ".") {
				left = append(left, e.Name())
			}
		}
		if got := strings.Join(left, " "); got != workspaces || !slices.Equal(asked, collections) {
			t.Fatalf("after %s: workspaces %q, collections %v; want %q, %v", at, got, asked, workspaces, collections)
		}
	}
	due = 7
	step(0, "new week") // by age; no collection right after the start
	step(5*time.Minute, "new week")
	idle = false
	step(11*time.Minute, "new week") // a job runs and there is still room
	idle = true
	step(12*time.Minute, "new week", 7)
	step(13*time.Minute, "new week") // not again at once
	due = 0
	step(7*time.Hour, "new week") // enough room
	// Nearly full: under running jobs too, and the oldest workspace goes.
	due, missing, idle = 9, 1<<19, false
	step(8*time.Hour, "new", 9)
	missing, idle = 0, true
	step(8*time.Hour+time.Minute, "new", 9) // the dev shell of that workspace
	step(8*time.Hour+2*time.Minute, "new")
	// Collecting that fails is not fatal and not repeated at once.
	fail = errors.New("no daemon")
	step(15*time.Hour, "new", 9)
	step(15*time.Hour+time.Minute, "new")
	c.nixDue = nil // no nix here
	step(30*time.Hour, "new")
}

// TestCleanerFullAtStart: garbage goes first and at once, and a workspace only
// if that did not free enough.
func TestCleanerFullAtStart(t *testing.T) {
	for _, enough := range []bool{true, false} {
		root := t.TempDir()
		workspace(t, root, "older", 2*time.Hour)
		workspace(t, root, "newer", time.Hour)
		missing := uint64(1 << 19)
		collected := 0
		c := &cleaner{
			workDir: root, budget: 1 << 30, maxAge: defaultWorkspaceAge, logf: t.Logf,
			idle:    func() bool { return false },
			missing: func() uint64 { return missing },
			nixDue:  func() uint64 { return 5 },
			collectNix: func(context.Context, uint64) (string, error) {
				collected++
				if _, err := os.Stat(filepath.Join(root, "older")); err != nil {
					t.Error("a workspace went before the garbage")
				}
				if enough {
					missing = 0
				}
				return "ok", nil
			},
			nextNix: time.Now().Add(nixGCDelay),
		}
		c.step(t.Context(), time.Now())
		_, err := os.Stat(filepath.Join(root, "older"))
		if collected != 1 || (err == nil) != enough {
			t.Errorf("garbage was enough: %v; %d collections, older workspace: %v", enough, collected, err)
		}
		if _, err := os.Stat(filepath.Join(root, "newer")); err != nil {
			t.Error("more workspaces removed than needed")
		}
	}
}

// TestGCNix: `gc --nix` asks nix itself, and only then.
func TestGCNix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no nix on Windows")
	}
	bin, state := t.TempDir(), t.TempDir()
	calls := filepath.Join(bin, "calls")
	os.WriteFile(filepath.Join(bin, "nix"), []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(filepath.Join(bin, "nix-store"), []byte(`#!/bin/sh
echo "$*" >> "$(dirname "$0")/calls"
case "$*" in
*--print-dead) echo "finding garbage collector roots..." >&2; echo /nix/store/a; echo /nix/store/b ;;
*) echo "deleting garbage..."; echo "2 store paths deleted, 5.00 MiB freed" ;;
esac
`), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, errOut, code := run(t, "gc", "--state-dir", state); code != 0 {
		t.Fatal(errOut)
	}
	if _, err := os.Stat(calls); err == nil {
		t.Fatal("the Nix store was touched without --nix")
	}
	if out, errOut, code := run(t, "gc", "--state-dir", state, "--nix", "--dry-run"); code != 0 || !strings.Contains(out, "would delete 2 path(s)") {
		t.Fatalf("dry run: %d %q %q", code, out, errOut)
	}
	if out, errOut, code := run(t, "gc", "--state-dir", state, "--nix"); code != 0 || !strings.Contains(out, "2 store paths deleted, 5.00 MiB freed") {
		t.Fatalf("gc --nix: %d %q %q", code, out, errOut)
	}
	if b, _ := os.ReadFile(calls); string(b) != "--gc --print-dead\n--gc\n" {
		t.Fatalf("nix-store was called with %q", b)
	}
}
