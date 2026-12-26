package filetext

import (
	"os"

	"golang.org/x/sys/unix"
)

// limitSelf bounds what this process, and each it starts, can allocate. If the
// server runs out of memory all the same, it is the first to go.
func limitSelf(bytes uint64) error {
	_ = os.WriteFile("/proc/self/oom_score_adj", []byte("1000"), 0)
	return unix.Setrlimit(unix.RLIMIT_DATA, &unix.Rlimit{Cur: bytes, Max: bytes})
}
