package storage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestUsableWithoutItsDisk(t *testing.T) {
	root := t.TempDir()
	d := New(filepath.Join(root, "data"), filepath.Join(root, "disks"))
	logs, disk := filepath.Join(root, "data", "deploy", "logs"), filepath.Join(root, "disks", "a")
	real := filepath.Join(disk, subdir, "deploy-logs-1")
	put := func(p, text string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{real, filepath.Dir(logs)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(real, "old"), "old")
	put(filepath.Join(real, "both"), "old")
	if err := os.Symlink(real, logs); err != nil {
		t.Fatal(err)
	}
	usable := func() {
		t.Helper()
		if err := d.Usable(context.Background(), logs); err != nil {
			t.Fatal(err)
		}
	}
	usable()
	if err := os.Rename(disk, filepath.Join(root, "away")); err != nil {
		t.Fatal(err)
	}
	for range 2 { // two starts without it
		usable()
	}
	put(filepath.Join(logs, "new"), "new")
	put(filepath.Join(logs, "both"), "new")
	if err := os.Rename(filepath.Join(root, "away"), disk); err != nil {
		t.Fatal(err)
	}
	if err := d.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	usable()
	for name, want := range map[string]string{"old": "old", "new": "new", "both": "new"} {
		if got, err := os.ReadFile(filepath.Join(real, name)); err != nil || string(got) != want {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	if to, err := os.Readlink(logs); err != nil || to != real {
		t.Errorf("the link goes to %q: %v", to, err)
	}
}
