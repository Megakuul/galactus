//go:build linux || darwin

package storage

import (
	"io/fs"
	"syscall"
)

// Stat returns how full the file system at path is. Free is what this user
// can still write.
func Stat(path string) (Space, error) {
	var fsst syscall.Statfs_t
	if err := syscall.Statfs(path, &fsst); err != nil {
		return Space{}, err
	}
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return Space{}, err
	}
	b := uint64(fsst.Bsize)
	return Space{Total: fsst.Blocks * b, Free: fsst.Bavail * b, ID: uint64(st.Dev)}, nil
}

func blocks(fi fs.FileInfo) (n uint64, id inode, several bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return uint64(fi.Size()), inode{}, false
	}
	return uint64(st.Blocks) * 512, inode{uint64(st.Dev), uint64(st.Ino)}, !fi.IsDir() && st.Nlink > 1
}
