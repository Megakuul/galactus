package screencast

import (
	"os"
	"syscall"
)

// growPipe raises a pipe's buffer to 1 MiB (the limit for unprivileged
// processes), which cuts the system calls per frame by a factor of 16.
func growPipe(f *os.File) {
	const fSetPipeSize = 1031 // F_SETPIPE_SZ
	rc, err := f.SyscallConn()
	if err != nil {
		return
	}
	_ = rc.Control(func(fd uintptr) {
		_, _, _ = syscall.Syscall(syscall.SYS_FCNTL, fd, fSetPipeSize, 1<<20)
	})
}
