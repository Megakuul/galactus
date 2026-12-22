//go:build !windows

package runner

import (
	"os"
	"syscall"
)

func execReplace(path string, argv []string) error {
	return syscall.Exec(path, argv, os.Environ())
}
