// Package storage spreads the large directories of the control plane over the
// disks of the server (decisions D91 and D191): session directories, working
// trees, artifacts, what the sessions of a project share, the repositories and
// the copies made of them. The database and everything else small stay in the
// data directory. Move brings what exists to another disk (move.go).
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
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/megakuul/galactus/internal/rmtree"
)

const (
	// subdir is where Galactus's files are on a disk.
	subdir = "galactus"
	// keepDir is the directory in it for what versions before D191 did not
	// place there. Their Sweep would take a repository for a leftover, should
	// one of them run again after a failed update. It leaves alone what a link
	// in one of its places leads to, so there is one to this directory.
	keepDir  = "keep"
	keepLink = ".keep-"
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
	keep atomic.Pointer[func() uint64]
}

// KeepFree sets how many bytes a further disk must have free to get anything
// new, where that is more than minFree.
func (d *Disks) KeepFree(bytes func() uint64) { d.keep.Store(&bytes) }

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

// InUse returns those of Extra that have files of Galactus.
func (d *Disks) InUse() []string {
	return slices.DeleteFunc(d.Extra(), func(p string) bool {
		f, err := os.Open(p)
		if err != nil {
			return true
		}
		defer f.Close()
		names, _ := f.Readdirnames(1)
		return len(names) == 0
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
	least := uint64(minFree)
	if keep := d.keep.Load(); keep != nil {
		least = max(least, (*keep)())
	}
	var disks []disk
	for _, p := range d.Extra() {
		if n, err := d.room(p); err == nil && n >= least && n > own {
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

// MostFree is the space on the disk that has most of it, unknown counts as enough.
func (d *Disks) MostFree() (most uint64) {
	for _, p := range append(d.Extra(), d.dataDir) {
		n, err := d.room(p)
		if err != nil {
			return math.MaxUint64
		}
		most = max(most, n)
	}
	return most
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
			target, err := d.mkdirOn(disk, path)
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

// mkdirOn makes the directory on a further disk that path is to lead to.
func (d *Disks) mkdirOn(disk, path string) (string, error) {
	parent := filepath.Dir(path)
	if !slices.Contains([]string{"sessions", "artifacts", "caches"}, filepath.Base(parent)) {
		disk = filepath.Join(disk, keepDir)
		if err := os.MkdirAll(disk, 0o700); err != nil {
			return "", err
		}
		mark := filepath.Join(d.dataDir, "sessions", keepLink+filepath.Base(filepath.Dir(filepath.Dir(disk))))
		if err := os.MkdirAll(filepath.Dir(mark), 0o700); err != nil {
			return "", err
		}
		if err := os.Symlink(disk, mark); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	// The name says what it is; the backup leaves caches-* out.
	return os.MkdirTemp(disk, filepath.Base(parent)+"-"+strings.TrimLeft(filepath.Base(path), ".")+"-*")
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
	// <disk>/galactus/<name> or <disk>/galactus/keep/<name>, nothing else.
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) < 3 || parts[0] == ".." || parts[1] != subdir {
		return ""
	}
	if len(parts) == 3 && parts[2] != keepDir || len(parts) == 4 && parts[2] == keepDir {
		return to
	}
	return ""
}

// RemoveBelow deletes dir as Remove does, with what those of its entries and
// of their entries that were placed on another disk lead to.
func (d *Disks) RemoveBelow(ctx context.Context, dir string) error {
	var errs []error
	for _, pattern := range []string{"*/*", "*"} {
		for _, p := range children(dir, pattern) {
			if d.target(p) != "" {
				_, err := d.Remove(ctx, p)
				errs = append(errs, err)
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	_, err := d.Remove(ctx, dir)
	return err
}

// children is filepath.Glob in a directory whose name may have special
// characters, with the names that begin with a dot.
func children(dir, pattern string) (out []string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if pattern == "*" {
			out = append(out, p)
		} else if e.IsDir() || e.Type()&fs.ModeSymlink != 0 { // also one that was linked by hand
			out = append(out, children(p, "*")...)
		}
	}
	return out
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
	errs := []error{d.sweepMoves(ctx)}
	var old []string
	for _, disk := range d.Extra() {
		if kept, err := os.ReadDir(filepath.Join(disk, keepDir)); err == nil {
			for _, e := range kept {
				if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > orphanAge {
					old = append(old, filepath.Join(disk, keepDir, e.Name()))
				}
			}
		}
		entries, err := os.ReadDir(disk)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if fi, err := e.Info(); err == nil && e.Name() != keepDir && time.Since(fi.ModTime()) > orphanAge {
				old = append(old, filepath.Join(disk, e.Name()))
			}
		}
	}
	// No move changes a link meanwhile: what it moved is as old as before.
	swapMu.Lock()
	defer swapMu.Unlock()
	// Twice: a link that is renamed while a directory is listed can be missed.
	for range 2 {
		if len(old) == 0 {
			return errors.Join(errs...)
		}
		used, err := d.links()
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		old = slices.DeleteFunc(old, func(p string) bool { return used[p] })
	}
	for _, p := range old {
		if _, err := rmtree.Remove(ctx, p); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// On returns the further disk path is on, as Extra names it, and "" for one
// that is on the disk with the data directory. It may be there because of a
// link somebody made by hand, also to a directory above it.
func (d *Disks) On(path string) string {
	if d == nil || d.dir == "" {
		return ""
	}
	to := d.target(path) // also while its disk is away
	if to == "" {
		to = resolved(path)
	}
	for _, dir := range []string{d.dir, resolved(d.dir)} {
		rel, err := filepath.Rel(dir, to)
		if err != nil {
			continue
		}
		if parts := strings.Split(rel, string(filepath.Separator)); len(parts) >= 3 && parts[0] != ".." && parts[1] == subdir {
			return filepath.Join(d.dir, parts[0], subdir)
		}
	}
	return ""
}

// Placed returns dir and where those of its entries are that were placed on
// a further disk.
func (d *Disks) Placed(dir string) []string {
	out := []string{dir}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if to := d.target(filepath.Join(dir, e.Name())); to != "" {
			out = append(out, to)
		}
	}
	return out
}

// places are the directories whose entries may be on another disk, whoever
// moved them there: the data directory, everything directly in it, and each
// project with what is directly in that. What a session has inside its own
// directories is not looked at.
func (d *Disks) places() ([]string, error) {
	out := []string{d.dataDir}
	projects := filepath.Join(d.dataDir, "projects")
	for _, dir := range []string{d.dataDir, projects} {
		below, err := subdirs(dir)
		if err != nil {
			return nil, err
		}
		out = append(out, below...)
	}
	trees, err := subdirs(projects)
	if err != nil {
		return nil, err
	}
	for _, dir := range trees {
		below, err := subdirs(dir)
		if err != nil {
			return nil, err
		}
		out = append(out, below...)
	}
	return out, nil
}

// subdirs are the directories in dir, those behind a link as well.
func subdirs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || e.Type()&fs.ModeSymlink != 0 {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out, nil
}

// links returns the directories <disk>/galactus/<name> that something links
// to, or to something inside them: people move directories by hand as well.
func (d *Disks) links() (map[string]bool, error) {
	places, err := d.places()
	if err != nil {
		return nil, err // rather delete nothing than too much
	}
	out := map[string]bool{}
	for _, dir := range places {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.Type()&fs.ModeSymlink == 0 {
				continue
			}
			to, err := os.Readlink(filepath.Join(dir, e.Name()))
			if err != nil {
				continue // renamed or deleted just now
			}
			if !filepath.IsAbs(to) {
				to = filepath.Join(dir, to)
			}
			for _, to := range []string{filepath.Clean(to), resolved(to)} {
				rel, err := filepath.Rel(d.dir, to)
				if err != nil {
					continue
				}
				if parts := strings.Split(rel, string(filepath.Separator)); len(parts) >= 3 && parts[1] == subdir {
					out[filepath.Join(d.dir, parts[0], subdir, parts[2])] = true
					if len(parts) > 3 && parts[2] == keepDir {
						out[filepath.Join(d.dir, parts[0], subdir, keepDir, parts[3])] = true
					}
				}
			}
		}
	}
	return out, nil
}

func resolved(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return path
}
