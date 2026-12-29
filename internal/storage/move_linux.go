package storage

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// exchange lets two names change what they lead to, in one step.
func exchange(a, b string) error {
	if err := unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE); err != nil {
		return &os.LinkError{Op: "exchange", Old: a, New: b, Err: err}
	}
	return nil
}

// flush writes the file system with dir to its disk.
func flush(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return os.NewSyscallError("syncfs", unix.Syncfs(int(f.Fd())))
}

func details(fi fs.FileInfo) (id fileID, changed time.Time, linked bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return id, time.Now(), false
	}
	return fileID{uint64(st.Dev), st.Ino}, time.Unix(st.Ctim.Unix()), st.Nlink > 1
}

// data returns the next part of a file at or after at that is no hole.
func data(f *os.File, at, size int64) (from, to int64) {
	from, err := f.Seek(at, unix.SEEK_DATA)
	if err != nil {
		if errno, ok := unwrapErrno(err); ok && errno == unix.ENXIO {
			return size, size
		}
		return at, size
	}
	if to, err = f.Seek(from, unix.SEEK_HOLE); err != nil || to <= from {
		return from, size
	}
	return from, min(to, size)
}

func unwrapErrno(err error) (syscall.Errno, bool) {
	if pe, ok := err.(*fs.PathError); ok {
		err = pe.Err
	}
	errno, ok := err.(syscall.Errno)
	return errno, ok
}

func mkfifo(root *os.Root, name string, perm fs.FileMode) error {
	dir, err := root.Open(filepath.Dir(name))
	if err != nil {
		return err
	}
	defer dir.Close()
	return unix.Mkfifoat(int(dir.Fd()), path.Base(name), uint32(perm))
}
