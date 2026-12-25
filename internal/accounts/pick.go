package accounts

import (
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// limitedUntil is core.Usage.Blocked, which has the rule.
func limitedUntil(u core.Usage, now time.Time) (bool, time.Time) { return u.Blocked(now) }

// usable reports whether the account can take work of the provider at now: it
// is enabled, logged in as far as is known, and not limited. What its owner
// keeps free counts as used (core.Account.Spendable).
func usable(a core.Account, provider core.AgentKind, now time.Time) bool {
	if a.Disabled || a.NeedsLogin || a.Provider != provider {
		return false
	}
	limited, _ := limitedUntil(a.Spendable(now), now)
	return !limited
}

// pick is the pure selection over accounts whose WorkingSessions is filled:
// prefer if it is usable, else by core.ChooseAccount.
func pick(as []core.Account, provider core.AgentKind, prefer string, now time.Time) (core.Picked, error) {
	var can []core.Account
	for _, a := range as {
		if !usable(a, provider, now) {
			continue
		}
		if a.ID == prefer {
			return core.Picked{Account: a}, nil
		}
		can = append(can, a)
	}
	if len(can) > 0 {
		i, why := core.ChooseAccount(can, now)
		return core.Picked{Account: can[i], Why: why}, nil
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
	return core.Picked{}, e
}
