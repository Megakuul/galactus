package core

import (
	"context"
	"slices"
	"strings"
	"time"
)

// Limits of single models (R2.12, D178). A used-up limit of one model stops
// the sessions on that model; the account goes on with the others. They are
// kept apart from the account's own numbers in Usage.Models, and
// Account.For is the one place that puts the two together, for one model.

// ModelLimit is a limit that counts only for some of an account's models.
type ModelLimit struct {
	// Name is how people call it ("Fable", "Claude and GPT models").
	Name string `json:"name"`
	// Models are lower-case words. The limit is that of a model with one of
	// them in its name or ID. The first identifies the limit.
	Models []string `json:"models"`
	// Own: these models have a quota of their own, so the account's other
	// numbers do not count for them. Otherwise the limit comes on top.
	Own bool `json:"own,omitempty"`
	// The rest is as in Usage.
	WindowPercent float64   `json:"window_percent"`
	WeeklyPercent float64   `json:"weekly_percent"`
	WindowResets  time.Time `json:"window_resets,omitzero"`
	WeeklyResets  time.Time `json:"weekly_resets,omitzero"`
	NoWindow      bool      `json:"no_window,omitempty"`
	NoWeekly      bool      `json:"no_weekly,omitempty"`
	LimitedUntil  time.Time `json:"limited_until,omitzero"`
	LimitedAt     time.Time `json:"limited_at,omitzero"`
}

// ThirdPartyModels is Antigravity's quota for the models that are not
// Google's, by the name `agy usage` gives it.
func ThirdPartyModels() ModelLimit {
	return ModelLimit{Name: "Claude and GPT models", Models: []string{"claude", "gpt"}, Own: true, WindowPercent: -1, WeeklyPercent: -1}
}

// LimitWords are the words of ModelLimit.Models for a model with this name.
func LimitWords(name string) []string {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return nil
	}
	if id := strings.Join(strings.Fields(name), "-"); id != name {
		return []string{name, id}
	}
	return []string{name}
}

// CodexLimit puts a report about one of Codex's limits where it belongs. The
// plan's own limit has the ID "codex"; one with another ID and the name of a
// model is a quota of that model alone. Any other stays the account's.
func CodexLimit(u Usage, id, name string) Usage {
	if id == "" || id == "codex" || !strings.HasPrefix(strings.ToLower(name), "gpt") {
		return u
	}
	l := ModelLimit{Name: name, Models: LimitWords(name), Own: true, WindowPercent: u.WindowPercent, WeeklyPercent: u.WeeklyPercent,
		WindowResets: u.WindowResets, WeeklyResets: u.WeeklyResets, NoWindow: u.NoWindow, NoWeekly: u.NoWeekly}
	return Usage{WindowPercent: -1, WeeklyPercent: -1, UpdatedAt: u.UpdatedAt, Models: []ModelLimit{l}}
}

// Same reports whether both are the same limit.
func (l ModelLimit) Same(o ModelLimit) bool {
	return len(l.Models) > 0 && len(o.Models) > 0 && l.Models[0] == o.Models[0]
}

// Usage is the limit alone, as if it were an account's.
func (l ModelLimit) Usage() Usage {
	return Usage{WindowPercent: l.WindowPercent, WeeklyPercent: l.WeeklyPercent, WindowResets: l.WindowResets, WeeklyResets: l.WeeklyResets,
		NoWindow: l.NoWindow, NoWeekly: l.NoWeekly, LimitedUntil: l.LimitedUntil, LimitedAt: l.LimitedAt}
}

// covers reports whether the limit is that of the model with these names.
// Without a name nobody knows which model works: every limit that comes on
// top counts then, so that no session runs into it again and again. A quota
// of its own is left out, because the CLIs' own choice is never one of those.
func (l ModelLimit) covers(names []string) bool {
	if len(names) == 0 {
		return !l.Own
	}
	return slices.ContainsFunc(names, func(name string) bool {
		return slices.ContainsFunc(l.Models, func(word string) bool { return word != "" && strings.Contains(name, word) })
	})
}

// modelNames returns what a session's model is called, in lower case: the
// name it was given and what the account's CLI says that stands for. "" is
// the model the CLI uses by itself. Empty if that is not known.
func (a Account) modelNames(model string) []string {
	model = strings.ToLower(strings.TrimSpace(model))
	var names []string
	add := func(name string) {
		if name = strings.ToLower(strings.TrimSpace(name)); name != "" && name != "default" {
			names = append(names, name)
		}
	}
	add(model)
	for _, m := range a.Info.Models {
		if model != "" && strings.ToLower(m.ID) == model || (model == "" || model == "default") && m.Default {
			add(m.ID)
			add(m.Resolved)
			add(m.Name)
		}
	}
	if strings.HasPrefix(model, "opusplan") { // plans with Opus, works with Sonnet
		add("sonnet")
	}
	return names
}

// HasLimit reports whether the limit counts for a session on model.
func (a Account) HasLimit(model string, l ModelLimit) bool { return l.covers(a.modelNames(model)) }

// For returns the account as a session on model has to see it: with the
// limits of that model counted into its usage. Whatever asks if and when a
// session can work on an account asks this one (For(…).Usage.Blocked,
// Spendable, HeadroomResets, ChooseAccount). It is for reading, never stored.
func (a Account) For(model string) Account {
	if len(a.Usage.Models) == 0 {
		return a
	}
	names := a.modelNames(model)
	u := a.Usage
	u.Models = nil
	for _, l := range a.Usage.Models {
		if l.Own && l.covers(names) {
			// The size of a plan can depend on which limits it has.
			a.SizeSet = a.KnownSize()
			u.WindowPercent, u.WindowResets, u.NoWindow = l.WindowPercent, l.WindowResets, l.NoWindow
			u.WeeklyPercent, u.WeeklyResets, u.NoWeekly = l.WeeklyPercent, l.WeeklyResets, l.NoWeekly
			u.LimitedUntil, u.LimitedAt = l.LimitedUntil, l.LimitedAt
			break
		}
	}
	for _, l := range a.Usage.Models {
		if l.Own || !l.covers(names) {
			continue
		}
		fuller(&u.WindowPercent, &u.WindowResets, &u.NoWindow, l.WindowPercent, l.WindowResets)
		fuller(&u.WeeklyPercent, &u.WeeklyResets, &u.NoWeekly, l.WeeklyPercent, l.WeeklyResets)
		if l.LimitedUntil.After(u.LimitedUntil) {
			u.LimitedUntil, u.LimitedAt = l.LimitedUntil, l.LimitedAt
		}
	}
	a.Usage = u
	return a
}

// fuller puts a further limit of the same kind in the place of the first one
// if it is used up more, or just as much and for longer.
func fuller(pct *float64, resets *time.Time, none *bool, morePct float64, moreResets time.Time) {
	if morePct < 0 {
		return
	}
	have, more := min(*pct, 100), min(morePct, 100)
	if *none || more > have || more == have && moreResets.After(*resets) {
		*pct, *resets, *none = morePct, moreResets, false
	}
}

// LimitReport is the usage report for a limit that a session on model ran
// into and that lifts at until. limit is the model the CLI named with it, ""
// if it named none.
//
// The limit counts for one model only when it is known to be the session's.
// Any other counts for the whole account: the session that has seen it would
// otherwise not wait for it, and try again at once.
func (a Account) LimitReport(model, limit string, until time.Time) Usage {
	u := Usage{WindowPercent: -1, WeeklyPercent: -1}
	names := a.modelNames(model)
	var l ModelLimit
	if limit = strings.TrimSpace(limit); limit != "" {
		l = ModelLimit{Name: limit, Models: LimitWords(limit), Own: a.Provider == AgentCodex, WindowPercent: -1, WeeklyPercent: -1}
		l.NoWindow = !l.Own // seen are only weeks
	} else {
		// A quota apart is used up without the CLI saying which one it is.
		own := a.Usage.Models
		if a.Provider == AgentAntigravity {
			own = append(slices.Clone(own), ThirdPartyModels())
		}
		if i := slices.IndexFunc(own, func(o ModelLimit) bool { return o.Own && o.covers(names) }); i >= 0 {
			l = ModelLimit{Name: own[i].Name, Models: own[i].Models, Own: true, WindowPercent: -1, WeeklyPercent: -1}
		}
	}
	if len(l.Models) == 0 || !l.covers(names) {
		u.LimitedUntil = until
		return u
	}
	l.LimitedUntil = until
	u.Models = []ModelLimit{l}
	return u
}

// LimitGroup names the limits a session on model shares with others on the
// account: those with the same group are stopped, and freed, together.
func (a Account) LimitGroup(model string) string {
	group := a.ID
	names := a.modelNames(model)
	for _, l := range a.Usage.Models {
		if l.covers(names) {
			group += "/" + l.Models[0]
		}
	}
	return group
}

// UsedUpModels returns the limits of single models of which nothing is left
// for Galactus at now, and until when, for people to read. Those that the
// account's own limits block anyway are left out.
func (a Account) UsedUpModels(now time.Time) []ModelLimit {
	blocked, whole := a.Spendable(now).Blocked(now)
	var out []ModelLimit
	for _, l := range a.Usage.Models {
		one := Account{Headroom: a.Headroom, Usage: l.Usage()}
		if used, until := one.Spendable(now).Blocked(now); used && (l.Own || !blocked || until.After(whole)) {
			l.LimitedUntil = until
			out = append(out, l)
		}
	}
	return out
}

// MainQuota says whose limits the account's own numbers are, if not those of
// all its models: "Gemini" where others have a quota of their own, else "".
func (a Account) MainQuota() string {
	if a.Provider == AgentAntigravity && slices.ContainsFunc(a.Usage.Models, func(l ModelLimit) bool { return l.Own }) {
		return "Gemini"
	}
	return ""
}

// ModelWithRoom returns the first of the models that Galactus may use on the
// account at now, else the first that has anything left, which its owner
// keeps. ok is false, and the model the first one, if all are used up.
func (a Account) ModelWithRoom(models []string, now time.Time) (model string, ok bool) {
	for _, usage := range []func(Account) Usage{
		func(a Account) Usage { return a.Spendable(now) },
		func(a Account) Usage { return a.Usage },
	} {
		for _, x := range models {
			if blocked, _ := usage(a.For(x)).Blocked(now); !blocked {
				return x, true
			}
		}
	}
	if len(models) > 0 {
		model = models[0]
	}
	return model, false
}

type modelKey struct{}

// WithModel says which model the account that Accounts.Pick chooses under ctx
// is to work with, "" for the CLI's own choice.
func WithModel(ctx context.Context, model string) context.Context {
	return WithAnyModel(ctx, func(Account) []string { return []string{model} })
}

// WithAnyModel is WithModel for work that any of several models can do, the
// first that has room: an account counts if one of them has.
func WithAnyModel(ctx context.Context, models func(Account) []string) context.Context {
	return context.WithValue(ctx, modelKey{}, models)
}

// ForWork is For with the model that ctx names (WithModel, WithAnyModel).
// Without one only what counts for the whole account matters.
func (a Account) ForWork(ctx context.Context, now time.Time) Account {
	models, ok := ctx.Value(modelKey{}).(func(Account) []string)
	if !ok {
		return a
	}
	model, _ := a.ModelWithRoom(models(a), now)
	return a.For(model)
}
