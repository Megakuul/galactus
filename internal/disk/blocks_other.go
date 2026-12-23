//go:build !unix

package disk

import "io/fs"

type fileID struct{}

func blocks(fi fs.FileInfo) (n uint64, id fileID, linked bool) { return uint64(fi.Size()), id, false }
