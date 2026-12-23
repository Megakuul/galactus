package autoidea

import (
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
	unknownPercent = 50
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
