//go:build !linux && !darwin

package storage

import (
	"errors"
	"io/fs"
)

func Stat(string) (Space, error) { return Space{}, errors.ErrUnsupported }

func blocks(fi fs.FileInfo) (n uint64, id inode, several bool) {
	return uint64(fi.Size()), inode{}, false
}
