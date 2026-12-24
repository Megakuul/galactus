package accounts

import (
	"math"
	"sort"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// The headroom rule.
//
// An account is usable for a provider when it is enabled, of that provider,
// logged in as far as is known, and not limited. It is limited when LimitedUntil is in the future, or when
// the window or weekly percentage is at 100 or more and that period's reset
// is in the future (see limitedUntil for an unknown reset).
//
// A percentage only describes the period it was measured in: once that
// period's reset time has passed, the account has started a fresh period and
// the percentage counts as 0.
//
// Unknown percentages (-1) count as unknownPercent. That is deliberately
// neither 0 nor 100: a freshly added login gets tried before an account that
// is known to be mostly used up, but an account known to be lightly used is
// preferred over one we know nothing about.
//
// A limit the plan does not have (NoWindow, NoWeekly) counts as 0.
//
// headroom = 100 - max(effective window %, effective weekly %), because
// whichever allowance runs out first ends the session. Higher wins. Headroom
// is compared in whole percent, since reports are not more precise than that
// and a fraction of a percent should not outweigh a difference in load. Ties
// go to the account with fewer active sessions, then to the lower ID so the
// choice is deterministic.
//
// What an account's owner keeps free (Account.Headroom) counts as used in all
// of this: see Account.Spendable.
const unknownPercent = core.UnknownPercent

// effectivePercent returns the used percentage of one period as it stands at
// now.
func effectivePercent(pct float64, resets, now time.Time) float64 {
	if !resets.IsZero() && !resets.After(now) {
		return 0
	}
	if pct < 0 {
		return unknownPercent
	}
	return min(pct, 100)
}

// limitedUntil is core.Usage.Blocked, which has the rule.
func limitedUntil(u core.Usage, now time.Time) (bool, time.Time) { return u.Blocked(now) }

// Headroom returns the percentage of allowance left on the account at now,
// following the rule above. Limited accounts have 0.
func Headroom(u core.Usage, now time.Time) float64 {
	if limited, _ := limitedUntil(u, now); limited {
		return 0
	}
	var used float64
	if !u.NoWindow {
		used = effectivePercent(u.WindowPercent, u.WindowResets, now)
	}
	if !u.NoWeekly {
		used = max(used, effectivePercent(u.WeeklyPercent, u.WeeklyResets, now))
	}
	return max(100-used, 0)
}

func usable(a core.Account, provider core.AgentKind, now time.Time) bool {
	if a.Disabled || a.NeedsLogin || a.Provider != provider {
		return false
	}
	limited, _ := limitedUntil(a.Spendable(now), now)
	return !limited
}

// pick is the pure selection over accounts whose ActiveSessions is filled.
func pick(as []core.Account, provider core.AgentKind, prefer string, now time.Time) (core.Account, error) {
	if prefer != "" {
		for _, a := range as {
			if a.ID == prefer && usable(a, provider, now) {
				return a, nil
			}
		}
	}
	type cand struct {
		a core.Account
		h float64
	}
	var cs []cand
	for _, a := range as {
		if usable(a, provider, now) {
			cs = append(cs, cand{a, math.Round(Headroom(a.Spendable(now), now))})
		}
	}
	if len(cs) > 0 {
		sort.Slice(cs, func(i, j int) bool {
			if cs[i].h != cs[j].h {
				return cs[i].h > cs[j].h
			}
			if cs[i].a.Usage.ActiveSessions != cs[j].a.Usage.ActiveSessions {
				return cs[i].a.Usage.ActiveSessions < cs[j].a.Usage.ActiveSessions
			}
			return cs[i].a.ID < cs[j].a.ID
		})
		return cs[0].a, nil
	}

	e := &core.NoAccountError{Provider: provider}
	for _, a := range as {
		if a.Disabled || a.Provider != provider {
			continue
		}
		if a.NeedsLogin {
			label := a.Label
			if label == "" {
				label = a.ID
			}
			e.NeedLogin = append(e.NeedLogin, label)
			continue
		}
		if _, until := limitedUntil(a.Spendable(now), now); !until.IsZero() && (e.Until.IsZero() || until.Before(e.Until)) {
			e.Until = until
		}
	}
	return core.Account{}, e
}
