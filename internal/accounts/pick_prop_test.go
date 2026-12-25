package accounts

import (
	"errors"
	"math"
	"math/rand"
	"reflect"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

var propNow = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

func randPct(r *rand.Rand, valid bool) float64 {
	choices := []float64{-1, 0, 0.4, 0.5, 49.5, 50, 99.4, 99.5, 100, 100.0001, 150, 1e300}
	if !valid {
		choices = append(choices, math.NaN(), math.Inf(1), math.Inf(-1), -0.5, -2, math.Copysign(0, -1))
	}
	return choices[r.Intn(len(choices))]
}

func randWhen(r *rand.Rand) time.Time {
	switch r.Intn(6) {
	case 0:
		return time.Time{}
	case 1:
		return propNow
	case 2:
		return propNow.Add(time.Nanosecond)
	case 3:
		return propNow.Add(-time.Nanosecond)
	}
	return propNow.Add(time.Duration(r.Int63n(int64(14*24*time.Hour))) - 7*24*time.Hour)
}

func randUsage(r *rand.Rand, valid bool) core.Usage {
	return core.Usage{
		WindowPercent: randPct(r, valid), WeeklyPercent: randPct(r, valid),
		WindowResets: randWhen(r), WeeklyResets: randWhen(r), LimitedUntil: randWhen(r), UpdatedAt: randWhen(r),
		WorkingSessions: r.Intn(4),
	}
}

// Headroom is a number in [0, 100] for every usage a report can produce,
// and 0 exactly when the account is limited.
func TestHeadroomBoundsProp(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 200000; i++ {
		u := randUsage(r, true)
		h := u.Free(propNow)
		if math.IsNaN(h) || h < 0 || h > 100 {
			t.Fatalf("Headroom(%+v) = %v", u, h)
		}
		if limited, until := limitedUntil(u, propNow); limited {
			if h != 0 {
				t.Fatalf("limited account has headroom %v: %+v", h, u)
			}
			// Limits always clear once their time passes, with the same
			// usage and no new report.
			if !until.After(propNow) {
				t.Fatalf("limited until %v, which is not after now", until)
			}
			if l, _ := limitedUntil(u, until.Add(time.Nanosecond)); l {
				t.Fatalf("still limited after %v: %+v", until, u)
			}
			if l, _ := limitedUntil(u, until.Add(-time.Nanosecond)); !l {
				t.Fatalf("not limited just before %v: %+v", until, u)
			}
		}
	}
}

// Values ReportUsage refuses never reach Headroom through the pool; this
// documents what Headroom does with them should a store hand them over.
func TestHeadroomOnInvalidInputs(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	nan := 0
	for i := 0; i < 20000; i++ {
		u := randUsage(r, false)
		accepted := validPercent(u.WindowPercent) && validPercent(u.WeeklyPercent)
		h := u.Free(propNow)
		if accepted && (math.IsNaN(h) || h < 0 || h > 100) {
			t.Fatalf("accepted usage %+v gives headroom %v", u, h)
		}
		if math.IsNaN(h) {
			nan++
		}
	}
	t.Logf("%d of 20000 refused usages give NaN headroom (unreachable: ReportUsage refuses NaN)", nan)
}

// pick never returns a disabled, foreign or limited account; no account of a
// larger plan has more left than a smaller one it picks; and when it fails, it
// says when the first account frees up.
func TestPickProp(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	providers := []core.AgentKind{core.AgentClaude, core.AgentCodex}
	for i := 0; i < 50000; i++ {
		var as []core.Account
		for j := range r.Intn(6) {
			as = append(as, core.Account{
				ID: string(rune('a' + j)), Provider: providers[r.Intn(2)], Disabled: r.Intn(4) == 0, Headroom: r.Intn(3) * 30, Usage: randUsage(r, true),
				Info: core.AgentInfo{Plan: []string{"pro", "max", "ultra"}[r.Intn(3)]},
			})
		}
		prefer := ""
		if len(as) > 0 && r.Intn(3) == 0 {
			prefer = as[r.Intn(len(as))].ID
		}
		got, err := pick(as, core.AgentClaude, prefer, propNow)
		var best *core.Account
		for k := range as {
			a := &as[k]
			if !usable(*a, core.AgentClaude, propNow) {
				continue
			}
			if best == nil {
				best = a
				continue
			}
			if a.Left(propNow) > best.Left(propNow) {
				best = a
			}
		}
		if best == nil {
			var na *core.NoAccountError
			if !errors.As(err, &na) {
				t.Fatalf("no usable account, got %+v %v", got, err)
			}
			var first time.Time
			for _, a := range as {
				if a.Disabled || a.Provider != core.AgentClaude {
					continue
				}
				if _, until := limitedUntil(a.Spendable(propNow), propNow); first.IsZero() || until.Before(first) {
					first = until
				}
			}
			if !na.Until.Equal(first) || (!na.Until.IsZero() && !na.Until.After(propNow)) {
				t.Fatalf("NoAccountError.Until = %v, want %v", na.Until, first)
			}
			continue
		}
		if err != nil {
			t.Fatalf("usable account %s but error %v", best.ID, err)
		}
		if got.Disabled || got.Provider != core.AgentClaude {
			t.Fatalf("picked %+v", got)
		}
		if l, _ := limitedUntil(got.Usage, propNow); l {
			t.Fatalf("picked a limited account %+v", got)
		}
		if prefer != "" && got.ID != prefer {
			for _, a := range as {
				if a.ID == prefer && usable(a, core.AgentClaude, propNow) {
					t.Fatalf("usable preferred %s not picked", prefer)
				}
			}
		}
		if prefer == "" {
			for _, a := range as {
				if usable(a, core.AgentClaude, propNow) && core.PlanSize(a.Provider, a.Info.Plan) > core.PlanSize(got.Provider, got.Info.Plan) && a.Left(propNow) > got.Left(propNow) {
					t.Fatalf("picked %+v although the larger %+v has more left", got, a)
				}
			}
			if got.Usage.WorkingSessions == 0 && got.Why == "most left" && got.Left(propNow) != best.Left(propNow) {
				t.Fatalf("picked %s as the one with the most left, which is %s", got.ID, best.ID)
			}
		}
	}
}

// Applying the same report twice is the same as once; reports that touch
// different fields commute (apart from UpdatedAt, which is the last
// report's); -1 and zero times never overwrite.
func TestMergeUsageProp(t *testing.T) {
	r := rand.New(rand.NewSource(4))
	for i := 0; i < 100000; i++ {
		old := randUsage(r, true)
		u := randUsage(r, true)
		once := mergeUsage(old, u, propNow)
		twice := mergeUsage(once, u, propNow)
		if !reflect.DeepEqual(once, twice) {
			t.Fatalf("not idempotent:\n old %+v\n rep %+v\nonce %+v\ntwice %+v", old, u, once, twice)
		}
		if u.WindowPercent == -1 && once.WindowPercent != old.WindowPercent {
			t.Fatalf("-1 overwrote the window percentage")
		}
		room := hasRoom(u.WindowPercent, u.NoWindow) && hasRoom(u.WeeklyPercent, u.NoWeekly)
		if u.LimitedUntil.IsZero() && !room && !once.LimitedUntil.Equal(old.LimitedUntil) {
			t.Fatalf("zero LimitedUntil overwrote")
		}
		if once.WorkingSessions != 0 {
			t.Fatal("ActiveSessions stored")
		}

		// A window-only and a weekly-only report, in either order.
		w := core.Usage{WindowPercent: randPct(r, true), WeeklyPercent: -1, WindowResets: randWhen(r), UpdatedAt: propNow}
		k := core.Usage{WindowPercent: -1, WeeklyPercent: randPct(r, true), WeeklyResets: randWhen(r), UpdatedAt: propNow}
		ab := mergeUsage(mergeUsage(old, w, propNow), k, propNow)
		ba := mergeUsage(mergeUsage(old, k, propNow), w, propNow)
		if !reflect.DeepEqual(ab, ba) {
			t.Fatalf("disjoint reports do not commute:\n old %+v\n w %+v\n k %+v\n ab %+v\n ba %+v", old, w, k, ab, ba)
		}
	}
}
