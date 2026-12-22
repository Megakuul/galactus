package runner

// Written from the netstat documentation; not run on Windows.

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// jobListens asks netstat which process listens on the port and checks it
// against the processes of the job object.
func jobListens(pids []int, port int) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "netstat.exe", "-ano", "-p", "TCP")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out4, err := cmd.Output()
	if err != nil {
		return false, errors.New("netstat failed: " + err.Error())
	}
	cmd = exec.CommandContext(ctx, "netstat.exe", "-ano", "-p", "TCPv6")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out6, _ := cmd.Output()
	mine := map[int]bool{}
	for _, p := range pids {
		mine[p] = true
	}
	for _, pid := range netstatListeners(string(out4)+"\n"+string(out6), port) {
		if mine[pid] {
			return true, nil
		}
	}
	return false, nil
}
