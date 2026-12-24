package session

import (
	"context"
	"encoding/json"
	"fmt"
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

// windowRetry is how long a failed start waits for the next try.
const windowRetry = 30 * time.Minute

// windowStarterFor lets tests replace the CLI's request.
var windowStarterFor = usageprobe.WindowStarterFor

// windowRecord is stored per account ("window/<id>"), so that a restart of
// galactusd does not send another request.
type windowRecord struct {
	At time.Time `json:"at"`
	OK bool      `json:"ok"`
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

// windowDue says whether the account's next window is to be started at now.
func windowDue(a core.Account, last windowRecord, now time.Time) bool {
	if !a.KeepWindow || a.Disabled || a.NeedsLogin || !a.Info.LoggedIn || a.Usage.NoWindow {
		return false
	}
	// Nothing may be started while nothing can be used: the week is gone,
	// or the provider said no.
	if blocked, _ := a.Spendable(now).Blocked(now); blocked || a.Usage.WindowResets.After(now) {
		return false
	}
	// The usage does not show a running window. Right after a start it may
	// not do so yet, so the start itself counts for the window's length.
	if last.OK {
		return now.Sub(last.At) >= usageprobe.WindowLength
	}
	return now.Sub(last.At) >= windowRetry
}

// keepWindow starts the account's next window when it is due.
func (m *Manager) keepWindow(ctx context.Context, a core.Account) {
	if !a.KeepWindow {
		return
	}
	var last windowRecord
	if b, err := m.deps.Store.KVGet(ctx, kvNamespace, "window/"+a.ID); err == nil {
		_ = json.Unmarshal(b, &last)
	}
	now := time.Now()
	if !windowDue(a, last, now) || m.accountBusy(a.ID) {
		return
	}
	if _, ok := windowStarterFor(a.Provider, ""); !ok {
		return
	}
	err := m.askAccount(ctx, a, func(a core.Account, run *accountRunner) error {
		starter, _ := windowStarterFor(a.Provider, run.bin)
		return starter.StartWindow(ctx, a, run)
	})
	if ctx.Err() != nil {
		return
	}
	b, _ := json.Marshal(windowRecord{At: now, OK: err == nil})
	if perr := m.deps.Store.KVPut(ctx, kvNamespace, "window/"+a.ID, b); perr != nil {
		m.log.Error("session: cannot store when a usage window was started", "account", a.ID, "err", perr)
	}
	if err != nil {
		m.log.Warn("session: starting a usage window failed", "account", a.ID, "err", err)
		return
	}
	m.log.Info("session: started the account's next usage window", "account", a.ID)
	_ = m.checkUsage(ctx, a)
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
