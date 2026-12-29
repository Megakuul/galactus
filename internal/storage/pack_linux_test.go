package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A packed directory comes back as it was, also when packing was cut off in
// the middle, and what is packed is gone from the disk right away.
func TestPack(t *testing.T) {
	defer func(n int64) { packPart = n }(packPart)
	packPart = 1000
	ctx := context.Background()
	for _, cutOff := range []bool{false, true} {
		root := t.TempDir()
		tree, archive := filepath.Join(root, "tree"), filepath.Join(root, "archive")
		os.MkdirAll(filepath.Join(tree, "a", "ro"), 0o755)
		os.MkdirAll(filepath.Join(tree, "empty"), 0o700)
		os.Mkdir(archive, 0o700)
		for i, name := range []string{"a/1", "a/2", "a/ro/3", "z"} {
			os.WriteFile(filepath.Join(tree, name), []byte{byte(i), 0, 1, 2}, 0o640)
			os.Truncate(filepath.Join(tree, name), 900)
		}
		os.Symlink("../z", filepath.Join(tree, "a", "link"))
		os.Chmod(filepath.Join(tree, "a", "ro"), 0o500)
		want := picture(t, tree)
		dirs := map[string]string{"tree": tree, "session": filepath.Join(root, "missing")}
		use := ctx
		if cutOff {
			c, cancel := context.WithCancel(ctx)
			use = &afterPart{Context: c, stop: cancel, dir: archive}
		}
		err := Pack(use, dirs, archive)
		parts, _ := filepath.Glob(filepath.Join(archive, "part-*"))
		if cutOff {
			if !errors.Is(err, context.Canceled) || len(parts) == 0 {
				t.Fatalf("not cut off in the middle: %v, %v", err, parts)
			}
			if _, err := os.Stat(filepath.Join(tree, "a", "1")); !os.IsNotExist(err) {
				t.Error("what is packed is still there")
			}
		} else if _, serr := os.Stat(tree); err != nil || !os.IsNotExist(serr) {
			t.Fatalf("%v, %v", err, serr)
		}
		if cutOff { // starting it breaks off in the middle of a file, and it is packed again
			c, cancel := context.WithCancel(ctx)
			err := Unpack(&afterFile{Context: c, stop: cancel, path: filepath.Join(tree, "a", "1")}, archive, dirs)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("not cut off: %v", err)
			}
			os.WriteFile(filepath.Join(tree, "a", unpacking), []byte("ha"), 0o600)
			if err := Pack(ctx, dirs, archive); err != nil {
				t.Fatal(err)
			}
		}
		if err := Unpack(ctx, archive, dirs); err != nil {
			t.Fatal(err)
		}
		os.Remove(filepath.Join(root, "missing"))
		if got := picture(t, tree); got != want {
			t.Errorf("cut off %v:\n%s\nbefore:\n%s", cutOff, got, want)
		}
		os.Chmod(filepath.Join(tree, "a", "ro"), 0o700)
	}
}

// afterFile ends once a file is there.
type afterFile struct {
	context.Context
	stop func()
	path string
}

func (c *afterFile) Err() error {
	if _, err := os.Lstat(c.path); err == nil {
		c.stop()
	}
	return c.Context.Err()
}

// afterPart ends once a part is written.
type afterPart struct {
	context.Context
	stop func()
	dir  string
}

func (c *afterPart) Err() error {
	if parts, _ := filepath.Glob(filepath.Join(c.dir, "part-*")); len(parts) > 0 {
		c.stop()
	}
	return c.Context.Err()
}
