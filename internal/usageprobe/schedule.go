package usageprobe

import (
	"sort"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Reason says why an account should be probed.
type Reason string

const (
	// ReasonUnknown: nothing is known about the account yet.
	ReasonUnknown Reason = "unknown"
	// ReasonStale: a session is about to be assigned and the numbers are old.
	ReasonStale Reason = "stale"
	// ReasonReset: a limit the account was close to (or over) has reset.
	ReasonReset Reason = "reset"
	// ReasonTurn: a turn on the account ended without fresh numbers.
	ReasonTurn Reason = "after_turn"
)

// Due is one probe to make. At is not after now when it is due already.
type Due struct {
	AccountID string
	At        time.Time
	Reason    Reason
}

// Policy is how often a provider's CLI may be asked.
type Policy struct {
	// Floor is the least time between two probes of one account, whatever
	// asks for them.
	Floor time.Duration
	// StaleAfter is the age from which numbers are refreshed before a
	// session is assigned.
	StaleAfter time.Duration
	// Background allows probes that no user action caused (an account
	// nothing is known about, a reset that has passed).
	Background bool
}

// How long after a failed probe the background schedule waits, so that an
// account that is signed out is not asked every Floor.
const failBackoff = 30 * time.Minute

// A reset is worth confirming when the period was at least this full; the
// pool already counts a passed period as empty on its own.
const highWater = 80

// Probes just after a reset wait this long, for the provider's own clock.
const resetGrace = time.Minute

// PolicyFor returns the probing policy of a provider. ok is false when the
// provider has no probe.
//
// Claude Code reuses its own answer for about a minute and Codex's backend
// read is one small request, so two minutes is a floor that never asks more
// often than the numbers can change meaningfully. Antigravity gets a longer
// floor and no background probes: Google's support replies call automatic
// background requests and polling loops unsupported on consumer plans (see
// the spike), so its usage is only read when the owner starts a session or
// a turn ends.
func PolicyFor(kind core.AgentKind) (Policy, bool) {
	switch kind {
	case core.AgentClaude, core.AgentCodex:
		return Policy{Floor: 2 * time.Minute, StaleAfter: 5 * time.Minute, Background: true}, true
	case core.AgentAntigravity:
		return Policy{Floor: 10 * time.Minute, StaleAfter: 15 * time.Minute, Background: false}, true
	}
	return Policy{}, false
}

// Schedule returns the background probes for the accounts as they stand at
// now, soonest first: accounts nothing is known about, and accounts whose
// limit was nearly or fully used once that limit has reset. Entries with At
// in the future tell the caller when to look again. It plans nothing for
// idle accounts with known numbers: those are refreshed when a session is
// about to be assigned (OnSessionStart) and after turns (AfterTurn).
//
// Schedule only sees successful probes (Usage.UpdatedAt). A caller that
// probes on this schedule must use ScheduleAttempts, or an account whose
// probe fails stays due.
func Schedule(accts []core.Account, now time.Time) []Due {
	return ScheduleAttempts(accts, now, nil)
}

// ScheduleAttempts is Schedule with the time of the caller's last probe
// attempt per account ID, successful or not.
func ScheduleAttempts(accts []core.Account, now time.Time, attempts map[string]time.Time) []Due {
	var dues []Due
	for _, a := range accts {
		pol, ok := PolicyFor(a.Provider)
		if !ok || !pol.Background || a.Disabled {
			continue
		}
		u := a.Usage
		var at time.Time
		var reason Reason
		if unknownUsage(u) {
			at, reason = now, ReasonUnknown
		} else {
			for _, t := range resetsToConfirm(u) {
				if t = t.Add(resetGrace); at.IsZero() || t.Before(at) {
					at, reason = t, ReasonReset
				}
			}
		}
		if at.IsZero() {
			continue
		}
		if e := earliest(u, attempts[a.ID], pol, true); e.After(at) {
			at = e
		}
		dues = append(dues, Due{AccountID: a.ID, At: at, Reason: reason})
	}
	sortDues(dues)
	return dues
}

// OnSessionStart returns the accounts of a provider to probe before the
// pool picks one for a new session: those whose numbers are unknown, older
// than the provider's StaleAfter, or from before a reset that has passed.
// Accounts probed (or tried) within the floor are left out. All entries are
// due at now.
func OnSessionStart(accts []core.Account, provider core.AgentKind, now time.Time, attempts map[string]time.Time) []Due {
	pol, ok := PolicyFor(provider)
	if !ok {
		return nil
	}
	var dues []Due
	for _, a := range accts {
		if a.Provider != provider || a.Disabled {
			continue
		}
		u := a.Usage
		reason := Reason("")
		switch {
		case unknownUsage(u):
			reason = ReasonUnknown
		case resetPassed(u, now):
			reason = ReasonReset
		case now.Sub(u.UpdatedAt) >= pol.StaleAfter:
			reason = ReasonStale
		}
		if reason == "" || earliest(u, attempts[a.ID], pol, false).After(now) {
			continue
		}
		dues = append(dues, Due{AccountID: a.ID, At: now, Reason: reason})
	}
	sortDues(dues)
	return dues
}

// AfterTurn reports whether the account a turn just ended on should be
// probed. It is not when the CLI reported usage during the turn (the
// adapter's report moved UpdatedAt) or when the last probe is within the
// floor.
func AfterTurn(acct core.Account, now time.Time, attempts map[string]time.Time) (Due, bool) {
	pol, ok := PolicyFor(acct.Provider)
	if !ok || acct.Disabled {
		return Due{}, false
	}
	if earliest(acct.Usage, attempts[acct.ID], pol, false).After(now) {
		return Due{}, false
	}
	return Due{AccountID: acct.ID, At: now, Reason: ReasonTurn}, true
}

// nearHeadroom: from this many percent before the headroom of an account the
// numbers are read as often as the provider's policy allows.
const nearHeadroom = 15

// DuringWork reports whether the usage of an account that keeps headroom is
// to be read while a session works on it. Turns can take hours, and its owner
// may use the subscription elsewhere, which no session would report.
func DuringWork(acct core.Account, now time.Time, attempts map[string]time.Time) (Due, bool) {
	pol, ok := PolicyFor(acct.Provider)
	if !ok || !pol.Background || acct.Disabled || acct.Headroom <= 0 {
		return Due{}, false
	}
	u := acct.Spendable(now)
	near := max(u.WindowPercent, u.WeeklyPercent) >= 100-nearHeadroom
	for _, l := range u.Models {
		near = near || max(l.WindowPercent, l.WeeklyPercent) >= float64(100-nearHeadroom-acct.Headroom)
	}
	if !near && now.Sub(u.UpdatedAt) < pol.StaleAfter || earliest(u, attempts[acct.ID], pol, true).After(now) {
		return Due{}, false
	}
	return Due{AccountID: acct.ID, At: now, Reason: ReasonStale}, true
}

func unknownUsage(u core.Usage) bool {
	return u.UpdatedAt.IsZero() || (u.WindowPercent < 0 && u.WeeklyPercent < 0 && u.LimitedUntil.IsZero())
}

// resetsToConfirm lists the resets of periods that were nearly or fully
// used and that no report has been seen after.
func resetsToConfirm(u core.Usage) []time.Time {
	var ts []time.Time
	add := func(t time.Time, relevant bool) {
		if relevant && !t.IsZero() && t.After(u.UpdatedAt) {
			ts = append(ts, t)
		}
	}
	add(u.WindowResets, u.WindowPercent >= highWater)
	add(u.WeeklyResets, u.WeeklyPercent >= highWater)
	add(u.LimitedUntil, true)
	for _, l := range u.Models {
		add(l.WindowResets, l.WindowPercent >= highWater)
		add(l.WeeklyResets, l.WeeklyPercent >= highWater)
		add(l.LimitedUntil, true)
	}
	return ts
}

// resetPassed reports whether any known reset lies between the last report
// and now: the stored percentage then describes a period that is over.
func resetPassed(u core.Usage, now time.Time) bool {
	resets := []time.Time{u.WindowResets, u.WeeklyResets, u.LimitedUntil}
	for _, l := range u.Models {
		resets = append(resets, l.WindowResets, l.WeeklyResets, l.LimitedUntil)
	}
	for _, t := range resets {
		if !t.IsZero() && t.After(u.UpdatedAt) && !t.After(now) {
			return true
		}
	}
	return false
}

// earliest is the first moment the floor allows another probe. In the
// background a failed attempt (one newer than the last report) waits longer.
func earliest(u core.Usage, attempt time.Time, pol Policy, background bool) time.Time {
	var e time.Time
	if !u.UpdatedAt.IsZero() {
		e = u.UpdatedAt.Add(pol.Floor)
	}
	if !attempt.IsZero() {
		wait := pol.Floor
		if background && attempt.After(u.UpdatedAt) {
			wait = failBackoff
		}
		if t := attempt.Add(wait); t.After(e) {
			e = t
		}
	}
	return e
}

func sortDues(dues []Due) {
	sort.SliceStable(dues, func(i, j int) bool {
		if !dues[i].At.Equal(dues[j].At) {
			return dues[i].At.Before(dues[j].At)
		}
		return dues[i].AccountID < dues[j].AccountID
	})
}
