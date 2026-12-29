package project

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/storage"
)

// What can go from a working tree without losing work: only what git
// ignores, and of that only what has the name of something a tool makes again
// (temporary files), or is a picture, a sound or a model (generated assets).
// Ignored files with any other name, such as .env, are nobody's to delete.

var tempNames = []string{
	"node_modules", "bower_components", "target", "dist", "build", "out", "bin", "obj", "tmp", "temp", ".tmp", "coverage",
	".next", ".nuxt", ".svelte-kit", ".turbo", ".parcel-cache", ".cache", ".vite", ".gradle", ".direnv", "result",
	"__pycache__", ".pytest_cache", ".mypy_cache", ".ruff_cache", ".tox", ".nox", "venv", ".venv",
	"zig-cache", ".zig-cache", "zig-out", "Pods", "DerivedData", ".dart_tool", "Intermediate", "Binaries", "DerivedDataCache",
}

var (
	tempExts  = []string{".o", ".a", ".so", ".pyc", ".class", ".log", ".tmp", ".test", ".prof"}
	assetExts = []string{
		".png", ".jpg", ".jpeg", ".webp", ".avif", ".gif", ".bmp", ".tga", ".exr", ".hdr", ".ktx", ".ktx2", ".dds", ".psd",
		".glb", ".gltf", ".fbx", ".obj", ".stl", ".blend", ".usdz", ".mp4", ".webm", ".mov", ".mkv", ".wav", ".mp3", ".ogg", ".flac",
	}
)

type disposable struct {
	path  string // relative to the tree
	asset bool
}

// Disposable measures what Dispose would delete.
func (s *Service) Disposable(ctx context.Context, projectID, checkoutID string) (temp, assets int64, err error) {
	err = s.disposables(ctx, projectID, checkoutID, func(_ *os.Root, dir string, x disposable) error {
		n := storage.Size(ctx, filepath.Join(dir, x.path))
		if x.asset {
			assets += n
		} else {
			temp += n
		}
		return nil
	})
	return temp, assets, err
}

// Dispose deletes the temporary files of a working tree, or with assets its
// generated assets. Nothing of the session may be running.
func (s *Service) Dispose(ctx context.Context, projectID, checkoutID string, assets bool) (freed int64, err error) {
	err = s.disposables(ctx, projectID, checkoutID, func(root *os.Root, dir string, x disposable) error {
		if x.asset != assets {
			return nil
		}
		n := storage.Size(ctx, filepath.Join(dir, x.path))
		if err := removeAll(root, x.path); err != nil {
			return err
		}
		freed += n
		return nil
	})
	return freed, err
}

// removeAll is root.RemoveAll that gets into read-only directories, such as
// those of a Go module cache.
func removeAll(root *os.Root, name string) error {
	err := root.RemoveAll(name)
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	_ = fs.WalkDir(root.FS(), name, func(p string, e fs.DirEntry, err error) error {
		if e != nil && e.IsDir() {
			_ = root.Chmod(p, 0o700)
		}
		return nil
	})
	return root.RemoveAll(name)
}

func (s *Service) disposables(ctx context.Context, projectID, checkoutID string, do func(root *os.Root, dir string, x disposable) error) error {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return err
	}
	if checkoutID == "" || checkoutID != filepath.Base(checkoutID) || strings.HasPrefix(checkoutID, ".") {
		return core.ErrInvalid
	}
	unlock := s.lock(p.ID)
	defer unlock()
	dir := filepath.Join(s.projectDir(p), "sessions", checkoutID)
	root, err := openCheckout(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	view, err := s.openView(ctx, p, root, dir, viewOpts{exclude: true})
	if err != nil {
		return err
	}
	defer view.close()
	out, err := view.gitRaw(ctx, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return err
	}
	for _, rel := range strings.Split(out, "\x00") {
		rel = strings.TrimSuffix(rel, "/")
		if rel == "" || !filepath.IsLocal(rel) || rel == ".git" || strings.HasPrefix(rel, ".git/") {
			continue
		}
		fi, err := root.Lstat(rel)
		if err != nil {
			continue
		}
		name, ext := path.Base(rel), strings.ToLower(path.Ext(rel))
		link := fi.Mode()&fs.ModeSymlink != 0
		switch {
		case link:
			continue // takes no room
		case fi.IsDir() && slices.Contains(tempNames, name), fi.Mode().IsRegular() && slices.Contains(tempExts, ext):
			err = do(root, dir, disposable{path: rel})
		case fi.Mode().IsRegular() && slices.Contains(assetExts, ext):
			err = do(root, dir, disposable{path: rel, asset: true})
		case fi.IsDir():
			err = fs.WalkDir(root.FS(), rel, func(q string, e fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if e.Name() == ".git" {
					return fs.SkipDir
				}
				if e.Type().IsRegular() && slices.Contains(assetExts, strings.ToLower(path.Ext(q))) {
					return do(root, dir, disposable{path: q, asset: true})
				}
				return ctx.Err()
			})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// TreeDirs are the working tree of a checkout and the copy of its objects.
func (s *Service) TreeDirs(ctx context.Context, projectID, checkoutID string) (tree, snapshot string) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return "", ""
	}
	tree = filepath.Join(s.projectDir(p), "sessions", checkoutID)
	return tree, s.snapshotDir(p, tree)
}
