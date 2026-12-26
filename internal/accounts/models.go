package accounts

import (
	"slices"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// presentModels is present for the limits of single models.
func presentModels(ls []core.ModelLimit, now time.Time) []core.ModelLimit {
	ls = slices.Clone(ls)
	for i := range ls {
		l := &ls[i]
		if !l.LimitedUntil.After(now) {
			l.LimitedUntil = time.Time{}
		}
		if !l.WindowResets.IsZero() && !l.WindowResets.After(now) {
			l.WindowPercent, l.WindowResets = 0, time.Time{}
		}
		if !l.WeeklyResets.IsZero() && !l.WeeklyResets.After(now) {
			l.WeeklyPercent, l.WeeklyResets = 0, time.Time{}
		}
	}
	return ls
}

// Merge applies a report to the account's stored usage: its own limits and,
// each by the same rules, those of single models.
func Merge(a core.Account, u core.Usage, now time.Time) core.Usage {
	models := mergeModels(a, u, now)
	if slices.ContainsFunc(a.Usage.Models, func(l core.ModelLimit) bool { return l.Own && a.HasLimit(u.WorkedModel, l) }) {
		u.WorkedSince = time.Time{} // it worked on a quota of its own, which says nothing about the account's
	}
	m := mergeUsage(a.Usage, u, now)
	m.Models, m.ModelsKnown, m.WorkedModel = models, false, ""
	return m
}

func mergeModels(a core.Account, u core.Usage, now time.Time) []core.ModelLimit {
	var out []core.ModelLimit
	put := func(l core.ModelLimit, r core.Usage) {
		m := mergeUsage(l.Usage(), r, now)
		l.WindowPercent, l.WindowResets, l.NoWindow = m.WindowPercent, m.WindowResets, m.NoWindow
		l.WeeklyPercent, l.WeeklyResets, l.NoWeekly = m.WeeklyPercent, m.WeeklyResets, m.NoWeekly
		l.LimitedUntil, l.LimitedAt = m.LimitedUntil, m.LimitedAt
		out = append(out, l)
	}
	for _, l := range a.Usage.Models {
		r := core.Usage{WindowPercent: -1, WeeklyPercent: -1}
		i := slices.IndexFunc(u.Models, l.Same)
		switch {
		case i >= 0:
			r = u.Models[i].Usage()
			l.Name, l.Models, l.Own = u.Models[i].Name, u.Models[i].Models, u.Models[i].Own
		case u.ModelsKnown && l.LimitedUntil.After(now) && now.Sub(l.LimitedAt) <= staleReport:
			// The report may be from before the limit.
		case u.ModelsKnown:
			continue
		}
		if a.HasLimit(u.WorkedModel, l) {
			r.WorkedSince = u.WorkedSince
		}
		put(l, r)
	}
	for _, r := range u.Models {
		if !slices.ContainsFunc(a.Usage.Models, r.Same) {
			l := r
			l.WindowPercent, l.WeeklyPercent, l.LimitedUntil, l.LimitedAt = -1, -1, time.Time{}, time.Time{}
			put(l, r.Usage())
		}
	}
	return out
}
