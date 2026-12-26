//go:build !windows

package main

import (
	"os"
	"os/signal"
	"syscall"
)

// apartFromTerminal: Ctrl+C reaches only the installed program, which then
// ends the build it runs in good order.
func apartFromTerminal() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }

// killGroup ends a process started with apartFromTerminal and its children.
func killGroup(p *os.Process) { syscall.Kill(-p.Pid, syscall.SIGKILL) }

// passSignals hands SIGUSR1 ("look at this machine again") on.
func passSignals(p *os.Process) (stop func()) {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGUSR1)
	go func() {
		for s := range c {
			p.Signal(s)
		}
	}()
	return func() { signal.Stop(c); close(c) }
}
