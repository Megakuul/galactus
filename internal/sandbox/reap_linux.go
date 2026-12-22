//go:build linux

package sandbox

import (
	"io"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// reapArg makes this executable the watchdog of one unsandboxed process:
//
//	<exe> __galactus-reap <process group>     (stdin: a pipe from galactusd)
//
// Without bubblewrap there is no PID namespace that takes a process tree
// down with galactusd. Pdeathsig ends the command itself, but not what the
// command started (an agent's shell tool and its children). The watchdog
// waits for its stdin to reach end of file, which happens when galactusd is
// gone however it died, and then kills the command's process group.
//
// Like the forwarder (netfwd_linux.go) it is hooked in from init, so it
// works for galactusd and for every test binary.
const reapArg = "__galactus-reap"

func init() {
	if len(os.Args) != 3 || os.Args[1] != reapArg {
		return
	}
	pgid, err := strconv.Atoi(os.Args[2])
	if err != nil || pgid <= 1 {
		os.Exit(125)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	os.Exit(0)
}

// startReaper starts the watchdog for the process group pgid and returns
// what stops it again once the group has ended in the ordinary way.
func startReaper(self string, pgid int) (stop func(), err error) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	w := exec.Command(self, reapArg, strconv.Itoa(pgid))
	w.Stdin = pr
	// Its own session: nothing that signals galactusd's or the command's
	// process group reaches it. No Pdeathsig: it must outlive galactusd.
	w.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = w.Start()
	pr.Close()
	if err != nil {
		pw.Close()
		return nil, err
	}
	return func() {
		// Killed before the pipe closes: the group ID may belong to
		// another process by now.
		_ = w.Process.Kill()
		_ = w.Wait()
		pw.Close()
	}, nil
}
