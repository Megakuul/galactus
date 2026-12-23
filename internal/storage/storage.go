// Package storage spreads the large directories of the control plane over the
// disks of the server (decision D87): session directories, working trees,
// artifacts and what the sessions of a project share. The database, the repositories and everything else small stay in
// the data directory.
//
// A disk is a directory <disks_dir>/<name>/galactus that this user may write.
// The NixOS module mounts empty disks there (nix/disks.sh); the last part is
// made on the disk itself, so it is missing while the disk is not mounted.
//
// A directory placed on such a disk is a symbolic link at its usual path. So
// nothing that knows the path has to know about disks, renaming works as
// before, sandboxes show the directory at its usual path, and each disk works
// without the others.
package storage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/rmtree"
)

const (
	// subdir is where Galactus's files are on a disk.
	subdir = "galactus"
	// minFree: a disk with less room gets nothing new. A session that builds
	// a Nix environment of its own takes about 3.5 GB.
	minFree = 4 << 30
	// orphanAge is how long a directory without a link to it is left alone.
	orphanAge = 24 * time.Hour
)

// Disks places directories. A nil *Disks keeps all of them where they are.
type Disks struct {
	dataDir, dir string
	// room returns the bytes that are free at a path (tests).
	room func(path string) (uint64, error)
}

// New returns the disks mounted below dir; an empty dir means that there is
// only the one with the data directory.
func New(dataDir, dir string) *Disks {
	return &Disks{dataDir: dataDir, dir: dir, room: func(path string) (uint64, error) {
		s, err := Stat(path)
		return s.Free, err
	}}
}

// Space is how full a file system is.
type Space struct {
	Total, Free uint64
	// ID tells file systems apart.
	ID uint64
}

// Extra returns the directories for Galactus on the further disks.
func (d *Disks) Extra() []string {
	if d == nil || d.dir == "" {
		return nil
	}
	found, _ := filepath.Glob(filepath.Join(d.dir, "*", subdir))
	return slices.DeleteFunc(found, func(p string) bool {
		fi, err := os.Stat(p)
		return err != nil || !fi.IsDir()
	})
}

// candidates are the further disks that have more room than the one with the
// data directory, the emptiest first. That one counts for half of what it has
// free: the system, its Nix store and the database grow there as well.
func (d *Disks) candidates() []string {
	type disk struct {
		path string
		free uint64
	}
	var own uint64
	if n, err := d.room(d.dataDir); err == nil {
		own = n / 2
	}
	var disks []disk
	for _, p := range d.Extra() {
		if n, err := d.room(p); err == nil && n >= minFree && n > own {
			disks = append(disks, disk{p, n})
		}
	}
	slices.SortStableFunc(disks, func(a, b disk) int {
		switch {
		case a.free > b.free:
			return -1
		case a.free < b.free:
			return 1
		}
		return 0
	})
	out := make([]string, len(disks))
	for i, x := range disks {
		out[i] = x.path
	}
	return out
}

// Mkdir makes path a private directory, on the disk with the most room,
// unless it exists. path must be absolute.
func (d *Disks) Mkdir(path string) error {
	if _, err := os.Lstat(path); err == nil {
		return Check(path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if d != nil && d.dir != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		for _, disk := range d.candidates() {
			// A disk that turned read-only or full is passed over.
			// The name says what it is; the backup leaves caches-* out.
			name := filepath.Base(filepath.Dir(path)) + "-" + strings.TrimLeft(filepath.Base(path), ".") + "-*"
			target, err := os.MkdirTemp(disk, name)
			if err != nil {
				continue
			}
			if err := os.Symlink(target, path); err != nil {
				os.Remove(target)
				if errors.Is(err, fs.ErrExist) {
					return Check(path) // made by someone else just now
				}
				return err
			}
			return nil
		}
	}
	return os.MkdirAll(path, 0o700)
}

// MkdirTemp makes a new directory in dir as os.MkdirTemp does, placed as by
// Mkdir. It can be renamed within dir.
func (d *Disks) MkdirTemp(dir, pattern string) (string, error) {
	path, err := os.MkdirTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	// Only its name was wanted.
	if err := os.Remove(path); err != nil {
		return "", err
	}
	return path, d.Mkdir(path)
}

// Check returns an error that says so if path is a directory on a disk that
// is not there. It wraps fs.ErrNotExist only when path itself is missing.
func Check(path string) error {
	fi, err := os.Stat(path)
	if err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("%s exists and is not a directory", path)
		}
		return nil
	}
	if target, lerr := os.Readlink(path); lerr == nil {
		return fmt.Errorf("the disk with %s is not connected or was emptied (%s is missing)", path, target)
	}
	return err
}

// target returns where path was placed, "" if it is not on a further disk.
func (d *Disks) target(path string) string {
	if d == nil || d.dir == "" {
		return ""
	}
	to, err := os.Readlink(path)
	if err != nil || filepath.Clean(to) != to {
		return ""
	}
	rel, err := filepath.Rel(d.dir, to)
	if err != nil {
		return ""
	}
	// <disk>/galactus/<name>, nothing else.
	if parts := strings.Split(rel, string(filepath.Separator)); len(parts) != 3 || parts[0] == ".." || parts[1] != subdir {
		return ""
	}
	return to
}

// Remove deletes path as rmtree.Remove does, with what is on another disk.
// If that disk is not there, only the link goes; Sweep deletes the rest once
// it is back.
func (d *Disks) Remove(ctx context.Context, path string) (freed int64, err error) {
	if to := d.target(path); to != "" {
		if freed, err = rmtree.Remove(ctx, to); err != nil {
			return freed, err
		}
	}
	n, err := rmtree.Remove(ctx, path)
	return freed + n, err
}

// Sweep deletes what nothing links to any more: left by a crash, or because
// its disk was missing when it was deleted.
func (d *Disks) Sweep(ctx context.Context) error {
	var old []string
	for _, disk := range d.Extra() {
		entries, err := os.ReadDir(disk)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > orphanAge {
				old = append(old, filepath.Join(disk, e.Name()))
			}
		}
	}
	// Twice: a link that is renamed while a directory is listed can be missed.
	for range 2 {
		if len(old) == 0 {
			return nil
		}
		used, err := d.links()
		if err != nil {
			return err
		}
		old = slices.DeleteFunc(old, func(p string) bool { return used[p] })
	}
	var errs []error
	for _, p := range old {
		if _, err := rmtree.Remove(ctx, p); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// places are the directories whose entries may be on another disk.
func (d *Disks) places() (sessions, trees, artifacts, caches []string) {
	trees, _ = filepath.Glob(filepath.Join(d.dataDir, "projects", "*", "sessions"))
	return []string{filepath.Join(d.dataDir, "sessions")}, trees, []string{filepath.Join(d.dataDir, "artifacts")}, []string{filepath.Join(d.dataDir, "caches")}
}

func (d *Disks) links() (map[string]bool, error) {
	out := map[string]bool{}
	sessions, trees, artifacts, caches := d.places()
	for _, dir := range slices.Concat(sessions, trees, artifacts, caches) {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err // rather delete nothing than too much
		}
		for _, e := range entries {
			if to := d.target(filepath.Join(dir, e.Name())); to != "" {
				out[to] = true
			}
		}
	}
	return out, nil
}

// Usage is what the control plane's own files take up, in bytes.
type Usage struct {
	Sessions, Trees, Artifacts, Caches, Repositories, Database, Other uint64
}

// Usage adds up the sizes of all files, which takes a while.
func (d *Disks) Usage(ctx context.Context) (Usage, error) {
	var u Usage
	seen := map[inode]bool{}
	sessions, trees, artifacts, caches := d.places()
	placed := func(dirs []string) (n uint64) {
		for _, dir := range dirs {
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				p := filepath.Join(dir, e.Name())
				if to := d.target(p); to != "" {
					p = to
				}
				n += size(ctx, p, seen, nil)
			}
		}
		return n
	}
	u.Sessions, u.Trees, u.Artifacts, u.Caches = placed(sessions), placed(trees), placed(artifacts), placed(caches)
	skip := map[string]bool{}
	for _, dir := range slices.Concat(sessions, trees, artifacts, caches) {
		skip[dir] = true
	}
	u.Repositories = size(ctx, filepath.Join(d.dataDir, "projects"), seen, skip)
	skip[filepath.Join(d.dataDir, "projects")] = true
	db, _ := filepath.Glob(filepath.Join(d.dataDir, "galactus.db*"))
	for _, p := range db {
		u.Database += size(ctx, p, seen, nil)
		skip[p] = true
	}
	u.Other = size(ctx, d.dataDir, seen, skip)
	return u, ctx.Err()
}

type inode struct{ dev, ino uint64 }

// size is what the files at path take on the disk, those with several names
// once. What cannot be read is left out.
func size(ctx context.Context, path string, seen map[inode]bool, skip map[string]bool) (n uint64) {
	_ = filepath.WalkDir(path, func(p string, e fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if skip[p] {
			if e != nil && e.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err != nil || e == nil {
			return nil
		}
		if fi, err := e.Info(); err == nil {
			b, id, several := blocks(fi)
			if several {
				if seen[id] {
					return nil
				}
				seen[id] = true
			}
			n += b
		}
		return nil
	})
	return n
}
