package accounts

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

var t0 = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

func usage(win, week float64) core.Usage {
	return core.Usage{WindowPercent: win, WeeklyPercent: week}
}

func acct(id string, p core.AgentKind, u core.Usage) core.Account {
	return core.Account{ID: id, Provider: p, Usage: u}
}

func TestPick(t *testing.T) {
	future := t0.Add(time.Hour)
	later := t0.Add(3 * time.Hour)
	past := t0.Add(-time.Minute)
	withActive := func(a core.Account, n int) core.Account { a.Usage.WorkingSessions = n; return a }
	disabled := func(a core.Account) core.Account { a.Disabled = true; return a }
	u := func(f func(*core.Usage)) core.Usage {
		x := usage(10, 10)
		f(&x)
		return x
	}

	tests := []struct {
		name     string
		accounts []core.Account
		provider core.AgentKind
		prefer   string
		want     string
		// wantUntil is checked when want is empty (ErrNoAccount expected).
		wantUntil time.Time
	}{
		{name: "most headroom wins",
			accounts: []core.Account{acct("a", "claude", usage(70, 10)), acct("b", "claude", usage(20, 30))},
			provider: "claude", want: "b"},
		{name: "weekly percent counts as much as window",
			accounts: []core.Account{acct("a", "claude", usage(10, 90)), acct("b", "claude", usage(40, 40))},
			provider: "claude", want: "b"},
		{name: "other provider ignored",
			accounts: []core.Account{acct("a", "codex", usage(0, 0)), acct("b", "claude", usage(80, 80))},
			provider: "claude", want: "b"},
		{name: "disabled ignored",
			accounts: []core.Account{disabled(acct("a", "claude", usage(0, 0))), acct("b", "claude", usage(80, 80))},
			provider: "claude", want: "b"},
		{name: "tie broken by fewest active sessions",
			accounts: []core.Account{withActive(acct("a", "claude", usage(30, 30)), 2), withActive(acct("b", "claude", usage(30, 30)), 1)},
			provider: "claude", want: "b"},
		{name: "sub-percent difference is a tie",
			accounts: []core.Account{withActive(acct("a", "claude", usage(30.1, 0)), 3), withActive(acct("b", "claude", usage(30.3, 0)), 0)},
			provider: "claude", want: "b"},
		{name: "sessions at work share what is left",
			accounts: []core.Account{withActive(acct("a", "claude", usage(30, 30)), 5), acct("b", "claude", usage(60, 0))},
			provider: "claude", want: "b"},
		{name: "a busy account with enough left still wins",
			accounts: []core.Account{withActive(acct("a", "claude", usage(30, 30)), 1), acct("b", "claude", usage(70, 0))},
			provider: "claude", want: "a"},
		{name: "full tie broken by id",
			accounts: []core.Account{acct("b", "claude", usage(30, 30)), acct("a", "claude", usage(30, 30))},
			provider: "claude", want: "a"},
		{name: "limited until future is unusable",
			accounts: []core.Account{acct("a", "claude", u(func(x *core.Usage) { x.LimitedUntil = future })), acct("b", "claude", usage(95, 95))},
			provider: "claude", want: "b"},
		{name: "limited until past is usable",
			accounts: []core.Account{acct("a", "claude", u(func(x *core.Usage) { x.LimitedUntil = past })), acct("b", "claude", usage(95, 95))},
			provider: "claude", want: "a"},
		{name: "stale window percent after reset counts as zero",
			accounts: []core.Account{acct("a", "claude", core.Usage{WindowPercent: 99, WindowResets: past, WeeklyPercent: 5}), acct("b", "claude", usage(20, 20))},
			provider: "claude", want: "a"},
		{name: "stale weekly percent after reset counts as zero",
			accounts: []core.Account{acct("a", "claude", core.Usage{WindowPercent: 5, WeeklyPercent: 99, WeeklyResets: past}), acct("b", "claude", usage(20, 20))},
			provider: "claude", want: "a"},
		{name: "window percent before reset still counts",
			accounts: []core.Account{acct("a", "claude", core.Usage{WindowPercent: 99, WindowResets: future, WeeklyPercent: 5}), acct("b", "claude", usage(20, 20))},
			provider: "claude", want: "b"},
		{name: "exhausted window with future reset is unusable",
			accounts: []core.Account{acct("a", "claude", core.Usage{WindowPercent: 100, WindowResets: future, WeeklyPercent: 0})},
			provider: "claude", wantUntil: future},
		{name: "exhausted window with past reset is usable",
			accounts: []core.Account{acct("a", "claude", core.Usage{WindowPercent: 100, WindowResets: past, WeeklyPercent: 0})},
			provider: "claude", want: "a"},
		{name: "unknown loses to known light usage",
			accounts: []core.Account{acct("a", "claude", usage(-1, -1)), acct("b", "claude", usage(20, 20))},
			provider: "claude", want: "b"},
		{name: "unknown beats known heavy usage",
			accounts: []core.Account{acct("a", "claude", usage(-1, -1)), acct("b", "claude", usage(80, 20))},
			provider: "claude", want: "a"},
		{name: "unknown window, known heavy weekly",
			accounts: []core.Account{acct("a", "claude", usage(-1, 90)), acct("b", "claude", usage(60, 60))},
			provider: "claude", want: "b"},
		{name: "prefer wins over more headroom",
			accounts: []core.Account{acct("a", "claude", usage(0, 0)), acct("b", "claude", usage(90, 90))},
			provider: "claude", prefer: "b", want: "b"},
		{name: "prefer ignored when limited",
			accounts: []core.Account{acct("a", "claude", usage(50, 50)), acct("b", "claude", u(func(x *core.Usage) { x.LimitedUntil = future }))},
			provider: "claude", prefer: "b", want: "a"},
		{name: "prefer ignored when disabled",
			accounts: []core.Account{acct("a", "claude", usage(50, 50)), disabled(acct("b", "claude", usage(0, 0)))},
			provider: "claude", prefer: "b", want: "a"},
		{name: "prefer ignored when wrong provider",
			accounts: []core.Account{acct("a", "claude", usage(50, 50)), acct("b", "codex", usage(0, 0))},
			provider: "claude", prefer: "b", want: "a"},
		{name: "prefer unknown id falls back",
			accounts: []core.Account{acct("a", "claude", usage(50, 50))},
			provider: "claude", prefer: "zzz", want: "a"},
		{name: "none at all",
			accounts: nil, provider: "claude"},
		{name: "only disabled", accounts: []core.Account{disabled(acct("a", "claude", usage(0, 0)))}, provider: "claude"},
		{name: "earliest lift reported",
			accounts: []core.Account{
				acct("a", "claude", u(func(x *core.Usage) { x.LimitedUntil = later })),
				acct("b", "claude", u(func(x *core.Usage) { x.LimitedUntil = future })),
				disabled(acct("c", "claude", u(func(x *core.Usage) { x.LimitedUntil = t0.Add(time.Minute) }))),
			},
			provider: "claude", wantUntil: future},
		{name: "account blocked twice lifts at the later time",
			accounts: []core.Account{acct("a", "claude", core.Usage{LimitedUntil: future, WeeklyPercent: 100, WeeklyResets: later})},
			provider: "claude", wantUntil: later},
		{name: "exhausted without reset time is a last resort",
			accounts: []core.Account{acct("a", "claude", usage(100, 10))},
			provider: "claude", want: "a"},
		{name: "exhausted without reset time loses to anything else",
			accounts: []core.Account{acct("a", "claude", usage(100, 10)), withActive(acct("b", "claude", usage(99, 99)), 9)},
			provider: "claude", want: "b"},
		{name: "exhausted weekly with future reset",
			accounts: []core.Account{acct("a", "claude", core.Usage{WeeklyPercent: 100, WeeklyResets: future})},
			provider: "claude", wantUntil: future},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pick(tc.accounts, tc.provider, tc.prefer, t0)
			if tc.want != "" {
				if err != nil {
					t.Fatalf("pick: %v", err)
				}
				if got.ID != tc.want {
					t.Fatalf("picked %q, want %q", got.ID, tc.want)
				}
				return
			}
			if !errors.Is(err, core.ErrNoAccount) {
				t.Fatalf("err = %v (picked %q), want ErrNoAccount", err, got.ID)
			}
			var ne *core.NoAccountError
			if !errors.As(err, &ne) {
				t.Fatalf("err %T is not *core.NoAccountError", err)
			}
			if !ne.Until.Equal(tc.wantUntil) {
				t.Fatalf("until = %v, want %v", ne.Until, tc.wantUntil)
			}
		})
	}
}

func TestHeadroom(t *testing.T) {
	past, future := t0.Add(-time.Second), t0.Add(time.Second)
	tests := []struct {
		name string
		u    core.Usage
		want float64
	}{
		{"zero", usage(0, 0), 100},
		{"max of both", usage(20, 70), 30},
		{"unknown both", usage(-1, -1), 100 - core.UnknownPercent},
		{"unknown but reset passed", core.Usage{WindowPercent: -1, WindowResets: past, WeeklyPercent: 0}, 100},
		{"over 100 clamps", core.Usage{WindowPercent: 120, WindowResets: past, WeeklyPercent: 0}, 100},
		{"reset exactly now counts as passed", core.Usage{WindowPercent: 80, WindowResets: t0, WeeklyPercent: 0}, 100},
		{"limited", core.Usage{LimitedUntil: future}, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.u.Free(t0); got != tc.want {
				t.Fatalf("Headroom = %v, want %v", got, tc.want)
			}
		})
	}
}

// harness is a pool on a fake store, bus, clock and timer. The clock starts
// at t0 and only moves when the test sets it.
type harness struct {
	p   *Pool
	st  *fakeStore
	bus *fakeBus
	clk *fakeClock
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{st: newFakeStore(), bus: &fakeBus{}, clk: &fakeClock{t: t0}}
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	h.p = newPool(cfg, h.st, h.bus, h.clk.now, h.clk.afterFunc)
	return h
}

func newTestPool(t *testing.T) (*Pool, *fakeStore, *fakeBus) {
	h := newHarness(t)
	return h.p, h.st, h.bus
}

func TestAddCreatesPrivateDir(t *testing.T) {
	ctx := context.Background()
	p, st, b := newTestPool(t)
	a, err := p.Add(ctx, core.AgentClaude, "work")
	if err != nil {
		t.Fatal(err)
	}
	if a.ConfigDir != filepath.Join(p.cfg.AccountsDir(), a.ID) {
		t.Fatalf("ConfigDir = %q", a.ConfigDir)
	}
	fi, err := os.Stat(a.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("mode = %v", fi.Mode())
	}
	if a.Usage.WindowPercent != -1 || a.Usage.WeeklyPercent != -1 {
		t.Fatalf("fresh usage should be unknown: %+v", a.Usage)
	}
	if _, err := st.GetAccount(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if m, _ := b.last(); m.Topic != core.TopicAccount {
		t.Fatalf("published %q", m.Topic)
	}
	if _, err := p.Add(ctx, "copilot", "x"); err == nil {
		t.Fatal("unknown provider accepted")
	}
}

// The page did not hear the answer and asks the next galactusd, which may find
// the account, or only its empty directory.
func TestAddAskedAgain(t *testing.T) {
	h := newHarness(t)
	ctx := core.WithRequestKey(context.Background(), "k")
	first, err := h.p.Add(ctx, core.AgentClaude, "work")
	if err != nil {
		t.Fatal(err)
	}
	for _, halfway := range []bool{false, true} {
		if halfway {
			if err := h.st.DeleteAccount(ctx, first.ID); err != nil {
				t.Fatal(err)
			}
		}
		next := newPool(h.p.cfg, h.st, h.bus, h.clk.now, h.clk.afterFunc)
		a, err := next.Add(ctx, core.AgentClaude, "work")
		if err != nil || a.ID != first.ID || a.ConfigDir != first.ConfigDir {
			t.Errorf("halfway %t: %+v %v", halfway, a, err)
		}
	}
	if all, _ := h.st.ListAccounts(ctx); len(all) != 1 {
		t.Errorf("%d accounts", len(all))
	}
}

func TestActiveSessionsAndPick(t *testing.T) {
	ctx := context.Background()
	p, st, _ := newTestPool(t)
	a, _ := p.Add(ctx, core.AgentClaude, "a")
	c, _ := p.Add(ctx, core.AgentClaude, "c")
	for _, id := range []string{a.ID, c.ID} {
		if err := p.ReportUsage(ctx, id, usage(10, 10)); err != nil {
			t.Fatal(err)
		}
	}
	states := []core.SessionState{core.SessionRunning, core.SessionWaiting, core.SessionIdle, core.SessionClosed, core.SessionFailed, core.SessionLimited}
	for i, s := range states {
		_ = st.PutSession(ctx, core.Session{ID: string(rune('0' + i)), AccountID: a.ID, State: s, UpdatedAt: time.Now()})
	}
	_ = st.PutSession(ctx, core.Session{ID: "x", AccountID: c.ID, State: core.SessionRunning})

	got, err := p.Get(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Usage.ActiveSessions != 3 {
		t.Fatalf("ActiveSessions = %d, want 3 (running, waiting, idle)", got.Usage.ActiveSessions)
	}
	picked, err := p.Pick(ctx, core.AgentClaude, "")
	if err != nil {
		t.Fatal(err)
	}
	if picked.ID != c.ID {
		t.Fatalf("picked %s, want the less loaded %s", picked.ID, c.ID)
	}
}

func TestReportUsagePublishesAndLimits(t *testing.T) {
	ctx := context.Background()
	p, _, b := newTestPool(t)
	a, _ := p.Add(ctx, core.AgentCodex, "")
	until := t0.Add(2 * time.Hour)
	if err := p.ReportUsage(ctx, a.ID, core.Usage{WindowPercent: 100, WeeklyPercent: 40, LimitedUntil: until, ActiveSessions: 99}); err != nil {
		t.Fatal(err)
	}
	m, _ := b.last()
	pub, ok := m.Payload.(core.Account)
	if m.Topic != core.TopicAccount || !ok || pub.Usage.WindowPercent != 100 || !pub.Usage.UpdatedAt.Equal(t0) {
		t.Fatalf("published %+v", m)
	}
	if pub.Usage.ActiveSessions != 0 {
		t.Fatal("reported ActiveSessions must not be trusted")
	}
	_, err := p.Pick(ctx, core.AgentCodex, a.ID)
	var ne *core.NoAccountError
	if !errors.As(err, &ne) || !ne.Until.Equal(until) {
		t.Fatalf("err = %v", err)
	}
	p.now = func() time.Time { return until.Add(time.Second) }
	// The hard limit has passed; the 100% window without a reset time must
	// not strand the account.
	if got, err := p.Pick(ctx, core.AgentCodex, ""); err != nil || got.ID != a.ID {
		t.Fatalf("after lift: %v, %v", got.ID, err)
	}
	if err := p.ReportUsage(ctx, "nope", usage(0, 0)); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestSetDisabled(t *testing.T) {
	ctx := context.Background()
	p, _, _ := newTestPool(t)
	a, _ := p.Add(ctx, core.AgentGemini, "")
	if err := p.SetDisabled(ctx, a.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pick(ctx, core.AgentGemini, ""); !errors.Is(err, core.ErrNoAccount) {
		t.Fatalf("err = %v", err)
	}
	if err := p.SetDisabled(ctx, a.ID, false); err != nil {
		t.Fatal(err)
	}
	if got, err := p.Pick(ctx, core.AgentGemini, ""); err != nil || got.ID != a.ID {
		t.Fatalf("got %v, %v", got.ID, err)
	}
}

func TestRemove(t *testing.T) {
	ctx := context.Background()
	p, st, _ := newTestPool(t)
	a, _ := p.Add(ctx, core.AgentClaude, "")
	_ = st.PutSession(ctx, core.Session{ID: "s1", AccountID: a.ID, State: core.SessionLimited})
	if err := p.Remove(ctx, a.ID); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("remove with limited session: %v", err)
	}
	_ = st.PutSession(ctx, core.Session{ID: "s1", AccountID: a.ID, State: core.SessionClosed})
	if err := p.Remove(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.ConfigDir); !os.IsNotExist(err) {
		t.Fatalf("config dir left behind: %v", err)
	}
	if _, err := p.Get(ctx, a.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("get after remove: %v", err)
	}
	if err := p.Remove(ctx, a.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("second remove: %v", err)
	}
}

func TestRemoveDoesNotDeleteForeignDir(t *testing.T) {
	ctx := context.Background()
	p, st, _ := newTestPool(t)
	foreign := t.TempDir()
	_ = st.PutAccount(ctx, core.Account{ID: "x", Provider: core.AgentClaude, ConfigDir: foreign})
	if err := p.Remove(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatalf("foreign dir removed: %v", err)
	}
}

func TestValidation(t *testing.T) {
	ctx := context.Background()
	p, _, _ := newTestPool(t)
	if _, err := p.Add(ctx, "copilot", "x"); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("unknown provider: %v", err)
	}
	if _, err := p.Pick(ctx, "", ""); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("pick without provider: %v", err)
	}
	a, err := p.Add(ctx, core.AgentAntigravity, "")
	if err != nil {
		t.Fatalf("antigravity: %v", err)
	}
	if got, err := p.Pick(ctx, core.AgentAntigravity, ""); err != nil || got.ID != a.ID {
		t.Fatalf("pick antigravity: %v, %v", got.ID, err)
	}
	for _, bad := range []float64{-2, -0.5, math.NaN(), math.Inf(1)} {
		if err := p.ReportUsage(ctx, a.ID, core.Usage{WindowPercent: bad, WeeklyPercent: -1}); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("percent %v: %v", bad, err)
		}
	}
}

func TestReportUsageMerges(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	p := h.p
	a, _ := p.Add(ctx, core.AgentClaude, "")
	winReset, weekReset := t0.Add(3*time.Hour), t0.Add(72*time.Hour)
	full := core.Usage{WindowPercent: 40, WeeklyPercent: 20, WindowResets: winReset, WeeklyResets: weekReset}
	if err := p.ReportUsage(ctx, a.ID, full); err != nil {
		t.Fatal(err)
	}

	// A caller that only knows a hard limit.
	h.clk.set(t0.Add(time.Minute))
	limit := t0.Add(time.Hour)
	if err := p.ReportUsage(ctx, a.ID, core.Usage{WindowPercent: -1, WeeklyPercent: -1, LimitedUntil: limit}); err != nil {
		t.Fatal(err)
	}
	got, _ := p.Get(ctx, a.ID)
	u := got.Usage
	if u.WindowPercent != 40 || u.WeeklyPercent != 20 || !u.WindowResets.Equal(winReset) || !u.WeeklyResets.Equal(weekReset) ||
		!u.LimitedUntil.Equal(limit) || !u.UpdatedAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("limit-only report lost stored values: %+v", u)
	}

	// A later real report replaces what it carries and keeps the rest.
	h.clk.set(t0.Add(2 * time.Minute))
	newWin := t0.Add(4 * time.Hour)
	if err := p.ReportUsage(ctx, a.ID, core.Usage{WindowPercent: 70, WeeklyPercent: 25, WindowResets: newWin}); err != nil {
		t.Fatal(err)
	}
	got, _ = p.Get(ctx, a.ID)
	u = got.Usage
	if u.WindowPercent != 70 || u.WeeklyPercent != 25 || !u.WindowResets.Equal(newWin) || !u.WeeklyResets.Equal(weekReset) ||
		!u.LimitedUntil.Equal(limit) {
		t.Fatalf("real report not merged: %+v", u)
	}
	// A limit is lifted early by reporting it as over.
	if err := p.ReportUsage(ctx, a.ID, core.Usage{WindowPercent: -1, WeeklyPercent: -1, LimitedUntil: t0}); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.Get(ctx, a.ID); !got.Usage.LimitedUntil.IsZero() {
		t.Fatalf("limit still shown: %+v", got.Usage)
	}
	if _, err := p.Pick(ctx, core.AgentClaude, ""); err != nil {
		t.Fatal(err)
	}
}

// A limit ends before the time that was named when the account is seen to
// work, or when a report from well after it shows room in both limits.
func TestLimitEndsEarly(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		after time.Duration
		u     core.Usage
		ends  bool
	}{
		{"a turn begun after it worked", time.Minute, core.Usage{WindowPercent: -1, WeeklyPercent: -1, WorkedSince: t0.Add(time.Second)}, true},
		{"a turn begun before it worked", time.Minute, core.Usage{WindowPercent: -1, WeeklyPercent: -1, WorkedSince: t0.Add(-time.Second)}, false},
		{"room, reported later", 2 * time.Hour, core.Usage{WindowPercent: 10, WeeklyPercent: 20}, true},
		{"room, but maybe from before", 10 * time.Minute, core.Usage{WindowPercent: 10, WeeklyPercent: 20}, false},
		{"the week is full", 2 * time.Hour, core.Usage{WindowPercent: 10, WeeklyPercent: 97}, false},
		{"nothing known of the week", 2 * time.Hour, core.Usage{WindowPercent: 10, WeeklyPercent: -1}, false},
		{"a plan without a weekly limit", 2 * time.Hour, core.Usage{WindowPercent: 10, WeeklyPercent: -1, NoWeekly: true}, true},
	} {
		h := newHarness(t)
		a, _ := h.p.Add(ctx, core.AgentClaude, "")
		if err := h.p.ReportUsage(ctx, a.ID, core.Usage{WindowPercent: -1, WeeklyPercent: -1, LimitedUntil: t0.Add(20 * time.Hour)}); err != nil {
			t.Fatal(err)
		}
		h.clk.set(t0.Add(c.after))
		if err := h.p.ReportUsage(ctx, a.ID, c.u); err != nil {
			t.Fatal(err)
		}
		if got, _ := h.p.Get(ctx, a.ID); got.Usage.LimitedUntil.IsZero() != c.ends {
			t.Errorf("%s: %+v", c.name, got.Usage)
		}
	}
}

// Claude and Codex accounts keep their window running unless the user turns it
// off; Google does not support requests nobody asked for.
func TestNewAccountKeepsWindow(t *testing.T) {
	h := newHarness(t)
	for kind, want := range map[core.AgentKind]bool{core.AgentClaude: true, core.AgentCodex: true, core.AgentAntigravity: false} {
		a, err := h.p.Add(context.Background(), kind, "")
		if err != nil || a.KeepWindow != want {
			t.Errorf("%s: %v %v", kind, a.KeepWindow, err)
		}
	}
}

// A plan can lose a limit: a full report without it drops what was stored,
// and the account is no longer held back by it.
func TestReportDropsLimitThePlanLost(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	p := h.p
	a, _ := p.Add(ctx, core.AgentClaude, "")
	week := t0.Add(72 * time.Hour)
	report := func(u core.Usage) core.Usage {
		t.Helper()
		if err := p.ReportUsage(ctx, a.ID, u); err != nil {
			t.Fatal(err)
		}
		got, err := p.Get(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Usage
	}
	report(core.Usage{WindowPercent: 10, WeeklyPercent: 100, WeeklyResets: week, LimitedUntil: week})
	if _, err := p.Pick(ctx, core.AgentClaude, ""); err == nil {
		t.Fatal("picked an account whose week is used up")
	}

	u := report(core.Usage{WindowPercent: 20, WeeklyPercent: -1, NoWeekly: true})
	if !u.NoWeekly || u.WeeklyPercent != -1 || !u.WeeklyResets.IsZero() || !u.LimitedUntil.IsZero() || u.WindowPercent != 20 {
		t.Fatalf("weekly limit still on record: %+v", u)
	}
	if h := u.Free(t0); h != 80 {
		t.Fatalf("headroom %v, want 80", h)
	}
	if _, err := p.Pick(ctx, core.AgentClaude, ""); err != nil {
		t.Fatal(err)
	}

	// A partial report keeps the mark, a weekly percentage takes it back.
	if u = report(core.Usage{WindowPercent: 25, WeeklyPercent: -1}); !u.NoWeekly {
		t.Fatalf("mark lost: %+v", u)
	}
	if u = report(core.Usage{WindowPercent: 25, WeeklyPercent: 5}); u.NoWeekly || u.WeeklyPercent != 5 {
		t.Fatalf("weekly limit not back: %+v", u)
	}
}

func TestReportAfterResetStartsNewPeriod(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	a, _ := h.p.Add(ctx, core.AgentClaude, "")
	if err := h.p.ReportUsage(ctx, a.ID, core.Usage{WindowPercent: 90, WindowResets: t0.Add(time.Hour), WeeklyPercent: 10}); err != nil {
		t.Fatal(err)
	}
	// After the reset a percentage arrives without its new reset time: it
	// belongs to the new period and must not count as aged out.
	h.clk.set(t0.Add(2 * time.Hour))
	if err := h.p.ReportUsage(ctx, a.ID, core.Usage{WindowPercent: 30, WeeklyPercent: -1}); err != nil {
		t.Fatal(err)
	}
	got, _ := h.p.Get(ctx, a.ID)
	if got.Usage.WindowPercent != 30 || !got.Usage.WindowResets.IsZero() {
		t.Fatalf("got %+v", got.Usage)
	}
	if hr := got.Usage.Free(h.clk.now()); hr != 70 {
		t.Fatalf("headroom = %v", hr)
	}
}

func TestConcurrentPicksSpread(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	p := h.p
	const n = 4
	ids := map[string]bool{}
	for range n {
		a, _ := p.Add(ctx, core.AgentClaude, "")
		_ = p.ReportUsage(ctx, a.ID, usage(10, 10))
		ids[a.ID] = true
	}
	// Each account gets two of 2n parallel starts.
	var wg sync.WaitGroup
	picked := make(chan string, 2*n)
	for range 2 * n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, err := p.Pick(ctx, core.AgentClaude, "")
			if err != nil {
				t.Error(err)
				return
			}
			picked <- a.ID
		}()
	}
	wg.Wait()
	close(picked)
	count := map[string]int{}
	for id := range picked {
		count[id]++
	}
	for id := range ids {
		if count[id] != 2 {
			t.Fatalf("picks per account = %v, want 2 each", count)
		}
	}

	// The sessions of those starts reach the store: they now count through
	// the store, not twice.
	i := 0
	for id := range ids {
		for range 2 {
			i++
			_ = h.st.PutSession(ctx, core.Session{ID: fmt.Sprint("s", i), AccountID: id, State: core.SessionRunning})
		}
	}
	as, _ := p.List(ctx)
	for _, a := range as {
		if a.Usage.ActiveSessions != 2 {
			t.Fatalf("%s: ActiveSessions = %d", a.ID, a.Usage.ActiveSessions)
		}
	}
	p.mu.Lock()
	left := len(p.reserved)
	p.mu.Unlock()
	if left != 0 {
		t.Fatalf("reservations not settled by the new sessions: %d accounts", left)
	}
}

func TestReservationExpires(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	p := h.p
	a, _ := p.Add(ctx, core.AgentClaude, "")
	b, _ := p.Add(ctx, core.AgentClaude, "")
	for _, id := range []string{a.ID, b.ID} {
		_ = p.ReportUsage(ctx, id, usage(10, 10))
	}
	first, _ := p.Pick(ctx, core.AgentClaude, "")
	second, _ := p.Pick(ctx, core.AgentClaude, "")
	if first.ID == second.ID {
		t.Fatal("second pick ignored the first one's reservation")
	}
	// Those starts failed: no session ever shows up. After the interval
	// both accounts are equal again and the tie goes to the lower ID.
	h.clk.set(t0.Add(reserveFor))
	third, _ := p.Pick(ctx, core.AgentClaude, "")
	if want := min(a.ID, b.ID); third.ID != want {
		t.Fatalf("picked %s, want %s", third.ID, want)
	}
}

func TestRemoveWaitsForStartingSession(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	p := h.p
	a, _ := p.Add(ctx, core.AgentClaude, "")
	if _, err := p.Pick(ctx, core.AgentClaude, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := p.Remove(ctx, a.ID); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("remove right after pick: %v", err)
	}
	// The session arrives and ends; then the account can go.
	_ = h.st.PutSession(ctx, core.Session{ID: "s1", AccountID: a.ID, State: core.SessionRunning})
	if err := p.Remove(ctx, a.ID); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("remove with running session: %v", err)
	}
	_ = h.st.PutSession(ctx, core.Session{ID: "s1", AccountID: a.ID, State: core.SessionClosed})
	if err := p.Remove(ctx, a.ID); err != nil {
		t.Fatal(err)
	}

	// A start that never produced a session blocks only for the interval.
	b, _ := p.Add(ctx, core.AgentClaude, "")
	if _, err := p.Pick(ctx, core.AgentClaude, ""); err != nil {
		t.Fatal(err)
	}
	h.clk.set(t0.Add(reserveFor))
	if err := p.Remove(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
}

// TestPickRacesRemove: whichever runs first, a picked account is never
// removed underneath the session it was picked for.
func TestPickRacesRemove(t *testing.T) {
	ctx := context.Background()
	for range 200 {
		h := newHarness(t)
		a, _ := h.p.Add(ctx, core.AgentClaude, "")
		var picked core.Picked
		var pickErr, rmErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); picked, pickErr = h.p.Pick(ctx, core.AgentClaude, "") }()
		go func() { defer wg.Done(); rmErr = h.p.Remove(ctx, a.ID) }()
		wg.Wait()
		switch {
		case pickErr == nil && rmErr == nil:
			t.Fatalf("picked %s and removed it", picked.ID)
		case pickErr == nil && !errors.Is(rmErr, core.ErrConflict):
			t.Fatalf("remove: %v", rmErr)
		case rmErr == nil && !errors.Is(pickErr, core.ErrNoAccount):
			t.Fatalf("pick: %v", pickErr)
		}
	}
}

func TestRemovePublishesID(t *testing.T) {
	ctx := context.Background()
	p, _, b := newTestPool(t)
	a, _ := p.Add(ctx, core.AgentClaude, "")
	if err := p.Remove(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	m, _ := b.last()
	if id, ok := m.Payload.(string); m.Topic != core.TopicAccountRemoved || !ok || id != a.ID {
		t.Fatalf("published %+v", m)
	}
}

func TestLimitLiftsByItself(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	p := h.p
	a, _ := p.Add(ctx, core.AgentClaude, "")
	other, _ := p.Add(ctx, core.AgentClaude, "")
	until := t0.Add(2 * time.Hour)
	if err := p.ReportUsage(ctx, a.ID, core.Usage{WindowPercent: 30, WeeklyPercent: 30, LimitedUntil: until}); err != nil {
		t.Fatal(err)
	}
	if got := h.clk.armed(); len(got) != 1 || !got[0].Equal(until) {
		t.Fatalf("timer armed at %v, want %v", got, until)
	}
	if got, _ := p.Get(ctx, a.ID); !got.Usage.LimitedUntil.Equal(until) {
		t.Fatalf("limit not shown before it lifts: %+v", got.Usage)
	}
	if n := h.clk.fire(); n != 0 {
		t.Fatal("timer fired early")
	}

	// The limit has passed but the timer has not run yet: reads already
	// present the account as usable.
	h.clk.set(until.Add(time.Second))
	got, _ := p.Get(ctx, a.ID)
	if !got.Usage.LimitedUntil.IsZero() || got.Usage.WindowPercent != 30 {
		t.Fatalf("Get after lift: %+v", got.Usage)
	}
	as, _ := p.List(ctx)
	for _, x := range as {
		if !x.Usage.LimitedUntil.IsZero() {
			t.Fatalf("List after lift: %+v", x)
		}
	}

	// The timer publishes the lifted account, and only that one.
	before := len(h.bus.all())
	if n := h.clk.fire(); n != 1 {
		t.Fatalf("fired %d timers", n)
	}
	msgs := h.bus.all()[before:]
	if len(msgs) != 1 {
		t.Fatalf("published %d messages: %+v", len(msgs), msgs)
	}
	pub, ok := msgs[0].Payload.(core.Account)
	if msgs[0].Topic != core.TopicAccount || !ok || pub.ID != a.ID || !pub.Usage.LimitedUntil.IsZero() {
		t.Fatalf("published %+v", msgs[0])
	}
	if pub.ID == other.ID {
		t.Fatal("unchanged account published")
	}
	if got := h.clk.armed(); len(got) != 0 {
		t.Fatalf("timer still armed at %v", got)
	}
}

func TestPeriodResetPublishedAndTimerFollowsEarliest(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	p := h.p
	a, _ := p.Add(ctx, core.AgentCodex, "")
	b, _ := p.Add(ctx, core.AgentCodex, "")
	winReset := t0.Add(5 * time.Hour)
	weekReset := t0.Add(48 * time.Hour)
	_ = p.ReportUsage(ctx, a.ID, core.Usage{WindowPercent: 100, WindowResets: winReset, WeeklyPercent: 50, WeeklyResets: weekReset})
	if got := h.clk.armed(); len(got) != 1 || !got[0].Equal(winReset) {
		t.Fatalf("armed %v", got)
	}
	// An earlier limit on another account moves the timer forward.
	early := t0.Add(time.Hour)
	_ = p.ReportUsage(ctx, b.ID, core.Usage{WindowPercent: -1, WeeklyPercent: -1, LimitedUntil: early})
	if got := h.clk.armed(); len(got) != 1 || !got[0].Equal(early) {
		t.Fatalf("armed %v", got)
	}
	if _, err := p.Pick(ctx, core.AgentCodex, ""); !errors.Is(err, core.ErrNoAccount) {
		t.Fatalf("pick while both limited: %v", err)
	}

	h.clk.set(early)
	h.clk.fire()
	if got := h.clk.armed(); len(got) != 1 || !got[0].Equal(winReset) {
		t.Fatalf("after first lift armed %v", got)
	}
	if m, _ := h.bus.last(); m.Payload.(core.Account).ID != b.ID {
		t.Fatalf("published %+v", m)
	}

	h.clk.set(winReset)
	h.clk.fire()
	m, _ := h.bus.last()
	pub := m.Payload.(core.Account)
	if pub.ID != a.ID || pub.Usage.WindowPercent != 0 || !pub.Usage.WindowResets.IsZero() || pub.Usage.WeeklyPercent != 50 {
		t.Fatalf("published %+v", pub.Usage)
	}
	if got := h.clk.armed(); len(got) != 1 || !got[0].Equal(weekReset) {
		t.Fatalf("armed %v", got)
	}
	if got, err := p.Pick(ctx, core.AgentCodex, a.ID); err != nil || got.ID != a.ID {
		t.Fatalf("pick after window reset: %v, %v", got.ID, err)
	}
	p.Close()
	if got := h.clk.armed(); len(got) != 0 {
		t.Fatalf("armed after Close: %v", got)
	}
}

// A caller acting for a user is only handed that user's accounts, however
// much better another one looks.
func TestPickWithAccountFilter(t *testing.T) {
	ctx := context.Background()
	p, _, _ := newTestPool(t)
	mine, err := p.Add(ctx, core.AgentClaude, "mine")
	if err != nil {
		t.Fatal(err)
	}
	other, err := p.Add(ctx, core.AgentClaude, "other")
	if err != nil {
		t.Fatal(err)
	}
	only := func(id string) context.Context {
		return core.WithAccountFilter(ctx, func(a string) bool { return a == id })
	}
	for i := 0; i < 4; i++ {
		got, err := p.Pick(only(mine.ID), core.AgentClaude, other.ID)
		if err != nil || got.ID != mine.ID {
			t.Fatalf("pick %d = %q, %v; want the caller's own account", i, got.ID, err)
		}
	}
	if _, err := p.Pick(only("none"), core.AgentClaude, ""); !errors.Is(err, core.ErrNoAccount) {
		t.Fatalf("pick with no account allowed: %v", err)
	}
}

// An account without a login is announced once, given no work, named when
// nothing else is left, and back in the pool only when the mark is cleared.
func TestNeedsLogin(t *testing.T) {
	ctx := context.Background()
	p, store, bus := newTestPool(t)
	for _, a := range []core.Account{acct("a", "claude", usage(0, 0)), acct("b", "claude", usage(80, 80))} {
		a.Label = "label " + a.ID
		if err := store.PutAccount(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	told := func() (n int) {
		bus.mu.Lock()
		defer bus.mu.Unlock()
		for _, m := range bus.msgs {
			if m.Topic == core.TopicAccountLogin {
				n++
			}
		}
		return n
	}
	set := func(id string, needs, tell bool) {
		t.Helper()
		if err := p.SetNeedsLogin(ctx, id, needs, tell); err != nil {
			t.Fatal(err)
		}
	}
	set("a", true, true)
	set("a", true, true)
	if told() != 1 {
		t.Fatalf("announced %d times, want once", told())
	}
	if got, err := p.Pick(ctx, "claude", "a"); err != nil || got.ID != "b" {
		t.Fatalf("Pick = %q, %v; want the account with a login, even against the wish", got.ID, err)
	}
	set("b", true, false)
	if told() != 1 {
		t.Fatal("a quiet mark was announced")
	}
	_, err := p.Pick(ctx, "claude", "")
	var none *core.NoAccountError
	if !errors.As(err, &none) || len(none.NeedLogin) != 2 || !strings.Contains(err.Error(), `"label a"`) {
		t.Fatalf("Pick = %v; want both accounts named", err)
	}
	set("a", false, false)
	if got, err := p.Pick(ctx, "claude", ""); err != nil || got.ID != "a" {
		t.Fatalf("after the login Pick = %q, %v", got.ID, err)
	}
	set("a", true, true)
	if told() != 2 {
		t.Fatal("the next loss was not announced")
	}
	if err := p.SetNeedsLogin(ctx, "gone", true, true); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown account: %v", err)
	}
}
