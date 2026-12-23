package runner

// macOS has no cgroups and no job objects. Limits are best effort: CPU by
// duty-cycling the job's process group, memory by reporting only. Written
// from documentation; not run on a real Mac.

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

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
	return pages * uint64(unix.Getpagesize()), pages > 0
}

// sacrificeFirst: macOS chooses by itself what it ends.
func sacrificeFirst(int) {}

// ru_maxrss is in bytes on macOS (kilobytes on Linux).
func maxRSSBytes(ru *syscall.Rusage) uint64 { return uint64(ru.Maxrss) }

// parsePSTime reads the BSD ps TIME column, [[dd-]hh:]mm:ss.ss.
func parsePSTime(s string) float64 {
	var days float64
	if d, rest, ok := strings.Cut(s, "-"); ok {
		days, _ = strconv.ParseFloat(d, 64)
		s = rest
	}
	var sec float64
	for _, part := range strings.Split(s, ":") {
		v, _ := strconv.ParseFloat(strings.Replace(part, ",", ".", 1), 64)
		sec = sec*60 + v
	}
	return days*86400 + sec
}

func groupUsage(pgid int) (cpu float64, rss uint64, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/ps", "-A", "-o", "pgid=,rss=,time=").Output()
	if err != nil {
		return 0, 0, false
	}
	want := strconv.Itoa(pgid)
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || f[0] != want {
			continue
		}
		ok = true
		kb, _ := strconv.ParseUint(f[1], 10, 64)
		rss += kb << 10
		cpu += parsePSTime(f[2])
	}
	return cpu, rss, ok
}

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
		"memory limits are not enforced on macOS: usage is measured twice a second and a job above its limit is reported, not stopped",
		"usage figures cover the job's process group: a process that starts its own session leaves it and is neither limited nor counted",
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
