package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/usageprobe"
)

// errNoLogin is what a usage request without a login fails with.
var errNoLogin = usageprobe.ErrNotLoggedIn

// stubCLI answers the account checks in place of a CLI. It still goes
// through the account's Runner, so the command runs the way a real one would.
type stubCLI struct {
	info  core.AgentInfo
	usage core.Usage
	err   error
	// usageErr is what the usage request alone fails with.
	usageErr error
	calls    atomic.Int32
	// ran is what the command run through the Runner printed.
	ran atomic.Value
}

func (s *stubCLI) Info(ctx context.Context, acct core.Account, run usageprobe.Runner) (core.AgentInfo, error) {
	s.calls.Add(1)
	out, _, code, err := run.Run(ctx, []string{"/bin/sh", "-c", `cat; printf ' %s' "$GALACTUS_PROBE" "$HOME"`}, map[string]string{"GALACTUS_PROBE": "env-reached"}, []byte("stdin-reached"))
	if err != nil || code != 0 {
		return core.AgentInfo{}, errors.Join(err, errors.New("the command did not run"))
	}
	s.ran.Store(string(out))
	return s.info, s.err
}

func (s *stubCLI) Probe(context.Context, core.Account, usageprobe.Runner) (core.Usage, error) {
	return s.usage, cmp.Or(s.err, s.usageErr)
}

func stubChecks(t *testing.T, s *stubCLI) {
	t.Helper()
	oldInfo, oldProbe := informerFor, proberFor
	informerFor = func(core.AgentKind, string) (usageprobe.Informer, bool) { return s, true }
	proberFor = func(core.AgentKind, string) (usageprobe.Prober, bool) { return s, true }
	t.Cleanup(func() { informerFor, proberFor = oldInfo, oldProbe })
}

func TestCheckAccount(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	account := kinds[0].account
	now := time.Now()
	stub := &stubCLI{
		info: core.AgentInfo{Plan: "Claude Max", CLIVersion: "2.1.347", LoggedIn: true, CheckedAt: now,
			Models: []core.Model{{ID: "claude-fable-5-2", Name: "Fable 5.2", Efforts: []string{"low", "high"}}}},
		usage: core.Usage{WindowPercent: 65, WeeklyPercent: 17, UpdatedAt: now},
	}
	stubChecks(t, stub)

	got, err := h.m.CheckAccount(ctx, account)
	if err != nil {
		t.Fatal(err)
	}
	if got.Info.Plan != "Claude Max" || len(got.Info.Models) != 1 || got.Info.Models[0].ID != "claude-fable-5-2" {
		t.Errorf("info = %+v", got.Info)
	}
	if got.Usage.WindowPercent != 65 || got.Usage.WeeklyPercent != 17 {
		t.Errorf("usage = %+v", got.Usage)
	}
	ran, _ := stub.ran.Load().(string)
	if !strings.HasPrefix(ran, "stdin-reached env-reached ") {
		t.Errorf("the command's stdin and environment did not arrive: %q", ran)
	}
	if entries, _ := os.ReadDir(h.cfg.SessionsDir()); len(entries) != 0 {
		t.Errorf("the check's scratch directory was not removed: %v", entries)
	}
}

// A CLI that cannot be asked is recorded on the account instead of failing
// silently, and what was known about the login stays.
func TestCheckAccountFailure(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	account := kinds[0].account
	stub := &stubCLI{err: usageprobe.ErrNoData}
	stubChecks(t, stub)

	got, err := h.m.CheckAccount(ctx, account)
	if !errors.Is(err, usageprobe.ErrNoData) {
		t.Fatalf("err = %v", err)
	}
	if got.ID != account || got.Info.Error == "" || got.Info.CheckedAt.IsZero() {
		t.Errorf("the failure must be on the account: %+v", got.Info)
	}
	if _, err := h.m.CheckAccount(ctx, "no-such-account"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown account: %v", err)
	}
}

// The plan of an Antigravity account is only told on a terminal.
func TestRunTerminal(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	run, err := h.m.runnerFor(h.account("claude-a"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := run.RunTerminal(context.Background(), []string{"/bin/sh", "-c", "test -t 0 && test -t 1 && echo on-a-terminal"}, nil)
	if err != nil || !strings.Contains(string(out), "on-a-terminal") {
		t.Fatalf("%q, %v", out, err)
	}
}

// Old numbers are read again before an account is chosen, those of accounts
// the session may not use, or whose numbers are new, are not.
func TestFreshUsageBeforePick(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	stubChecks(t, &stubCLI{usage: core.Usage{WindowPercent: 91, WeeklyPercent: 17, UpdatedAt: time.Now()}})
	set := func(age time.Duration) {
		h.accounts.mu.Lock()
		defer h.accounts.mu.Unlock()
		a := h.accounts.accounts["claude-a"]
		a.Usage = core.Usage{WindowPercent: 1, WeeklyPercent: 1, UpdatedAt: time.Now().Add(-age)}
		h.accounts.accounts["claude-a"] = a
	}
	start := func() float64 {
		h.start(core.StartSession{ProjectID: "p1", Prompt: "say:x"})
		return h.account("claude-a").Usage.WindowPercent
	}
	set(time.Hour)
	if got := start(); got != 1 {
		t.Errorf("with GALACTUS_ACCOUNT_CHECKS=manual nothing is asked: %v", got)
	}
	h.m.autoChecks = true
	set(time.Second)
	h.m.freshUsage(ctx, core.AgentClaude)
	if got := h.account("claude-a").Usage.WindowPercent; got != 1 {
		t.Errorf("numbers a second old were read again: %v", got)
	}
	set(time.Hour)
	h.m.freshUsage(core.WithAccountFilter(ctx, func(string) bool { return false }), core.AgentClaude)
	if got := h.account("claude-a").Usage.WindowPercent; got != 1 {
		t.Errorf("an account that may not be used was asked: %v", got)
	}
	if got := start(); got != 91 {
		t.Errorf("the usage of an hour ago was used: %v", got)
	}
}

// Before a session leaves a used-up account, the usage of the others is read
// again: one that had room an hour ago may be used up by now.
func TestFreshUsageBeforeMove(t *testing.T) {
	for _, left := range []bool{false, true} {
		t.Run(fmt.Sprintf("room=%v", left), func(t *testing.T) {
			h := newHarness(t, config.Sandbox{Disabled: true})
			week := time.Now().Add(72 * time.Hour)
			now := core.Usage{WindowPercent: 10, WeeklyPercent: 100, WeeklyResets: week, UpdatedAt: time.Now()}
			if left {
				now.WeeklyPercent = 30
			}
			stubChecks(t, &stubCLI{usage: now})
			s := h.start(core.StartSession{Prompt: "say:begun"})
			h.waitState(s.ID, core.SessionIdle)
			h.accounts.mu.Lock()
			b := h.accounts.accounts["claude-b"]
			b.Usage = core.Usage{WindowPercent: 5, WeeklyPercent: 5, WeeklyResets: week, UpdatedAt: time.Now().Add(-time.Hour)}
			h.accounts.accounts["claude-b"] = b
			h.accounts.mu.Unlock()
			h.m.autoChecks = true
			h.send(s.ID, "limit:100000")
			if left {
				h.waitEvent(s.ID, 0, core.EventState, "goes on with the Claude account")
				if got := h.waitState(s.ID, core.SessionIdle); got.AccountID != "claude-b" {
					t.Errorf("stayed: %+v", got)
				}
			} else {
				h.waitState(s.ID, core.SessionLimited)
				time.Sleep(10 * limitPoll)
				if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionLimited || got.AccountID != "claude-a" {
					t.Errorf("went to an account that is used up: %+v", got)
				}
				if got := h.account("claude-b").Usage.WeeklyPercent; got != 100 {
					t.Errorf("the usage of an hour ago was used: %v %%", got)
				}
			}
		})
	}
}

// shellCheck is a usage check that runs a script as the account's CLI.
type shellCheck string

func (s shellCheck) Probe(ctx context.Context, _ core.Account, run usageprobe.Runner) (core.Usage, error) {
	_, _, code, err := run.Run(ctx, []string{"/bin/sh", "-c", "cd ~/.gemini/antigravity-cli && " + string(s)}, nil, nil)
	if err == nil && code != 0 {
		err = fmt.Errorf("exit %d", code)
	}
	return core.Usage{UpdatedAt: time.Now()}, err
}

func shellChecks(t *testing.T, script string) {
	t.Helper()
	old := proberFor
	proberFor = func(core.AgentKind, string) (usageprobe.Prober, bool) { return shellCheck(script), true }
	t.Cleanup(func() { proberFor = old })
}
