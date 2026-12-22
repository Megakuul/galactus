package session

import (
	"context"
	"fmt"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
)

const limitContinuePrompt = "Your last turn was cut off because the account had used up its allowance. It is available again now. " +
	"Check where you stopped (the working tree may hold half-finished changes) and continue the work you were doing."

// limited records that the account's usage limit stopped a turn. The caller
// holds stateMu and has set hold.
func (r *run) limited(end agent.TurnEnd) {
	until := end.Limit.Until
	assumed := false
	if until.IsZero() || until.Before(time.Now()) {
		until, assumed = time.Now().Add(r.m.assumedLimit), true
	}
	r.mu.Lock()
	queued := 0
	for _, q := range r.queue {
		if !q.Auto {
			queued++
		}
	}
	r.meta.LimitedMidTurn = true
	auto := r.meta.autoResume()
	r.mu.Unlock()
	r.saveMeta()
	// Only what is known here: the percentages stay as the pool has them.
	r.reportUsage(core.Usage{WindowPercent: -1, WeeklyPercent: -1, LimitedUntil: until})

	detail := fmt.Sprintf("the %s account %q reached its usage limit: %s. ", r.s.Agent, firstNonEmpty(r.account.Label, r.account.ID), firstNonEmpty(end.Limit.Message, end.Message, "limit reached"))
	if assumed {
		detail += fmt.Sprintf("The CLI did not say when the limit lifts; assuming %s. ", until.Format(time.RFC3339))
	} else {
		detail += fmt.Sprintf("It lifts at %s. ", until.Format(time.RFC3339))
	}
	detail += "Nothing is switched automatically: "
	if auto {
		detail += "the session continues on this account by itself when the limit has lifted. Send a message to try earlier, or hand the session off to another account."
	} else {
		detail += "send a message to try again on this account, or hand the session off to another account."
	}
	if queued > 0 {
		detail += fmt.Sprintf(" %d queued message(s) are kept.", queued)
	}
	// The process cannot do anything useful now and only holds memory.
	r.stopProc(true)
	r.update(func(s *core.Session) { s.State, s.LimitedUntil = core.SessionLimited, until })
	r.note(detail, map[string]any{"auto_resume": auto})
}

// watchLimits continues sessions whose usage limit has lifted. It reads the
// Store rather than the runtimes so that it also covers sessions that were
// limited before galactusd was restarted.
func (m *Manager) watchLimits(poll time.Duration) {
	defer m.wg.Done()
	tick := time.NewTicker(poll)
	defer tick.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-tick.C:
		}
		sessions, err := m.deps.Store.ListSessions(context.Background(), "")
		if err != nil {
			continue
		}
		now := time.Now()
		for _, s := range sessions {
			if s.State != core.SessionLimited || s.LimitedUntil.IsZero() || now.Before(s.LimitedUntil) {
				continue
			}
			meta, err := m.loadMeta(context.Background(), s.ID)
			if err != nil || !meta.autoResume() {
				continue
			}
			r, err := m.active(context.Background(), s.ID)
			if err != nil {
				continue // shutting down, or the session cannot run; it stays limited
			}
			r.resumeAfterLimit()
		}
	}
}

// resumeAfterLimit continues a session on the same account after its limit
// lifted: the turn that was cut off is picked up with a short prompt, and
// the queued messages follow. No account is ever switched here.
func (r *run) resumeAfterLimit() {
	r.stateMu.Lock()
	r.mu.Lock()
	ok := !r.closed && r.hold && r.turn == nil && r.s.State == core.SessionLimited && r.meta.autoResume() &&
		!r.s.LimitedUntil.IsZero() && !time.Now().Before(r.s.LimitedUntil)
	midTurn := r.meta.LimitedMidTurn
	if ok {
		r.hold = false
		r.meta.LimitedMidTurn = false
	}
	queued := len(r.queue)
	r.mu.Unlock()
	r.stateMu.Unlock()
	if !ok {
		return
	}
	r.saveMeta()
	r.note(fmt.Sprintf("the usage limit of the %s account %q has lifted; the session continues automatically on the same account", r.s.Agent, firstNonEmpty(r.account.Label, r.account.ID)),
		map[string]any{"auto_resume": true, "resumed": true})
	if midTurn {
		if _, err := r.enqueue(message{Text: limitContinuePrompt, Auto: true}, true); err != nil {
			r.m.log.Warn("session: cannot continue after the usage limit", "session", r.id, "err", err)
		}
		return
	}
	if queued > 0 {
		r.stateMu.Lock()
		r.setState(core.SessionRunning, "")
		r.stateMu.Unlock()
		r.kick()
		return
	}
	r.stateMu.Lock()
	r.setState(core.SessionIdle, "")
	r.stateMu.Unlock()
}

// SetAutoResume turns the automatic continuation after a usage limit on or
// off for one session. It is on by default.
func (m *Manager) SetAutoResume(ctx context.Context, sessionID string, on bool) error {
	if r := m.lookup(sessionID); r != nil {
		<-r.ready
		if r.err == nil {
			r.mu.Lock()
			r.meta.AutoResume = &on
			r.mu.Unlock()
			r.saveMeta()
			r.note(map[bool]string{true: "automatic continuation after a usage limit is on", false: "automatic continuation after a usage limit is off"}[on],
				map[string]any{"auto_resume": on})
			return nil
		}
	}
	if _, err := m.deps.Store.GetSession(ctx, sessionID); err != nil {
		return err
	}
	meta, err := m.loadMeta(ctx, sessionID)
	if err != nil {
		return err
	}
	meta.AutoResume = &on
	return m.saveMeta(ctx, sessionID, meta)
}

// AutoResume reports the session's auto_resume flag.
func (m *Manager) AutoResume(ctx context.Context, sessionID string) (bool, error) {
	if r := m.lookup(sessionID); r != nil {
		<-r.ready
		if r.err == nil {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.meta.autoResume(), nil
		}
	}
	if _, err := m.deps.Store.GetSession(ctx, sessionID); err != nil {
		return false, err
	}
	meta, err := m.loadMeta(ctx, sessionID)
	return meta.autoResume(), err
}
