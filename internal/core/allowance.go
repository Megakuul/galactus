package core

import (
	"math"
	"slices"
	"strings"
	"time"
)

// How accounts are compared, everywhere one is chosen (R2.3).
//
// A percentage says nothing about how much is left: 80 % of a large plan is
// many times 90 % of a small one. So what counts is the size of the plan
// times the share that is free, for the current window and for the week, and
// of the two the one that runs out first.
//
// Sizes are multiples of the provider's smallest paid plan, so they only
// compare accounts of one provider, which is all that is ever compared.

// planSizes are the plans whose provider states their size, by the name the
// CLI gives them without the vendor's. Read on 2026-12-25:
//
//   - Claude: Max is "five times the Pro plan's usage every five hours and
//     every week", Ultra "10 times the Pro plan's usage every week" and has no
//     five-hour limit (support.claude.com, articles 11049741 and 17728952).
//   - ChatGPT: the pricing page states no multiple for any plan above Plus,
//     and "pro" is sold at three prices, so only Plus itself is here.
//   - Antigravity: no multiples are published for it, only the order: Ultra
//     "the highest", Pro "higher", without a paid plan "a weekly rate limit"
//     (antigravity.google/docs/plans). Ultra counts as the least Google
//     states for the same subscription elsewhere, "5x or 20x higher than AI
//     Pro limits" in the Gemini app (support.google.com/gemini/answer/16275805);
//     the free plans count as less than the smallest paid one.
//
// A plan that is missing is unknown, never guessed: its account says so and
// the user can set the size.
var planSizes = map[AgentKind]map[string]float64{
	AgentClaude: {"pro": 1, "max": 5, "ultra": 10},
	AgentCodex:  {"plus": 1},
	AgentAntigravity: {
		"google ai pro": 1, "pro": 1, "google ai ultra": 5, "ultra": 5,
		"antigravity starter quota": freePlanSize, "free": freePlanSize, "google ai plus": freePlanSize, "plus": freePlanSize,
	},
}

// freePlanSize ranks Google's plans without paid Antigravity quota below the
// paid ones. How much smaller they are is not published.
const freePlanSize = 0.1

// unknownPlanSize is what an account of unknown size counts as: the smallest
// paid plan. It then never takes work from a plan known to have more left.
const unknownPlanSize = 1

// MinPlanSize and MaxPlanSize bound Account.SizeSet.
const (
	MinPlanSize = 0.1
	MaxPlanSize = 1000
)

// PlanSize is the size of a plan as its CLI names it, 0 if unknown.
func PlanSize(provider AgentKind, plan string) float64 {
	name := strings.ToLower(strings.TrimSpace(plan))
	for _, vendor := range []string{"claude ", "chatgpt "} {
		name = strings.TrimPrefix(name, vendor)
	}
	return planSizes[provider][name]
}

// MakesPictures: Galactus has pictures made on it (`galactus imagine`). Only
// Codex does that, and on ChatGPT's free plan it has no image tool [RUN 0.179.0:
// the same prompt on Free and on Plus]. A plan nobody has read yet counts as
// one that does.
func (a Account) MakesPictures() bool {
	return a.Provider == AgentCodex && !strings.EqualFold(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(a.Info.Plan)), "chatgpt "), "free")
}

// KnownSize is the size of the account's plan: what the user set, else what
// its plan is known to have, else 0.
//
// Claude Code calls an Ultra plan "Claude Max" like the smaller one (seen with
// 2.1.354 and a made-up login of the 20x tier, which Ultra was before its new
// name). The five-hour limit tells them apart: Max has one, Ultra has none
// once the account is verified. Until then it counts as Max.
func (a Account) KnownSize() float64 {
	if a.SizeSet > 0 {
		return a.SizeSet
	}
	size := PlanSize(a.Provider, a.Info.Plan)
	if a.Provider == AgentClaude && size == planSizes[AgentClaude]["max"] && a.Usage.NoWindow {
		return planSizes[AgentClaude]["ultra"]
	}
	// Only Google's plans without paid quota have no five-hour limit.
	if a.Provider == AgentAntigravity && size == 0 && a.Info.Plan == "" && a.Usage.NoWindow {
		return freePlanSize
	}
	return size
}

func (a Account) size() float64 {
	if s := a.KnownSize(); s > 0 {
		return s
	}
	return unknownPlanSize
}

// Free is the percentage left at now of the limit that runs out first, 0
// while the account is blocked.
//
// A percentage only describes the period it was measured in: once that
// period's reset time has passed, it counts as 0 used. An unknown percentage
// (-1) counts as UnknownPercent, deliberately neither 0 nor 100: a freshly
// added login is tried before one known to be mostly used up, but after one
// known to be lightly used. A limit the plan does not have never runs out.
func (u Usage) Free(now time.Time) float64 {
	if blocked, _ := u.Blocked(now); blocked {
		return 0
	}
	used := func(pct float64, resets time.Time, none bool) float64 {
		switch {
		case none, !resets.IsZero() && !resets.After(now):
			return 0
		case pct < 0:
			return UnknownPercent
		}
		return pct
	}
	return max(100-max(used(u.WindowPercent, u.WindowResets, u.NoWindow), used(u.WeeklyPercent, u.WeeklyResets, u.NoWeekly)), 0)
}

// Left is what Galactus may still use of the account at now, in percent of
// the provider's smallest paid plan. What its owner keeps free is not left.
// The percentage is rounded, since reports are not more precise.
func (a Account) Left(now time.Time) float64 {
	return a.size() * math.Round(a.Spendable(now).Free(now))
}

// ChooseAccount returns the index of the account to give the next session to
// and why, for people to read. as are accounts of one provider that can all
// work now, at least one, with Usage.WorkingSessions filled in.
//
// The account with the most left gets it. The sessions at work on an account
// share what it has left, so that several do not all land on one: another
// account gets the session when more is left there for each. An account is out
// of this while a larger plan has more left: a small plan is not chosen just
// because the large ones are busy.
//
// Ties go to the account with fewer sessions at work, then to the lower ID.
func ChooseAccount(as []Account, now time.Time) (int, string) {
	best := func(among func(Account) bool, value func(Account) float64) int {
		b := -1
		for i, a := range as {
			if !among(a) {
				continue
			}
			if b < 0 {
				b = i
				continue
			}
			v, w := value(a), value(as[b])
			n, m := a.Usage.WorkingSessions, as[b].Usage.WorkingSessions
			if v > w || v == w && (n < m || n == m && a.ID < as[b].ID) {
				b = i
			}
		}
		return b
	}
	most := best(func(Account) bool { return true }, func(a Account) float64 { return a.Left(now) })
	got := best(func(a Account) bool {
		return !slices.ContainsFunc(as, func(b Account) bool { return b.size() > a.size() && b.Left(now) > a.Left(now) })
	},
		func(a Account) float64 { return a.Left(now) / float64(a.Usage.WorkingSessions+1) })
	switch {
	case len(as) == 1:
		return got, "the only one that can work now"
	case got != most:
		return got, "most left for one more session"
	}
	return got, "most left"
}

// Picked is an account and why it was chosen, "" when it is the one the
// caller preferred.
type Picked struct {
	Account
	Why string
}

// settleTime is how long a new session counts as working whatever its state
// says: its first turn takes a moment to begin.
const settleTime = 2 * time.Minute

// AnswerSoon is how long a session that stands still for an answer counts as
// working: a user who is there answers within minutes, another may be asleep.
const AnswerSoon = 10 * time.Minute

// Working reports whether the session uses its account now or is about to.
// One that waits for its limit to lift or for the user's next message does
// not.
func (s Session) Working(now time.Time) bool {
	switch s.State {
	case SessionRunning:
		return true
	case SessionWaiting:
		return now.Sub(s.UpdatedAt) < AnswerSoon
	case SessionIdle:
		return s.QueuedMessages > 0 || now.Sub(s.CreatedAt) < settleTime
	}
	return false
}
