package storage

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/megakuul/galactus/internal/agentfile"
)

// Moving a directory to another disk while Galactus runs.
//
// Next to the directory comes a second name, .moved-<name>, that leads to the
// copy being made. Copy fills it while the directory is still in use, as often
// as wanted. Swap brings the copy up to date while nobody uses the directory,
// writes it to the disk for good and exchanges the two names in one step of
// the file system. So at every moment the usual name leads to a complete
// directory, and what .moved-<name> leads to is never needed: before the
// exchange it is an unfinished copy, after it the old directory. Whatever
// interrupts a move, deleting that name is all there is to repair, and Sweep
// does it.
//
// What is copied can belong to an agent that changes it meanwhile. It is read
// and written through an os.Root, which no link leads out of.

const movedPrefix = ".moved-"

// ErrMoving: the directory is being moved already.
var ErrMoving = errors.New("it is being moved already")

var (
	// moving are the directories with a Move, of all Disks of the process.
	moving sync.Map
	// swapMu keeps Sweep from looking at links while one is exchanged.
	swapMu sync.Mutex
)

// Move is one directory on its way to another disk.
type Move struct {
	d         *Disks
	path, tmp string
	dst       string // where the copy is
	keep      uint64
	// began is when the first copy did.
	began  time.Time
	copied atomic.Int64
	since  int64 // bytes and files since the room was looked at
	links  map[fileID]string
	done   bool
}

type fileID struct{ dev, ino uint64 }

// Begin prepares to move path to a further disk (as Extra names it), or to
// the one with the data directory with to "". At least keep bytes stay free
// there. End has to be called in every case but an error.
func (d *Disks) Begin(ctx context.Context, path, to string, keep uint64) (_ *Move, err error) {
	if err := Check(path); err != nil {
		return nil, err
	}
	if d.On(path) == to {
		return nil, fmt.Errorf("%s is on that disk already", path)
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode()&os.ModeSymlink != 0 && d.target(path) == "" {
		return nil, cmp.Or(err, fmt.Errorf("%s is a link that Galactus did not make", path))
	}
	if to == "" && d.On(filepath.Dir(path)) != "" {
		return nil, fmt.Errorf("%s was linked to another disk by hand, so what is in it stays there", filepath.Dir(path))
	}
	if _, on := moving.LoadOrStore(path, true); on {
		return nil, ErrMoving
	}
	defer func() {
		if err != nil {
			moving.Delete(path)
		}
	}()
	m := &Move{d: d, path: path, keep: keep, tmp: filepath.Join(filepath.Dir(path), movedPrefix+filepath.Base(path))}
	if _, err := d.Remove(ctx, m.tmp); err != nil {
		return nil, err
	}
	if to == "" {
		m.dst = m.tmp
		return m, os.Mkdir(m.tmp, 0o700)
	}
	if m.dst, err = d.mkdirOn(to, path); err != nil {
		return nil, err
	}
	if err := os.Symlink(m.dst, m.tmp); err != nil {
		os.Remove(m.dst)
		return nil, err
	}
	return m, nil
}

// Copied is how many bytes were written so far. It may be called while Copy runs.
func (m *Move) Copied() int64 { return m.copied.Load() }

// Copy makes the copy like the directory, as far as that does not change meanwhile.
func (m *Move) Copy(ctx context.Context) error {
	if m.began.IsZero() {
		// Earlier than now: a file can be changed through memory without a
		// new time until the system has written it.
		m.began = time.Now().Add(-time.Minute)
	}
	src, err := os.OpenRoot(m.path)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenRoot(m.dst)
	if err != nil {
		return err
	}
	defer dst.Close()
	m.links = map[fileID]string{}
	if err := m.dir(ctx, src, dst, "."); err != nil {
		return fmt.Errorf("copying %s: %w", m.path, err)
	}
	return nil
}

// Swap puts the copy in the place of the directory. Nobody may use that.
func (m *Move) Swap(ctx context.Context) error {
	if err := m.Copy(ctx); err != nil {
		return err
	}
	if err := flush(m.dst); err != nil {
		return err
	}
	swapMu.Lock()
	defer swapMu.Unlock()
	if err := exchange(m.path, m.tmp); err != nil {
		return err
	}
	m.done = true
	return syncDir(filepath.Dir(m.path))
}

// End deletes what the usual name does not lead to: the old directory after
// Swap, else the copy. What it cannot delete, Sweep does.
func (m *Move) End(ctx context.Context) (freed int64, err error) {
	defer moving.Delete(m.path)
	freed, err = m.d.Remove(ctx, m.tmp)
	if !m.done {
		freed = 0
	}
	return freed, err
}

// sweepMoves deletes what interrupted moves left.
func (d *Disks) sweepMoves(ctx context.Context) error {
	places, err := d.places()
	errs := []error{err}
	for _, dir := range places {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			name, ok := strings.CutPrefix(e.Name(), movedPrefix)
			if !ok {
				continue
			}
			path := filepath.Join(dir, name)
			if _, on := moving.LoadOrStore(path, true); on {
				continue
			}
			_, err := d.Remove(ctx, filepath.Join(dir, e.Name()))
			moving.Delete(path)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

const (
	// maxEntries and maxPath are more than any directory of a project has.
	maxEntries = 1 << 24
	maxPath    = 16 << 10
	// lookEvery is how much is written until the room is looked at again; a
	// file counts for its inode and block.
	lookEvery = 64 << 20
	perFile   = 8 << 10
)

// wrote counts what was written and stops the copy before the disk is full.
func (m *Move) wrote(n int64) error {
	m.copied.Add(n)
	if m.since += n + perFile; m.since < lookEvery {
		return nil
	}
	m.since = 0
	free, err := m.d.room(filepath.Dir(m.dst))
	if err != nil {
		return err
	}
	if free < m.keep {
		return fmt.Errorf("the disk it goes to has not enough room: %w", syscall.ENOSPC)
	}
	return nil
}

// dir makes dst's name like src's.
func (m *Move) dir(ctx context.Context, src, dst *os.Root, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(name) > maxPath {
		return fmt.Errorf("%.100s... is nested too deeply", name)
	}
	fi, err := src.Lstat(name)
	if err != nil {
		return err
	}
	names, err := agentfile.Names(src, name, maxEntries)
	if errors.Is(err, fs.ErrPermission) && src.Chmod(name, fi.Mode().Perm()|0o700) == nil {
		names, err = agentfile.Names(src, name, maxEntries)
	}
	if err != nil {
		return err
	}
	defer func() { // what was locked away from its owner is again
		if fi.Mode().Perm()&0o500 != 0o500 {
			_ = src.Chmod(name, fi.Mode().Perm())
		}
	}()
	if have, err := dst.Lstat(name); err == nil && !have.IsDir() {
		if err := dst.Remove(name); err != nil {
			return err
		}
	}
	if err := dst.Mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := dst.Chmod(name, 0o700); err != nil {
		return err
	}
	want := make(map[string]bool, len(names))
	for _, n := range names {
		want[n] = true
		p := path.Join(name, n)
		fi, err := src.Lstat(p)
		if err == nil {
			err = m.entry(ctx, src, dst, p, fi)
		}
		if errors.Is(err, fs.ErrNotExist) {
			// Gone meanwhile. Under Swap nothing changes, and in the
			// copies before it nothing needs to be complete.
			if _, still := src.Lstat(p); still == nil {
				return fmt.Errorf("%s: %w", p, err)
			}
			delete(want, n)
			continue
		}
		if err != nil {
			return err
		}
	}
	have, err := agentfile.Names(dst, name, maxEntries)
	if err != nil {
		return err
	}
	for _, n := range have {
		if !want[n] {
			if err := removeAll(dst, path.Join(name, n)); err != nil {
				return err
			}
		}
	}
	if err := dst.Chmod(name, chmodBits(fi.Mode())); err != nil {
		return err
	}
	return dst.Chtimes(name, fi.ModTime(), fi.ModTime())
}

func chmodBits(m fs.FileMode) fs.FileMode {
	return m & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
}

// removeAll deletes name also where directories are read-only.
func removeAll(root *os.Root, name string) error {
	if fi, err := root.Lstat(name); err == nil && fi.IsDir() {
		if err := root.Chmod(name, 0o700); err != nil {
			return err
		}
		names, err := agentfile.Names(root, name, maxEntries)
		if err != nil {
			return err
		}
		for _, n := range names {
			if err := removeAll(root, path.Join(name, n)); err != nil {
				return err
			}
		}
	}
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (m *Move) entry(ctx context.Context, src, dst *os.Root, name string, fi fs.FileInfo) error {
	have, herr := dst.Lstat(name)
	if herr != nil && !errors.Is(herr, fs.ErrNotExist) {
		return herr
	}
	switch {
	case fi.IsDir():
		return m.dir(ctx, src, dst, name)
	case fi.Mode()&fs.ModeSymlink != 0:
		to, err := src.Readlink(name)
		if err != nil {
			return err
		}
		if herr == nil {
			if old, err := dst.Readlink(name); err == nil && old == to {
				return nil
			}
			if err := removeAll(dst, name); err != nil {
				return err
			}
		}
		if err := dst.Symlink(to, name); err != nil {
			return err
		}
		return m.wrote(0)
	case fi.Mode().IsRegular():
	case fi.Mode()&fs.ModeNamedPipe != 0:
		if herr == nil && have.Mode().Type() == fs.ModeNamedPipe {
			return nil
		}
		if err := removeAll(dst, name); err != nil {
			return err
		}
		return mkfifo(dst, name, fi.Mode().Perm())
	default:
		return nil // a socket: whoever listens on it makes it again
	}

	id, changed, linked := details(fi)
	if linked {
		if first, ok := m.links[id]; ok {
			if herr == nil {
				if f, err := dst.Lstat(first); err == nil && os.SameFile(f, have) {
					return nil
				}
				if err := removeAll(dst, name); err != nil {
					return err
				}
			}
			return dst.Link(first, name)
		}
	}
	if herr == nil && have.Mode() == fi.Mode() && have.Size() == fi.Size() && have.ModTime().Equal(fi.ModTime()) && changed.Before(m.began) {
		if linked {
			m.links[id] = name
		}
		return nil
	}
	if herr == nil {
		if err := removeAll(dst, name); err != nil {
			return err
		}
	}
	if err := m.file(ctx, src, dst, name, fi); err != nil {
		return err
	}
	if linked {
		m.links[id] = name
	}
	return nil
}

func (m *Move) file(ctx context.Context, src, dst *os.Root, name string, fi fs.FileInfo) error {
	in, now, err := agentfile.Open(src, name)
	if errors.Is(err, fs.ErrPermission) && src.Chmod(name, fi.Mode().Perm()|0o400) == nil {
		in, now, err = agentfile.Open(src, name)
		_ = src.Chmod(name, chmodBits(fi.Mode()))
	}
	if errors.Is(err, agentfile.ErrNotRegular) {
		return nil // replaced just now
	}
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := dst.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = m.content(ctx, out, in, now.Size())
	if err == nil {
		err = out.Chmod(chmodBits(fi.Mode()))
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	// The times from before it was read: a later change shows.
	return dst.Chtimes(name, fi.ModTime(), fi.ModTime())
}

// content copies the parts of a file that are no holes: a sparse file must
// not fill the disk it goes to.
func (m *Move) content(ctx context.Context, out, in *os.File, size int64) error {
	for at := int64(0); at < size; {
		from, to := data(in, at, size)
		if from >= size {
			break
		}
		if _, err := in.Seek(from, io.SeekStart); err != nil {
			return err
		}
		if _, err := out.Seek(from, io.SeekStart); err != nil {
			return err
		}
		for left := to - from; left > 0; {
			if err := ctx.Err(); err != nil {
				return err
			}
			n, err := io.CopyN(out, in, min(left, lookEvery))
			left -= n
			if werr := m.wrote(n); werr != nil {
				return werr
			}
			if errors.Is(err, io.EOF) {
				return nil // it got shorter; the next copy sees that
			}
			if err != nil {
				return err
			}
		}
		at = to
	}
	if err := m.wrote(0); err != nil {
		return err
	}
	return out.Truncate(size)
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// Unfinished reports whether an entry of a directory whose entries are placed
// is what a move works with, and nothing of its own.
func Unfinished(name string) bool { return strings.HasPrefix(name, movedPrefix) }
