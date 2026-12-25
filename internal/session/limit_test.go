package session

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/usageprobe"
)

// TestLimitLifts: the CLI's own time wins, then the account's usage, and
// only when neither knows Galactus waits in growing steps.
func TestLimitLifts(t *testing.T) {
	now := time.Now()
	window, week := now.Add(2*time.Hour), now.Add(50*time.Hour)
	usage := func(w, k float64) core.Usage {
		return core.Usage{WindowPercent: w, WeeklyPercent: k, WindowResets: window, WeeklyResets: week}
	}
	for _, c := range []struct {
		name   string
		cli    time.Time
		usage  core.Usage
		want   time.Time // zero: the first step
		source string
	}{
		{"named by the CLI", now.Add(time.Hour), usage(100, 100), now.Add(time.Hour), liftCLI},
		{"window full", time.Time{}, usage(100, 40), window, liftUsage},
		{"both full", time.Time{}, usage(100, 100), week, liftUsage},
		{"window nearly full", time.Time{}, usage(96, 91), window, liftUsage},
		{"week nearly full", time.Time{}, usage(20, 97), week, liftUsage},
		{"the CLI names the past", now.Add(-time.Minute), usage(100, 0), window, liftUsage},
		{"usage does not explain it", time.Time{}, usage(30, 40), time.Time{}, liftAssumed},
		{"usage unknown", time.Time{}, core.Usage{WindowPercent: -1, WeeklyPercent: -1}, time.Time{}, liftAssumed},
	} {
		r := &run{account: core.Account{ID: "a"}, m: &Manager{limitSteps: []time.Duration{time.Minute, time.Hour},
			deps: Deps{Accounts: &fakeAccounts{accounts: map[string]core.Account{"a": {ID: "a", Usage: c.usage}}}}}}
		got, source := r.limitLifts(agent.TurnEnd{Limit: &agent.Limit{Until: c.cli}})
		if source != c.source {
			t.Errorf("%s: source %s, want %s", c.name, source, c.source)
		}
		if !c.want.IsZero() {
			if !got.Equal(c.want) {
				t.Errorf("%s: %s, want %s", c.name, got, c.want)
			}
			continue
		}
		for i, step := range []time.Duration{time.Minute, time.Hour, time.Hour} {
			if i > 0 {
				got, _ = r.limitLifts(agent.TurnEnd{Limit: &agent.Limit{}})
			}
			if d := time.Until(got); d > step || d < step-10*time.Second {
				t.Errorf("%s: limit %d in a row waits %s, want %s", c.name, i+1, d, step)
			}
		}
	}
}

// TestLimitOneFirst: of the sessions of one account a single one tries after
// the limit, and the others follow when it has shown that the account works.
func TestLimitOneFirst(t *testing.T) {
	m := &Manager{proveTimeout: time.Minute, limits: limits{proving: map[string]proof{}, lifted: map[string]time.Time{}}}
	now := time.Now()
	lim := now.Add(-time.Second)
	s1, s2 := core.Session{ID: "1", LimitedUntil: lim}, core.Session{ID: "2", LimitedUntil: lim}
	may := func(acct string, s core.Session, at time.Time) bool { return m.mayTry(acct, s, at) }
	if !may("a", s1, now) || may("a", s2, now) || !may("b", s2, now) {
		t.Fatal("one session per account goes first")
	}
	m.proved("2", "a", true) // not the one that tries
	if may("a", s2, now) {
		t.Fatal("only the session that went first proves anything")
	}
	m.proved("1", "a", false)
	if !may("a", s2, now) || may("a", s1, now) {
		t.Fatal("when the first told nothing the next one tries")
	}
	if !may("a", s1, now.Add(2*time.Minute)) {
		t.Fatal("a session that never answers must not hold the others back")
	}
	m.proved("1", "a", true)
	if !may("a", s1, now) || !may("a", s2, now) {
		t.Fatal("all follow once the account works")
	}
	s1.LimitedUntil = time.Now().Add(time.Second)
	later := s1.LimitedUntil.Add(time.Second)
	s2.LimitedUntil = s1.LimitedUntil
	if !may("a", s1, later) || may("a", s2, later) {
		t.Fatal("the next limit starts over")
	}
}

// TestLimitSharedAccount: two sessions of one account continue one after the
// other, and a session whose account is limited anew waits on.
func TestLimitSharedAccount(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	a, b := h.start(core.StartSession{Prompt: "limit:2"}), h.start(core.StartSession{Prompt: "limit:2"})
	for _, s := range []core.Session{a, b} {
		if got := h.waitState(s.ID, core.SessionLimited); got.AccountID != "claude-a" {
			t.Fatalf("account %s", got.AccountID)
		}
	}
	la := h.waitEvent(a.ID, 0, core.EventState, "has lifted; the session continues")
	lb := h.waitEvent(b.ID, 0, core.EventState, "has lifted; the session continues")
	first, second := a, lb
	if lb.Time.Before(la.Time) {
		first, second = b, la
	}
	if ack := h.waitEvent(first.ID, 0, core.EventAssistant, "ack"); second.Time.Before(ack.Time.Add(-50 * time.Millisecond)) {
		t.Errorf("the second session continued at %s, before the first had an answer at %s", second.Time, ack.Time)
	}
	h.waitState(a.ID, core.SessionIdle)
	h.waitState(b.ID, core.SessionIdle)

	c := h.start(core.StartSession{Prompt: "limit:1"})
	h.waitState(c.ID, core.SessionLimited)
	until := time.Now().Add(3 * time.Second)
	if err := h.accounts.ReportUsage(ctx, "claude-a", core.Usage{WindowPercent: -1, WeeklyPercent: -1, LimitedUntil: until}); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(c.ID, 0, core.EventState, "the session waits until then")
	if got, _ := h.m.Get(ctx, c.ID); got.State != core.SessionLimited || !got.LimitedUntil.Equal(until) {
		t.Errorf("the session must wait for the account: %+v", got)
	}
	if e := h.waitEvent(c.ID, 0, core.EventState, "has lifted; the session continues"); e.Time.Before(until) {
		t.Error("continued while the account was limited")
	}
	h.waitState(c.ID, core.SessionIdle)
}

// A session does not sit out a limit that is over: here another session has
// worked on the account since.
func TestLimitGoneEarly(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	a := h.start(core.StartSession{Prompt: "limit:3600"})
	h.waitState(a.ID, core.SessionLimited)
	h.m.continueLimited(time.Now())
	if got, _ := h.m.Get(ctx, a.ID); got.State != core.SessionLimited {
		t.Fatalf("went on during the limit: %+v", got)
	}
	// The percentages came with the limit; only the limit itself is left.
	if err := h.accounts.ReportUsage(ctx, "claude-a", core.Usage{WindowPercent: 5, WeeklyPercent: 5}); err != nil {
		t.Fatal(err)
	}
	h.m.accountWorked("claude-a", time.Now().Add(-time.Hour))
	if h.accounts.usage("claude-a").LimitedUntil.IsZero() {
		t.Fatal("a turn from before the limit took it off")
	}
	h.m.accountWorked("claude-a", time.Now())
	h.waitEvent(a.ID, 0, core.EventState, "has lifted; the session continues")
	h.waitState(a.ID, core.SessionIdle)
}

// A limit of days is not sat out while another account of the user has room,
// except in a project that is tied to its account.
func TestLongLimitMovesOn(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:begun"})
	h.waitState(s.ID, core.SessionIdle)
	h.send(s.ID, "limit:100000")
	h.waitEvent(s.ID, 0, core.EventState, "goes on with another Claude account")
	h.waitEvent(s.ID, 0, core.EventState, "has no allowance left for this session. The session goes on with the Claude account")
	cont := h.waitEvent(s.ID, 0, core.EventUser, "Your last turn was cut off")
	h.waitEvent(s.ID, cont.Seq, core.EventAssistant, "")
	if got := h.waitState(s.ID, core.SessionIdle); got.AccountID != "claude-b" {
		t.Errorf("account %s", got.AccountID)
	}

	h.projects.mu.Lock()
	h.projects.tied = "claude-b"
	h.projects.mu.Unlock()
	s = h.start(core.StartSession{Prompt: "say:begun", AccountID: "claude-b"})
	h.waitState(s.ID, core.SessionIdle)
	h.send(s.ID, "limit:100000")
	h.waitState(s.ID, core.SessionLimited)
	time.Sleep(5 * limitPoll)
	if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionLimited || got.AccountID != "claude-b" {
		t.Errorf("left the account its project is tied to: %+v", got)
	}
}

func TestWindowDue(t *testing.T) {
	now := time.Now()
	ok := core.Account{KeepWindow: true, Info: core.AgentInfo{LoggedIn: true}, Usage: core.Usage{WeeklyPercent: 40, WeeklyResets: now.Add(50 * time.Hour)}}
	with := func(edit func(a *core.Account)) core.Account { a := ok; edit(&a); return a }
	for _, c := range []struct {
		name string
		a    core.Account
		last windowRecord
		want bool
	}{
		{"no window running", ok, windowRecord{}, true},
		{"window ended", with(func(a *core.Account) { a.Usage.WindowResets = now.Add(-time.Second) }), windowRecord{At: now.Add(-5 * time.Hour), OK: true}, true},
		{"window running", with(func(a *core.Account) { a.Usage.WindowResets = now.Add(time.Minute) }), windowRecord{}, false},
		{"off", with(func(a *core.Account) { a.KeepWindow = false }), windowRecord{}, false},
		{"disabled", with(func(a *core.Account) { a.Disabled = true }), windowRecord{}, false},
		{"signed out", with(func(a *core.Account) { a.Info.LoggedIn = false }), windowRecord{}, false},
		{"week used up", with(func(a *core.Account) { a.Usage.WeeklyPercent = 100 }), windowRecord{}, false},
		{"just started, usage does not show it", ok, windowRecord{At: now.Add(-time.Hour), OK: true}, false},
		{"just failed", ok, windowRecord{At: now.Add(-time.Minute)}, false},
		{"failed a while ago", ok, windowRecord{At: now.Add(-time.Hour)}, true},
	} {
		if got := windowDue(c.a, c.last, now); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

type stubStarter struct {
	calls atomic.Int32
	err   error
}

func (s *stubStarter) StartWindow(context.Context, core.Account, usageprobe.Runner) error {
	s.calls.Add(1)
	return s.err
}

func TestKeepWindow(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	stub := &stubStarter{}
	old := windowStarterFor
	windowStarterFor = func(k core.AgentKind, _ string) (usageprobe.WindowStarter, bool) { return stub, k == core.AgentClaude }
	t.Cleanup(func() { windowStarterFor = old })
	now := time.Now()
	stubChecks(t, &stubCLI{usage: core.Usage{WindowPercent: 1, WeeklyPercent: 20, WindowResets: now.Add(5 * time.Hour), UpdatedAt: now}})

	if err := h.m.SetKeepWindow(ctx, "claude-a", true); !errors.Is(err, core.ErrConflict) {
		t.Errorf("with GALACTUS_ACCOUNT_CHECKS=manual nothing is sent by itself: %v", err)
	}
	h.m.autoChecks = true
	if err := h.m.SetKeepWindow(ctx, "codex-a", true); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("codex windows cannot be started: %v", err)
	}
	if err := h.m.SetKeepWindow(ctx, "claude-a", true); err != nil {
		t.Fatal(err)
	}
	keep := func() {
		a, err := h.accounts.Get(ctx, "claude-a")
		if err != nil {
			t.Fatal(err)
		}
		a.Info.LoggedIn = true
		h.m.keepWindow(ctx, a)
	}
	// A turn on the account starts its window anyway.
	s := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	h.accounts.mu.Lock()
	a := h.accounts.accounts["claude-a"]
	a.Usage = core.Usage{WindowPercent: -1, WeeklyPercent: -1}
	h.accounts.accounts["claude-a"] = a
	h.accounts.mu.Unlock()
	keep()
	if n := stub.calls.Load(); n != 0 {
		t.Fatalf("%d requests while a turn runs", n)
	}
	if err := h.m.Interrupt(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	h.waitState(s.ID, core.SessionIdle)
	h.accounts.mu.Lock()
	h.accounts.accounts["claude-a"] = a
	h.accounts.mu.Unlock()
	keep()
	keep()
	if n := stub.calls.Load(); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}
	if u := h.accounts.usage("claude-a"); u.WindowPercent != 1 || !u.WindowResets.After(now) {
		t.Errorf("the usage is read after the start: %+v", u)
	}
}

// TestLimitedQueue: what is sent while the account is at its limit is
// delivered once it lifts, also with the automatic continuation off, also
// for a session that has not run into the limit itself; SendNow insists.
func TestLimitedQueue(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	other := h.start(core.StartSession{Prompt: "say:hello"})
	h.waitState(other.ID, core.SessionIdle)
	s := h.start(core.StartSession{})
	if err := h.m.SetAutoResume(ctx, s.ID, false); err != nil {
		t.Fatal(err)
	}
	h.send(s.ID, "limit:3")
	until := h.waitState(s.ID, core.SessionLimited).LimitedUntil
	h.send(s.ID, "say:afterwards")
	mark := h.lastSeq(other.ID)
	h.send(other.ID, "say:me_too")
	h.waitEvent(other.ID, mark, core.EventState, "is at its usage limit until")
	if got, _ := h.m.Get(ctx, other.ID); got.State != core.SessionLimited || got.QueuedMessages != 1 || !got.LimitedUntil.Equal(until) {
		t.Errorf("a session of a limited account must wait: %+v", got)
	}
	if e := h.waitEvent(s.ID, 0, core.EventAssistant, `"afterwards"`); e.Time.Before(until) {
		t.Error("delivered before the limit lifted")
	}
	if h.count(s.ID, core.EventUser, "cut off") != 0 {
		t.Error("with the automatic continuation off only the message is delivered")
	}
	if e := h.waitEvent(other.ID, mark, core.EventAssistant, "me too"); e.Time.Before(until) {
		t.Error("delivered before the limit lifted")
	}
	h.waitState(s.ID, core.SessionIdle)
	h.waitState(other.ID, core.SessionIdle)

	h.send(s.ID, "limit:600")
	h.waitState(s.ID, core.SessionLimited)
	if err := h.m.SendNow(ctx, s.ID, "say:insist"); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(s.ID, 0, core.EventAssistant, "insist")
	h.waitState(s.ID, core.SessionIdle)
}
