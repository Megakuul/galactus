package usageprobe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Antigravity reads plan quota with `agy usage --json` (CLI 1.5.22 and
// later), which the documentation describes as the way to "check your quota
// without starting an interactive session"; the same report as
// `agy -p "/usage"`, which runs "without starting an agent turn, spending
// quota, or leaving a conversation behind" (changelog 1.1.11).
//
// Seen with 1.6.2 on a Google AI Pro and on a free account (testdata): groups
// of models with a weekly and, on the paid plan, a five-hour bucket each. The
// quota for pictures is not in it. Google does not document the layout, so
// the parser looks for objects with the bucket fields anywhere in the output
// and takes a bucket's name from the object or the key it is under. If it
// recognises nothing it says so; it never guesses a number.
//
// The CLI finds its login only under $HOME/.gemini; the Runner has to run
// the command with the home directory the account's sessions use (the
// session manager links $HOME/.gemini into the account's directory).
type Antigravity struct {
	// Bin is the CLI's path; empty means "agy".
	Bin string
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

func (a Antigravity) Probe(ctx context.Context, acct core.Account, run Runner) (core.Usage, error) {
	if err := needRunner(run); err != nil {
		return core.Usage{}, err
	}
	argv := []string{binOr(a.Bin, "agy"), "usage", "--json"}
	stdout, stderr, code, err := run.Run(ctx, argv, map[string]string{"AGY_CLI_DISABLE_AUTO_UPDATE": "true"}, nil)
	if err != nil {
		return core.Usage{}, fmt.Errorf("usageprobe: running agy: %w", err)
	}
	if code != 0 {
		out := excerpt(append(stderr, stdout...))
		switch {
		// Seen with 1.5.29 signed out: exit 1, "Error: Please sign in to
		// view account usage. Launch the CLI without arguments to sign in."
		case strings.Contains(out, "sign in"), notLoggedIn.MatchString(out):
			return core.Usage{}, fmt.Errorf("usageprobe: agy: %s: %w", out, ErrNotLoggedIn)
		// Documented: with a Gemini API key the command explains that a key
		// has no account quota and exits 2.
		case code == 2:
			return core.Usage{}, fmt.Errorf("%w: agy usage exited 2 (%s); it has no account quota to show for an API key", ErrNotAvailable, out)
		}
		return core.Usage{}, fmt.Errorf("usageprobe: agy usage exited %d: %s: %w", code, out, ErrNoData)
	}
	return ParseAntigravityUsage(stdout, nowOr(a.Now))
}

// agyBucket is one quota limit with the documented fields: how much is left
// as a fraction (0-1) or as a count, and when it resets.
type agyBucket struct {
	name     string
	fraction *float64
	resets   time.Time
	disabled bool
}

// ParseAntigravityUsage reads the JSON of `agy usage --json`.
//
// A bucket's used share is 1 - remaining_fraction. A bucket that only has a
// count (remaining_amount) has no known total, so no percentage can be
// derived, except that a count of 0 is 100% used. Buckets are sorted into
// the five-hour and the weekly limit by their name. The Gemini models have a
// quota apart from the Claude and GPT models; theirs is the account's, because
// sessions use them unless told otherwise, and the other one stands beside it
// as a limit of those models. Several buckets of one kind collapse to the
// fullest.
func ParseAntigravityUsage(stdout []byte, now time.Time) (core.Usage, error) {
	var buckets []agyBucket
	dec := json.NewDecoder(bytes.NewReader(stdout))
	docs := 0
	for {
		var v any
		if err := dec.Decode(&v); err != nil {
			break
		}
		docs++
		agyWalk(v, "", &buckets)
	}
	if docs == 0 {
		return core.Usage{}, fmt.Errorf("usageprobe: agy usage --json printed no JSON: %s: %w", excerpt(stdout), ErrNoData)
	}
	// of returns the buckets for models with one of the words in their name.
	of := func(words ...string) []agyBucket {
		out := slices.DeleteFunc(slices.Clone(buckets), func(b agyBucket) bool {
			return b.disabled || !slices.ContainsFunc(words, func(w string) bool { return strings.Contains(strings.ToLower(b.name), w) })
		})
		if !slices.ContainsFunc(out, func(b agyBucket) bool { return b.fraction != nil && agyPeriod(b.name) != "" }) {
			return nil
		}
		return out
	}
	third := core.ThirdPartyModels()
	gemini, others := of("gemini"), of(third.Models...)
	if gemini == nil {
		return agyUsage(buckets, now)
	}
	u, err := agyUsage(gemini, now)
	if err != nil {
		return u, err
	}
	u.ModelsKnown = true
	if others != nil {
		o, err := agyUsage(others, now)
		if err != nil {
			return core.Usage{}, err
		}
		third.WindowPercent, third.WindowResets, third.NoWindow = o.WindowPercent, o.WindowResets, o.NoWindow
		third.WeeklyPercent, third.WeeklyResets, third.NoWeekly = o.WeeklyPercent, o.WeeklyResets, o.NoWeekly
		u.Models = []core.ModelLimit{third}
	}
	return u, nil
}

// agyUsage collapses the buckets of one quota.
func agyUsage(buckets []agyBucket, now time.Time) (core.Usage, error) {
	u := core.Usage{WindowPercent: -1, WeeklyPercent: -1, UpdatedAt: now}
	found := false
	var unplaced []string
	countOnly := false
	for _, b := range buckets {
		if b.disabled {
			continue
		}
		if b.fraction == nil {
			countOnly = true
			continue
		}
		pct := (1 - min(max(*b.fraction, 0), 1)) * 100
		switch agyPeriod(b.name) {
		case "weekly":
			if worse(u.WeeklyPercent, pct) {
				u.WeeklyPercent, u.WeeklyResets = pct, b.resets
			}
			found = true
		case "window":
			if worse(u.WindowPercent, pct) {
				u.WindowPercent, u.WindowResets = pct, b.resets
			}
			found = true
		default:
			unplaced = append(unplaced, b.name)
		}
	}
	if !found {
		if len(unplaced) > 0 {
			sort.Strings(unplaced)
			return core.Usage{}, fmt.Errorf("usageprobe: agy reported quota buckets whose names say neither weekly nor five-hour (%s): %w", strings.Join(unplaced, ", "), ErrNoData)
		}
		return core.Usage{}, fmt.Errorf("usageprobe: no quota bucket with a remaining share in the output of agy usage --json: %w", ErrNoData)
	}
	// With every bucket placed, a kind without one is a limit the plan does
	// not have.
	if len(unplaced) == 0 && !countOnly {
		u.NoWindow, u.NoWeekly = u.WindowPercent < 0, u.WeeklyPercent < 0
	}
	return u, nil
}

// agyWalk collects every object that has remaining_fraction or
// remaining_amount, wherever it sits.
func agyWalk(v any, key string, out *[]agyBucket) {
	switch t := v.(type) {
	case []any:
		for _, e := range t {
			agyWalk(e, key, out)
		}
	case map[string]any:
		frac, hasFrac := t["remaining_fraction"].(float64)
		amount, hasAmount := t["remaining_amount"].(float64)
		if hasFrac || hasAmount {
			b := agyBucket{name: key}
			// Names found in the object say more than the key it is under,
			// and the surrounding group's name may be needed too.
			var names []string
			for _, k := range []string{"id", "bucket", "bucket_id", "name", "limit", "window", "period", "type", "display_name", "label"} {
				if s, ok := t[k].(string); ok && s != "" {
					names = append(names, s)
				}
			}
			if len(names) > 0 {
				b.name = strings.TrimSpace(key + " " + strings.Join(names, " "))
			}
			switch {
			case hasFrac:
				b.fraction = &frac
			case amount == 0:
				zero := 0.0
				b.fraction = &zero
			}
			if s, ok := t["reset_time"].(string); ok {
				b.resets, _ = time.Parse(time.RFC3339, s)
			}
			b.disabled, _ = t["disabled"].(bool)
			*out = append(*out, b)
			return
		}
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			// A generic container key adds nothing to a bucket's name.
			sub := strings.TrimSpace(key + " " + k)
			switch k {
			case "quota", "buckets", "limits", "groups", "data", "result", "usage", "command", "items":
				sub = key
				if name, ok := t["name"].(string); ok && k == "buckets" {
					sub = strings.TrimSpace(key + " " + name)
				}
			}
			agyWalk(t[k], sub, out)
		}
	}
}

// agyPeriod sorts a bucket by its name. The one bucket ID Google documents
// is "gemini-weekly"; the five-hour spellings are what the documentation's
// prose suggests and are not confirmed.
func agyPeriod(name string) string {
	n := strings.ToLower(name)
	switch {
	case strings.Contains(n, "week"), strings.Contains(n, "7d"), strings.Contains(n, "7-day"), strings.Contains(n, "7 day"):
		return "weekly"
	case strings.Contains(n, "5h"), strings.Contains(n, "5-h"), strings.Contains(n, "5 h"), strings.Contains(n, "five"), strings.Contains(n, "hour"), strings.Contains(n, "session"):
		return "window"
	}
	return ""
}
