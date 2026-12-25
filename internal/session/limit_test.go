package session

import (
	"context"
	"encoding/json"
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
		{"seen, and over before five hours", with(func(a *core.Account) { a.Usage.WindowResets = now.Add(-time.Second) }), windowRecord{At: now.Add(-290 * time.Minute), OK: true, Seen: true}, true},
		{"no 5-hour limit", with(func(a *core.Account) { a.Usage.NoWindow = true }), windowRecord{}, false},
	} {
		if got := windowDue(c.a, c.last, now); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

type stubStarter struct {
	calls   atomic.Int32
	err     error
	started func()
}

func (s *stubStarter) StartWindow(context.Context, core.Account, usageprobe.Runner) error {
	s.calls.Add(1)
	if s.started != nil {
		s.started()
	}
	return s.err
}

func TestKeepWindow(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	stub := &stubStarter{}
	old := windowStarterFor
	windowStarterFor = func(k core.AgentKind, _ string) (usageprobe.WindowStarter, bool) {
		return stub, k != core.AgentAntigravity
	}
	t.Cleanup(func() { windowStarterFor = old })
	now := time.Now()
	cli := &stubCLI{usage: core.Usage{WindowPercent: 0, WeeklyPercent: 20, WindowResets: now.Add(-time.Minute), UpdatedAt: now}}
	stubChecks(t, cli)
	stub.started = func() {
		cli.usage.WindowPercent, cli.usage.WindowResets, cli.usage.UpdatedAt = 1, now.Add(5*time.Hour), time.Now()
	}

	if err := h.m.SetKeepWindow(ctx, "claude-a", true); !errors.Is(err, core.ErrConflict) {
		t.Errorf("with GALACTUS_ACCOUNT_CHECKS=manual nothing is sent by itself: %v", err)
	}
	h.m.autoChecks = true
	h.accounts.signIn("claude-a")
	if err := h.m.SetKeepWindow(ctx, "agy-a", true); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("antigravity windows cannot be started: %v", err)
	}
	if err := h.m.SetKeepWindow(ctx, "claude-a", true); err != nil {
		t.Fatal(err)
	}
	keep := func() {
		a, err := h.accounts.Get(ctx, "claude-a")
		if err != nil {
			t.Fatal(err)
		}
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
	if u := h.accounts.usage("claude-a"); u.WindowPercent != 1 || !u.WindowResets.After(now) || u.WindowStarted.Before(now) {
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

// TestWindowsAreSpread: two accounts whose windows ended together get their
// next ones two and a half hours apart, and stay apart.
func TestWindowsAreSpread(t *testing.T) {
	now := time.Now()
	acc := func(id string, resetsIn time.Duration) core.Account {
		return core.Account{ID: id, Provider: core.AgentClaude, KeepWindow: true, Info: core.AgentInfo{LoggedIn: true},
			Usage: core.Usage{WindowPercent: 5, WeeklyPercent: 20, WindowResets: now.Add(resetsIn), UpdatedAt: now.Add(-time.Hour)}}
	}
	ends := func(o core.Account) time.Time {
		if usageprobe.WindowRunning(o.Usage, now) {
			return o.Usage.WindowResets
		}
		return time.Time{}
	}
	due := acc("a", -time.Second)
	with := func(a core.Account, edit func(a *core.Account)) core.Account { edit(&a); return a }
	for name, c := range map[string]struct {
		a    core.Account
		all  []core.Account
		want time.Duration
	}{
		"alone":                       {due, nil, 0},
		"none runs":                   {due, []core.Account{acc("b", -time.Minute)}, 0},
		"the other just started":      {due, []core.Account{acc("b", 299*time.Minute)}, 149 * time.Minute},
		"the other is half way":       {due, []core.Account{acc("b", 150*time.Minute)}, 0},
		"roughly half way will do":    {due, []core.Account{acc("b", 100*time.Minute)}, 0},
		"the other resets in a bit":   {due, []core.Account{acc("b", 30*time.Minute)}, 180 * time.Minute},
		"three in turn":               {due, []core.Account{acc("b", 100*time.Minute), acc("c", 200*time.Minute)}, 0},
		"three, two together":         {due, []core.Account{acc("b", 290*time.Minute), acc("c", 10*time.Minute)}, 150 * time.Minute},
		"another provider":            {due, []core.Account{with(acc("b", 299*time.Minute), func(a *core.Account) { a.Provider = core.AgentCodex })}, 0},
		"the other has no week left":  {due, []core.Account{with(acc("b", 299*time.Minute), func(a *core.Account) { a.Usage.WeeklyPercent, a.Usage.WeeklyResets = 100, now.Add(50*time.Hour) })}, 0},
		"held back already":           {with(due, func(a *core.Account) { a.Usage.WindowNext = now.Add(time.Hour) }), []core.Account{acc("b", 210*time.Minute)}, time.Hour},
		"its time has come":           {with(due, func(a *core.Account) { a.Usage.WindowNext = now.Add(-time.Minute) }), []core.Account{acc("b", 299*time.Minute)}, 0},
		"held back, the other is off": {with(due, func(a *core.Account) { a.Usage.WindowNext = now.Add(time.Hour) }), []core.Account{with(acc("b", 210*time.Minute), func(a *core.Account) { a.Disabled = true })}, 0},
	} {
		if got := windowStart(c.a, append(c.all, c.a), ends, now).Sub(now); got != c.want {
			t.Errorf("%s: in %s, want %s", name, got, c.want)
		}
	}
}

// TestWindowNotSeen: a start the provider's numbers do not show is looked at
// again and then said, not repeated.
func TestWindowNotSeen(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	stub := &stubStarter{}
	old := windowStarterFor
	windowStarterFor = func(core.AgentKind, string) (usageprobe.WindowStarter, bool) { return stub, true }
	t.Cleanup(func() { windowStarterFor = old })
	stubChecks(t, &stubCLI{usage: core.Usage{WindowPercent: 0, WeeklyPercent: 20, UpdatedAt: time.Now()}})
	h.m.autoChecks = true
	h.accounts.signIn("claude-a")
	if err := h.m.SetKeepWindow(ctx, "claude-a", true); err != nil {
		t.Fatal(err)
	}
	keep := func(ago time.Duration) {
		t.Helper()
		if ago > 0 {
			var rec windowRecord
			b, err := h.store.KVGet(ctx, kvNamespace, "window/claude-a")
			if err != nil || json.Unmarshal(b, &rec) != nil {
				t.Fatal(err)
			}
			rec.At = time.Now().Add(-ago)
			h.m.storeWindow(ctx, core.Account{ID: "claude-a"}, rec)
		}
		a, err := h.accounts.Get(ctx, "claude-a")
		if err != nil {
			t.Fatal(err)
		}
		h.m.keepWindow(ctx, a)
	}
	keep(0)
	for i := range windowReads {
		if u := h.accounts.usage("claude-a"); u.WindowProblem != "" {
			t.Fatalf("after %d reads: %q", i, u.WindowProblem)
		}
		keep(time.Duration(i+1)*windowSettle + time.Second)
	}
	keep(time.Hour)
	if u := h.accounts.usage("claude-a"); u.WindowProblem == "" || !u.WindowStarted.IsZero() || stub.calls.Load() != 1 {
		t.Fatalf("%+v after %d requests", u, stub.calls.Load())
	}
	keep(5 * time.Hour)
	if n := stub.calls.Load(); n != 2 {
		t.Fatalf("%d requests, want the next one after five hours", n)
	}
}

// TestTwoWindowsInOnePass: both accounts rest, and the provider still says 0 %
// with a full window ahead right after a start. Only one is started; the other
// waits, also after the first is confirmed, and also beside a turn at work.
func TestTwoWindowsInOnePass(t *testing.T) {
	for _, percent := range []float64{0, 1} {
		h := newHarness(t, config.Sandbox{Disabled: true})
		stub := &stubStarter{}
		old := windowStarterFor
		windowStarterFor = func(core.AgentKind, string) (usageprobe.WindowStarter, bool) { return stub, true }
		t.Cleanup(func() { windowStarterFor = old })
		cli := &stubCLI{usage: core.Usage{WindowPercent: 0, WeeklyPercent: 20, UpdatedAt: time.Now()}}
		stub.started = func() {
			now := time.Now()
			cli.usage.WindowPercent, cli.usage.WindowResets, cli.usage.UpdatedAt = percent, now.Add(usageprobe.WindowLength), now
		}
		stubChecks(t, cli)
		h.m.autoChecks = true
		pass := func() {
			for _, id := range []string{"claude-a", "claude-b"} {
				a, err := h.accounts.Get(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				h.m.keepWindow(ctx, a)
			}
		}
		for _, id := range []string{"claude-a", "claude-b"} {
			h.accounts.signIn(id)
			if err := h.m.SetKeepWindow(ctx, id, true); err != nil {
				t.Fatal(err)
			}
		}
		pass()
		pass()
		next := time.Until(h.accounts.usage("claude-b").WindowNext)
		if n := stub.calls.Load(); n != 1 || next < 149*time.Minute || next > 150*time.Minute {
			t.Errorf("at %g %%: %d requests, the second account waits %s", percent, n, next)
		}
	}

	// A third account sees the place the second one waits for.
	h := newHarness(t, config.Sandbox{Disabled: true})
	now := time.Now()
	first := core.Account{ID: "a", Provider: core.AgentClaude, KeepWindow: true, Usage: core.Usage{WindowPercent: 5, WindowResets: now.Add(usageprobe.WindowLength), UpdatedAt: now.Add(-time.Hour)}}
	second := core.Account{ID: "b", Provider: core.AgentClaude, KeepWindow: true, Usage: core.Usage{WindowNext: now.Add(150 * time.Minute)}}
	third := core.Account{ID: "c", Provider: core.AgentClaude, KeepWindow: true}
	ends := func(o core.Account) time.Time { return h.m.windowEnds(ctx, o, now) }
	if wait := windowStart(third, []core.Account{first, second, third}, ends, now).Sub(now); wait != 75*time.Minute {
		t.Errorf("the third account waits %s", wait)
	}

	s := h.start(core.StartSession{Prompt: "sleep", AccountID: "claude-a"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "working")
	now = time.Now()
	if end := h.m.windowEnds(ctx, core.Account{ID: "claude-a"}, now); !end.Equal(now.Add(usageprobe.WindowLength)) {
		t.Errorf("a turn at work has started a window: %s", end)
	}
}
