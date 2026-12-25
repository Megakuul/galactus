package accounts

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// The owner's accounts: one Pro and two Ultras. Ultra has no 5-hour window, and
// the CLI calls it "Claude Max".
func planned(id, plan string, u core.Usage) core.Account {
	a := acct(id, core.AgentClaude, u)
	a.Info.Plan = plan
	return a
}

func ultra(id string, week float64) core.Account {
	return planned(id, "Claude Max", core.Usage{WindowPercent: -1, NoWindow: true, WeeklyPercent: week, WeeklyResets: t0.Add(72 * time.Hour)})
}

func TestPickOneProTwoUltras(t *testing.T) {
	with := func(a core.Account, edit func(*core.Account)) core.Account { edit(&a); return a }
	pro := func(window, week float64) core.Account {
		u := usage(window, week)
		u.WindowResets, u.WeeklyResets = t0.Add(2*time.Hour), t0.Add(72*time.Hour)
		return planned("pro", "pro", u)
	}
	for _, c := range []struct {
		name string
		as   []core.Account
		want string
		why  string
	}{
		// By percentage alone the Pro won here: 90 % free against 80 %.
		{"the owner's case", []core.Account{pro(10, 10), ultra("u1", 20), ultra("u2", 25)}, "u1", "most left"},
		{"an unused Pro", []core.Account{pro(0, 0), ultra("u1", 85), ultra("u2", 88)}, "u1", "most left"},
		{"the Pro really has more left", []core.Account{pro(10, 10), ultra("u1", 95), ultra("u2", 97)}, "pro", "most left"},
		{"the Pro's window is nearly used", []core.Account{pro(80, 10), ultra("u1", 95), ultra("u2", 97)}, "u1", "most left"},
		{"the Ultras are busy", []core.Account{pro(0, 0),
			with(ultra("u1", 20), func(a *core.Account) { a.Usage.WorkingSessions = 12 }),
			with(ultra("u2", 25), func(a *core.Account) { a.Usage.WorkingSessions = 10 })}, "u2", "most left for one more session"},
		{"a small plan does not pass a busy larger one because a third has the most", []core.Account{pro(0, 0),
			with(planned("m1", "max", usage(0, 0)), func(a *core.Account) { a.Usage.WorkingSessions = 9 }),
			planned("m2", "max", usage(70, 70)), with(ultra("u1", 80), func(a *core.Account) { a.Usage.WorkingSessions = 3 })}, "u1", "most left for one more session"},
		{"the Ultras cannot be used", []core.Account{pro(60, 60), ultra("u1", 100), with(ultra("u2", 0), func(a *core.Account) { a.NeedsLogin = true })}, "pro", "the only one that can work now"},
		{"the Ultras are kept free", []core.Account{pro(60, 60),
			with(ultra("u1", 20), func(a *core.Account) { a.Headroom = 80 }), with(ultra("u2", 30), func(a *core.Account) { a.Headroom = 75 })}, "pro", "the only one that can work now"},
		{"an Ultra of unknown usage", []core.Account{pro(0, 0), planned("u1", "Claude Ultra", usage(-1, -1))}, "u1", "most left"},
		{"a size the user set", []core.Account{pro(10, 10), with(planned("u1", "", usage(20, 20)), func(a *core.Account) { a.SizeSet = 10 })}, "u1", "most left"},
		{"an unknown plan counts as the smallest", []core.Account{ultra("u1", 80), planned("x", "team", usage(0, 0))}, "u1", "most left"},
	} {
		got, err := pick(c.as, core.AgentClaude, "", t0)
		if err != nil || got.ID != c.want || got.Why != c.why {
			t.Errorf("%s: %q %q, %v; want %q %q", c.name, got.ID, got.Why, err, c.want, c.why)
		}
	}
	// What the user or the project chose wins, with no reason of the pool's.
	if got, err := pick([]core.Account{pro(50, 50), ultra("u1", 0)}, core.AgentClaude, "pro", t0); err != nil || got.ID != "pro" || got.Why != "" {
		t.Errorf("%+v, %v", got, err)
	}
}

// Sessions that start at once spread over the Ultras and leave the Pro alone.
func TestParallelStartsSpreadOverTheLargePlans(t *testing.T) {
	h := newHarness(t)
	ids := map[string]string{}
	for label, plan := range map[string]string{"pro": "pro", "u1": "ultra", "u2": "ultra"} {
		a, err := h.p.Add(t.Context(), core.AgentClaude, label)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.p.ReportInfo(t.Context(), a.ID, core.AgentInfo{Plan: plan, LoggedIn: true}); err != nil {
			t.Fatal(err)
		}
		used := map[string]float64{"pro": 5, "u1": 20, "u2": 40}[label]
		if err := h.p.ReportUsage(t.Context(), a.ID, usage(used, used)); err != nil {
			t.Fatal(err)
		}
		ids[a.ID] = label
	}
	n := map[string]int{}
	for range 7 {
		got, err := h.p.Pick(t.Context(), core.AgentClaude, "")
		if err != nil {
			t.Fatal(err)
		}
		n[ids[got.ID]]++
	}
	if n["u1"] != 4 || n["u2"] != 3 {
		t.Errorf("%v, want 4 on u1 and 3 on u2", n)
	}
}

func TestSetSize(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	a, err := h.p.Add(ctx, core.AgentClaude, "x")
	if err != nil {
		t.Fatal(err)
	}
	size := func(what string, want float64) {
		t.Helper()
		if got, err := h.p.Get(ctx, a.ID); err != nil || got.Size != want {
			t.Errorf("%s: size %v, %v, want %v", what, got.Size, err, want)
		}
	}
	report := func(plan string) {
		t.Helper()
		if err := h.p.ReportInfo(ctx, a.ID, core.AgentInfo{Plan: plan, LoggedIn: true}); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []float64{-1, 0.01, 1001, math.NaN(), math.Inf(1)} {
		if err := h.p.SetSize(ctx, a.ID, bad); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	size("no plan known", 0)
	report("max")
	size("from the plan", 5)
	if err := h.p.ReportUsage(ctx, a.ID, core.Usage{WindowPercent: -1, NoWindow: true, WeeklyPercent: 20}); err != nil {
		t.Fatal(err)
	}
	size("a Max without a 5-hour limit is an Ultra", 10)
	if err := h.p.ReportUsage(ctx, a.ID, usage(20, 20)); err != nil {
		t.Fatal(err)
	}
	size("with one it is not", 5)
	if err := h.p.SetSize(ctx, a.ID, 7); err != nil {
		t.Fatal(err)
	}
	report("Claude Max")
	size("set by the user", 7)
	report("ultra")
	size("another plan now", 10)
}

// Seen on 2026-12-25 with the owner's two Google accounts: both counted the
// same, so the free one got sessions and pictures as well.
func TestPickGooglePlans(t *testing.T) {
	google := func(id, plan string, u core.Usage) core.Account {
		a := acct(id, core.AgentAntigravity, u)
		a.Info.Plan = plan
		return a
	}
	pro := google("pro", "Google AI Pro", usage(70, 60))
	for _, c := range []struct {
		name string
		as   []core.Account
		want string
	}{
		{"free against Pro", []core.Account{google("free", "Antigravity Starter Quota", core.Usage{WindowPercent: -1, NoWindow: true}), pro}, "pro"},
		{"a free plan nobody named", []core.Account{google("free", "", core.Usage{WindowPercent: -1, NoWindow: true}), pro}, "pro"},
		{"Pro against Ultra", []core.Account{google("fresh", "Google AI Pro", usage(0, 0)), google("ultra", "Google AI Ultra", usage(50, 50))}, "ultra"},
	} {
		if got, err := pick(c.as, core.AgentAntigravity, "", t0); err != nil || got.ID != c.want {
			t.Errorf("%s: %q, %v", c.name, got.ID, err)
		}
	}
}

// A refused quota for pictures is kept over other reports, keeps the account
// from no other work and goes at its time.
func TestPicturesRefused(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	a, _ := h.p.Add(ctx, core.AgentAntigravity, "g")
	until := t0.Add(6 * 24 * time.Hour)
	for _, u := range []core.Usage{{WindowPercent: -1, WeeklyPercent: -1, PicturesUntil: until}, {WindowPercent: 10, WeeklyPercent: 10}} {
		if err := h.p.ReportUsage(ctx, a.ID, u); err != nil {
			t.Fatal(err)
		}
	}
	got, err := h.p.Pick(ctx, core.AgentAntigravity, "")
	if err != nil || !got.Usage.PicturesUntil.Equal(until) {
		t.Fatalf("%+v, %v", got.Usage, err)
	}
	h.clk.set(until)
	if got, _ := h.p.Get(ctx, a.ID); !got.Usage.PicturesUntil.IsZero() {
		t.Fatalf("still refused after the reset: %+v", got.Usage)
	}
}
