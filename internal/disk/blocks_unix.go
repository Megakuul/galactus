//go:build unix

package disk

import (
	"io/fs"
	"syscall"
)

type fileID struct{ dev, ino uint64 }

// blocks is the space a file takes; linked reports that it has other names.
func blocks(fi fs.FileInfo) (n uint64, id fileID, linked bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return uint64(fi.Size()), id, false
	}
	return uint64(st.Blocks) * 512, fileID{uint64(st.Dev), uint64(st.Ino)}, !fi.IsDir() && st.Nlink > 1
}
