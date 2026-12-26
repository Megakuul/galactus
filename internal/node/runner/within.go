package runner

import (
	"fmt"
	"io"
	"os"
)

// The helper runs outside of the walls of its jobs, and a job owns its
// workspace, its home and its run directory: any path in there may be a link
// to a file of the machine by the time the helper uses it, or a device that
// never ends, or a FIFO nobody writes to. So the helper goes through an
// os.Root, which links do not lead out of, and reads plain files only, up to
// a size.

const (
	// maxNoteFile bounds the small files the helper and the first process of
	// a job exchange.
	maxNoteFile = 64 << 10
	// maxEnvFile bounds the script of a dev environment and the files its
	// key is made of. Large real ones have a few MiB.
	maxEnvFile = 32 << 20
)

// readWithin reads the regular file name below dir. dir itself must be out of
// the job's hands.
func readWithin(dir, name string, limit int64) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readIn(root, name, limit)
}

func readIn(root *os.Root, name string, limit int64) ([]byte, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|openNonblock, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	// It can grow while it is read.
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", name, limit)
	}
	return b, nil
}

func removeWithin(dir, name string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Remove(name)
}
