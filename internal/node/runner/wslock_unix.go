//go:build !windows

package runner

import (
	"errors"
	"os"
	"syscall"
)

var errLocked = errors.New("in use")

// lockFile takes an advisory lock on path, shared or exclusive, creating
// the file. Without wait it fails with errLocked instead of blocking.
func lockFile(path string, exclusive, wait bool) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if !wait {
		how |= syscall.LOCK_NB
	}
	for {
		err = syscall.Flock(int(f.Fd()), how)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		f.Close()
		if err == syscall.EWOULDBLOCK {
			return nil, errLocked
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}

// diskUsage is what a file occupies, and an identity to count hard links
// once (the flake source shadow links the files of the tree).
func diskUsage(fi os.FileInfo) (bytes int64, id [2]uint64, ok bool) {
	st, isStat := fi.Sys().(*syscall.Stat_t)
	if !isStat {
		return fi.Size(), id, false
	}
	return int64(st.Blocks) * 512, [2]uint64{uint64(st.Dev), uint64(st.Ino)}, st.Nlink > 1
}
