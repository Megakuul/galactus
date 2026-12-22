package runner

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

var errLocked = errors.New("in use")

// lockFile takes a lock on path with LockFileEx, shared or exclusive,
// creating the file. Without wait it fails with errLocked instead of
// blocking. Written from the API documentation; not run on Windows.
func lockFile(path string, exclusive, wait bool) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	var flags uint32
	if exclusive {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	if !wait {
		flags |= windows.LOCKFILE_FAIL_IMMEDIATELY
	}
	var ol windows.Overlapped
	if err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &ol); err != nil {
		f.Close()
		if err == windows.ERROR_LOCK_VIOLATION || err == windows.ERROR_IO_PENDING {
			return nil, errLocked
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}

func diskUsage(fi os.FileInfo) (bytes int64, id [2]uint64, ok bool) {
	return fi.Size(), id, false
}
