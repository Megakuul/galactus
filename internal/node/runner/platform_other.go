//go:build !linux && !darwin && !windows

package runner

import (
	"errors"
	"os/exec"
)

func systemMemory() uint64 { return 0 }

func availableMemory() (uint64, bool) { return 0, false }

func sacrificeFirst(int) {}

func diskSpace(string) (free, total uint64, ok bool) { return 0, 0, false }

func setupStdio(cmd *exec.Cmd, tty bool, cols, rows int) (*stdio, error) {
	return nil, errors.New("galactus-node does not run jobs on this operating system")
}

func exitCode(cmd *exec.Cmd, waitErr error) int { return -1 }

func rusageOf(cmd *exec.Cmd) (float64, uint64) { return 0, 0 }

func detectLaunchers(cfg *Config) (*launchers, error) {
	return nil, errors.New("galactus-node does not run jobs on this operating system")
}

func endLeftovers(string, func(string, ...any)) {}
