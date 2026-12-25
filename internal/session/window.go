package session

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/usageprobe"
)

// Keeping an account's usage windows running (core.Account.KeepWindow).
//
// A 5-hour window starts with the first request after the last one ended. An
// account that rests until the evening starts its window then, and a long
// job runs into the limit with the whole wait ahead. Started right after the
// last one, the window is well under way by the time the account is needed,
// and its reset comes that much sooner.
//
// Accounts of one provider stand in for each other, so their windows are
// spread: with two of them one resets every two and a half hours, instead of
// both at once (windowStart).

const (
	// windowRetry is how long a failed start waits for the next try.
	windowRetry = 30 * time.Minute
	// windowSettle is how long after a start the usage is read again if it
	// did not show the window at once, windowReads how often.
	windowSettle = 2 * time.Minute
	windowReads  = 3
	// windowUsageAge: older usage is read again before a start. The owner may
	// have started a window elsewhere.
	windowUsageAge = 5 * time.Minute
	// windowPlanAge is how long after its time a held back start still counts
	// as planned.
	windowPlanAge = time.Hour
)

// windowStarterFor lets tests replace the CLI's request.
var windowStarterFor = usageprobe.WindowStarterFor

// windowRecord is stored per account ("window/<id>"), so that a restart of
// galactusd does not send another request.
type windowRecord struct {
	At time.Time `json:"at"`
	OK bool      `json:"ok"`
	// Seen: the provider's numbers showed the window afterwards. Reads is how
	// often they were looked at for it since.
	Seen  bool `json:"seen,omitempty"`
	Reads int  `json:"reads,omitempty"`
}

// SetKeepWindow turns the keeping of an account's windows on or off.
func (m *Manager) SetKeepWindow(ctx context.Context, accountID string, on bool) error {
	a, err := m.deps.Accounts.Get(ctx, accountID)
	if err != nil {
		return err
	}
	if _, ok := windowStarterFor(a.Provider, ""); on && !ok {
		return fmt.Errorf("%w: Galactus cannot start usage windows for %s accounts", core.ErrInvalid, a.Provider)
	}
	if on && !m.autoChecks {
		return fmt.Errorf("%w: GALACTUS_ACCOUNT_CHECKS=manual keeps Galactus from asking a provider for anything by itself", core.ErrConflict)
	}
	return m.deps.Accounts.SetKeepWindow(ctx, accountID, on)
}

// windowDue says whether the account has no window running at now and may be
// given one.
func windowDue(a core.Account, last windowRecord, now time.Time) bool {
	if !a.KeepWindow || a.Disabled || a.NeedsLogin || !a.Info.LoggedIn || a.Usage.NoWindow {
		return false
	}
	// Nothing may be started while nothing can be used: the week is gone,
	// or the provider said no.
	if blocked, _ := a.Spendable(now).Blocked(now); blocked || usageprobe.WindowRunning(a.Usage, now) {
		return false
	}
	switch {
	case !last.OK:
		return now.Sub(last.At) >= windowRetry
	case !last.Seen:
		// The usage does not show the window that was started, so the start
		// itself counts for the window's length.
		return now.Sub(last.At) >= usageprobe.WindowLength
	}
	return true
}

// windowStart says when the account's next window is to start, now or later,
// so that the resets of the provider's accounts are spread over the five
// hours. A start that would reset close to another account's reset is put into
// the middle of the widest gap between them. An account that is needed
// meanwhile is not held back: its first turn starts the window.
// ends says when an account's window ends, zero if none runs.
func windowStart(a core.Account, all []core.Account, ends func(core.Account) time.Time, now time.Time) time.Time {
	const length = usageprobe.WindowLength
	// at are the moments of the next five hours at which a start would reset
	// together with another account.
	var at []time.Duration
	for _, o := range all {
		if o.ID == a.ID || o.Provider != a.Provider || o.Disabled || o.NeedsLogin || o.Usage.NoWindow {
			continue
		}
		end := ends(o)
		if !end.After(now) {
			continue
		}
		// With its week used up its window brings nobody anything.
		if blocked, until := o.Spendable(now).Blocked(now); blocked && until.After(end.Add(time.Minute)) {
			continue
		}
		at = append(at, end.Sub(now)%length)
	}
	if len(at) == 0 {
		return now
	}
	if next := a.Usage.WindowNext; next.After(now.Add(-windowPlanAge)) {
		if next.After(now) {
			return next
		}
		return now
	}
	slices.Sort(at)
	nearest := min(at[0], length-at[len(at)-1])
	if nearest >= length/time.Duration(2*(len(at)+1)) {
		return now
	}
	var from, gap time.Duration
	for i, d := range at {
		next := at[0] + length
		if i+1 < len(at) {
			next = at[i+1]
		}
		if next-d > gap {
			from, gap = d, next-d
		}
	}
	return now.Add((from + gap/2) % length)
}

// windowEnds says when the account's window ends, or the one that is held back
// for it, zero if there is neither. For some minutes after its first request a
// window may not show in the usage: one that Galactus has started counts until
// the numbers have been read often enough without it, and a turn at work has
// started one.
func (m *Manager) windowEnds(ctx context.Context, a core.Account, now time.Time) time.Time {
	if usageprobe.WindowRunning(a.Usage, now) {
		return a.Usage.WindowResets
	}
	if last := m.lastWindow(ctx, a.ID); last.OK && !last.Seen && last.Reads < windowReads {
		if end := last.At.Add(usageprobe.WindowLength); end.After(now) {
			return end
		}
	}
	if m.accountBusy(a.ID) {
		return now.Add(usageprobe.WindowLength)
	}
	// One that is held back has its place already, so that a third account
	// does not get the same.
	if next := a.Usage.WindowNext; a.KeepWindow && next.After(now) {
		return next.Add(usageprobe.WindowLength)
	}
	return time.Time{}
}

func (m *Manager) lastWindow(ctx context.Context, accountID string) (last windowRecord) {
	if b, err := m.deps.Store.KVGet(ctx, kvNamespace, "window/"+accountID); err == nil {
		_ = json.Unmarshal(b, &last)
	}
	return last
}

// keepWindow starts the account's next window when it is due, and looks
// whether the last one it started really runs.
func (m *Manager) keepWindow(ctx context.Context, a core.Account) {
	if !a.KeepWindow {
		return
	}
	last := m.lastWindow(ctx, a.ID)
	now := time.Now()
	if last.OK && !last.Seen && last.Reads < windowReads && now.Sub(last.At) < usageprobe.WindowLength {
		if now.Sub(last.At) >= time.Duration(last.Reads+1)*windowSettle {
			last.Reads++
			m.confirmWindow(ctx, a, last)
		}
		return
	}
	if !windowDue(a, last, now) || m.accountBusy(a.ID) {
		return
	}
	if _, ok := windowStarterFor(a.Provider, ""); !ok {
		return
	}
	all, err := m.deps.Accounts.List(ctx)
	if err != nil {
		return
	}
	held := func() bool {
		at := windowStart(a, all, func(o core.Account) time.Time { return m.windowEnds(ctx, o, now) }, now)
		if at.After(now) && !at.Equal(a.Usage.WindowNext) {
			m.reportWindow(ctx, a, core.Usage{WindowNext: at})
			m.log.Info("session: holding back the account's next usage window", "account", a.ID, "until", at)
		}
		return at.After(now)
	}
	if held() {
		return
	}
	if now.Sub(a.Usage.UpdatedAt) >= windowUsageAge && m.checkUsage(ctx, a) == nil {
		if a, err = m.deps.Accounts.Get(ctx, a.ID); err != nil || !windowDue(a, last, now) || held() {
			return
		}
	}
	err = m.askAccount(ctx, a, func(a core.Account, run *accountRunner) error {
		starter, _ := windowStarterFor(a.Provider, run.bin)
		return starter.StartWindow(ctx, a, run)
	})
	if ctx.Err() != nil {
		return
	}
	last = windowRecord{At: now, OK: err == nil}
	m.storeWindow(ctx, a, last)
	if err != nil {
		m.log.Warn("session: starting a usage window failed", "account", a.ID, "err", err)
		m.reportWindow(ctx, a, core.Usage{WindowProblem: "The request that starts the window failed. Galactus tries again every half hour."})
		return
	}
	m.log.Info("session: started the account's next usage window", "account", a.ID)
	m.confirmWindow(ctx, a, last)
}

// confirmWindow reads the usage after a start and records whether the
// provider shows the window.
func (m *Manager) confirmWindow(ctx context.Context, a core.Account, last windowRecord) {
	_ = m.checkUsage(ctx, a)
	a, err := m.deps.Accounts.Get(ctx, a.ID)
	if err != nil || ctx.Err() != nil {
		return
	}
	last.Seen = a.Usage.UpdatedAt.After(last.At) && usageprobe.WindowRunning(a.Usage, time.Now())
	m.storeWindow(ctx, a, last)
	switch {
	case last.Seen:
		m.log.Info("session: the usage window runs", "account", a.ID, "started", last.At, "resets", a.Usage.WindowResets)
		m.reportWindow(ctx, a, core.Usage{WindowStarted: last.At})
	case last.Reads >= windowReads:
		m.log.Warn("session: the usage shows no window after the start of one", "account", a.ID, "started", last.At)
		m.reportWindow(ctx, a, core.Usage{WindowProblem: "Galactus sent the request that starts the window, but the provider's numbers do not show one."})
	}
}

func (m *Manager) storeWindow(ctx context.Context, a core.Account, rec windowRecord) {
	b, _ := json.Marshal(rec)
	if err := m.deps.Store.KVPut(ctx, kvNamespace, "window/"+a.ID, b); err != nil {
		m.log.Error("session: cannot store when a usage window was started", "account", a.ID, "err", err)
	}
}

// reportWindow stores what became of a start beside the usage, whose age it
// leaves as it is.
func (m *Manager) reportWindow(ctx context.Context, a core.Account, u core.Usage) {
	u.WindowPercent, u.WeeklyPercent, u.UpdatedAt = -1, -1, a.Usage.UpdatedAt
	if err := m.deps.Accounts.ReportUsage(ctx, a.ID, u); err != nil {
		m.log.Error("session: cannot store the state of a usage window", "account", a.ID, "err", err)
	}
}

// accountBusy says whether a turn is running on the account: its requests
// start the window anyway.
func (m *Manager) accountBusy(accountID string) bool {
	m.mu.Lock()
	runs := make([]*run, 0, len(m.runs))
	for _, r := range m.runs {
		runs = append(runs, r)
	}
	m.mu.Unlock()
	for _, r := range runs {
		r.mu.Lock()
		busy := r.s.AccountID == accountID && (r.turn != nil || r.selfTurn)
		r.mu.Unlock()
		if busy {
			return true
		}
	}
	return false
}
