package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// The files of sessions on their way to another disk (decision D191, package
// diskroom). A directory is copied while the session works; only for the last
// step, which takes seconds, the session has to stand still. That is between
// two of its turns: the runtime is taken down as for a restart, and set up
// again for the messages that wait. No other session is concerned.

// restPoll is how often a session at work is looked at while its files wait.
const restPoll = 100 * time.Millisecond

// WhileResting calls do while none of the sessions has a process or a
// runtime, and none starts. For one at work it waits until its turn and its
// background work have ended, for wait at most; then it gives up with
// core.ErrConflict. What users write meanwhile is delivered afterwards.
func (m *Manager) WhileResting(ctx context.Context, ids []string, wait time.Duration, do func() error) error {
	ids = slices.Clone(ids)
	slices.Sort(ids) // two callers cannot wait for each other
	var pending []string
	var taken []string
	defer func() {
		for _, id := range taken {
			m.setMove(id, moveNone)
		}
		for _, id := range pending {
			m.goOn(id)
		}
	}()
	end := time.Now().Add(wait)
	for _, id := range ids {
		goesOn, err := m.takeDown(ctx, id, end)
		if err != nil {
			return err
		}
		taken = append(taken, id)
		if goesOn {
			pending = append(pending, id)
		}
	}
	return do()
}

// StandsStill reports whether WhileResting would not have to wait: no turn is
// open (one that waits for an answer is), no background task or terminal runs.
func (m *Manager) StandsStill(id string) bool {
	m.mu.Lock()
	r := m.runs[id]
	m.mu.Unlock()
	if r == nil {
		return true
	}
	if !r.isReady() || r.inUse() {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.standsStillLocked()
}

// takeDown waits until the session stands still, ends its runtime and leaves
// it claimed (moves), so that nothing sets it up again. goesOn reports that
// messages wait in it.
func (m *Manager) takeDown(ctx context.Context, id string, end time.Time) (goesOn bool, err error) {
	var marked *run
	defer func() {
		if marked != nil && err != nil {
			marked.mu.Lock()
			marked.toMove = false
			marked.mu.Unlock()
			marked.kick()
		}
	}()
	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return false, errClosing
		}
		if m.moves[id] == moveNone {
			r := m.runs[id]
			m.moves[id] = moveClosing
			m.mu.Unlock()
			if r == nil {
				return m.waiting(ctx, id)
			}
			select {
			case <-r.ready:
				if r != marked && r.err == nil {
					r.mu.Lock()
					r.toMove = true
					r.mu.Unlock()
					marked = r
				}
				if r.err == nil && !r.inUse() && r.shutdownIf("Its files are moved.", r.standsStillLocked) {
					return m.waiting(ctx, id)
				}
			default: // still being set up
			}
			m.setMove(id, moveNone)
		} else {
			m.mu.Unlock()
		}
		if time.Now().After(end) {
			return false, fmt.Errorf("%w: session %s is still at work", core.ErrConflict, id)
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-m.stop:
			return false, errClosing
		case <-time.After(restPoll):
		}
	}
}

// waiting reports whether the session, which has no runtime, has to be set up
// again by itself.
func (m *Manager) waiting(ctx context.Context, id string) (bool, error) {
	s, err := m.deps.Store.GetSession(ctx, id)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		m.setMove(id, moveNone)
		return false, err
	}
	return err == nil && s.State != core.SessionClosed && (s.State == core.SessionRunning || len(m.loadQueue(ctx, id)) > 0), nil
}

// goOn sets the session up again, as after a restart.
func (m *Manager) goOn(id string) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return // the next galactusd does
	}
	m.wg.Add(1)
	m.mu.Unlock()
	go m.resume(id)
}

// standsStillLocked: no process does anything for the session. Messages may
// wait, and it may be paused or at a limit.
func (r *run) standsStillLocked() bool {
	between := r.s.State != core.SessionRunning || len(r.queue) > 0 // a turn has settled
	return between && !r.closed && r.turn == nil && len(r.tasks) == 0 && !r.selfTurn && r.settle == nil && !r.attached && !r.moving && !r.pushing && !r.holding.Load() &&
		(r.meta.Pause == nil || r.meta.Pause.Settled)
}

// inUse reports whether something else than a turn uses its files.
func (r *run) inUse() bool {
	if ac, ok := r.m.deps.AgentSocket.(activeCalls); ok && ac.Active(r.id) {
		return true
	}
	r.asides.mu.Lock()
	defer r.asides.mu.Unlock()
	for _, a := range r.asides.open {
		if a.busy {
			return true
		}
	}
	return false
}

// ------------------------------------------------------- what is on the disks

// Dirs lists the directories of sessions by their ID, those of project chats
// apart, by project and user.
func (m *Manager) Dirs() (sessions map[string]string, chats map[[2]string]string) {
	sessions, chats = map[string]string{}, map[[2]string]string{}
	entries, _ := os.ReadDir(m.cfg.SessionsDir())
	for _, e := range entries {
		dir := filepath.Join(m.cfg.SessionsDir(), e.Name())
		if sessionDirRE.MatchString(e.Name()) {
			sessions[e.Name()] = dir
		} else if rest, ok := strings.CutPrefix(e.Name(), "chat-"); ok {
			if project, user, ok := strings.Cut(rest, "-"); ok {
				chats[[2]string{project, user}] = dir
			}
		}
	}
	return sessions, chats
}

// CachesOf lists the shared caches of projects by their path, with the project.
func (m *Manager) CachesOf() map[string]string {
	out := map[string]string{}
	entries, _ := os.ReadDir(m.cfg.CachesDir())
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			project, _, _ := strings.Cut(e.Name(), cacheGen)
			out[filepath.Join(m.cfg.CachesDir(), e.Name())] = project
		}
	}
	return out
}

// WhileChatRests calls do while no question to the project's chat of a user
// is being answered, unless one is.
func (m *Manager) WhileChatRests(projectID, user string, do func() error) error {
	_, end, err := m.beginChat(chatKey(projectID, user))
	if err != nil {
		return err
	}
	defer end()
	return do()
}

// WhileCacheRests calls do while no process uses the shared caches at a path
// CachesOf names, unless one does: then it returns core.ErrConflict.
func (m *Manager) WhileCacheRests(path string, do func() error) error {
	err := fmt.Errorf("%w: the caches are in use", core.ErrConflict)
	if ierr := m.whileIdle(filepath.Base(path), func() error { err = nil; return do() }); ierr != nil {
		return ierr
	}
	return err
}

// RenewCaches is renewCache for what is on a disk (core.DiskSpace.Dir): for
// each project at work with caches there, or only for the one that is named.
func (m *Manager) RenewCaches(disk, only string, asked bool) {
	for path, project := range m.CachesOf() {
		if (only == "" || only == project) && m.disks.On(path) == disk && filepath.Base(path) == m.currentCache(project) {
			m.renewCache(project, asked)
		}
	}
}

// FilesLost says what deleting the files of a session takes away for good:
// work that is nowhere else, "" if there is none.
func (m *Manager) FilesLost(ctx context.Context, id string) (string, error) {
	s, err := m.deps.Store.GetSession(ctx, id)
	if err != nil {
		return "", err
	}
	if m.shared(ctx, s) {
		return "", nil // another session has the working tree, and keeps it
	}
	if m.rescue.state(id) != core.PackNone {
		return "it is packed, and its archive is the only place with its working tree and with commits that are not on the default branch", nil
	}
	f, ok := m.deps.Projects.(finisher)
	if !ok {
		return "whether it holds unsaved work cannot be told", nil
	}
	left, err := f.Unsaved(ctx, s.ProjectID, s.Checkout())
	if errors.Is(err, core.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "whether it holds unsaved work cannot be told (" + err.Error() + ")", nil
	}
	return left, nil
}

// DeleteFiles closes a session if it is open and deletes its files: working
// tree, home and the CLI's conversation. The conversation stays in Galactus.
// Work that is nowhere else is deleted only with discard; without, the call
// fails with core.ErrConflict and nothing is deleted.
func (m *Manager) DeleteFiles(ctx context.Context, id string, discard bool) error {
	if m.isClosed() {
		return errClosing
	}
	refuse := func() error {
		if discard {
			return nil
		}
		lost, err := m.FilesLost(ctx, id)
		if err != nil {
			return err
		}
		if lost != "" {
			return fmt.Errorf("%w: the session has work that is nowhere else: %s", core.ErrConflict, lost)
		}
		return nil
	}
	if err := refuse(); err != nil {
		return err
	}
	if m.rescue.state(id) != core.PackNone {
		// Nothing packs or unpacks it meanwhile.
		if err := m.beginPack(id, core.PackPacking); err != nil {
			return err
		}
		defer m.endPackLater(id)
	}
	if err := m.closeWith(ctx, id, "session closed: somebody had its files deleted to make room", false, map[string]any{}); err != nil {
		return err
	}
	done := false
	err := m.whileClosed(ctx, id, func() error {
		// Again: until it was closed its agent could work on.
		if err := refuse(); err != nil {
			return err
		}
		done = true
		s, err := m.deps.Store.GetSession(ctx, id)
		if err != nil {
			return err
		}
		if kept, err := m.releaseCheckout(ctx, s, discard); err != nil {
			return err
		} else if kept != "" {
			return fmt.Errorf("%w: the working tree was kept: %s", core.ErrConflict, kept)
		}
		if m.packed(id) != nil {
			if err := m.savePack(ctx, id, nil); err != nil {
				return err
			}
			m.dropPack(ctx, id)
		}
		return m.removeFiles(ctx, id)
	})
	if err == nil && !done {
		return fmt.Errorf("%w: somebody wrote to the session just now, so it goes on", core.ErrConflict)
	}
	return err
}
