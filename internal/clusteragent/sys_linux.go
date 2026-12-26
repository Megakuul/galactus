package clusteragent

import (
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// boottime runs also while the machine sleeps.
func boottime() time.Duration {
	var ts unix.Timespec
	_ = unix.ClockGettime(unix.CLOCK_BOOTTIME, &ts)
	return time.Duration(ts.Nano())
}

func syncfs(fd int) error { return unix.Syncfs(fd) }

func changedAt(st *syscall.Stat_t) int64 { return st.Ctim.Nano() }
