package session

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
)

const limitContinuePrompt = "Your last turn was cut off because the account had used up its allowance. It is available again now. " +
	"Check where you stopped (the working tree may hold half-finished changes) and continue the work you were doing.\n"

// limited records that the account's usage limit stopped a turn. The caller
// holds stateMu and has set hold.
func (r *run) limited(end agent.TurnEnd) {
	until, source := r.limitLifts(end)
	// Only what is known here: the percentages stay as the pool has them.
	r.reportLimit(end.Limit.Model, until)

	whose := "its usage limit"
	if u := r.limitReport(end.Limit.Model, until); len(u.Models) > 0 {
		whose = "its usage limit for " + u.Models[0].Name
	}
	detail := fmt.Sprintf("the %s account %q reached %s: %s. ", r.s.Agent, firstNonEmpty(r.acct().Label, r.acct().ID), whose, firstNonEmpty(end.Limit.Message, end.Message, "limit reached"))
	switch source {
	case liftAssumed:
		detail += fmt.Sprintf("Neither the CLI nor the account's usage says when the limit lifts; trying again at %s. ", until.Format(time.RFC3339))
	case liftUsage:
		detail += fmt.Sprintf("By the account's usage it lifts at %s. ", until.Format(time.RFC3339))
	default:
		detail += fmt.Sprintf("It lifts at %s. ", until.Format(time.RFC3339))
	}
	r.waitLimited(until, detail)
}

// waitLimited puts the session to waiting for a limit that is on the
// account's record. The caller holds stateMu and has set hold.
func (r *run) waitLimited(until time.Time, detail string) {
	r.mu.Lock()
	queued := 0
	for _, q := range r.queue {
		if !q.Auto {
			queued++
		}
	}
	r.meta.LimitedMidTurn, r.meta.HeadroomHeld = true, false
	auto := r.meta.autoResume()
	r.mu.Unlock()
	r.saveMeta()
	detail += "Nothing is switched automatically: "
	if auto && r.m.leavesLimit(context.Background(), r.session(), until, time.Now()) {
		detail = strings.TrimSuffix(detail, "Nothing is switched automatically: ") +
			"The session goes on with another Claude account as soon as one has room, else on this one when the limit has lifted. Messages sent until then wait for it."
	} else if auto {
		detail += "the session continues on this account by itself when the limit has lifted. Messages sent until then wait for it; hand the session off to another account to go on now."
	} else {
		detail += "send a message to have it delivered when the limit has lifted, or hand the session off to another account."
	}
	if queued > 0 {
		detail += fmt.Sprintf(" %d queued message(s) are kept.", queued)
	}
	// The process cannot do anything useful now and only holds memory.
	r.stopProc(true)
	r.update(func(s *core.Session) { s.State, s.LimitedUntil = core.SessionLimited, until })
	r.note(detail, map[string]any{"auto_resume": auto})
}

// How limitLifts knows its answer.
const (
	liftCLI     = "cli"     // the CLI named the time
	liftUsage   = "usage"   // the account's usage has it
	liftAssumed = "assumed" // nobody knows; one of limitSteps
)

// nearlyFull is the percentage from which a period may be the one that ran
// out although it does not say 100: usage reports lag behind.
const nearlyFull = 90

// limitLifts says when the limit a turn ran into lifts: by the CLI's own
// word, else by what the account's usage says, else after a wait that grows
// with every limit in a row. It counts the limit.
func (r *run) limitLifts(end agent.TurnEnd) (time.Time, string) {
	r.mu.Lock()
	n := r.meta.Limits
	r.meta.Limits++
	r.mu.Unlock()
	return r.m.limitLifts(r.acct().ID, r.session().Model, end.Limit.Until, n)
}

// limitReport is what a limit that this session has run into says about its
// account; limit is the model the CLI named with it.
func (r *run) limitReport(limit string, until time.Time) core.Usage {
	a, err := r.accountNow()
	if err != nil {
		a = r.acct()
	}
	return a.LimitReport(r.session().Model, limit, until)
}

func (r *run) reportLimit(limit string, until time.Time) { r.reportUsage(r.limitReport(limit, until)) }

// reportLimit is run.reportLimit for work outside of a session, on model.
func (m *Manager) reportLimit(ctx context.Context, account core.Account, model string, limit *agent.Limit) error {
	until, _ := m.limitLifts(account.ID, model, limit.Until, 0)
	ctx = context.WithoutCancel(ctx)
	if a, err := m.deps.Accounts.Get(ctx, account.ID); err == nil {
		account = a
	}
	return m.deps.Accounts.ReportUsage(ctx, account.ID, account.LimitReport(model, limit.Model, until))
}

// limitLifts answers for an account that ran into a limit the CLI says lifts
// at until (zero: it does not say), after n limits in a row before this one.
func (m *Manager) limitLifts(accountID, model string, until time.Time, n int) (time.Time, string) {
	now := time.Now()
	if until.After(now) {
		return until, liftCLI
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if a, err := m.deps.Accounts.Get(ctx, accountID); err == nil {
		if t := usageLifts(a.For(model).Usage, now); !t.IsZero() {
			return t, liftUsage
		}
	}
	steps := m.limitSteps
	return now.Add(steps[min(n, len(steps)-1)]), liftAssumed
}

// usageLifts reads from an account's usage when a limit it just ran into
// lifts; zero when the usage does not tell.
func usageLifts(u core.Usage, now time.Time) time.Time {
	if blocked, until := u.Blocked(now); blocked {
		return until
	}
	window := u.WindowPercent >= nearlyFull && u.WindowResets.After(now)
	week := u.WeeklyPercent >= nearlyFull && u.WeeklyResets.After(now)
	switch {
	case window && (!week || u.WindowPercent >= u.WeeklyPercent):
		return u.WindowResets
	case week:
		return u.WeeklyResets
	}
	return time.Time{}
}

// limits is what is known about accounts whose limit has just lifted. After
// a limit one session per account, and per limit of a model
// (core.Account.LimitGroup), goes first; the others follow once it has shown
// that the account works, so a limit that is still there costs one
// request and not one per session.
type limits struct {
	mu sync.Mutex
	// proving is the session that went first, per limit group.
	proving map[string]proof
	// lifted is when a limit group was last seen to work.
	lifted map[string]time.Time
}

type proof struct {
	session string
	since   time.Time
}

// proved takes in what the session that went first found out: worked says
// that the account answered. Of any other session it changes nothing.
func (m *Manager) proved(sessionID string, worked bool) {
	m.limits.mu.Lock()
	defer m.limits.mu.Unlock()
	for group, p := range m.limits.proving {
		if p.session != sessionID {
			continue
		}
		delete(m.limits.proving, group)
		if worked {
			m.limits.lifted[group] = time.Now()
		}
	}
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
		m.continueLimited(time.Now())
		m.guardHeadroom(time.Now())
		m.continueLoggedOut(time.Now())
	}
}

func (m *Manager) continueLimited(now time.Time) {
	ctx := context.Background()
	sessions, err := m.deps.Store.ListSessions(ctx, "")
	if err != nil {
		return
	}
	due, metas := map[string][]core.Session{}, map[string]sessionMeta{}
	for _, s := range sessions {
		if s.State != core.SessionLimited || s.LimitedUntil.IsZero() {
			continue
		}
		meta, err := m.loadMeta(ctx, s.ID)
		if err != nil {
			continue
		}
		if meta.autoResume() && m.leavesLimit(ctx, s, s.LimitedUntil, now) && m.leaveLimit(ctx, s) {
			continue
		}
		if now.Before(s.LimitedUntil) {
			if meta.HeadroomHeld && !m.headroomFreed(ctx, s, meta, now) || !meta.HeadroomHeld && !m.limitGone(ctx, s, now) {
				continue
			}
			s.LimitedUntil = now
		}
		if meta.autoResume() || meta.LimitMessage {
			metas[s.ID] = meta
			due[s.AccountID] = append(due[s.AccountID], s)
		}
	}
	for accountID, list := range due {
		// The one that has waited longest goes first.
		slices.SortFunc(list, func(a, b core.Session) int {
			return cmp.Or(a.UpdatedAt.Compare(b.UpdatedAt), cmp.Compare(a.ID, b.ID))
		})
		acct, accErr := m.deps.Accounts.Get(ctx, accountID)
		for _, s := range list {
			a, group := acct.For(s.Model), acct.LimitGroup(s.Model)
			var blockedUntil time.Time
			headroom := false
			if accErr == nil {
				_, blockedUntil = a.Usage.Blocked(now)
				if t := metas[s.ID].headroomUntil(a, now); t.After(blockedUntil) {
					blockedUntil, headroom = t, true
				}
			}
			if blockedUntil.IsZero() && !m.mayTry(group, s, now) {
				continue
			}
			r, err := m.active(ctx, s.ID)
			if err != nil {
				m.proved(s.ID, false)
				continue // shutting down, or the session cannot run; it stays limited
			}
			if !blockedUntil.IsZero() {
				// Another session ran into a limit meanwhile, or the week
				// is used up as well.
				r.postpone(blockedUntil, headroom)
				continue
			}
			if !r.resumeAfterLimit(false) {
				m.proved(s.ID, false) // it had nothing to do
			}
		}
	}
}

// accountWorked takes a limit off the account's record that a turn begun at
// since has disproved, so that nothing waits for a reset that does not matter
// any more.
func (m *Manager) accountWorked(accountID, model string, since time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a, err := m.deps.Accounts.Get(ctx, accountID)
	if err != nil {
		return
	}
	over := func(until, at time.Time) bool { return !until.IsZero() && at.Before(since) }
	if !over(a.Usage.LimitedUntil, a.Usage.LimitedAt) && !slices.ContainsFunc(a.Usage.Models, func(l core.ModelLimit) bool {
		return a.HasLimit(model, l) && over(l.LimitedUntil, l.LimitedAt)
	}) {
		return
	}
	if err := m.deps.Accounts.ReportUsage(ctx, accountID, core.Usage{WindowPercent: -1, WeeklyPercent: -1, WorkedSince: since, WorkedModel: model, UpdatedAt: a.Usage.UpdatedAt}); err != nil {
		m.log.Warn("session: cannot take a limit off an account", "account", accountID, "err", err)
	}
}

// longLimit is the wait above which a session moves to another account of its
// user instead: the week is used up, not only the 5-hour window. The owner
// chose it, and only for Claude (D141); core.AtLimit turns it off.
const longLimit = 5 * time.Hour

// leaveAgain is how long a session waits before it tries to move once more,
// if the last attempt left it where it was.
const leaveAgain = 15 * time.Minute

func (m *Manager) leavesLimit(ctx context.Context, s core.Session, until, now time.Time) bool {
	if until.Sub(now) <= longLimit {
		return false
	}
	if set, err := m.AtLimit(ctx); err != nil || !set.Moves(s.Agent) {
		return false
	}
	p, err := m.deps.Projects.Get(ctx, s.ProjectID)
	return err == nil && p.AccountID == "" // a project can be tied to one account
}

// leaveLimit lets a limited session go on with another account, if there is
// one that has room.
func (m *Manager) leaveLimit(ctx context.Context, s core.Session) bool {
	r, err := m.active(ctx, s.ID)
	if err != nil {
		return false
	}
	r.mu.Lock()
	soon := time.Since(r.left[s.AccountID]) < leaveAgain
	r.mu.Unlock()
	if soon {
		return false
	}
	r.freshAccounts()
	to, err := r.otherAccount(map[string]bool{s.AccountID: true})
	if err != nil {
		return false
	}
	why := "is at its usage limit"
	r.mu.Lock()
	if r.meta.HeadroomHeld {
		why = "has only left what its owner keeps free"
	}
	if r.left == nil {
		r.left = map[string]time.Time{}
	}
	r.left[s.AccountID] = time.Now()
	r.mu.Unlock()
	return r.leaveFor(to, fmt.Sprintf("the %s %s until %s, which is long; the session goes on with the %s", accountName(r.acct()), why,
		s.LimitedUntil.Format(time.RFC3339), accountName(to.Account)))
}

// limitGone reports whether a session that waits for a limit need not wait any
// longer, because its account can be used again before the time that was named.
func (m *Manager) limitGone(ctx context.Context, s core.Session, now time.Time) bool {
	a, err := m.deps.Accounts.Get(ctx, s.AccountID)
	if err != nil {
		return false
	}
	if blocked, _ := a.For(s.Model).Spendable(now).Blocked(now); blocked {
		return false
	}
	r, err := m.active(ctx, s.ID)
	if err != nil {
		return false
	}
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.mu.Lock()
	ok := !r.closed && r.turn == nil && r.s.State == core.SessionLimited
	r.mu.Unlock()
	if ok {
		r.update(func(s *core.Session) { s.LimitedUntil = now })
	}
	return ok
}

// mayTry says whether a session whose limit has passed may try now:
// when the account has been seen to work since, or when nobody else is
// trying; it is then the one that goes first.
func (m *Manager) mayTry(group string, s core.Session, now time.Time) bool {
	m.limits.mu.Lock()
	defer m.limits.mu.Unlock()
	if m.limits.lifted[group].After(s.LimitedUntil) {
		return true
	}
	p, trying := m.limits.proving[group]
	if trying && now.Sub(p.since) < m.proveTimeout {
		return false
	}
	m.limits.proving[group] = proof{session: s.ID, since: now}
	return true
}

// postpone moves the time a limited session waits for. headroom: it is what
// the account's owner keeps free that it has to wait for.
func (r *run) postpone(until time.Time, headroom bool) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.mu.Lock()
	ok := !r.closed && r.turn == nil && r.s.State == core.SessionLimited && r.s.LimitedUntil.Before(until)
	if ok {
		r.meta.HeadroomHeld = headroom
	}
	r.mu.Unlock()
	if !ok {
		return
	}
	r.saveMeta()
	r.update(func(s *core.Session) { s.LimitedUntil = until })
	why := "the account is at a usage limit"
	if headroom {
		why = "the account has only left what its owner keeps free"
	}
	r.note(fmt.Sprintf("%s until %s; the session waits until then", why, until.Format(time.RFC3339)),
		map[string]any{"auto_resume": true})
}

// resumeAfterLimit continues a session on the same account after its limit
// lifted: the turn that was cut off is picked up with a short prompt, and
// the queued messages follow. No account is switched here (leaveFor does). It reports
// whether the agent has something to do now. insist is the user's "try now",
// whatever the time and the session's settings say.
func (r *run) resumeAfterLimit(insist bool) bool {
	detail := fmt.Sprintf("the usage limit of the %s account %q has lifted; the session continues automatically on the same account", r.s.Agent, firstNonEmpty(r.acct().Label, r.acct().ID))
	if insist {
		r.useHeadroom()
		detail = fmt.Sprintf("trying the %s account %q again at the user's request", r.s.Agent, firstNonEmpty(r.acct().Label, r.acct().ID))
	}
	return r.resumeLimited(insist, detail)
}

func (r *run) resumeLimited(insist bool, detail string) bool {
	r.stateMu.Lock()
	r.mu.Lock()
	ok := !r.closed && r.hold && r.turn == nil && r.s.State == core.SessionLimited && (insist ||
		(r.meta.autoResume() || r.meta.LimitMessage) && !r.s.LimitedUntil.IsZero() && !time.Now().Before(r.s.LimitedUntil))
	// With the automatic continuation off, the user's message alone says
	// what comes next.
	midTurn := r.meta.LimitedMidTurn && (insist || r.meta.autoResume())
	if ok {
		r.hold = false
		r.meta.LimitedMidTurn, r.meta.LimitMessage, r.meta.HeadroomHeld = false, false, false
	}
	queued := len(r.queue)
	r.mu.Unlock()
	r.stateMu.Unlock()
	if !ok {
		return false
	}
	r.saveMeta()
	r.note(detail, map[string]any{"resumed": true})
	if midTurn {
		if _, err := r.enqueue(message{Text: limitContinuePrompt + r.lostAgents(), Auto: true}, true); err != nil {
			r.m.log.Warn("session: cannot continue after the usage limit", "session", r.id, "err", err)
			return false
		}
		return true
	}
	if queued > 0 {
		r.stateMu.Lock()
		r.setState(core.SessionRunning, "")
		r.stateMu.Unlock()
		r.kick()
		return true
	}
	r.stateMu.Lock()
	r.setState(core.SessionIdle, "")
	r.stateMu.Unlock()
	return false
}

// holdForAccount puts a session at rest into the limited state when its
// account has reported a hard limit that has not lifted yet.
func (r *run) holdForAccount() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a, err := r.m.deps.Accounts.Get(ctx, r.acct().ID)
	a = a.For(r.session().Model)
	if err != nil || a.NeedsLogin { // the turn moves to another account
		return
	}
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.mu.Lock()
	now := time.Now()
	until := r.meta.waitsUntil(a, now)
	headroom := !until.IsZero() && until.After(a.Usage.LimitedUntil)
	rest := !until.IsZero() && !r.closed && !r.attached && !r.moving && r.turn == nil && !r.selfTurn && len(r.tasks) == 0 && len(r.queue) == 0 &&
		r.meta.Pause == nil && (r.s.State == core.SessionIdle || r.s.State == core.SessionFailed)
	if rest {
		r.hold = true
		r.meta.LimitedMidTurn, r.meta.HeadroomHeld = false, headroom
	}
	r.mu.Unlock()
	if !rest {
		return
	}
	r.saveMeta()
	r.update(func(s *core.Session) { s.State, s.LimitedUntil = core.SessionLimited, until })
	if headroom {
		r.note(headroomDetail(a, until)+" The session starts working then, or when you choose to go on now.", nil)
		return
	}
	r.note(fmt.Sprintf("the %s account %q is at its usage limit until %s; the session starts working when it has lifted", r.s.Agent,
		firstNonEmpty(a.Label, a.ID), until.Format(time.RFC3339)), nil)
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
