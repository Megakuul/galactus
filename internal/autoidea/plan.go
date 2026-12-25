package autoidea

import (
	"context"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

const (
	windowPeriod = 5 * time.Hour
	weekPeriod   = 7 * 24 * time.Hour
	// minLeft is the least allowance a session is started with, however
	// close the reset is: with less it only runs into the limit.
	minLeft = 5
	// unknownPercent is what an account that reports nothing counts as
	// used, like in the account pool.
	unknownPercent = core.UnknownPercent

	// What a session at work is expected to use yet, in percent of each
	// allowance. Usage is only known minutes later, so without this several
	// would start on the same free allowance. It is a cautious guess: plans
	// differ by a factor of twenty.
	windowPerSession = 15
	weekPerSession   = 3

	// maxPerProject bounds the sessions in one project while their number is
	// automatic: each has to be merged with all the others.
	maxPerProject = 3

	// answerSoon is how long a session that stands still for an answer keeps
	// its place: a user who is there answers within minutes.
	answerSoon = 10 * time.Minute

	// What a session needs of the machines to build and test without
	// slowing the others down, and of the control plane for its agent.
	coresPerSession = 2
	memPerSession   = 2 << 30
	hostPerSession  = 3 << 29 // 1.5 GiB
)

// spare reports whether an account can give allowance away at now without
// touching the user's reserve. When not, at is the moment it can, provided
// nothing else is used until then; zero if unknown.
//
// Both allowances (the short window and the week) must agree. For each, the
// part that has to stay free is the reserve times the share of the period
// that is still ahead: early in a period the user may need it, at the end it
// is lost.
func spare(u core.Usage, reserve float64, now time.Time) (ok bool, at time.Time) {
	ok = true
	unknown := false
	wait := func(t time.Time) {
		ok = false
		if t.IsZero() {
			unknown = true
		} else if t.After(at) {
			at = t
		}
	}
	if u.LimitedUntil.After(now) {
		wait(u.LimitedUntil)
	}
	for _, p := range []struct {
		used   float64
		resets time.Time
		length time.Duration
		none   bool
	}{{u.WindowPercent, u.WindowResets, windowPeriod, u.NoWindow}, {u.WeeklyPercent, u.WeeklyResets, weekPeriod, u.NoWeekly}} {
		if p.none {
			continue // the plan has no such limit
		}
		used := p.used
		if used < 0 {
			used = unknownPercent
		}
		if !p.resets.IsZero() && !p.resets.After(now) {
			continue // a fresh period, nothing used
		}
		left := 100 - used
		if p.resets.IsZero() {
			if left < max(reserve, minLeft) {
				wait(time.Time{})
			}
			continue
		}
		ahead := min(float64(p.resets.Sub(now))/float64(p.length), 1)
		switch {
		case left < minLeft:
			wait(p.resets)
		case left < reserve*ahead:
			wait(p.resets.Add(-time.Duration(left / reserve * float64(p.length))))
		}
	}
	if unknown {
		at = time.Time{}
	}
	return ok, at
}

// expect is the usage once the n sessions at work have used their share.
func expect(u core.Usage, n int, now time.Time) core.Usage {
	if n == 0 {
		return u
	}
	add := func(used *float64, resets *time.Time, none bool, each float64) {
		switch {
		case none:
			return
		case !resets.IsZero() && !resets.After(now): // a fresh period; its end is not known yet
			*used, *resets = 0, time.Time{}
		case *used < 0:
			*used = unknownPercent
		}
		*used = min(*used+float64(n)*each, 100)
	}
	add(&u.WindowPercent, &u.WindowResets, u.NoWindow, windowPerSession)
	add(&u.WeeklyPercent, &u.WeeklyResets, u.NoWeekly, weekPerSession)
	return u
}

// room returns why the user's machines or the control plane cannot carry one
// more session beside the working ones, "" if they can. Whoever has no
// machine works on the control plane alone. Machines on battery do not count:
// their owner is on the road with them.
func (s *Service) room(ctx context.Context, nodes []core.Node, user string, working int) string {
	if free, ok := s.hostMemory(); ok && free < hostPerSession {
		return "the control plane is short of memory"
	}
	usable, places := false, 0
	for _, n := range nodes {
		if n.Capabilities.RefusesJobs() || !s.deps.Access.MayUse(ctx, user, core.KindNode, n.ID) {
			continue
		}
		usable = true
		if !n.Online || n.Limits.Paused || n.Load.OnBattery {
			continue
		}
		cores, mem := n.Idle()
		places += min(int(cores/coresPerSession), int(mem/memPerSession))
	}
	if usable && places <= working {
		return "no machine has enough free for one more"
	}
	return ""
}

// hostMemory reads what this machine has available; only Linux says.
func hostMemory() (uint64, bool) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "MemAvailable:" {
			kib, err := strconv.ParseUint(f[1], 10, 64)
			return kib << 10, err == nil
		}
	}
	return 0, false
}

// left is what remains of the scarcer allowance, to compare accounts by.
func left(u core.Usage, now time.Time) float64 {
	l := 100.0
	for _, p := range []struct {
		used   float64
		resets time.Time
		none   bool
	}{{u.WindowPercent, u.WindowResets, u.NoWindow}, {u.WeeklyPercent, u.WeeklyResets, u.NoWeekly}} {
		switch {
		case p.none:
		case !p.resets.IsZero() && !p.resets.After(now):
		case p.used < 0:
			l = min(l, 100-unknownPercent)
		default:
			l = min(l, 100-p.used)
		}
	}
	return l
}
