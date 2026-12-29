//go:build !linux

package storage

// galactusd runs on Linux. Elsewhere this is for its tests: the exchange is
// not one step, and holes are filled.

import (
	"io/fs"
	"os"
	"time"
)

func exchange(a, b string) error {
	aside := b + ".x"
	if err := os.Rename(a, aside); err != nil {
		return err
	}
	if err := os.Rename(b, a); err != nil {
		return err
	}
	return os.Rename(aside, b)
}

func flush(string) error { return nil }

func details(fs.FileInfo) (fileID, time.Time, bool) { return fileID{}, time.Now(), false }

func data(_ *os.File, at, size int64) (from, to int64) { return at, size }

func mkfifo(*os.Root, string, fs.FileMode) error { return nil }
