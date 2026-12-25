package clusteragent

import (
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The servers run Linux. This is for building and testing on a Mac.

func boottime() time.Duration {
	var ts unix.Timespec
	_ = unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts)
	return time.Duration(ts.Nano())
}

func syncfs(int) error { return unix.Sync() }

func changedAt(st *syscall.Stat_t) int64 { return st.Ctimespec.Nano() }
