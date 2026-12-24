package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Workspace garbage collection
//
// A node keeps one directory per workspace so that build caches survive
// between jobs, and nothing ever tells it that a session is over. So the
// node bounds what it keeps: when the workspaces together exceed a disk
// budget, the least recently used ones are removed until they fit.
//
// Every job holds a shared lock on its workspace (a file under
// <work>/.locks) for as long as it runs, and the collector removes a
// workspace only while holding that lock exclusively. Because it is a file
// lock, the rule holds between processes: `galactus-node gc` is safe to run
// beside a helper that is serving jobs.

const (
	lockDirName  = ".locks"
	lastUsedName = "last-used"
)

// useWorkspace marks a workspace as in use until release is called, and
// records the time of use.
func (r *Runner) useWorkspace(id string) (release func(), err error) {
	return useWorkspace(r.cfg.WorkRoot, id)
}

func useWorkspace(root, id string) (func(), error) {
	if err := os.MkdirAll(filepath.Join(root, lockDirName), 0o700); err != nil {
		return nil, err
	}
	// Waits for a collector that is removing this very workspace.
	unlock, err := lockFile(filepath.Join(root, lockDirName, id+".lock"), false, true)
	if err != nil {
		return nil, err
	}
	touch := func() {
		p := filepath.Join(root, id, lastUsedName)
		now := time.Now()
		if os.Chtimes(p, now, now) != nil {
			os.MkdirAll(filepath.Dir(p), 0o700)
			os.WriteFile(p, nil, 0o600)
		}
	}
	touch()
	return func() {
		// A long job counts as use until it ends.
		touch()
		unlock()
	}, nil
}

// WorkspaceUsage describes one workspace directory on a node.
type WorkspaceUsage struct {
	ID       string
	Bytes    int64
	LastUsed time.Time
	InUse    bool // a job was running in it
	Removed  bool
	Err      error // why a removal failed
}

// GCOptions selects what a collection removes.
type GCOptions struct {
	// Budget is how many bytes all workspaces together may occupy. Zero
	// removes nothing by size.
	Budget int64
	// Free is how many bytes to free even within the budget, because the
	// disk is nearly full.
	Free int64
	// MaxAge removes workspaces not used for longer than this, whatever
	// the budget. Zero disables it.
	MaxAge time.Duration
	// All removes every workspace that is not in use.
	All    bool
	DryRun bool
}

// GC removes least-recently-used workspaces under root until what remains
// fits the options, never touching a workspace with a running job. It
// returns every workspace it looked at, oldest first.
func GC(root string, o GCOptions) ([]WorkspaceUsage, error) {
	ents, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var ws []WorkspaceUsage
	var total, freed int64
	for _, e := range ents {
		// Dot names are the runner's own (.locks, .rootfs, .toolchain).
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dir := filepath.Join(root, e.Name())
		u := WorkspaceUsage{ID: e.Name(), Bytes: dirBytes(dir)}
		if fi, err := os.Stat(filepath.Join(dir, lastUsedName)); err == nil {
			u.LastUsed = fi.ModTime()
		} else if fi, err := e.Info(); err == nil {
			u.LastUsed = fi.ModTime()
		}
		total += u.Bytes
		ws = append(ws, u)
	}
	sort.Slice(ws, func(a, b int) bool { return ws[a].LastUsed.Before(ws[b].LastUsed) })
	now := time.Now()
	for i := range ws {
		u := &ws[i]
		over := (o.Budget > 0 && total > o.Budget) || freed < o.Free
		old := o.MaxAge > 0 && now.Sub(u.LastUsed) > o.MaxAge
		if !o.All && !over && !old {
			continue
		}
		os.MkdirAll(filepath.Join(root, lockDirName), 0o700)
		lock := filepath.Join(root, lockDirName, u.ID+".lock")
		unlock, err := lockFile(lock, true, false)
		if err != nil {
			if errors.Is(err, errLocked) {
				u.InUse = true
			} else {
				u.Err = err
			}
			continue
		}
		if !o.DryRun {
			if err := removeAll(filepath.Join(root, u.ID)); err != nil {
				u.Err = err
				unlock()
				continue
			}
			os.Remove(lock)
		}
		unlock()
		u.Removed = true
		total -= u.Bytes
		freed += u.Bytes
	}
	return ws, nil
}

// dirBytes is the disk space under dir, counting hard-linked files once.
func dirBytes(dir string) int64 {
	var total int64
	seen := map[[2]uint64]bool{}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable parts are simply not counted
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		n, id, linked := diskUsage(fi)
		if linked {
			if seen[id] {
				return nil
			}
			seen[id] = true
		}
		total += n
		return nil
	})
	return total
}

// removeAll is os.RemoveAll for trees that tools made read-only on purpose,
// like Go's module cache.
func removeAll(dir string) error {
	err := os.RemoveAll(dir)
	if err == nil {
		return nil
	}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// ParseSize reads a size like "50GiB", "500M" or "1073741824".
func ParseSize(s string) (int64, error) {
	t := strings.ToLower(strings.TrimSpace(s))
	shift := 0
	for suffix, sh := range map[string]int{"k": 10, "m": 20, "g": 30, "t": 40} {
		for _, form := range []string{suffix + "ib", suffix + "b", suffix} {
			if rest, ok := strings.CutSuffix(t, form); ok {
				t, shift = strings.TrimSpace(rest), sh
				break
			}
		}
		if shift != 0 {
			break
		}
	}
	v, err := strconv.ParseFloat(t, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("%q is not a size (examples: 50GiB, 500M, 0)", s)
	}
	return int64(v * float64(int64(1)<<shift)), nil
}

// RemoveWorkspaces deletes workspaces that will not be used again. It waits
// a while for one whose last job is just ending, and returns those that are
// gone.
func (r *Runner) RemoveWorkspaces(ctx context.Context, ids []string) (removed []string, err error) {
	ctx, cancel := context.WithTimeout(ctx, removeWait)
	defer cancel()
	var errs []error
	for _, id := range ids {
		if _, err := r.WorkspaceDir(id); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := r.removeWorkspace(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
			continue
		}
		removed = append(removed, id)
	}
	return removed, errors.Join(errs...)
}

const removeWait = time.Minute

func (r *Runner) removeWorkspace(ctx context.Context, id string) error {
	root := r.cfg.WorkRoot
	dir, lock := filepath.Join(root, id), filepath.Join(root, lockDirName, id+".lock")
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		return err
	}
	for {
		unlock, err := lockFile(lock, true, false)
		if err == nil {
			defer unlock()
			if err := removeAll(dir); err != nil {
				return err
			}
			os.Remove(lock)
			return nil
		}
		if !errors.Is(err, errLocked) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(200 * time.Millisecond):
		}
	}
}
