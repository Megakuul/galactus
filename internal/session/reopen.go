package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// A closed session goes on when the user writes to it (decision D166): it
// closes by itself soon after it is done (cleanup.go), so closing must not
// take anything away. While its files are there it opens its conversation
// again. Once they are deleted the agent starts a new one with Galactus's
// record of the old, as after a change of the account (resumeElsewhere), and
// its working tree is made again from its branch.

// claimPoll is how often a session that is being closed or whose files are
// being deleted is looked at again.
const claimPoll = 20 * time.Millisecond

// claim waits until nothing else moves the session and keeps everything else
// from starting in it until release is called.
func (m *Manager) claim(ctx context.Context, id string) (release func(), err error) {
	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil, errClosing
		}
		side := m.moves[id]
		if side == moveNone {
			m.moves[id] = moveClosing
			m.mu.Unlock()
			return func() { m.setMove(id, moveNone) }, nil
		}
		m.mu.Unlock()
		if side != moveClosing {
			return nil, fmt.Errorf("session %s is being handed off: %w", id, core.ErrConflict)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-m.stop:
			return nil, errClosing
		case <-time.After(claimPoll):
		}
	}
}

// whileClosed does something to what a closed session left, unless the user
// has written to it again.
func (m *Manager) whileClosed(ctx context.Context, id string, do func() error) error {
	release, err := m.claim(ctx, id)
	if err != nil {
		return err
	}
	defer release()
	if s, err := m.deps.Store.GetSession(ctx, id); err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	} else if err == nil && s.State != core.SessionClosed {
		return nil
	}
	return do()
}

// awake is active for something the user sends: a session that is closed, or
// is closing right now, is opened again.
func (m *Manager) awake(ctx context.Context, id string) (*run, error) {
	for {
		s, err := m.deps.Store.GetSession(ctx, id)
		if err != nil {
			return nil, err
		}
		if s.State != core.SessionClosed && !m.closing(id) {
			r, err := m.active(ctx, id)
			if errors.Is(err, core.ErrConflict) {
				// It may have begun to close in between.
				if now, gerr := m.deps.Store.GetSession(ctx, id); m.closing(id) || gerr == nil && now.State == core.SessionClosed {
					continue
				}
			}
			return r, err
		}
		if err := m.openAgain(ctx, id); err != nil {
			return nil, err
		}
	}
}

func (m *Manager) closing(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.moves[id] == moveClosing
}

// closeWait is how long a message waits for a session that is just closing.
const closeWait = 30 * time.Second

// send hands a message of the user to the session's runtime. One that closes
// under the message is opened again for it.
func (m *Manager) send(ctx context.Context, id string, enqueue func(r *run) error) error {
	for end := time.Now().Add(closeWait); ; time.Sleep(claimPoll) {
		r, err := m.awake(ctx, id)
		if err != nil {
			return err
		}
		if err = enqueue(r); !errors.Is(err, core.ErrConflict) || time.Now().After(end) {
			return err
		}
		r.mu.Lock()
		closed := r.closed
		r.mu.Unlock()
		if !closed {
			return err
		}
	}
}

// openAgain makes a closed session one at rest. One that turns out to be open
// is left as it is.
func (m *Manager) openAgain(ctx context.Context, id string) error {
	release, err := m.claim(ctx, id)
	if err != nil {
		return err
	}
	defer release()
	s, err := m.deps.Store.GetSession(ctx, id)
	if err != nil || s.State != core.SessionClosed {
		return err
	}
	// From here on it is not given up halfway.
	ctx = context.WithoutCancel(ctx)
	meta, err := m.loadMeta(ctx, id)
	if err != nil {
		return err
	}
	if meta.DelegateOf != "" {
		return fmt.Errorf("session %s did one task for session %s; write to that one: %w", id, meta.DelegateOf, core.ErrConflict)
	}
	others, err := m.deps.Store.ListSessions(ctx, s.ProjectID)
	if err != nil {
		return err
	}
	for _, o := range others {
		if o.HandoffFrom != id {
			continue
		}
		if om, err := m.loadMeta(ctx, o.ID); err != nil {
			return err
		} else if !om.Arriving {
			return fmt.Errorf("session %s was handed over; its work goes on in session %s: %w", id, o.ID, core.ErrConflict)
		}
	}
	project, err := m.deps.Projects.Get(ctx, s.ProjectID)
	if err != nil {
		return fmt.Errorf("project %q: %w", s.ProjectID, err)
	}
	if project.Archived {
		return fmt.Errorf("the project %q is archived: %w", project.Name, core.ErrConflict)
	}
	if m.deps.DiskFull != nil {
		if err := m.deps.DiskFull(ctx); err != nil {
			return err
		}
	}
	a, err := m.deps.Accounts.Get(ctx, s.AccountID)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	}
	moved, gone := false, err != nil || refuseAccount(project, a) != nil
	if gone || a.Disabled {
		got, err := m.deps.Accounts.Pick(core.WithModel(m.asUser(ctx, id), s.Model), s.Agent, "")
		switch {
		case err == nil:
			moved = true
			s.AccountID, s.AccountWhy = got.ID, got.Why+"; the account it ran on cannot be used any more"
		case gone:
			return fmt.Errorf("no %s account for the session: %w", s.Agent, err)
		}
	}
	// The user's message says what comes next, not what was going on then.
	meta.Reopened = true
	meta.Pause, meta.Follow, meta.Handoff = nil, nil, nil
	meta.Turn, meta.CheckoutKept = "", ""
	meta.Continued, meta.Limits = 0, 0
	meta.LimitedMidTurn, meta.LimitMessage, meta.HeadroomHeld, meta.AwaitLogin = false, false, false, false
	base := filepath.Join(m.cfg.SessionsDir(), id)
	if moved {
		// Nothing of the old account's login may reach the new one.
		if _, err := m.disks.Remove(ctx, filepath.Join(base, "config")); err != nil {
			return err
		}
		meta.RefCreated = false
	}
	if _, err := os.Stat(base); errors.Is(err, os.ErrNotExist) {
		meta.RefCreated = false // its conversation was in there
	}
	if err := m.saveMeta(ctx, id, meta); err != nil {
		return err
	}
	if err := m.deps.Store.KVDelete(ctx, kvNamespace, "queue/"+id); err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	}
	s.State, s.QueuedMessages, s.LimitedUntil, s.UpdatedAt = core.SessionIdle, 0, time.Time{}, time.Now()
	if err := m.deps.Store.PutSession(ctx, s); err != nil {
		return err
	}
	m.recordState(ctx, id, core.SessionIdle, "opened again: the user wrote to it", map[string]any{"reopened": true})
	m.deps.Bus.Publish(core.TopicSessionState, s)
	m.log.Info("session: a closed session goes on", "session", id, "project", s.ProjectID)
	return nil
}
