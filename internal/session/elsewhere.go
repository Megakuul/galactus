package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// A session that waits at a usage limit while another account has room: what
// moves by itself is in limit.go (D141), the rest moves when the user says so.

const atLimitKey = "at-limit"

// AtLimit returns which providers' sessions move by themselves at a limit.
func (m *Manager) AtLimit(ctx context.Context) (core.AtLimit, error) {
	set := core.DefaultAtLimit
	b, err := m.deps.Store.KVGet(ctx, kvNamespace, atLimitKey)
	if errors.Is(err, core.ErrNotFound) {
		return set, nil
	}
	if err != nil {
		return core.AtLimit{}, err
	}
	if err := json.Unmarshal(b, &set); err != nil {
		return core.AtLimit{}, fmt.Errorf("session: stored settings for usage limits: %w", err)
	}
	return set, nil
}

// SetAtLimit stores the setting. Sessions that wait follow it within one
// look at the limits.
func (m *Manager) SetAtLimit(ctx context.Context, set core.AtLimit) error {
	b, err := json.Marshal(set)
	if err != nil {
		return err
	}
	return m.deps.Store.KVPut(ctx, kvNamespace, atLimitKey, b)
}

// FreeAccount returns the account with the most left that a session waiting at
// a limit could go on with, nil if there is none or nothing to go on with. It
// keeps to the accounts ctx is narrowed to, those of the session's user and
// those its project allows. Unlike Accounts.Pick it reserves nothing.
func (m *Manager) FreeAccount(ctx context.Context, sessionID string) (*core.FreeAccount, error) {
	s, err := m.deps.Store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if s.State != core.SessionLimited {
		return nil, nil
	}
	meta, err := m.loadMeta(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if meta.Pictures || !meta.LimitedMidTurn && len(m.loadQueue(ctx, sessionID)) == 0 {
		return nil, nil
	}
	p, err := m.deps.Projects.Get(ctx, s.ProjectID)
	if err != nil {
		return nil, err
	}
	if p.AccountID != "" { // tied to one account
		return nil, nil
	}
	accounts, err := m.deps.Accounts.List(ctx)
	if err != nil {
		return nil, err
	}
	accounts = slices.Clone(accounts)
	for i, a := range accounts {
		accounts[i] = a.For(s.Model)
	}
	now := time.Now()
	allow := core.AccountFilter(m.asUser(ctx, sessionID))
	can := slices.DeleteFunc(slices.Clone(accounts), func(a core.Account) bool {
		blocked, _ := a.Spendable(now).Blocked(now)
		return a.ID == s.AccountID || a.Provider != s.Agent || a.Disabled || a.NeedsLogin || blocked ||
			m.loginUnsure(a.ID) || allow != nil && !allow(a.ID)
	})
	if len(can) == 0 {
		return nil, nil
	}
	i, _ := core.ChooseAccount(can, now)
	a := can[i]
	out := &core.FreeAccount{ID: a.ID, Label: firstNonEmpty(a.Label, a.ID), Provider: a.Provider, Left: -1,
		ByItself: meta.autoResume() && !m.triedToLeave(s) && m.leavesLimit(ctx, s, s.LimitedUntil, now)}
	if u := a.Usage; (u.NoWindow || u.WindowPercent >= 0) && (u.NoWeekly || u.WeeklyPercent >= 0) {
		out.Left = math.Round(a.Spendable(now).Free(now))
	}
	return out, nil
}

// triedToLeave reports whether an automatic move of the session has just failed;
// until the next attempt it waits like any other.
func (m *Manager) triedToLeave(s core.Session) bool {
	r := m.lookup(s.ID)
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Since(r.left[s.AccountID]) < leaveAgain
}

// MoveOn lets a session that waits at a limit go on with another account at
// the user's word: the same session, conversation and queue. accountID is the
// account they were offered, "" for the one with the most left.
func (m *Manager) MoveOn(ctx context.Context, sessionID, accountID string) (core.Session, error) {
	r, err := m.active(ctx, sessionID)
	if err != nil {
		return core.Session{}, err
	}
	if r.session().State != core.SessionLimited {
		return core.Session{}, fmt.Errorf("session %s does not wait at a usage limit: %w", sessionID, core.ErrConflict)
	}
	// The usage may be old: ask before the work moves to a full account.
	r.freshAccounts()
	if accountID != "" {
		ctx = core.NarrowAccounts(ctx, func(id string) bool { return id == accountID })
	}
	free, err := m.FreeAccount(ctx, sessionID)
	if err != nil {
		return core.Session{}, err
	}
	if free == nil {
		return core.Session{}, fmt.Errorf("no other account has room for session %s now: %w", sessionID, core.ErrConflict)
	}
	to, err := m.deps.Accounts.Get(ctx, free.ID)
	if err != nil {
		return core.Session{}, err
	}
	if !r.leaveFor(core.Picked{Account: to, Why: "you moved the session here"}, "the session goes on with the "+accountName(to)+" at the user's request") {
		return core.Session{}, fmt.Errorf("session %s has gone on meanwhile: %w", sessionID, core.ErrConflict)
	}
	return r.session(), nil
}

// leaveFor continues a limited session on another account. The turn it starts
// makes the move (withLogin).
func (r *run) leaveFor(to core.Picked, detail string) bool {
	r.mu.Lock()
	if r.leave.ID != "" {
		r.mu.Unlock()
		return false // it is on its way already
	}
	r.leave = to
	r.mu.Unlock()
	if r.resumeLimited(true, detail) {
		return true
	}
	r.mu.Lock()
	r.leave = core.Picked{}
	r.mu.Unlock()
	return false
}
