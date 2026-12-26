// Package agentfile reads and writes files in directories that an agent can
// write while galactusd uses them.
//
// An os.Root keeps links from leading outside, and nothing else. A FIFO where
// a file is expected blocks whoever opens it, for ever and with every lock
// held, and a sparse file of a terabyte costs the agent nothing but ends
// galactusd when it is read into memory: Go cannot recover from that. A check
// before the open does not help, because the agent can change the file in
// between. So everything here opens without blocking, looks at what was
// opened, and stops at a limit.
package agentfile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

var (
	// ErrTooLarge: there is more than the caller is ready to read.
	ErrTooLarge = errors.New("too large")
	// ErrNotRegular: a FIFO, socket or device is where a file should be.
	ErrNotRegular = errors.New("not a regular file")
)

// Planted reports whether err means that something is there which cannot be
// what it should be, as opposed to nothing being there. Whoever takes an
// unreadable file for a missing one has to ask: "no branch" and "a branch file
// nobody can read" must not lead to the same decision.
func Planted(err error) bool {
	return errors.Is(err, ErrTooLarge) || errors.Is(err, ErrNotRegular)
}

// Open opens a regular file for reading.
func Open(root *os.Root, name string) (*os.File, os.FileInfo, error) {
	return checked(root.OpenFile, name, os.O_RDONLY, 0)
}

// OpenPath is Open for a file that is not below a Root. Links are followed.
func OpenPath(name string) (*os.File, os.FileInfo, error) {
	return checked(os.OpenFile, name, os.O_RDONLY, 0)
}

// checked opens name and refuses what is not a regular file. The flag that
// keeps the open from blocking has no effect on regular files.
func checked(open func(string, int, os.FileMode) (*os.File, error), name string, flag int, perm os.FileMode) (*os.File, os.FileInfo, error) {
	f, err := open(name, flag|syscall.O_NONBLOCK, perm)
	if err != nil {
		// A socket, or a FIFO nobody reads that is opened for writing.
		if errors.Is(err, syscall.ENXIO) {
			err = fmt.Errorf("%s: %w", name, ErrNotRegular)
		}
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err == nil {
		switch {
		case fi.IsDir():
			err = &os.PathError{Op: "read", Path: name, Err: syscall.EISDIR}
		case !fi.Mode().IsRegular():
			err = fmt.Errorf("%s: %w", name, ErrNotRegular)
		}
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

func tooLarge(name string, size, limit int64) error {
	return fmt.Errorf("%s has %s, and at most %s are read: %w", name, bytesText(size), bytesText(limit), ErrTooLarge)
}

func bytesText(n int64) string {
	if n >= 10<<20 {
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return fmt.Sprintf("%d bytes", n)
}

// OpenMax is Open for a file of at most limit bytes. What is read from the
// result also ends there, should the file grow meanwhile.
func OpenMax(root *os.Root, name string, limit int64) (io.ReadCloser, error) {
	f, fi, err := Open(root, name)
	if err != nil {
		return nil, err
	}
	if fi.Size() > limit {
		f.Close()
		return nil, tooLarge(name, fi.Size(), limit)
	}
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(f, limit), f}, nil
}

// Read returns the content of a file of at most limit bytes.
func Read(root *os.Root, name string, limit int64) ([]byte, error) {
	f, err := OpenMax(root, name, limit)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// Names lists a directory, at most limit entries of it.
func Names(root *os.Root, name string, limit int) ([]string, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ENXIO) {
			err = fmt.Errorf("%s: %w", name, ErrNotRegular)
		}
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%s should be a directory: %w", name, ErrNotRegular)
	}
	names, err := f.Readdirnames(limit + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(names) > limit {
		return nil, fmt.Errorf("%s has more than %d entries: %w", name, limit, ErrTooLarge)
	}
	return names, nil
}

// Write replaces the content of a file, or creates it. Like os.WriteFile it
// writes through a link: projects have one instruction file link to another.
func Write(root *os.Root, name string, data []byte, perm os.FileMode) error {
	// Truncated once it is known to be a file.
	f, _, err := checked(root.OpenFile, name, os.O_WRONLY|os.O_CREATE, perm)
	if err != nil {
		return err
	}
	err = f.Truncate(0)
	if err == nil {
		_, err = f.Write(data)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// copyPiece is how much Copy copies before it looks at the context.
const copyPiece = 64 << 20

// Copy copies at most n bytes and stops when ctx ends.
func Copy(ctx context.Context, dst io.Writer, src io.Reader, n int64) error {
	for n > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		done, err := io.CopyN(dst, src, min(n, copyPiece))
		n -= done
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}
