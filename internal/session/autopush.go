package session

import (
	"context"
	"fmt"
	"time"
)

// autoPushTimeout bounds one push after a turn.
const autoPushTimeout = 3 * time.Minute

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
	r.mu.Unlock()
	if !ok || skip || r.m.isClosed() {
		return
	}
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
		r.mu.Unlock()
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
