//go:build !unix

package rmtree

import "io/fs"

func size(fi fs.FileInfo) int64 { return fi.Size() }
