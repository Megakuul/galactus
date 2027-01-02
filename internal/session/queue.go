package session

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// QueuedMessage is a user message waiting for the current turn to end.
type QueuedMessage struct {
	ID   string    `json:"id"`
	Text string    `json:"text"`
	Time time.Time `json:"time"`
	// Priority: higher ones are delivered first.
	Priority core.Priority `json:"priority,omitempty"`
}

// place inserts a message behind everything of the same or a higher
// priority. Prompts Galactus wrote belong to where they are: those at the
// head of the queue stay there.
func place(queue []message, msg message) []message {
	i := 0
	for i < len(queue) && (queue[i].Auto || queue[i].Priority.Rank() >= msg.Priority.Rank()) {
		i++
	}
	return slices.Insert(queue, i, msg)
}

func (r *run) saveQueueLocked() {
	keep := make([]message, 0, len(r.queue))
	for _, q := range r.queue {
		if !q.handoff {
			keep = append(keep, q)
		}
	}
	b, _ := json.Marshal(keep)
	if err := r.m.deps.Store.KVPut(context.Background(), kvNamespace, "queue/"+r.id, b); err != nil {
		r.m.log.Error("session: cannot store the message queue", "session", r.id, "err", err)
	}
}

// syncQueued keeps Session.QueuedMessages equal to the number of user
// messages waiting. Prompts Galactus queued itself are not the user's.
func (r *run) syncQueued() {
	r.mu.Lock()
	n := 0
	for _, m := range r.queue {
		if !m.Auto {
			n++
		}
	}
	same := r.s.QueuedMessages == n
	r.mu.Unlock()
	if !same {
		r.update(func(s *core.Session) { s.QueuedMessages = n })
	}
}

// maxTaken is how many of the latest messages are told from ones sent again.
const maxTaken = 50

// take notes that the message with this ID has arrived, and reports whether it
// had not before.
func (r *run) take(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if slices.Contains(r.meta.Taken, id) {
		return false
	}
	if r.closed || len(r.queue) >= maxQueue {
		return true // refused below
	}
	r.meta.Taken = append(r.meta.Taken, id)
	if n := len(r.meta.Taken) - maxTaken; n > 0 {
		r.meta.Taken = slices.Clone(r.meta.Taken[n:])
	}
	r.takenDirty = true // stored with the queue
	return true
}

// enqueue adds a prompt and returns its ID. front puts it before everything
// waiting.
func (r *run) enqueue(msg message, front bool) (string, error) {
	if msg.ID == "" {
		msg.ID = core.NewID()
	} else if !msg.Auto && !r.take(msg.ID) {
		return msg.ID, nil // it is here already
	}
	if msg.Time.IsZero() {
		msg.Time = time.Now()
	}
	// A message for an account that is known to be at its limit waits like
	// one that ran into it: asking anyway only costs a refusal. SendNow
	// (front) is the way to insist.
	if !msg.Auto && !front {
		r.holdForAccount()
	} else if !msg.Auto {
		r.useHeadroom()
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return "", fmt.Errorf("session %s is closed: %w", r.id, core.ErrConflict)
	}
	if len(r.queue) >= maxQueue && !msg.handoff {
		r.mu.Unlock()
		return "", fmt.Errorf("session %s already has %d messages waiting: %w", r.id, maxQueue, core.ErrConflict)
	}
	if front {
		r.queue = append([]message{msg}, r.queue...)
	} else {
		r.queue = place(r.queue, msg)
	}
	if !msg.Auto && !msg.own && r.meta.Preset != "" && r.s.Own == core.OwnIdea {
		r.meta.Preset = "" // what the user says may be more than the preset allows
		r.saveMetaLocked()
	}
	if !msg.Auto && !msg.own && r.meta.Memory {
		r.meta.Memory = false // now it does what the user says
		r.saveMetaLocked()
	}
	paused := r.meta.Pause != nil
	limited := !paused && !front && r.hold && r.s.State == core.SessionLimited && time.Now().Before(r.s.LimitedUntil)
	until := r.s.LimitedUntil
	wrote := false
	switch {
	case msg.Auto || paused:
	case limited:
		// Delivered when the limit lifts, also where the session would not
		// continue by itself: this message is what it was waiting for.
		wrote, r.meta.LimitMessage = !r.meta.LimitMessage, true
	default:
		r.hold = false // the user acted; try again after a failure or insist
	}
	r.saveQueueLocked()
	if r.takenDirty {
		// After the queue: a crash in between has it asked again, not lost.
		r.takenDirty = false
		r.saveMetaLocked()
	}
	n := len(r.queue)
	ahead := slices.IndexFunc(r.queue, func(q message) bool { return q.ID == msg.ID })
	busy := r.turn != nil || r.attached || r.moving || paused || limited || n > 1
	r.mu.Unlock()
	if wrote {
		r.saveMeta()
	}
	checking := r.unchecked(msg, r.session().ProjectID)
	if (busy || checking) && !msg.Auto {
		detail := "message queued; it is delivered when the current turn ends"
		if !busy {
			detail = "message queued; it is checked before the agent gets it"
		}
		if ahead > 0 {
			detail = fmt.Sprintf("message queued behind %d others; it is delivered when the current turn ends", ahead)
		}
		if limited {
			detail = "message queued; it is delivered when the usage limit has lifted, at " + until.Format(time.RFC3339)
		}
		if paused {
			detail = "message queued; it is delivered when the session is resumed"
		}
		r.noteQueued(detail, msg)
	}
	r.syncQueued()
	// The session is working from the moment it has something to do, not
	// from when its goroutine gets to it: a caller that sends and then
	// reads the state must not see "idle".
	r.stateMu.Lock()
	r.mu.Lock()
	pending := (len(r.queue) > 0 || r.turn != nil) && !r.attached && !r.hold && !r.closed && !r.waiting && (!paused || msg.Pause)
	r.mu.Unlock()
	if pending {
		r.setState(core.SessionRunning, "")
	}
	r.stateMu.Unlock()
	r.kick()
	return msg.ID, nil
}

// noteQueued says in the conversation that a message waits, with its text, for
// the user to deliver it at once or take it back.
func (r *run) noteQueued(detail string, msg message) {
	r.mu.Lock()
	for i := range r.queue {
		if r.queue[i].ID == msg.ID {
			r.queue[i].Noted = true
		}
	}
	r.saveQueueLocked()
	r.mu.Unlock()
	r.note(detail, map[string]any{"queued": QueuedMessage{ID: msg.ID, Text: msg.Text, Time: msg.Time, Priority: msg.Priority}})
}

// next takes the next prompt off the queue and opens its turn. Both happen
// under one lock so Attach either sees the turn or prevents it.
func (r *run) next() (message, *turn, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.attached || len(r.queue) == 0 || (r.hold && !r.moving) {
		return message{}, nil, false
	}
	if r.toMove && len(r.tasks) == 0 && !r.selfTurn {
		return message{}, nil, false // its files go to another disk now (diskmove.go)
	}
	i := 0
	if r.moving {
		if i = slices.IndexFunc(r.queue, func(q message) bool { return q.handoff }); i < 0 {
			return message{}, nil, false
		}
	} else if r.meta.Pause != nil && !r.queue[0].Pause {
		return message{}, nil, false
	}
	msg := r.queue[i]
	if r.unchecked(msg, r.s.ProjectID) {
		// It moved to the front after gateGuard had looked.
		r.kick()
		return message{}, nil, false
	}
	if !msg.Auto {
		// Prompts of Galactus's own continue what somebody asked for.
		r.meta.Prompter, r.meta.Others = msg.By, nil
		r.alsoLocked(msg.Author)
		r.meta.askedBy(msg)
		r.meta.Follow = nil
		if r.meta.DelegateOf == "" {
			r.meta.Work.Asked = msg.ID
		}
	}
	r.alsoLocked(msg.Others...)
	r.s.Quiet = msg.FollowUp || (msg.Auto && !msg.OwnWork && r.s.Quiet)
	if !msg.handoff && !msg.Pause {
		// Before the message leaves the stored queue, so that a crash in
		// between does not lose it.
		r.meta.Turn = firstNonEmpty(msg.Continues, msg.Text)
		r.meta.OnlyWaited = false
		if msg.Continues == "" {
			r.meta.Continued = 0 // counts for one turn
		}
		r.saveMetaLocked()
	}
	r.queue = append(append([]message(nil), r.queue[:i]...), r.queue[i+1:]...)
	r.saveQueueLocked()
	t := &turn{begun: time.Now(), interrupt: make(chan struct{}), ended: make(chan struct{})}
	r.turn = t
	r.waiting = false
	return msg, t, true
}

// Queued returns the user messages of a session that wait for the current
// turn to end, in delivery order.
func (m *Manager) Queued(ctx context.Context, sessionID string) ([]QueuedMessage, error) {
	var queue []message
	if r := m.lookup(sessionID); r != nil {
		<-r.ready
		r.mu.Lock()
		queue = append(queue, r.queue...)
		r.mu.Unlock()
	} else {
		if _, err := m.deps.Store.GetSession(ctx, sessionID); err != nil {
			return nil, err
		}
		queue = m.loadQueue(ctx, sessionID)
	}
	out := []QueuedMessage{}
	for _, q := range queue {
		if !q.Auto {
			out = append(out, QueuedMessage{ID: q.ID, Text: q.Text, Time: q.Time, Priority: q.Priority})
		}
	}
	return out, nil
}

// CancelQueued removes a queued user message before it is delivered. It
// returns core.ErrNotFound when no such message is waiting (it was delivered
// or cancelled already).
func (m *Manager) CancelQueued(ctx context.Context, sessionID, messageID string) error {
	r, err := m.active(ctx, sessionID)
	if err != nil {
		return err
	}
	r.mu.Lock()
	found := false
	for i, q := range r.queue {
		if q.ID == messageID && !q.Auto {
			r.queue = append(append([]message(nil), r.queue[:i]...), r.queue[i+1:]...)
			found = true
			break
		}
	}
	if found {
		r.saveQueueLocked()
	}
	r.mu.Unlock()
	if !found {
		return fmt.Errorf("session %s has no queued message %q: %w", sessionID, messageID, core.ErrNotFound)
	}
	r.note("queued message cancelled", map[string]any{"cancelled": messageID})
	r.syncQueued()
	r.m.capacity.leaveIfEmpty(r)
	r.idleIfEmpty()
	return nil
}

// idleIfEmpty: nothing left to do may mean the session is idle after all.
func (r *run) idleIfEmpty() {
	r.stateMu.Lock()
	r.mu.Lock()
	idle := len(r.queue) == 0 && r.turn == nil && len(r.tasks) == 0 && !r.selfTurn && r.s.State == core.SessionRunning
	r.mu.Unlock()
	if idle {
		r.setState(core.SessionIdle, "")
	}
	r.stateMu.Unlock()
}

// PrioritizeQueued changes the priority of a queued user message and moves it
// to where that belongs: behind what already waits with the same or a higher
// one. It returns core.ErrNotFound when no such message is waiting.
func (m *Manager) PrioritizeQueued(ctx context.Context, sessionID, messageID string, p core.Priority) error {
	if !p.Valid() {
		return fmt.Errorf("%w: unknown priority %q", core.ErrInvalid, p)
	}
	r, err := m.active(ctx, sessionID)
	if err != nil {
		return err
	}
	r.mu.Lock()
	i := slices.IndexFunc(r.queue, func(q message) bool { return q.ID == messageID && !q.Auto })
	if i < 0 {
		r.mu.Unlock()
		return fmt.Errorf("session %s has no queued message %q: %w", sessionID, messageID, core.ErrNotFound)
	}
	msg := r.queue[i]
	if msg.Priority == p {
		r.mu.Unlock()
		return nil
	}
	msg.Priority = p
	r.queue = place(slices.Delete(slices.Clone(r.queue), i, i+1), msg)
	r.saveQueueLocked()
	r.mu.Unlock()
	r.note("priority of a queued message changed", map[string]any{"prioritized": map[string]any{"id": messageID, "priority": p}})
	return nil
}

// SendNow delivers a message at once: a running turn is interrupted and the
// agent continues with this message, ahead of everything queued. With no
// turn running it is the same as Send, except that it does not wait for a
// usage limit to lift but tries at once. The interrupted turn's work is not
// lost; the agent sees that it was interrupted and what it is asked now.
func (m *Manager) SendNow(ctx context.Context, sessionID, text string) error {
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("%w: empty message", core.ErrInvalid)
	}
	msg := message{ID: core.RequestID(ctx, "message"), Text: text, By: m.askedBy(ctx, sessionID), Author: core.Author(ctx), From: askers(ctx), Priority: core.PriorityHigh, Now: true}
	var r *run
	if err := m.send(ctx, sessionID, func(to *run) error {
		r = to
		_, err := r.enqueue(msg, true)
		return err
	}); err != nil {
		return err
	}
	r.mu.Lock()
	// While the session is being paused the turn is the one that writes the
	// status; the message waits like any other.
	t, busy := r.turn, r.attached || r.moving || r.meta.Pause != nil
	r.mu.Unlock()
	if t != nil && !busy {
		// Not waited for: the caller wants the message on its way, and the
		// loop picks it up as soon as the turn has stopped.
		t.stop()
	}
	return nil
}
