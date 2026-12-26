package session

import (
	"context"
	"fmt"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// autoPushTimeout bounds one push after a turn.
const autoPushTimeout = 3 * time.Minute

// pushWaits are the waits before a push that failed is tried again.
var pushWaits = []time.Duration{time.Minute, 5 * time.Minute, 20 * time.Minute, time.Hour, 3 * time.Hour}

// maxPushStarts is after how many pushes in a row that galactusd did not
// survive a restart does not repeat them. One that ends galactusd would
// otherwise end every one after it too, and with it all other sessions.
const maxPushStarts = 3

// setPush records whether commits are left to push, and how many pushes have
// begun and not returned.
func (r *run) setPush(unpushed bool, starts int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.meta.Unpushed != unpushed || r.meta.PushStarts != starts {
		r.meta.Unpushed, r.meta.PushStarts = unpushed, starts
		r.saveMetaLocked()
	}
}

// giveUpPush leaves the push of a session to its next turn.
func (m *Manager) giveUpPush(ctx context.Context, s core.Session, meta sessionMeta) {
	m.log.Error("session: galactusd ended during every try to push the commits of this session; not tried again before its next turn", "session", s.ID, "tries", meta.PushStarts)
	meta.Unpushed, meta.PushStarts = false, 0
	if err := m.saveMeta(ctx, s.ID, meta); err != nil {
		m.log.Error("session: recording that a push was given up", "session", s.ID, "err", err)
		return
	}
	m.record(ctx, s.ID, core.EventState, map[string]any{
		"state":      s.State,
		"detail":     fmt.Sprintf("the commits are not pushed to GitHub for now: galactusd stopped %d times in a row while it was pushing them. The next turn tries again.", maxPushStarts),
		"push_error": true,
	})
}

// pushAfterRestart makes the push a restart cut off.
func (m *Manager) pushAfterRestart(sessionID string) {
	defer m.wg.Done()
	r, err := m.active(context.Background(), sessionID)
	if err != nil {
		m.log.Warn("session: commits are not pushed after the restart", "session", sessionID, "err", err)
		return
	}
	r.autoPush()
}

// autoPush sends what the agent committed to GitHub after a turn, in the
// background: the next turn does not wait for it. Whether the project wants
// that, and whether there is anything to push, is the project service's to
// know.
func (r *run) autoPush() {
	ap, ok := r.m.deps.Projects.(autoPusher)
	r.mu.Lock()
	skip := r.closed || r.meta.DelegateOf != "" // a delegate's commits are its parent's
	if ok && !skip {
		skip, r.pushAgain = r.pushing, r.pushing
		r.pushing = true
	}
	projectID, checkout := r.s.ProjectID, r.s.Checkout()
	starts := r.meta.PushStarts + 1
	r.mu.Unlock()
	if !ok || skip || r.m.isClosed() {
		return
	}
	r.setPush(true, starts)
	r.m.wg.Add(1)
	go func() {
		defer r.m.wg.Done()
		stop, cancel := r.m.stopContext()
		defer cancel()
		ctx, cancelTime := context.WithTimeout(stop, autoPushTimeout)
		defer cancelTime()
		res, err := ap.AutoPush(ctx, projectID, checkout)
		r.mu.Lock()
		again := r.pushAgain
		r.pushing, r.pushAgain = false, false
		closed := r.closed
		said := r.pushSaid
		switch {
		case err != nil:
			r.pushSaid = err.Error()
		case res.HeldBy != 0:
			r.pushSaid = fmt.Sprintf("#%d", res.HeldBy)
		case res.Commits != 0:
			r.pushSaid = ""
		}
		if again {
			defer r.autoPush()
		}
		repeated := r.pushSaid != "" && r.pushSaid == said
		if err == nil {
			r.pushTries = 0
		}
		later := err != nil && stop.Err() == nil && !closed && r.pushTries < len(pushWaits)
		if later {
			// GitHub or the way there may be down; the next turn may be far.
			time.AfterFunc(pushWaits[r.pushTries], r.autoPush)
			r.pushTries++
		}
		r.mu.Unlock()
		// What is left is pushed by the next galactusd, should this one end
		// before.
		r.setPush(stop.Err() != nil || later, 0)
		// The same obstacle is told once, not after every turn.
		if closed || repeated || stop.Err() != nil {
			return
		}
		switch {
		case err != nil:
			r.m.log.Warn("session: automatic push failed", "session", r.id, "err", err)
			r.note("the commits could not be pushed to GitHub: "+err.Error(), map[string]any{"push_error": true})
		case res.HeldBy != 0:
			r.note(fmt.Sprintf("pull request #%d is open, so new commits stay here until the agent updates it", res.HeldBy), map[string]any{"push_held": res.HeldBy})
		case res.Commits != 0:
			r.note(fmt.Sprintf("pushed %d commit(s) to %s", res.Commits, res.Branch), map[string]any{"pushed": res})
		}
	}()
}
