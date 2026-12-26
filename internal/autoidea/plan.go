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
	// allowance of a plan of the size guessSize (Claude Max). Usage is only
	// known minutes later, so without this several would start on the same
	// free allowance. It is a cautious guess, and the same work is a larger
	// share of a smaller plan (perSession).
	windowPerSession = 15
	weekPerSession   = 3
	guessSize        = 5
	// maxPerSession: more than this no session is expected to use, or a
	// small plan would never be given one.
	maxPerSession = 75

	// maxPerProject bounds the sessions in one project while their number is
	// automatic: each has to be merged with all the others.
	maxPerProject = 3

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

// perSession is what a session is expected to use of the account's window and
// week, in percent. A plan of unknown size counts as guessSize.
func perSession(a core.Account) (window, week float64) {
	size := a.KnownSize()
	if size <= 0 {
		size = guessSize
	}
	return min(windowPerSession*guessSize/size, maxPerSession), min(weekPerSession*guessSize/size, maxPerSession)
}

// expect is what Galactus may use of the account, as a usage, once the n
// sessions at work have used their share.
func expect(a core.Account, n int, now time.Time) core.Usage {
	u := a.Spendable(now)
	if n == 0 {
		return u
	}
	window, week := perSession(a)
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
	add(&u.WindowPercent, &u.WindowResets, u.NoWindow, window)
	add(&u.WeeklyPercent, &u.WeeklyResets, u.NoWeekly, week)
	return u
}

// ideaNeeds is what an account must have left, in percent, to be given an
// idea because its allowance is about to lapse. Not by the size of the plan:
// what a session uses after the reset does not count.
const ideaNeeds = windowPerSession + minLeft

// lapsing returns the account of can whose allowance is the most in danger of
// being lost at a reset: picked, the choice of the rule for all sessions,
// unless another of at least its size would have to be used up faster until
// its week resets. Weeks count first, because what a window loses can still
// be used in a later one of the same week; among accounts whose weeks are
// about equally urgent the window decides. n is the number of sessions at
// work on an account.
func lapsing(can []core.Account, picked int, n func(core.Account) int, now time.Time) int {
	size := func(a core.Account) float64 {
		if s := a.KnownSize(); s > 0 {
			return s
		}
		return 1
	}
	// rate is what would have to be used per hour to lose nothing.
	rate := func(a core.Account, used float64, resets time.Time, length time.Duration, none bool) float64 {
		if none {
			return 0
		}
		ahead := length
		if resets.After(now) {
			ahead = min(max(resets.Sub(now), 10*time.Minute), length)
		} else if !resets.IsZero() {
			used = 0
		}
		if used < 0 {
			used = unknownPercent
		}
		return size(a) * max(100-used, 0) / ahead.Hours()
	}
	week, window := make([]float64, len(can)), make([]float64, len(can))
	for i, a := range can {
		u := expect(a, n(a), now)
		if i != picked && (size(a) < size(can[picked]) || u.Free(now) < ideaNeeds) {
			week[i] = -1
			continue
		}
		// The reset is the account's own; expect forgets one that has passed.
		week[i] = rate(a, u.WeeklyPercent, u.WeeklyResets, weekPeriod, u.NoWeekly)
		window[i] = rate(a, u.WindowPercent, u.WindowResets, windowPeriod, u.NoWindow)
	}
	// A difference has to be clear before it overrules the usual choice.
	const clear = 1.25
	best := picked
	for i := range can {
		if week[i] > week[picked]*clear && week[i] > week[best] {
			best = i
		}
	}
	urgent := best
	for i := range can {
		if week[i]*clear >= week[urgent] && window[i] > window[best]*clear {
			best = i
		}
	}
	return best
}

// room returns why the user's machines or the control plane cannot carry one
// more session beside the working ones, "" if they can. Whoever has no
// machine works on the control plane alone. Machines on battery do not count:
// their owner is on the road with them.
func (s *Service) room(ctx context.Context, nodes []core.Node, user string, working int) string {
	if s.deps.Room != nil {
		if why := s.deps.Room(); why != "" {
			return why
		}
	} else if free, ok := s.hostMemory(); ok && free < hostPerSession {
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
