package runner

// macOS has no cgroups and no job objects, and setrlimit refuses every limit
// on memory. The helper does it itself: CPU by stopping and continuing the
// job's processes in a cycle, memory by looking about ten times a second and
// ending a job above its limit (softCtl, proctree_darwin.go).

import (
	"errors"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

func systemMemory() uint64 {
	v, _ := unix.SysctlUint64("hw.memsize")
	return v
}

// availableMemory is what is free or can be dropped at once: file caches and
// what programs marked as purgeable. kern.memorystatus_level, which macOS warns
// programs by, also counts everything that could still be compressed and stays
// high until the Mac is already crawling.
func availableMemory() (uint64, bool) {
	var pages uint64
	for _, name := range []string{"vm.page_free_count", "vm.page_pageable_external_count", "vm.page_purgeable_count"} {
		n, err := unix.SysctlUint32(name)
		if err != nil {
			return 0, false
		}
		pages += uint64(n)
	}
	// 4 is critical: macOS has begun to end programs, whatever the pages say.
	if level, err := unix.SysctlUint32("kern.memorystatus_vm_pressure_level"); err == nil && level >= 4 {
		return 0, true
	}
	return pages * uint64(unix.Getpagesize()), pages > 0
}

// sacrificeFirst: macOS chooses by itself what it ends.
func sacrificeFirst(int) {}

// ru_maxrss is in bytes on macOS (kilobytes on Linux).
func maxRSSBytes(ru *syscall.Rusage) uint64 { return uint64(ru.Maxrss) }

const softLimiter = "soft (duty-cycle CPU throttling; a job above its memory limit is ended)"

// jobNice is the scheduling priority jobs run at on macOS.
const jobNice = 10

// softStarted lowers the priority of the job's process group (what
// `renice -g` does, without starting a program). The duty-cycle limiter
// caps how much CPU a job gets; the priority decides who wins while it
// runs, so that the person working on the Mac is served first. Children
// inherit it.
//
// `taskpolicy -b` was considered and is not used: it would put jobs into
// the background QoS tier, which on Apple silicon confines them to the
// efficiency cores and throttles their disk and network I/O. That is not a
// core limit, cannot be set to a number, and makes builds several times
// slower even on an otherwise idle machine.
func softStarted(pgid int) {
	unix.Setpriority(unix.PRIO_PGRP, pgid, jobNice)
}

func detectLaunchers(cfg *Config) (*launchers, error) {
	if cfg.Mode == "container" {
		return nil, errors.New("container mode is not available on macOS (decision D5)")
	}
	limits := []string{
		"core limits are approximated by stopping and continuing the job's process group in a 100 ms cycle: accurate on average, bursty within the cycle",
		"memory limits are enforced by the helper, not by macOS: it looks about ten times a second and ends a job above its limit, so a job can be above it for a moment",
	}
	native := &softLauncher{notes: append([]string{
		"jobs run natively as this user, without isolation (the default on macOS, decision D5; isolation level \"standard\" puts them in macOS's sandbox), each in its own process group at nice " + strconv.Itoa(jobNice),
	}, limits...)}
	ls := &launchers{none: always(native), auto: native, strong: never("%w; on macOS \"standard\" is the most there is", errStrongLinuxOnly)}
	ls.standard = once(func() (launcher, error) { return detectSandbox(cfg, limits) })
	if cfg.Mode == "native" {
		ls.standard = never("%s", Info{}.WhyNotIsolated())
	}
	return ls, nil
}
