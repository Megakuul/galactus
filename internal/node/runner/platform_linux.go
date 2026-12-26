package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func systemMemory() uint64 { return memInfo("MemTotal") }

func availableMemory() (uint64, bool) {
	n := memInfo("MemAvailable")
	return n, n > 0
}

// jobOOMScore makes the kernel kill a job before anything else when the
// machine is out of memory. User services have 100 to 200, a desktop's
// programs up to 300.
const jobOOMScore = "800"

// sacrificeFirst applies it to a job without a container; its children
// inherit it. Raising the score needs no privilege.
func sacrificeFirst(pid int) {
	os.WriteFile(fmt.Sprintf("/proc/%d/oom_score_adj", pid), []byte(jobOOMScore), 0o644)
}

func memInfo(key string) uint64 {
	b, _ := os.ReadFile("/proc/meminfo")
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, key+":"); ok {
			f := strings.Fields(rest)
			if len(f) > 0 {
				n, _ := strconv.ParseUint(f[0], 10, 64)
				return n << 10
			}
		}
	}
	return 0
}

func maxRSSBytes(ru *syscall.Rusage) uint64 { return uint64(ru.Maxrss) << 10 }

// Without cgroups Linux only reports a job above its memory limit: shared
// pages count for every process, so the sum is no ground to end one.
const (
	softEnforces = false
	softLimiter  = "soft (duty-cycle CPU throttling, memory reported only)"
)

// procTree is the job as its process group.
type procTree struct{ leader int }

func newProcTree(leader int, _ string) *procTree { return &procTree{leader} }

func (t *procTree) usage() (cpu float64, rss uint64, ok bool) { return groupUsage(t.leader) }
func (t *procTree) pids() []int                               { return groupPids(t.leader) }
func (t *procTree) signal(sig syscall.Signal)                 { killGroup(t.leader, sig) }
func (t *procTree) count() int                                { return 0 }

func maxJobProcs() int { return 0 }

func endLeftovers(string, func(string, ...any)) {}

// groupUsage sums CPU time and resident memory of the process group, from
// /proc. CPU time of members that have exited and were reaped is found in
// their parents' children counters.
func groupUsage(pgid int) (cpu float64, rss uint64, ok bool) {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return 0, 0, false
	}
	page := uint64(os.Getpagesize())
	var ticks uint64
	for _, e := range ents {
		if c := e.Name()[0]; c < '0' || c > '9' {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		// The command name may contain spaces and parentheses; fields
		// are counted from the last ')'.
		i := strings.LastIndexByte(string(b), ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(string(b[i+1:]))
		if len(f) < 22 {
			continue
		}
		if g, _ := strconv.Atoi(f[2]); g != pgid {
			continue
		}
		ok = true
		for _, idx := range []int{11, 12, 13, 14} { // utime stime cutime cstime
			n, _ := strconv.ParseUint(f[idx], 10, 64)
			ticks += n
		}
		pages, _ := strconv.ParseUint(f[21], 10, 64)
		rss += pages * page
	}
	// USER_HZ is 100 on every Linux architecture Go supports.
	return float64(ticks) / 100, rss, ok
}

// detectLaunchers finds the ways to run jobs that work here. Without a level
// chosen by anyone that is the strongest one: rootless containers, then a
// delegated cgroup, then a systemd scope, then plain processes with soft
// limits.
func detectLaunchers(cfg *Config) (*launchers, error) {
	var notes []string
	if cfg.Mode == "" || cfg.Mode == "container" {
		var ls *launchers
		l, err := detectContainer(cfg)
		if err == nil {
			ls = &launchers{none: always(l), auto: l, standard: always(l), strong: once(l.strengthen)}
		} else {
			why := containerNotes(err)
			removeStaleBwrap(cfg.WorkRoot)
			b, berr := detectBwrap(cfg)
			if berr == nil {
				if cfg.Runtime != RuntimeBubblewrap {
					b.notes = append(b.notes, "jobs run in bubblewrap, which the helper brings along, because podman does not work here ("+podmanProblem(err)+")")
				}
				ls = &launchers{none: always(b), auto: b, standard: always(b),
					strong: never("strong isolation needs podman, and that does not work here: %s (to change that: %s)", podmanProblem(err), isolationFix(cfg.Mode, exists("/etc/NIXOS")))}
			} else {
				notes = append(notes, why...)
				notes = append(notes, "bubblewrap cannot take the place of a container runtime here: "+berr.Error())
				err = errors.Join(err, fmt.Errorf("bubblewrap: %w", berr))
			}
		}
		if ls != nil {
			if cfg.Mode == "" {
				ls.none = once(func() (launcher, error) { return detectNative(cfg, nil) })
			}
			return ls, nil
		}
		if cfg.Mode == "container" {
			return nil, fmt.Errorf("container mode requested but not usable: %w", err)
		}
	} else if cfg.Mode != "native" {
		return nil, fmt.Errorf("unknown mode %q", cfg.Mode)
	}
	l, err := detectNative(cfg, notes)
	if err != nil {
		return nil, err
	}
	no := never("%s (to change that: %s)", Info{Notes: notes}.WhyNotIsolated(), isolationFix(cfg.Mode, exists("/etc/NIXOS")))
	return &launchers{none: always(l), auto: l, standard: no, strong: no}, nil
}

// podmanProblem is the first line of what went wrong with podman.
func podmanProblem(err error) string {
	parts := []error{err}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		parts = j.Unwrap()
	}
	for _, e := range parts {
		if strings.HasPrefix(e.Error(), "podman") || len(parts) == 1 {
			line, _, _ := strings.Cut(strings.TrimPrefix(e.Error(), "podman: "), "\n")
			return line
		}
	}
	return err.Error()
}

// isolationFix is what makes containers work on this machine.
func isolationFix(mode string, nixOS bool) string {
	switch {
	case mode == "native":
		return "start the helper without --mode native"
	case nixOS:
		return "set `virtualisation.podman.enable = true;` in the NixOS configuration (the services.galactus-node module does), run `nixos-rebuild switch` and restart the helper with `systemctl --user restart galactus-node`"
	}
	return "install podman so that it runs rootless for the helper's user and restart the helper"
}

// detectNative picks how jobs without a container are limited; notes say why
// there is no container.
func detectNative(cfg *Config, notes []string) (launcher, error) {
	want := cfg.Limiter
	if want == "" || want == "cgroup" {
		d, err := setupDelegated()
		if err == nil {
			return &cgroupLauncher{d: d, notes: notes}, nil
		}
		if want == "cgroup" {
			return nil, fmt.Errorf("delegated cgroup requested but not usable: %w", err)
		}
		notes = append(notes, "no delegated cgroup: "+err.Error())
	}
	if want == "" || want == "scope" {
		l, err := detectScope(cfg)
		if err == nil {
			l.notes = append(notes, l.notes...)
			return l, nil
		}
		if want == "scope" {
			return nil, fmt.Errorf("systemd scope requested but not usable: %w", err)
		}
		notes = append(notes, "no systemd user scope: "+err.Error())
	}
	if want != "" && want != "soft" {
		return nil, fmt.Errorf("unknown limiter %q", want)
	}
	return &softLauncher{notes: notes}, nil
}

func detectScope(cfg *Config) (*scopeLauncher, error) {
	run, err := exec.LookPath("systemd-run")
	if err != nil {
		return nil, errors.New("systemd-run not found")
	}
	ctl, err := exec.LookPath("systemctl")
	if err != nil {
		return nil, errors.New("systemctl not found")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// The proof is a real scope with real limits.
	out, err := exec.CommandContext(ctx, run, "--user", "--scope", "--quiet", "--collect", "--expand-environment=no", "-p", "CPUQuota=100%", "-p", "MemoryMax=1G", "--", cfg.HelperPath, helperOK).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ok") {
		return nil, fmt.Errorf("trial scope failed: %v: %s", err, strings.TrimSpace(string(out)))
	}
	l := &scopeLauncher{systemdRun: run, systemctl: ctl, helper: cfg.HelperPath}
	// A scope is created whatever is delegated; only the controllers the
	// user manager was given are enforced inside it.
	cpu, mem, notes := delegationNotes(userControllers())
	l.hard = cpu && mem
	l.notes = append(l.notes, notes...)
	return l, nil
}

// softStarted: nothing more to do for a soft-limited job on Linux, where
// soft limits are the last resort after three kernel-enforced mechanisms.
func softStarted(pgid int) {}
