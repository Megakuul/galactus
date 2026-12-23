// Package rmtree deletes directory trees that os.RemoveAll cannot: those
// with read-only directories, as in a Nix store or a Go module cache.
package rmtree

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// Remove deletes path and everything below it and returns about how many
// bytes that freed. A path that does not exist is no error. Links are deleted, never
// followed. It stops when ctx ends; what is left can be removed later. No
// other process may be changing the tree.
func Remove(ctx context.Context, path string) (freed int64, err error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !fi.IsDir() {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
		return size(fi), nil
	}
	if fi.Mode().Perm()&0o700 != 0o700 {
		if err := os.Chmod(path, fi.Mode().Perm()|0o700); err != nil {
			return 0, err
		}
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return 0, err
	}
	// One file that cannot be deleted must not keep the others.
	var errs []error
	for _, e := range entries {
		if ctx.Err() != nil {
			return freed, ctx.Err()
		}
		n, err := Remove(ctx, filepath.Join(path, e.Name()))
		freed += n
		if err != nil && len(errs) < 5 {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return freed, err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return freed, err
	}
	return freed + size(fi), nil
}
