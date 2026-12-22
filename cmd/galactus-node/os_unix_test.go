//go:build !windows

package main

import (
	"os"
	"syscall"
)

func reprobeNow(p *os.Process) { p.Signal(syscall.SIGUSR1) }
