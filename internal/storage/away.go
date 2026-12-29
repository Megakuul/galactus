package storage

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// awayPrefix is the name of a link to a disk that is not there, set aside.
const awayPrefix = ".away-"

// Usable makes path a directory that can be written to, also while the disk
// it lies on is missing: then an empty one takes its place. Once the disk is
// back, what was written meanwhile is added to what is there. Nothing may use
// path yet. If it is cut off, the next call goes on.
func (d *Disks) Usable(ctx context.Context, path string) error {
	aside := filepath.Join(filepath.Dir(path), awayPrefix+filepath.Base(path))
	if _, err := os.Lstat(aside); errors.Is(err, fs.ErrNotExist) {
		if d.target(path) == "" || Check(path) == nil {
			return d.Mkdir(path)
		}
		if err := os.Rename(path, aside); err != nil {
			return err
		}
		return os.Mkdir(path, 0o700) // here: another further disk can go too
	} else if err != nil {
		return err
	}
	if Check(aside) != nil {
		return os.MkdirAll(path, 0o700)
	}
	if _, err := os.Lstat(path); err == nil {
		if err := addTo(ctx, path, aside); err != nil {
			return err
		}
		if _, err := d.Remove(ctx, path); err != nil {
			return err
		}
	}
	return os.Rename(aside, path)
}

// addTo copies the files in from to the same places in to.
func addTo(ctx context.Context, from, to string) error {
	return filepath.WalkDir(from, func(p string, e fs.DirEntry, err error) error {
		if err = errors.Join(err, ctx.Err()); err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		dst := filepath.Join(to, rel)
		if e.IsDir() {
			return os.MkdirAll(dst, 0o700)
		}
		if !e.Type().IsRegular() {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		tmp := filepath.Join(filepath.Dir(dst), awayPrefix+filepath.Base(dst))
		out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = out.ReadFrom(in)
		if err = errors.Join(err, out.Sync(), out.Close()); err != nil {
			return errors.Join(err, os.Remove(tmp))
		}
		return os.Rename(tmp, dst)
	})
}

// Emptier is the further disk that Mkdir would take now, "" for none.
func (d *Disks) Emptier() string {
	if d == nil || d.dir == "" {
		return ""
	}
	if c := d.candidates(); len(c) > 0 {
		return c[0]
	}
	return ""
}
