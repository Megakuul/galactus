package session

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
)

// maxContinued is how often in a row a turn is continued after restarts of
// galactusd. One that never gets to its end may be what brings galactusd
// down.
const maxContinued = 5

const restartContinuePrompt = "Galactus was restarted while you were working, which cut off your last turn. The conversation is kept; " +
	"files you already changed are as you left them, and commands that were running may have been stopped. Check the state of the working tree and " +
	"of anything you had started (`galactus jobs` and `galactus questions` list what is still open), then continue the work. The message you were working on was:\n\n"

// workOver reports whether nothing remains to be picked up of a turn that
// has ended. The caller holds mu.
func (r *run) workOver(t *turn, msg message, end agent.TurnEnd, stopping, background bool) bool {
	asked := false // to stop, by the user or for a terminal or a handoff
	select {
	case <-t.interrupt:
		asked = true
	default:
	}
	switch {
	case msg.handoff:
		return false // not the session's own work
	case end.Limit != nil:
		return true // continued when the limit lifts (limit.go)
	case end.Interrupted && (t.forAttach.Load() || r.moving):
		return false // paused
	case stopping && end.Interrupted && !asked:
		return false // cut off
	case background && !end.Interrupted && !end.Failed:
		return false // settleIdle ends it
	}
	return true
}

func (r *run) turnOverLocked() {
	if r.meta.Turn == "" && r.meta.Continued == 0 {
		return
	}
	r.meta.Turn, r.meta.Continued = "", 0
	r.saveMetaLocked()
}

// cutOff reports whether a restart of galactusd left work unfinished that
// nothing else picks up: a queued message continues the session anyway.
func cutOff(s core.Session, meta sessionMeta, queued int) bool {
	return s.State == core.SessionIdle && meta.Turn != "" && meta.Continued < maxContinued && queued == 0
}

func (r *run) cutOffLocked() bool {
	return !r.closed && !r.attached && !r.moving && !r.hold && r.turn == nil && cutOff(r.s, r.meta, len(r.queue))
}

// CutOff reports whether a restart of galactusd cut off the session's work
// and it has not been continued since.
func (m *Manager) CutOff(ctx context.Context, sessionID string) (bool, error) {
	if r := m.lookup(sessionID); r != nil {
		<-r.ready
		if r.err == nil {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.cutOffLocked(), nil
		}
	}
	s, err := m.deps.Store.GetSession(ctx, sessionID)
	if err != nil {
		return false, err
	}
	meta, err := m.loadMeta(ctx, sessionID)
	if err != nil {
		return false, err
	}
	return cutOff(s, meta, len(m.loadQueue(ctx, sessionID))), nil
}

// Continue picks up the work a restart of galactusd cut off, on the same
// conversation. It does nothing when there is none (any more).
func (m *Manager) Continue(ctx context.Context, sessionID string) error {
	r, err := m.active(ctx, sessionID)
	if err != nil {
		return err
	}
	r.mu.Lock()
	if !r.cutOffLocked() {
		r.mu.Unlock()
		return nil
	}
	msg := message{Text: r.meta.Turn, Continues: r.meta.Turn, Auto: true}
	if r.s.AgentRef != "" && r.meta.RefCreated {
		msg.Text = restartContinuePrompt + msg.Text
	} // else the agent never saw the message
	r.meta.Continued++
	r.saveMetaLocked()
	r.mu.Unlock()
	r.note("galactusd was restarted while the agent was working; the session continues automatically", map[string]any{"resumed": true})
	_, err = r.enqueue(msg, true)
	return err
}

// keepPrompt stores the first message of a session that was created while
// galactusd shuts down; the next galactusd delivers it.
func (m *Manager) keepPrompt(ctx context.Context, sessionID, prompt string) error {
	if strings.TrimSpace(prompt) == "" {
		return nil
	}
	b, err := json.Marshal([]message{{ID: core.NewID(), Text: prompt, Time: time.Now()}})
	if err != nil {
		return err
	}
	if err := m.deps.Store.KVPut(context.WithoutCancel(ctx), kvNamespace, "queue/"+sessionID, b); err != nil {
		return fmt.Errorf("session %s: keeping its first message for after the restart: %w", sessionID, err)
	}
	return nil
}
