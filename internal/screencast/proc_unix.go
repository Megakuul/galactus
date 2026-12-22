//go:build !windows

package screencast

import (
	"os/exec"
	"syscall"
	"time"
)

func hideWindow(*exec.Cmd) {}

// killGroup ends the command's process group: politely first, then not.
// done is closed when the command itself has been waited for.
func killGroup(cmd *exec.Cmd, done <-chan struct{}) {
	if cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
	// Also when the leader has gone: its children may not have.
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	<-done
}
