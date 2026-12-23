//go:build unix

package rmtree

import (
	"io/fs"
	"syscall"
)

// size is what deleting the file gives back: nothing while it has another
// name, as with the hard links of an optimised Nix store.
func size(fi fs.FileInfo) int64 {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fi.Size()
	}
	if !fi.IsDir() && st.Nlink > 1 {
		return 0
	}
	return int64(st.Blocks) * 512
}
