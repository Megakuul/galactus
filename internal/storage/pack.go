package storage

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/rmtree"
)

// Packing directories into an archive (decision D193). It is made of parts,
// and what is in a part is deleted as soon as that was written and compared,
// so little more room is needed than one part takes: this must work on a disk
// that is full. Unpack puts back every part there is, over what is there, so
// it also undoes a Pack that was cut off.

// Pack parts are about this large before compression.
var packPart int64 = 128 << 20

// packDirs is the part with the directories. It is written first, before
// deleting files changes them.
const packDirs = "dirs"

// Pack moves the files in dirs (by the name they have in the archive) to
// parts in dir.
func Pack(ctx context.Context, dirs map[string]string, dir string) error {
	n := 0
	if old, _ := filepath.Glob(filepath.Join(dir, "part-*.tar.gz")); len(old) > 0 {
		slices.Sort(old)
		fmt.Sscanf(filepath.Base(old[len(old)-1]), "part-%d", &n)
	}
	type file struct{ name, path string }
	var part []file
	var size int64
	if err := packTree(ctx, dirs, dir); err != nil {
		return err
	}
	flush := func() error {
		if len(part) == 0 {
			return nil
		}
		n++
		dst := filepath.Join(dir, fmt.Sprintf("part-%06d.tar.gz", n))
		err := writePart(dst, func(w *tar.Writer) error {
			for _, f := range part {
				if err := addFile(ctx, w, f.name, f.path); err != nil {
					return err
				}
			}
			return nil
		}, func(r *tar.Reader) error {
			for _, f := range part {
				if err := compareFile(ctx, r, f.name, f.path); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, f := range part {
			if err := removeFile(f.path); err != nil {
				return err
			}
		}
		part, size = nil, 0
		return nil
	}
	for _, name := range sortedKeys(dirs) {
		top := resolved(dirs[name])
		if _, err := os.Lstat(top); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(top, func(p string, e fs.DirEntry, err error) error {
			if err == nil {
				err = ctx.Err()
			}
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(top, p)
			in := path.Join(name, filepath.ToSlash(rel))
			fi, err := e.Info()
			if err != nil {
				return err
			}
			switch {
			case fi.IsDir():
				return nil
			case e.Name() == unpacking:
				return removeFile(p)
			case fi.Mode()&fs.ModeSymlink == 0 && !fi.Mode().IsRegular():
				return nil // sockets
			}
			part, size = append(part, file{in, p}), size+fi.Size()
			if size >= packPart || len(part) >= 20_000 {
				return flush()
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if err := flush(); err != nil {
		return err
	}
	for _, d := range dirs {
		if _, err := rmtree.Remove(ctx, resolved(d)); err != nil {
			return err
		}
	}
	return nil
}

// packTree writes the directories with their modes and times, unless an
// earlier try did.
func packTree(ctx context.Context, dirs map[string]string, dir string) error {
	final := filepath.Join(dir, packDirs+".tar.gz")
	if _, err := os.Lstat(final); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return writePart(final, func(w *tar.Writer) error {
		for _, name := range sortedKeys(dirs) {
			top := resolved(dirs[name])
			err := filepath.WalkDir(top, func(p string, e fs.DirEntry, err error) error {
				if p == top && errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				if err == nil {
					err = ctx.Err()
				}
				if err != nil || !e.IsDir() {
					return err
				}
				fi, err := e.Info()
				if err != nil {
					return err
				}
				rel, _ := filepath.Rel(top, p)
				return w.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: path.Join(name, filepath.ToSlash(rel)) + "/", Mode: int64(fi.Mode().Perm()), ModTime: fi.ModTime(), Format: tar.FormatPAX})
			})
			if err != nil {
				return err
			}
		}
		return nil
	}, func(r *tar.Reader) error {
		for {
			if _, err := r.Next(); err == io.EOF {
				return nil
			} else if err != nil {
				return err
			}
		}
	})
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func writePart(dst string, write func(*tar.Writer) error, check func(*tar.Reader) error) error {
	f, err := os.CreateTemp(filepath.Dir(dst), ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	b := bufio.NewWriterSize(f, 256<<10)
	z, _ := gzip.NewWriterLevel(b, gzip.BestSpeed)
	t := tar.NewWriter(z)
	if err := write(t); err != nil {
		return err
	}
	if err := errors.Join(t.Close(), z.Close(), b.Flush(), f.Sync()); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	r, err := gzip.NewReader(bufio.NewReaderSize(f, 256<<10))
	if err != nil {
		return err
	}
	if err := check(tar.NewReader(r)); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), dst); err != nil {
		return err
	}
	syncPacks(filepath.Dir(dst))
	return nil
}

func syncPacks(dir string) {
	if f, err := os.Open(dir); err == nil {
		_ = f.Sync()
		f.Close()
	}
}

func addFile(ctx context.Context, w *tar.Writer, name, p string) error {
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	h := &tar.Header{Name: name, Mode: int64(fi.Mode().Perm()), ModTime: fi.ModTime(), Format: tar.FormatPAX}
	if fi.Mode()&fs.ModeSymlink != 0 {
		h.Typeflag = tar.TypeSymlink
		if h.Linkname, err = os.Readlink(p); err != nil {
			return err
		}
		return w.WriteHeader(h)
	}
	h.Typeflag, h.Size = tar.TypeReg, fi.Size()
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := w.WriteHeader(h); err != nil {
		return err
	}
	_, err = io.Copy(w, ctxReader{ctx, f})
	return err
}

func compareFile(ctx context.Context, r *tar.Reader, name, p string) error {
	h, err := r.Next()
	if err != nil {
		return err
	}
	bad := fmt.Errorf("%s: %w", name, errPackChanged)
	if h.Name != name {
		return bad
	}
	if h.Typeflag == tar.TypeSymlink {
		if to, err := os.Readlink(p); err != nil || to != h.Linkname {
			return bad
		}
		return nil
	}
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	x, y := make([]byte, 256<<10), make([]byte, 256<<10)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := io.ReadFull(f, x)
		m, err2 := io.ReadFull(r, y)
		if n != m || !bytes.Equal(x[:n], y[:m]) {
			return bad
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		}
		if err := errors.Join(err, err2); err != nil {
			return err
		}
	}
}

// unpacking is the name of a file while Unpack writes it.
const unpacking = ".galactus-unpacking"

func removeFile(p string) error {
	err := os.Remove(p)
	if errors.Is(err, fs.ErrPermission) {
		_ = os.Chmod(filepath.Dir(p), 0o700)
		err = os.Remove(p)
	}
	return err
}

// Unpack puts the files of the archive in dir back into dirs and leaves the
// archive. What is there already is replaced.
func Unpack(ctx context.Context, dir string, dirs map[string]string) error {
	parts, _ := filepath.Glob(filepath.Join(dir, "part-*.tar.gz"))
	slices.Sort(parts)
	type stamp struct {
		path string
		mode fs.FileMode
		at   time.Time
	}
	var last []stamp
	made := map[string]bool{}
	each := func(file string, do func(h *tar.Header, r io.Reader, dst string) error) error {
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		z, err := gzip.NewReader(bufio.NewReaderSize(f, 256<<10))
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		r := tar.NewReader(z)
		for {
			h, err := r.Next()
			if err == io.EOF {
				return nil
			}
			if err == nil {
				err = ctx.Err()
			}
			if err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
			top, rel, _ := strings.Cut(strings.TrimSuffix(h.Name, "/"), "/")
			root, ok := dirs[top]
			if !ok || rel != "" && !filepath.IsLocal(rel) {
				return fmt.Errorf("%s: %q does not belong in it", file, h.Name)
			}
			if err := do(h, r, filepath.Join(resolved(root), filepath.FromSlash(rel))); err != nil {
				return err
			}
		}
	}
	for _, p := range parts {
		err := each(p, func(h *tar.Header, r io.Reader, dst string) error {
			if parent := filepath.Dir(dst); !made[parent] {
				if err := os.MkdirAll(parent, 0o700); err != nil {
					return err
				}
				_ = os.Chmod(parent, 0o700) // read-only until the end
				made[parent] = true
			}
			if err := os.Remove(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			if h.Typeflag == tar.TypeSymlink {
				return os.Symlink(h.Linkname, dst)
			}
			// Complete or not there: half a file would be packed as a newer
			// one if somebody packs again after this was cut off.
			tmp := filepath.Join(filepath.Dir(dst), unpacking)
			f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
			if err != nil {
				return err
			}
			_, err = copySparse(f, r)
			if err := errors.Join(err, f.Chmod(fs.FileMode(h.Mode).Perm()), f.Close(), os.Chtimes(tmp, h.ModTime, h.ModTime)); err != nil {
				os.Remove(tmp)
				return err
			}
			return os.Rename(tmp, dst)
		})
		if err != nil {
			return err
		}
	}
	final := filepath.Join(dir, packDirs+".tar.gz")
	if _, err := os.Lstat(final); err == nil {
		err := each(final, func(h *tar.Header, _ io.Reader, dst string) error {
			last = append(last, stamp{dst, fs.FileMode(h.Mode).Perm(), h.ModTime})
			return os.MkdirAll(dst, 0o700)
		})
		if err != nil {
			return err
		}
	}
	for i := len(last) - 1; i >= 0; i-- {
		if err := errors.Join(os.Chmod(last[i].path, last[i].mode), os.Chtimes(last[i].path, last[i].at, last[i].at)); err != nil {
			return err
		}
	}
	for _, d := range dirs {
		if _, err := os.Lstat(d); err == nil {
			if err := flush(resolved(d)); err != nil {
				return err
			}
		}
	}
	return nil
}

// Size is about what a directory takes, wherever it is. A file with several
// names counts once per name but for its later ones.
func Size(ctx context.Context, path string) (sum int64) {
	seen := map[fileID]bool{}
	_ = filepath.WalkDir(resolved(path), func(_ string, e fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil
		}
		if fi, err := e.Info(); err == nil {
			k, _, linked := details(fi)
			if linked {
				if seen[k] {
					return nil
				}
				seen[k] = true
			}
			sum += fi.Size()
		}
		return nil
	})
	return sum
}

var errPackChanged = errors.New("a file changed while it was packed")

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// copySparse writes everything but blocks of zeros, which take no room then:
// the image of a virtual machine can claim more than a disk has.
func copySparse(out *os.File, in io.Reader) (n int64, err error) {
	buf := make([]byte, 128<<10)
	zero := make([]byte, 4<<10)
	for {
		m, err := io.ReadFull(in, buf)
		for at := 0; at < m; at += len(zero) {
			b := buf[at:min(at+len(zero), m)]
			if bytes.Equal(b, zero[:len(b)]) {
				continue
			}
			if _, err := out.WriteAt(b, n+int64(at)); err != nil {
				return n, err
			}
		}
		n += int64(m)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return n, out.Truncate(n)
		}
		if err != nil {
			return n, err
		}
	}
}
