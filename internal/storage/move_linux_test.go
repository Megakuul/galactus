package storage

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// awkward fills dir with what agents leave: read-only directories, links that
// lead out, hard links, holes, FIFOs, files nobody may read.
func awkward(t *testing.T, dir string) {
	t.Helper()
	do := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	do(os.MkdirAll(filepath.Join(dir, "store", "ro"), 0o755))
	do(os.WriteFile(filepath.Join(dir, "store", "ro", "a"), []byte("a"), 0o444))
	do(os.Link(filepath.Join(dir, "store", "ro", "a"), filepath.Join(dir, "store", "ro", "b")))
	do(os.Chmod(filepath.Join(dir, "store", "ro"), 0o555))
	do(os.Symlink("/etc/passwd", filepath.Join(dir, "out")))
	do(os.WriteFile(filepath.Join(dir, "secret"), []byte("s"), 0))
	do(os.Mkdir(filepath.Join(dir, "shut"), 0o755))
	do(os.WriteFile(filepath.Join(dir, "shut", "in"), []byte("in"), 0o600))
	do(os.Chmod(filepath.Join(dir, "shut"), 0))
	do(syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o600))
	f, err := os.Create(filepath.Join(dir, "sparse"))
	do(err)
	do(f.Truncate(1 << 40))
	_, err = f.WriteAt([]byte("end"), 1<<39)
	do(err)
	do(f.Close())
	do(os.WriteFile(filepath.Join(dir, "x.sh"), []byte("#!"), 0o755))
	old := time.Now().Add(-72 * time.Hour)
	do(os.Chtimes(filepath.Join(dir, "x.sh"), old, old))
}

// picture describes a tree so that two can be compared.
func picture(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	var walk func(rel string)
	walk = func(rel string) {
		p := filepath.Join(dir, rel)
		fi, err := os.Lstat(p)
		if rel == "." {
			fi, err = os.Stat(p)
		}
		if err != nil {
			t.Fatal(err)
		}
		st := fi.Sys().(*syscall.Stat_t)
		fmt.Fprintf(&b, "%s %v", rel, fi.Mode())
		if fi.IsDir() || fi.Mode().IsRegular() {
			fmt.Fprintf(&b, " %d", fi.ModTime().UnixNano())
		}
		if !fi.IsDir() {
			fmt.Fprintf(&b, " %d links", st.Nlink)
		}
		perm := fi.Mode().Perm()
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			to, _ := os.Readlink(p)
			fmt.Fprintf(&b, " -> %s", to)
		case fi.IsDir():
			os.Chmod(p, perm|0o500)
			entries, err := os.ReadDir(p)
			if err != nil {
				t.Fatal(err)
			}
			b.WriteByte('\n')
			for _, e := range entries {
				walk(filepath.Join(rel, e.Name()))
			}
			os.Chmod(p, perm)
			return
		case fi.Mode().IsRegular():
			os.Chmod(p, perm|0o400)
			f, err := os.Open(p)
			if err != nil {
				t.Fatal(err)
			}
			part := make([]byte, 100)
			n, _ := f.Read(part)
			end := make([]byte, 3)
			f.ReadAt(end, 1<<39)
			f.Close()
			os.Chmod(p, perm)
			fmt.Fprintf(&b, " %d %x %q", fi.Size(), sha256.Sum256(part[:n]), end)
		}
		b.WriteByte('\n')
	}
	walk(".")
	return b.String()
}

func unlock(t *testing.T, dirs ...string) {
	t.Cleanup(func() {
		for _, d := range dirs {
			filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
				if e != nil && e.IsDir() {
					os.Chmod(p, 0o700)
				}
				return nil
			})
		}
	})
}

func TestMove(t *testing.T) {
	ctx := context.Background()
	f := setup(t, "a", "b")
	unlock(t, f.dataDir, f.dir)
	f.free["a"], f.free["b"] = 0, 0 // so that it begins on the main disk
	p := f.mkdir("projects/p/sessions/1")
	awkward(t, p)
	f.free["a"], f.free["b"] = 90<<30, 90<<30
	for _, to := range []string{"a", "b", ""} {
		dir := ""
		if to != "" {
			dir = f.disk(to)
		}
		m, err := f.Begin(ctx, p, dir, 1<<30)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Begin(ctx, p, f.disk("b"), 0); err == nil {
			t.Error("a second move of the same directory")
		}
		if err := m.Copy(ctx); err != nil {
			t.Fatal(err)
		}
		// Meanwhile its session works on.
		os.WriteFile(filepath.Join(p, "file2"), []byte(to), 0o600)
		os.Remove(filepath.Join(p, "file"))
		os.WriteFile(filepath.Join(p, "file"), []byte("new "+to), 0o600)
		os.Remove(filepath.Join(p, "gone"))
		os.MkdirAll(filepath.Join(p, "turned"+to), 0o700)
		want := picture(t, p)
		if err := f.Sweep(ctx); err != nil { // must not touch a move at work
			t.Fatal(err)
		}
		if err := m.Swap(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := m.End(ctx); err != nil {
			t.Fatal(err)
		}
		if got := picture(t, p); got != want {
			t.Errorf("on %q:\n%s\nwant:\n%s", to, got, want)
		}
		if f.on(p) != to {
			t.Errorf("it is on %q, want %q", f.on(p), to)
		}
	}
	for _, d := range []string{"a", "b"} {
		if left, _ := os.ReadDir(f.disk(d)); len(left) > 0 {
			t.Errorf("left on %s: %v", d, left)
		}
	}
	if left, _ := os.ReadDir(filepath.Dir(p)); len(left) != 1 {
		t.Errorf("left beside it: %v", left)
	}
}

// Whatever interrupts a move, the directory is whole and the rest goes.
func TestMoveInterrupted(t *testing.T) {
	f := setup(t, "a")
	unlock(t, f.dataDir, f.dir)
	f.free["a"] = 0
	p := f.mkdir("projects/p/repo.git")
	awkward(t, p)
	want := picture(t, p)
	clean := func(what, on string) {
		t.Helper()
		moving.Delete(p) // galactusd was killed
		if err := f.Sweep(context.Background()); err != nil {
			t.Error(what, err)
		}
		if got := picture(t, p); got != want || f.on(p) != on {
			t.Errorf("%s: on %q\n%s", what, f.on(p), got)
		}
		if left, _ := os.ReadDir(filepath.Dir(p)); len(left) != 1 {
			t.Errorf("%s: left beside it: %v", what, left)
		}
		n := 0
		if on != "" {
			n = 1
		}
		if left, _ := os.ReadDir(filepath.Join(f.disk("a"), keepDir)); len(left) != n {
			t.Errorf("%s: left on the disk: %v", what, left)
		}
	}
	f.free["a"] = 90 << 30
	ctx := context.Background()
	m, err := f.Begin(ctx, p, f.disk("a"), 0)
	if err != nil {
		t.Fatal(err)
	}
	clean("before the copy", "")

	m, _ = f.Begin(ctx, p, f.disk("a"), 0)
	stopped, stop := context.WithCancel(ctx)
	stop()
	if err := m.Copy(stopped); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	clean("in the copy", "")

	// The other disk gets full.
	m, _ = f.Begin(ctx, p, f.disk("a"), 91<<30)
	os.WriteFile(filepath.Join(p, "big"), make([]byte, lookEvery+1), 0o600)
	if err := m.Swap(ctx); !errors.Is(err, syscall.ENOSPC) {
		t.Error(err)
	}
	os.Remove(filepath.Join(p, "big"))
	want = picture(t, p)
	clean("disk full", "")

	m, _ = f.Begin(ctx, p, f.disk("a"), 0)
	if err := m.Swap(ctx); err != nil {
		t.Fatal(err)
	}
	clean("after the exchange", "a")
}

// An older Galactus that takes over deletes what no link in the places it
// knows leads to: a repository must not be among that.
func TestKeptFromOlderVersions(t *testing.T) {
	f := setup(t, "a")
	p := f.mkdir("projects/p/repo.git")
	if f.on(p) != "a" && f.On(p) != f.disk("a") {
		t.Fatal("not on the disk")
	}
	entries, _ := os.ReadDir(f.disk("a"))
	if len(entries) != 1 {
		t.Fatalf("%v", entries)
	}
	at := filepath.Join(f.disk("a"), entries[0].Name())
	links, _ := filepath.Glob(filepath.Join(f.dataDir, "sessions", ".*"))
	if len(links) != 1 {
		t.Fatalf("no link that keeps it: %v", links)
	}
	if to, _ := os.Readlink(links[0]); to != at {
		t.Errorf("the link leads to %s, want %s", to, at)
	}
	// This version neither follows that link nor takes it for a session's.
	if _, err := f.Remove(context.Background(), links[0]); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(p, "file")); err != nil {
		t.Error(err)
	}
	// It is swept only once nothing leads to it.
	old := time.Now().Add(-2 * orphanAge)
	os.Chtimes(f.target(p), old, old)
	if err := f.Sweep(context.Background()); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(p, "file")); err != nil {
		t.Error(err)
	}
	if err := f.RemoveBelow(context.Background(), filepath.Dir(p)); err != nil {
		t.Error(err)
	}
	if left, _ := os.ReadDir(at); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}
