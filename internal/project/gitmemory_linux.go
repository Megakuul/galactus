package project

import "golang.org/x/sys/unix"

// limitMemory bounds what a running git, and what it starts, can allocate.
// Files it maps to read them, such as packs, do not count.
func limitMemory(pid int, bytes uint64) error {
	return unix.Prlimit(pid, unix.RLIMIT_DATA, &unix.Rlimit{Cur: bytes, Max: bytes}, nil)
}
