//go:build !linux

package screencast

import "os"

func growPipe(*os.File) {}
