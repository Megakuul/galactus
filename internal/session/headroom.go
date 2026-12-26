package session

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// What an account's owner keeps free (core.Account.Headroom). A session that
// comes to it stops like at a usage limit and continues after the reset. The
// user can let one session go on: SendNow and "try now" spend the headroom of
// the limits that are in the way, until these reset.

// sameReset: reports of one reset differ by rounding.
const sameReset = 5 * time.Minute

// headroomUntil says until when the session has to leave the account's
// headroom alone, zero if it may work.
func (meta sessionMeta) headroomUntil(a core.Account, now time.Time) time.Time {
	var until time.Time
next:
	for _, t := range a.HeadroomResets(now) {
		for _, used := range meta.HeadroomUsed {
			if t.Sub(used).Abs() < sameReset {
				continue next
			}
		}
		if t.After(until) {
			until = t
		}
	}
	return until
}

// waitsUntil says until when a message for the account waits: the limit the
// provider reported or the headroom, whichever is later; zero for neither.
func (meta sessionMeta) waitsUntil(a core.Account, now time.Time) time.Time {
	until := meta.headroomUntil(a, now)
	if t := a.Usage.LimitedUntil; t.After(now) && t.After(until) {
		until = t
	}
	return until
}

func headroomDetail(a core.Account, until time.Time) string {
	return fmt.Sprintf("the %s account %q has only the %d %% left that its owner keeps free, until %s.",
		a.Provider, firstNonEmpty(a.Label, a.ID), a.Headroom, until.Format(time.RFC3339))
}

func (r *run) accountNow() (core.Account, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return r.m.deps.Accounts.Get(ctx, r.acct().ID)
}

// accountForModel is accountNow with the limits of the session's model.
func (r *run) accountForModel() (core.Account, error) {
	a, err := r.accountNow()
	return a.For(r.session().Model), err
}

// useHeadroom records that the user wants this session to go on although only
// the headroom is left.
func (r *run) useHeadroom() {
	a, err := r.accountForModel()
	if err != nil {
		return
	}
	resets := a.HeadroomResets(time.Now())
	if len(resets) == 0 {
		return
	}
	r.mu.Lock()
	r.meta.HeadroomUsed = resets
	r.saveMetaLocked()
	r.mu.Unlock()
}

// guardHeadroom stops sessions at work on accounts that have come to their
// headroom. Not while somebody works in a terminal, nor during the last turn
// before a pause or a handoff, nor while the agent only waits for an answer.
func (m *Manager) guardHeadroom(now time.Time) {
	accounts, err := m.deps.Accounts.List(context.Background())
	if err != nil {
		return
	}
	keeps := map[string]core.Account{}
	for _, a := range accounts {
		// A turn on one without a login moves to another account instead.
		if !a.NeedsLogin && a.Headroom > 0 {
			keeps[a.ID] = a
		}
	}
	if len(keeps) == 0 {
		return
	}
	m.mu.Lock()
	runs := make([]*run, 0, len(m.runs))
	for _, r := range m.runs {
		runs = append(runs, r)
	}
	m.mu.Unlock()
	for _, r := range runs {
		select {
		case <-r.ready:
		default:
			continue // still starting; it is looked at the next time
		}
		if r.err != nil {
			continue
		}
		if a, ok := keeps[r.acct().ID]; ok {
			r.guardHeadroom(a.For(r.session().Model), now)
		}
	}
}

func (r *run) guardHeadroom(a core.Account, now time.Time) {
	r.mu.Lock()
	until := r.meta.headroomUntil(a, now)
	if until.IsZero() || r.leave.ID != "" || r.closed || r.attached || r.moving || r.waiting || r.hold || r.meta.Pause != nil {
		r.mu.Unlock()
		return
	}
	t := r.turn
	// Shells left running cost nothing until the agent hears from them.
	own := r.selfTurn
	for _, task := range r.tasks {
		own = own || agentTask(task.Kind)
	}
	if t == nil && own {
		r.hold = true
	}
	r.mu.Unlock()
	if t != nil {
		t.stopForHeadroom() // runTurn does the rest
		return
	}
	if !own {
		return
	}
	// The CLI is in a turn of its own. Not under stateMu: what the process
	// says while it ends may need it.
	r.stopProc(true)
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.mu.Lock()
	still := !r.closed && r.hold && r.turn == nil && r.meta.Pause == nil && !r.moving
	r.mu.Unlock()
	if still {
		r.keepHeadroom(until, true)
	}
}

// stoppedForHeadroom reports whether a turn that has ended was stopped to
// keep the headroom, and until when the session waits.
func (r *run) stoppedForHeadroom(t *turn, stopped bool) (time.Time, bool) {
	if !t.forHeadroom.Load() || !stopped {
		return time.Time{}, false
	}
	now := time.Now()
	a, err := r.accountForModel()
	if err != nil {
		return now, true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if until := r.meta.headroomUntil(a, now); !until.IsZero() {
		return until, true
	}
	// Free again. If the user just insisted, their message comes next;
	// otherwise the turn is picked up right away.
	insisted := slices.ContainsFunc(r.meta.HeadroomUsed, func(t time.Time) bool { return t.After(now) })
	return now, !insisted
}

// gateHeadroom holds the queue before a turn starts on the headroom.
func (r *run) gateHeadroom() {
	r.mu.Lock()
	n := len(r.queue)
	r.mu.Unlock()
	if n == 0 {
		return
	}
	a, err := r.accountForModel()
	if err != nil || a.NeedsLogin { // the turn moves to another account
		return
	}
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.mu.Lock()
	until := r.meta.headroomUntil(a, time.Now())
	keep := !until.IsZero() && r.leave.ID == "" && len(r.queue) > 0 && !r.closed && !r.attached && !r.moving && !r.hold && r.meta.Pause == nil
	if keep {
		r.hold = true
		// What waits was accepted already, so it is delivered then.
		r.meta.LimitMessage = true
	}
	r.mu.Unlock()
	if keep {
		r.keepHeadroom(until, false)
	}
}

// keepHeadroom puts the session to waiting for the reset. midTurn: work was
// cut off and is picked up then. The caller holds stateMu and has set hold.
func (r *run) keepHeadroom(until time.Time, midTurn bool) {
	a, err := r.accountForModel()
	if err != nil {
		a = r.acct()
	}
	r.mu.Lock()
	r.meta.HeadroomHeld = true
	r.meta.LimitedMidTurn = r.meta.LimitedMidTurn || midTurn
	auto := r.meta.autoResume() || r.meta.LimitMessage
	r.mu.Unlock()
	r.saveMeta()
	detail := headroomDetail(a, until)
	if auto {
		detail += " The session continues by itself then. Choose to try now, or send a message right away, to let it use the rest."
	} else {
		detail += " Send a message to have it delivered then, or choose to try now to let the session use the rest."
	}
	r.update(func(s *core.Session) { s.State, s.LimitedUntil = core.SessionLimited, until })
	r.note(detail, map[string]any{"auto_resume": auto, "headroom": a.Headroom})
}

// headroomFreed brings the time a session waits for in line with the account:
// its owner may keep less free now. It reports whether the session may work.
func (m *Manager) headroomFreed(ctx context.Context, s core.Session, meta sessionMeta, now time.Time) bool {
	a, err := m.deps.Accounts.Get(ctx, s.AccountID)
	if err != nil {
		return false
	}
	until := meta.waitsUntil(a.For(s.Model), now)
	if !until.IsZero() && until.After(s.LimitedUntil.Add(-sameReset)) {
		return false
	}
	r, err := m.active(ctx, s.ID)
	if err != nil {
		return false
	}
	to := until
	if to.IsZero() {
		to = now
	}
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.mu.Lock()
	ok := !r.closed && r.turn == nil && r.s.State == core.SessionLimited && r.meta.HeadroomHeld
	r.mu.Unlock()
	if !ok {
		return false
	}
	r.update(func(s *core.Session) { s.LimitedUntil = to })
	return until.IsZero()
}
