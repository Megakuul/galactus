package agentfile

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// soon fails the test when f does not return: that is what a FIFO does to
// code that opens it the ordinary way.
func soon(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatalf("%s hangs", what)
	}
}

func testRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root, dir
}

func fifo(t *testing.T, name string) {
	t.Helper()
	if err := syscall.Mkfifo(name, 0o600); err != nil {
		t.Fatal(err)
	}
}

func sparse(t *testing.T, name string, size int64) {
	t.Helper()
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		t.Skipf("no sparse files here: %v", err)
	}
}

func TestFIFO(t *testing.T) {
	root, dir := testRoot(t)
	fifo(t, filepath.Join(dir, "p"))
	for what, f := range map[string]func() error{
		"Open":     func() error { _, _, err := Open(root, "p"); return err },
		"OpenPath": func() error { _, _, err := OpenPath(filepath.Join(dir, "p")); return err },
		"Read":     func() error { _, err := Read(root, "p", 10); return err },
		"Names":    func() error { _, err := Names(root, "p", 10); return err },
		"Write":    func() error { return Write(root, "p", []byte("x"), 0o600) },
	} {
		soon(t, what, func() {
			if err := f(); !errors.Is(err, ErrNotRegular) || !Planted(err) || !strings.Contains(err.Error(), "p") {
				t.Errorf("%s: %v", what, err)
			}
		})
	}
	// With someone at the other end the open succeeds, and must be refused
	// all the same.
	other, err := os.OpenFile(filepath.Join(dir, "p"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	soon(t, "Write to a FIFO that is read", func() {
		if err := Write(root, "p", []byte("x"), 0o600); !errors.Is(err, ErrNotRegular) {
			t.Error(err)
		}
	})
}

func TestReadLimits(t *testing.T) {
	root, dir := testRoot(t)
	sparse(t, filepath.Join(dir, "huge"), 1<<40)
	soon(t, "reading a sparse file", func() {
		_, err := Read(root, "huge", 1<<20)
		if !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), "huge has 1048576 MiB") {
			t.Error(err)
		}
	})
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := Read(root, "f", 5); err != nil || string(b) != "12345" {
		t.Errorf("a file of exactly the limit: %q %v", b, err)
	}
	if _, err := Read(root, "f", 4); !errors.Is(err, ErrTooLarge) {
		t.Errorf("one byte more: %v", err)
	}
	if _, err := Read(root, "none", 4); !errors.Is(err, fs.ErrNotExist) || Planted(err) {
		t.Errorf("missing: %v", err)
	}
	if _, err := Read(root, ".", 4); err == nil || Planted(err) {
		t.Errorf("a directory: %v", err)
	}
	if n, err := Names(root, ".", 2); err != nil || len(n) != 2 {
		t.Errorf("names: %v %v", n, err)
	}
	if _, err := Names(root, ".", 1); !errors.Is(err, ErrTooLarge) {
		t.Errorf("too many names: %v", err)
	}
	if _, err := Names(root, "f", 1); !errors.Is(err, ErrNotRegular) {
		t.Errorf("names of a file: %v", err)
	}
}

func TestWrite(t *testing.T) {
	root, dir := testRoot(t)
	outside := filepath.Join(t.TempDir(), "outside")
	os.Symlink("a", filepath.Join(dir, "link"))
	os.Symlink(outside, filepath.Join(dir, "out"))
	for _, text := range []string{"a long text", "short"} {
		if err := Write(root, "a", []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "a")); string(b) != text {
			t.Errorf("got %q", b)
		}
	}
	if err := Write(root, "link", []byte("through"), 0o600); err != nil {
		t.Error(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a")); string(b) != "through" {
		t.Errorf("through a link: %q", b)
	}
	if err := Write(root, "out", []byte("x"), 0o600); err == nil {
		t.Error("wrote through a link that leads out")
	}
	if _, err := os.Stat(outside); err == nil {
		t.Error("a file appeared outside")
	}
}

func TestHollow(t *testing.T) {
	_, dir := testRoot(t)
	name := filepath.Join(dir, "f")
	check := func(want bool) {
		t.Helper()
		f, fi, err := OpenPath(name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if got := Hollow(f, fi); got != want {
			t.Errorf("Hollow = %v", got)
		}
		if at, _ := f.Seek(0, 1); at != 0 {
			t.Errorf("left at %d", at)
		}
	}
	sparse(t, name, 1<<40)
	check(true)
	os.WriteFile(name, bytes.Repeat([]byte("data"), 1<<20), 0o600)
	check(false)
	os.WriteFile(name, nil, 0o600)
	check(false)
}

func TestCopyStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var b bytes.Buffer
	if err := Copy(ctx, &b, strings.NewReader("x"), 1); !errors.Is(err, context.Canceled) || b.Len() != 0 {
		t.Errorf("%v, %d bytes", err, b.Len())
	}
	if err := Copy(context.Background(), &b, strings.NewReader("abcdef"), 3); err != nil || b.String() != "abc" {
		t.Errorf("%v %q", err, b.String())
	}
}
