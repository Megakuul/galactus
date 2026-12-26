package agentfile

import (
	"io"
	"os"
	"syscall"
)

// seekHole is SEEK_HOLE of lseek(2).
const seekHole = 4

// Hollow reports whether most of a file is a hole. What git compressed never
// has one: such a pack costs whoever made it nothing, and copying it fills the
// disk with zeros. f is left at its beginning.
func Hollow(f *os.File, fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || fi.Size() <= 64<<10 || st.Blocks*512 >= fi.Size()/2 {
		return false
	}
	// Some file systems count the blocks of a new file only once it is on the
	// disk, so the count alone does not condemn it.
	at, err := f.Seek(0, seekHole)
	if _, serr := f.Seek(0, io.SeekStart); err != nil || serr != nil {
		return false
	}
	return at < fi.Size()
}
