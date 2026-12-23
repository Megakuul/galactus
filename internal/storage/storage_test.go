package storage

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fixture struct {
	*Disks
	t    *testing.T
	free map[string]uint64 // by disk name; "" is the data directory
}

func setup(t *testing.T, disks ...string) *fixture {
	root := t.TempDir()
	f := &fixture{Disks: New(filepath.Join(root, "data"), filepath.Join(root, "disks")), t: t, free: map[string]uint64{"": 10 << 30}}
	for _, d := range append([]string{""}, disks...) {
		dir := f.dataDir
		if d != "" {
			dir = f.disk(d)
			f.free[d] = 100 << 30
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.room = func(p string) (uint64, error) {
		if p == f.dataDir {
			return f.free[""], nil
		}
		return f.free[filepath.Base(filepath.Dir(p))], nil
	}
	return f
}

func (f *fixture) disk(name string) string { return filepath.Join(f.dir, name, subdir) }

func (f *fixture) mkdir(rel string) string {
	f.t.Helper()
	p := filepath.Join(f.dataDir, rel)
	if err := f.Mkdir(p); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "file"), make([]byte, 100_000), 0o400); err != nil {
		f.t.Fatal(err)
	}
	return p
}

// on returns the disk a directory was placed on, "" for the data directory.
func (f *fixture) on(p string) string {
	to := f.target(p)
	if to == "" {
		return ""
	}
	return filepath.Base(filepath.Dir(filepath.Dir(to)))
}

func TestPlacedWhereThereIsRoom(t *testing.T) {
	f := setup(t, "a", "b")
	f.free["b"] = 200 << 30
	if got := f.on(f.mkdir("sessions/1")); got != "b" {
		t.Errorf("placed on %q, want the emptiest", got)
	}
	f.free["b"] = minFree - 1
	if got := f.on(f.mkdir("sessions/2")); got != "a" {
		t.Errorf("placed on %q, b is full", got)
	}
	f.free[""], f.free["a"] = 300<<30, 140<<30
	if got := f.on(f.mkdir("projects/p/sessions/3")); got != "" {
		t.Errorf("placed on %q, the data directory has twice as much room", got)
	}
	// A disk that cannot be written is passed over.
	f.free[""], f.free["a"], f.free["b"] = 1<<30, 50<<30, 60<<30
	if err := os.RemoveAll(f.disk("b")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.disk("b"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	p := f.mkdir("sessions/4")
	if got := f.on(p); got != "a" {
		t.Errorf("placed on %q, want a", got)
	}
	if err := f.Mkdir(p); err != nil {
		t.Errorf("an existing directory: %v", err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("%v %v", fi, err)
	}

	for _, none := range []*Disks{nil, New(f.dataDir, "")} {
		p := filepath.Join(f.dataDir, "sessions", "plain")
		if err := none.Mkdir(p); err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Lstat(p); err != nil || !fi.IsDir() {
			t.Errorf("without disks: %v %v", fi, err)
		}
		if _, err := none.Remove(context.Background(), p); err != nil {
			t.Error(err)
		}
	}
}

// Sessions of a project that start together make its caches together.
func TestMkdirTogether(t *testing.T) {
	f := setup(t, "a")
	p := filepath.Join(f.dataDir, "caches", "p")
	errs := make(chan error)
	for range 20 {
		go func() { errs <- f.Mkdir(p) }()
	}
	for range 20 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if left, _ := os.ReadDir(f.disk("a")); len(left) != 1 || f.on(p) != "a" || !strings.HasPrefix(left[0].Name(), "caches-p-") {
		t.Errorf("on the disk: %v", left)
	}
}

func TestRenameAndRemove(t *testing.T) {
	f := setup(t, "a")
	dir := filepath.Join(f.dataDir, "projects", "p", "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	tmp, err := f.MkdirTemp(dir, ".tmp-1-")
	if err != nil {
		t.Fatal(err)
	}
	if f.on(tmp) != "a" {
		t.Fatal("not on the disk")
	}
	p := filepath.Join(dir, "1")
	if err := os.Rename(tmp, p); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(p, "nix", "store")
	os.MkdirAll(sub, 0o755)
	os.WriteFile(filepath.Join(sub, "x"), make([]byte, 1<<20), 0o444)
	os.Chmod(sub, 0o555)
	freed, err := f.Remove(context.Background(), p)
	if err != nil || freed < 1<<20 {
		t.Errorf("freed %d, %v", freed, err)
	}
	if left, _ := os.ReadDir(f.disk("a")); len(left) > 0 {
		t.Errorf("left on the disk: %v", left)
	}
	if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the link is still there: %v", err)
	}
}

// Only links Galactus made are followed.
func TestForeignLink(t *testing.T) {
	f := setup(t, "a")
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep")
	os.WriteFile(keep, nil, 0o600)
	os.MkdirAll(filepath.Join(f.dataDir, "sessions"), 0o700)
	for _, to := range []string{outside, f.disk("a"), f.disk("a") + "/../../../../" + filepath.Base(outside)} {
		p := filepath.Join(f.dataDir, "sessions", "1")
		if err := os.Symlink(to, p); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Remove(context.Background(), p); err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(f.disk("a")); err != nil {
		t.Error(err)
	}
}

func TestMissingDiskAndSweep(t *testing.T) {
	f := setup(t, "a")
	gone, kept := f.mkdir("sessions/gone"), f.mkdir("artifacts/kept")
	away := filepath.Join(f.dir, "a.away")
	if err := os.Rename(f.disk("a"), away); err != nil {
		t.Fatal(err)
	}
	if err := f.Mkdir(gone); err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "not connected") {
		t.Errorf("a session on a missing disk: %v", err)
	}
	if _, err := f.Remove(context.Background(), gone); err != nil {
		t.Errorf("deleting it: %v", err)
	}
	if err := os.Rename(away, f.disk("a")); err != nil {
		t.Fatal(err)
	}
	count := func() int { e, _ := os.ReadDir(f.disk("a")); return len(e) }
	if err := f.Sweep(context.Background()); err != nil || count() != 2 {
		t.Errorf("something new was swept: %d left, %v", count(), err)
	}
	entries, _ := os.ReadDir(f.disk("a"))
	old := time.Now().Add(-2 * orphanAge)
	for _, e := range entries {
		os.Chtimes(filepath.Join(f.disk("a"), e.Name()), old, old)
	}
	if err := f.Sweep(context.Background()); err != nil || count() != 1 {
		t.Errorf("%d left, %v", count(), err)
	}
	if _, err := os.Stat(filepath.Join(kept, "file")); err != nil {
		t.Error(err)
	}
}

func TestUsage(t *testing.T) {
	f := setup(t, "a")
	s := f.mkdir("sessions/1")
	os.Link(filepath.Join(s, "file"), filepath.Join(s, "again"))
	f.mkdir("projects/p/sessions/1")
	f.mkdir("artifacts/1")
	f.mkdir("caches/p")
	os.MkdirAll(filepath.Join(f.dataDir, "projects", "p", "repo.git"), 0o700)
	os.WriteFile(filepath.Join(f.dataDir, "projects", "p", "repo.git", "pack"), make([]byte, 300_000), 0o600)
	os.WriteFile(filepath.Join(f.dataDir, "galactus.db"), make([]byte, 200_000), 0o600)
	u, err := f.Usage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	near := func(name string, got, want uint64) {
		if got < want || got > want+50_000 {
			t.Errorf("%s: %d bytes, want about %d", name, got, want)
		}
	}
	near("sessions", u.Sessions, 100_000)
	near("trees", u.Trees, 100_000)
	near("artifacts", u.Artifacts, 100_000)
	near("caches", u.Caches, 100_000)
	near("repositories", u.Repositories, 300_000)
	near("database", u.Database, 200_000)
	near("other", u.Other, 0)
}
