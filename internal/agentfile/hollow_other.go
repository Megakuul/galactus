//go:build !linux

package agentfile

import "os"

// Hollow cannot tell here; galactusd runs on Linux.
func Hollow(*os.File, os.FileInfo) bool { return false }
