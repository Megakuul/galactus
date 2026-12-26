package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/agentfile"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/usageprobe"
)

// A handoff moves a session's work to another account, provider or model
// (requirements R2.4, R2.5):
//
//  1. The session stops taking new work. A running turn is interrupted;
//     queued messages stay queued, and new ones still join them.
//  2. The old agent, if its account can still run, writes what is only in
//     its conversation to a handover file, brings the project memory up to
//     date and commits. Then its process is stopped.
//  3. Galactus writes its own record of the conversation (what the user
//     asked, the last replies, open questions) into the same handover, so
//     that there is one even when the old agent could not write a word.
//  4. A new session starts in the same working tree, takes over the queue
//     and the attached files, reads the handover and continues.
//
// Until the new session has the queue, the old one can be put back to work;
// a failure before that point loses nothing.

// moveSide is a session's part in a handoff that is under way.
type moveSide int

const (
	moveNone moveSide = iota
	// moveLeaving: once its runtime is gone it must not be set up again.
	moveLeaving
	// moveArriving: its runtime starts with run.moving set.
	moveArriving
	// moveClosing: it is closing by itself (cleanup.go); no runtime starts.
	moveClosing
)

func (m *Manager) setMove(id string, side moveSide) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if side == moveNone {
		delete(m.moves, id)
	} else {
		m.moves[id] = side
	}
}

const handoverFile = "handover.md"

// maxHandover bounds what is taken from the file the old agent wrote.
const maxHandover = 256 << 10

const handoffMemoryPrompt = "This session is being handed over to another agent session, possibly another model on another account. " +
	"It continues the work on this branch and has no access to this conversation. If you were in the middle of something, you were interrupted for this; do not resume it. " +
	"Do these steps, and do not start any new work:\n" +
	"1. Stop sub-agents and background tasks that still run. Note what each was doing and how far it got.\n" +
	"2. Write a handover to the file named below. It is private to the next session and not part of the repository. Compress this conversation into it: " +
	"what the user asked for, in their words where the wording matters, with their corrections and preferences; what is done; what you were doing when you were interrupted and the exact next step; " +
	"what remains, in order; decisions and why; what you tried that did not work; the files, commands, jobs and questions that matter.\n" +
	"3. Bring the project memory up to date: docs/STATUS.md (the current state, what is in progress, concrete next steps, anything half-done in the working tree), " +
	"and docs/DECISIONS.md, docs/REQUIREMENTS.md and docs/IDEA.md where this session decided or changed something.\n" +
	"4. Commit all your work, including the memory files.\n\n" +
	"Handover file: "

const handoffStartPrompt = "You are taking over the work on this project from another agent session, possibly a different model. " +
	"You have no access to its conversation. Rebuild your context from:\n" +
	"- the handover of that session, %s (read all of it first),\n" +
	"- the project memory files docs/IDEA.md, docs/REQUIREMENTS.md, docs/STATUS.md and docs/DECISIONS.md,\n" +
	"- the repository itself,\n" +
	"- the git log of the current branch, and uncommitted changes in the working tree (git status, git diff).\n"

const handoffContinuePrompt = "The previous session was stopped in the middle of its work. " +
	"Say in a few sentences how you understand the state of that work, with any open questions, then continue it right away from where it stopped; do not wait for a confirmation. " +
	"If it turns out that nothing was left unfinished, stop after the summary."

const handoffIdlePrompt = "The previous session was not in the middle of anything. Do not change any files yet. " +
	"Reply with a short summary of your understanding of the project and of the state of the work, followed by your open questions."

const handoffAbortedPrompt = "Your last turn was interrupted for a handoff to another session that then did not happen. " +
	"Check where you stopped (the working tree may hold half-finished changes) and continue the work you were doing."

// Handoff moves a session's work to another account, provider or model. It
// does not end when the caller goes away: a phone that loses its connection
// must not leave the work half moved.
//
// It survives a restart of galactusd: the target is stored with the session,
// and the next galactusd makes the handoff again, or finishes one whose
// successor has taken over. A caller that asks again then gets its result.
func (m *Manager) Handoff(ctx context.Context, sessionID string, to core.HandoffTarget) (core.Session, error) {
	p := &pendingHandoff{to: to, live: true, done: make(chan struct{})}
	for {
		if s, err, ok := m.handedOff(ctx, sessionID, to); ok {
			return s, err
		}
		m.mu.Lock()
		other := m.handoffs[sessionID]
		free := other == nil || other.over()
		if free {
			m.handoffs[sessionID] = p
		}
		m.mu.Unlock()
		if free || other.to != to {
			break // the last is refused by m.handoff
		}
	}
	p.next, p.err = m.handoff(ctx, sessionID, to)
	m.mu.Lock()
	if m.handoffs[sessionID] == p {
		delete(m.handoffs, sessionID)
	}
	close(p.done)
	m.mu.Unlock()
	return p.next, p.err
}

// pendingHandoff is a handoff under way (live), or one a restart cut off. done
// is closed when it has been made, or made again; next and err are valid then.
type pendingHandoff struct {
	to   core.HandoffTarget
	live bool
	done chan struct{}
	next core.Session
	err  error
}

func (p *pendingHandoff) over() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// handedOff returns the result of a handoff that is under way, done, or was cut
// off by a restart, if this is the one that is asked for again: the answer to
// the first request may have been lost.
func (m *Manager) handedOff(ctx context.Context, sessionID string, to core.HandoffTarget) (core.Session, error, bool) {
	m.mu.Lock()
	p := m.handoffs[sessionID]
	m.mu.Unlock()
	if p == nil || p.to != to {
		return m.successor(ctx, sessionID, to)
	}
	select {
	case <-p.done:
		return p.next, p.err, p.err == nil || p.live
	case <-ctx.Done():
		return core.Session{}, ctx.Err(), true
	}
}

// successor finds the session that has taken over a closed one, if it is what
// to asks for.
func (m *Manager) successor(ctx context.Context, sessionID string, to core.HandoffTarget) (core.Session, error, bool) {
	none := core.Session{}
	old, err := m.deps.Store.GetSession(ctx, sessionID)
	if err != nil || old.State != core.SessionClosed {
		return none, nil, false
	}
	all, err := m.deps.Store.ListSessions(ctx, old.ProjectID)
	if err != nil {
		return none, nil, false
	}
	for _, s := range all {
		if s.HandoffFrom != sessionID || s.AccountID != firstNonEmpty(to.AccountID, old.AccountID) || to.Model != "" && s.Model != to.Model || to.Effort != "" && s.Effort != to.Effort {
			continue
		}
		// One that never took over was closed for it.
		if meta, err := m.loadMeta(ctx, s.ID); err == nil && !meta.Arriving {
			return s, nil, true
		}
	}
	return none, nil, false
}

// recoverHandoffs finds the handoffs a restart cut off. Where the successor
// has the work, the session it came from is closed; where it does not have it
// yet, the successor is, and the handoff is made again (m.handoffs).
func (m *Manager) recoverHandoffs(ctx context.Context, sessions []core.Session) ([]core.Session, error) {
	next := map[string]core.Session{}
	metas := map[string]sessionMeta{}
	for _, s := range sessions {
		if s.State == core.SessionClosed {
			continue
		}
		meta, err := m.loadMeta(ctx, s.ID)
		if err != nil {
			m.log.Error("session: cannot tell whether the session was being handed off", "session", s.ID, "err", err)
			continue
		}
		metas[s.ID] = meta
		if s.HandoffFrom == "" {
			continue
		}
		if meta.Arriving {
			if err := m.close(ctx, s.ID, "closed: Galactus was restarted before it had taken over; another session does", false); err != nil {
				return nil, err
			}
			continue
		}
		next[s.HandoffFrom] = s
	}
	out := make([]core.Session, 0, len(sessions))
	for _, s := range sessions {
		meta := metas[s.ID]
		switch n, taken := next[s.ID]; {
		case s.State == core.SessionClosed || meta.Arriving:
			continue
		case meta.Handoff != nil && taken:
			if err := m.close(ctx, s.ID, "handed off to session "+n.ID, false); err != nil {
				return nil, err
			}
			p := &pendingHandoff{to: *meta.Handoff, done: make(chan struct{}), next: n}
			close(p.done)
			m.handoffs[s.ID] = p
			continue
		case meta.Handoff != nil:
			m.handoffs[s.ID] = &pendingHandoff{to: *meta.Handoff, done: make(chan struct{})}
		}
		out = append(out, s)
	}
	return out, nil
}

// redoHandoff makes a handoff again that a restart cut off.
func (m *Manager) redoHandoff(sessionID string, p *pendingHandoff) {
	defer m.wg.Done()
	select {
	case <-p.done:
		return // it was only to be finished
	default:
	}
	p.next, p.err = m.handoff(context.Background(), sessionID, p.to)
	if p.err != nil && !m.isClosed() {
		m.log.Warn("session: a handoff could not be made again after the restart", "session", sessionID, "err", p.err)
		// Refused before anything was disturbed: the session itself goes on.
		if err := m.changeMeta(context.Background(), sessionID, func(meta *sessionMeta) { meta.Handoff = nil }); err != nil {
			m.log.Error("session: cannot store session meta", "session", sessionID, "err", err)
		}
		if r := m.lookup(sessionID); r != nil {
			r.mu.Lock()
			turn := r.meta.Turn
			r.mu.Unlock()
			if turn != "" {
				if err := r.continueTurn(turn); err != nil {
					m.log.Error("session: cannot continue after the restart", "session", sessionID, "err", err)
				}
			}
		}
	}
	close(p.done)
}

func (m *Manager) handoff(ctx context.Context, sessionID string, to core.HandoffTarget) (core.Session, error) {
	ctx = context.WithoutCancel(ctx)
	old, err := m.active(ctx, sessionID)
	if err != nil {
		return core.Session{}, err
	}
	if m.deps.DiskFull != nil {
		// Now, and not after the old session was interrupted for it.
		if err := m.deps.DiskFull(ctx); err != nil {
			return core.Session{}, err
		}
	}
	prev := old.session()
	in, targetName, err := m.handoffTarget(ctx, prev, to)
	if err != nil {
		return core.Session{}, err
	}

	// Step 1: from here on the session runs nothing but the handoff's turn.
	old.mu.Lock()
	switch {
	case old.closed:
		err = fmt.Errorf("session %s is closed: %w", sessionID, core.ErrConflict)
	case old.moving:
		err = fmt.Errorf("session %s is already being handed off: %w", sessionID, core.ErrConflict)
	case old.attached:
		err = fmt.Errorf("session %s has a terminal attached; detach it first: %w", sessionID, core.ErrConflict)
	case old.meta.Pause != nil && !old.meta.Pause.Settled:
		err = fmt.Errorf("session %s is still writing down its status; hand it off when it is paused: %w", sessionID, core.ErrConflict)
	case to.Check != "" && !old.settledLocked():
		err = fmt.Errorf("something happened in session %s meanwhile: %w", sessionID, core.ErrConflict)
	default:
		old.moving = true
		old.meta.Handoff = &to
		old.saveMetaLocked()
	}
	stopped := old.turn != nil || len(old.tasks) > 0 || old.selfTurn
	// A turn that a limit or a failure cut off is unfinished work too.
	unfinished := stopped || old.s.State == core.SessionFailed || (old.s.State == core.SessionLimited && old.meta.LimitedMidTurn) ||
		(old.meta.Pause != nil && old.meta.Pause.Working) || old.meta.Turn != "" || // a restart cut it off
		to.Check != ""
	cut := !stopped && old.meta.Turn != ""
	old.mu.Unlock()
	if err != nil {
		return core.Session{}, err
	}
	m.setMove(old.id, moveLeaving)
	defer m.setMove(old.id, moveNone)
	abort := func(err error) (core.Session, error) {
		if m.isClosed() {
			return core.Session{}, errClosing // the next galactusd makes it again
		}
		old.emit(core.EventError, map[string]string{"message": "handoff to " + targetName + " failed: " + err.Error()})
		old.abortHandoff(stopped || cut)
		return core.Session{}, fmt.Errorf("handoff: %w", err)
	}
	if stopped {
		ictx, cancel := context.WithTimeout(ctx, 2*m.interruptGrace+m.exitGrace+m.hookTimeout)
		err := old.interrupt(ictx, false)
		cancel()
		if err != nil {
			return abort(fmt.Errorf("the running turn could not be stopped: %w", err))
		}
	}

	// Step 2: the old agent compresses its context to disk, if it can run.
	note := ""
	if to.Check == "" {
		note = m.handoffMemory(old, targetName)
	} else { // not even that may be asked of it
		_ = os.RemoveAll(filepath.Join(old.base, "state", handoverFile))
		note = "The previous session was not asked to write a handover or to bring the memory files up to date; they may be behind the code."
	}
	// Nothing of it may still write when its files are read and its
	// successor starts in the same tree.
	old.stopProc(true)
	old.mu.Lock()
	gone := old.closed
	old.mu.Unlock()
	if gone && m.isClosed() {
		return core.Session{}, errClosing
	}
	if gone {
		return core.Session{}, fmt.Errorf("handoff: session %s was closed meanwhile: %w", sessionID, core.ErrConflict)
	}

	// Step 3: the handover, complete before anything is given up.
	handover, err := m.composeHandover(ctx, old, note)
	if err != nil {
		return abort(err)
	}

	// Step 4: the new session, created before the old one is closed so a
	// failure here leaves the old session usable.
	ns, err := m.start(ctx, in, startAs{from: old})
	if err != nil {
		return abort(err)
	}
	nr, err := m.active(ctx, ns.ID)
	if err != nil {
		return abort(err)
	}
	path := filepath.Join(nr.base, "ro", handoverFile)
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(handover, old.uploadsDir(), nr.uploadsDir())), 0o644); err != nil {
		_ = m.close(ctx, ns.ID, "the handoff failed", false)
		return abort(fmt.Errorf("writing the handover: %w", err))
	}

	// Only one agent may work in the tree, and the queue must not change
	// any more while it moves.
	old.shutdown("")
	if err := moveUploads(old.uploadsDir(), nr.uploadsDir()); err != nil {
		m.log.Error("session: files attached to the session did not all follow the handoff", "from", old.id, "to", ns.ID, "err", err)
		nr.emit(core.EventError, map[string]any{"message": "not every attached file could be taken over: " + err.Error(), "warning": true})
	}
	var queue []message
	old.mu.Lock()
	for _, q := range old.queue {
		// What Galactus queued itself speaks of the old conversation.
		if !q.Auto {
			q.Text = strings.ReplaceAll(q.Text, old.uploadsDir(), nr.uploadsDir())
			queue = append(queue, q)
		}
	}
	old.mu.Unlock()

	detail := fmt.Sprintf("continues session %s (%s) after a handoff, on the same branch and working tree. ", prev.ID, prev.Agent)
	if len(queue) > 0 {
		detail += fmt.Sprintf("%d queued message(s) came along and follow after the first turn. ", len(queue))
	}
	if to.Check != "" {
		detail += "Something was left to do, and " + usageprobe.StandInWhy(prev.Agent) + ". Whom Galactus asks instead is set under “Work that starts by itself” in the project's settings. "
	}
	nr.note(detail+note, map[string]any{"handoff_from": prev.ID})
	prompt := fmt.Sprintf(handoffStartPrompt, path)
	if to.Check != "" {
		prompt += fmt.Sprintf(handoffCheckPrompt, prev.Agent.Name(), clip(to.Check, 5000))
	} else if unfinished {
		prompt += handoffContinuePrompt
	} else {
		prompt += handoffIdlePrompt
	}
	if len(queue) > 0 {
		prompt += fmt.Sprintf(" %d message(s) the user had queued are delivered to you one by one after this turn.", len(queue))
	}
	if note != "" {
		prompt += "\n\nNote from Galactus: " + note
	}
	// The idle turn is asked not to change files, so it needs no check.
	start := message{Text: prompt, Auto: true, NoMemory: !unfinished, OwnWork: unfinished}
	if err := nr.takeOver(start, queue); err != nil {
		if m.isClosed() {
			return core.Session{}, errClosing
		}
		// The new session was closed under our hands. The old one still has
		// its queue in the store and can be used again.
		m.setMove(old.id, moveNone)
		m.reopen(ctx, old.id)
		return core.Session{}, fmt.Errorf("handoff: %w", err)
	}
	if err := m.close(ctx, old.id, fmt.Sprintf("handed off to session %s on the %s", ns.ID, targetName), false); err != nil {
		m.log.Error("session: closing the session after handoff", "session", old.id, "err", err)
	}
	return nr.session(), nil
}

// handoffTarget checks where a session is to go before its work is
// disturbed, and returns how to start the successor and what to call the
// target.
func (m *Manager) handoffTarget(ctx context.Context, prev core.Session, to core.HandoffTarget) (core.StartSession, string, error) {
	var none core.StartSession
	to.Model, to.Effort = strings.TrimSpace(to.Model), strings.TrimSpace(to.Effort)
	if to.AccountID == "" {
		to.AccountID = prev.AccountID
	}
	target, err := m.deps.Accounts.Get(ctx, to.AccountID)
	if err != nil {
		return none, "", fmt.Errorf("account %q: %w", to.AccountID, err)
	}
	project, err := m.deps.Projects.Get(ctx, prev.ProjectID)
	if err != nil {
		return none, "", err
	}
	if err := refuseAccount(project, target); err != nil {
		return none, "", err
	}
	if target.Disabled {
		return none, "", fmt.Errorf("%w: account %q is disabled", core.ErrInvalid, to.AccountID)
	}
	if target.NeedsLogin && target.ID != prev.AccountID {
		return none, "", fmt.Errorf("%w: %s", core.ErrInvalid, core.LoginNeeded([]string{firstNonEmpty(target.Label, target.ID)}))
	}
	if _, err := adapterFor(target.Provider); err != nil {
		return none, "", fmt.Errorf("%w: %w", core.ErrInvalid, err)
	}
	if acc := m.deps.Access; acc != nil {
		actor := core.Actor(ctx)
		if actor == "" {
			actor = acc.SessionActor(ctx, prev.ID)
		}
		if actor != "" && !acc.MayUse(ctx, actor, core.KindAccount, target.ID) {
			return none, "", fmt.Errorf("%w: account %q is not yours and not shared with you", core.ErrForbidden, target.ID)
		}
	}
	in := core.StartSession{ProjectID: prev.ProjectID, Agent: target.Provider, AccountID: target.ID, Title: prev.Title, Model: to.Model, Effort: to.Effort}
	if target.Provider == prev.Agent && (in.Model == "" || in.Model == prev.Model) {
		// Model names mean nothing to another provider's CLI, and an effort
		// not every model takes.
		in.Model, in.Effort = prev.Model, firstNonEmpty(in.Effort, prev.Effort)
	}
	if target.ID == prev.AccountID && in.Model == prev.Model && in.Effort == prev.Effort {
		return none, "", fmt.Errorf("%w: session %s already runs on account %q with this model and effort", core.ErrInvalid, prev.ID, target.ID)
	}
	if to.Check != "" {
		in.AccountWhy = "it stands in, because " + usageprobe.StandInWhy(prev.Agent)
	}
	name := fmt.Sprintf("%s account %q", target.Provider, firstNonEmpty(target.Label, target.ID))
	if in.Model != "" {
		name += " with " + in.Model
	}
	return in, name, nil
}

// abortHandoff puts a session back to work after a handoff that failed.
func (r *run) abortHandoff(stopped bool) {
	r.mu.Lock()
	r.moving = false
	r.meta.Handoff = nil
	r.saveMetaLocked()
	resume := stopped && !r.hold && !r.closed
	r.mu.Unlock()
	if resume {
		_, _ = r.enqueue(message{Text: handoffAbortedPrompt, Auto: true}, true)
	}
	r.kick()
}

// reopen makes a session whose runtime was already stopped for a handoff
// usable again and delivers its queue.
func (m *Manager) reopen(ctx context.Context, id string) {
	s, err := m.deps.Store.GetSession(ctx, id)
	if err != nil || s.State == core.SessionClosed {
		return
	}
	if s.State == core.SessionRunning || s.State == core.SessionWaiting {
		s.State, s.UpdatedAt = core.SessionIdle, time.Now()
		if err := m.deps.Store.PutSession(ctx, s); err != nil {
			m.log.Error("session: cannot store session", "session", id, "err", err)
			return
		}
		m.recordState(ctx, id, core.SessionIdle, "the handoff did not happen: the new session was closed. This session continues with the next message.", nil)
		m.deps.Bus.Publish(core.TopicSessionState, s)
	}
	if r, err := m.active(ctx, id); err == nil {
		r.kick()
	}
}

// takeOver gives a successor its first prompt and the messages that were
// queued for its predecessor, under their old IDs, and lets it start.
func (r *run) takeOver(start message, queue []message) error {
	start.ID, start.Time = core.NewID(), time.Now()
	for _, q := range queue {
		r.note("message taken over from the previous session's queue", map[string]any{"queued": QueuedMessage{ID: q.ID, Text: q.Text, Time: q.Time, Priority: q.Priority}})
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return fmt.Errorf("session %s was closed meanwhile: %w", r.id, core.ErrConflict)
	}
	// Whatever was sent to this session already is newer than the rest.
	later := r.queue
	r.queue = append([]message{start}, queue...)
	for _, q := range later {
		r.queue = place(r.queue, q)
	}
	r.moving = false
	r.saveQueueLocked()
	r.meta.Arriving = false // after the queue: from here on it has the work
	r.saveMetaLocked()
	r.mu.Unlock()
	r.syncQueued()
	r.stateMu.Lock()
	r.setState(core.SessionRunning, "")
	r.stateMu.Unlock()
	r.kick()
	return nil
}

// handoffMemory runs the old agent's last turn and returns a note for the
// new agent about how reliable the memory files and the handover are; empty
// when all went well.
func (m *Manager) handoffMemory(old *run, targetName string) string {
	old.mu.Lock()
	rec := old.meta.Pause
	old.mu.Unlock()
	if rec != nil {
		// A paused session runs nothing, but it wrote down where it was.
		note := "The previous session was paused and could not bring the memory files up to date before the handoff; they may be behind the code."
		if rec.Status != "" {
			note += " This is the status its agent wrote down for the pause:\n\n" + rec.Status
		}
		return note
	}
	prev := old.session()
	now := time.Now()
	limited := prev.State == core.SessionLimited && (prev.LimitedUntil.IsZero() || prev.LimitedUntil.After(now))
	loggedOut := false
	if acc, err := m.deps.Accounts.Get(context.Background(), prev.AccountID); err == nil {
		old.mu.Lock()
		limited = limited || !old.meta.waitsUntil(acc, now).IsZero()
		old.mu.Unlock()
		loggedOut = acc.NeedsLogin
	}
	file := filepath.Join(old.base, "state", handoverFile)
	// One left by an earlier attempt must not pass for this one's.
	_ = os.RemoveAll(file)
	if limited {
		old.note("handoff to the "+targetName+": this account is at its usage limit, so the memory update is skipped. "+
			"The new session starts from the memory files as they are and from Galactus's record of this conversation.", nil)
		return "The previous session's account was at its usage limit, so it could not write a handover or bring the memory files up to date. " +
			"They may be behind the code; trust the repository and the git log where they disagree."
	}
	if loggedOut {
		old.note("handoff to the "+targetName+": this account has lost its login, so the memory update is skipped. "+
			"The new session starts from the memory files as they are and from Galactus's record of this conversation.", nil)
		return "The previous session's account had lost its login, so it could not write a handover or bring the memory files up to date. " +
			"They may be behind the code; trust the repository and the git log where they disagree."
	}
	old.note("handoff to the "+targetName+": asking this agent to write down its context and bring the memory files up to date first", nil)
	done := make(chan agent.TurnEnd, 1)
	if _, err := old.enqueue(message{Text: handoffMemoryPrompt + file, Auto: true, NoMemory: true, handoff: true, done: done}, true); err != nil {
		return "The previous session could not be asked to update the memory files (" + err.Error() + "); they may be behind the code."
	}
	timeout := time.NewTimer(m.handoffTimeout)
	defer timeout.Stop()
	var end agent.TurnEnd
	select {
	case end = <-done:
	case <-old.stopped:
		return ""
	case <-timeout.C:
		ictx, cancel := context.WithTimeout(context.Background(), 2*m.interruptGrace)
		_ = old.interrupt(ictx, false)
		cancel()
		return "The previous session did not finish its handover and the memory files in time; they may be incomplete. Check them against the repository and the git log."
	}
	switch {
	case end.Limit != nil:
		return "The previous session ran into its usage limit while writing its handover and the memory files; they may be incomplete. Check them against the repository and the git log."
	case end.NotLoggedIn:
		return "The previous session's account had lost its login, so it could not write its handover or bring the memory files up to date. They may be behind the code; trust the repository and the git log where they disagree."
	case end.Failed || end.Interrupted:
		return "The previous session's memory update did not complete (" + firstNonEmpty(end.Message, "interrupted") + "); the handover and the memory files may be behind the code."
	}
	return ""
}

// ---------------------------------------------------------------- handover

// readHandover returns what the old agent wrote. The directory is the
// agent's to write, so the file is opened without leaving it and only if it
// is a plain one: a link must not make galactusd read a file of the host.
func readHandover(dir string) string {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ""
	}
	defer root.Close()
	if fi, err := root.Lstat(handoverFile); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	f, _, err := agentfile.Open(root, handoverFile)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxHandover))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.ToValidUTF8(string(b), ""))
}

// composeHandover puts together what the new session is given to read: the
// old agent's own words, then what Galactus recorded.
func (m *Manager) composeHandover(ctx context.Context, old *run, note string) (string, error) {
	prev := old.session()
	record, err := m.conversationRecord(ctx, prev.ID)
	if err != nil {
		return "", fmt.Errorf("reading the conversation: %w", err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Handover of session %s\n\nTitle: %s\nAgent: %s %s\nBranch: %s\n\n", prev.ID, prev.Title, prev.Agent, prev.Model, prev.Branch)
	b.WriteString("## Written by the previous agent\n\n")
	own := readHandover(filepath.Join(old.base, "state"))
	if own != "" {
		b.WriteString(own + "\n\n")
	} else {
		b.WriteString("(nothing: it could not or did not write a handover)\n\n")
		// What it was itself given is then the best account of what came
		// before it.
		if earlier, err := os.ReadFile(filepath.Join(old.base, "ro", handoverFile)); err == nil {
			b.WriteString("## The handover that session had started from\n\n" + clip(string(earlier), 32<<10) + "\n\n")
		}
	}
	if note != "" {
		b.WriteString("Note: " + note + "\n\n")
	}
	b.WriteString(record)

	if questions, err := m.deps.Store.ListQuestions(ctx, prev.ProjectID, false); err == nil {
		open, answered := "", ""
		for _, q := range questions {
			switch {
			case q.SessionID != prev.ID:
			case q.Answered:
				answered += fmt.Sprintf("- %s\n  Answer: %s\n", clip(q.Text, 2000), clip(q.Answer, 2000))
			default:
				open += fmt.Sprintf("- %s: %s\n", q.ID, clip(q.Text, 2000))
			}
		}
		if answered != "" {
			// They are sent to the session as messages of Galactus's own,
			// which the record leaves out.
			b.WriteString("## What the user answered to the session's questions\n\nIt may not have been acted on yet; check.\n\n" + answered + "\n")
		}
		if open != "" {
			b.WriteString("## Questions the user has not answered yet\n\nThey stay in the user's inbox. `galactus answer ID` works for you too; do not ask them again.\n\n" + open)
		}
	}
	return b.String(), nil
}

const (
	recordAsked   = 20 // latest messages of the user
	recordReplies = 6  // latest replies of the agent
	recordPage    = 500
	recordPages   = 20
)

// conversationRecord condenses the stored events of a session: its first
// message, the user's latest messages, and the agent's latest replies.
func (m *Manager) conversationRecord(ctx context.Context, sessionID string) (string, error) {
	type said struct {
		Text   string `json:"text"`
		Auto   bool   `json:"auto"`
		Parent string `json:"parent_tool_use_id"`
	}
	var asked, replies []string // newest first
	var firstSeq, before int64
	for page := 0; page < recordPages && (len(asked) < recordAsked || len(replies) < recordReplies); page++ {
		events, err := m.deps.Store.TailEvents(ctx, sessionID, before, recordPage)
		if err != nil {
			return "", err
		}
		for i := len(events) - 1; i >= 0; i-- {
			e := events[i]
			if e.Kind != core.EventUser && e.Kind != core.EventAssistant {
				continue
			}
			var d said
			if json.Unmarshal(e.Data, &d) != nil || strings.TrimSpace(d.Text) == "" || d.Auto || d.Parent != "" {
				continue
			}
			if e.Kind == core.EventUser {
				if len(asked) < recordAsked {
					asked, firstSeq = append(asked, clip(d.Text, 6000)), e.Seq
				}
			} else if len(replies) < recordReplies {
				replies = append(replies, clip(d.Text, 6000))
			}
		}
		if len(events) < recordPage {
			break
		}
		before = events[0].Seq
	}
	var b strings.Builder
	list := func(title string, texts []string) {
		if len(texts) == 0 {
			return
		}
		b.WriteString("## " + title + "\n\n")
		for i := len(texts) - 1; i >= 0; i-- {
			b.WriteString("> " + strings.ReplaceAll(strings.TrimSpace(texts[i]), "\n", "\n> ") + "\n\n")
		}
	}
	// The message a session began with usually says what it is about.
	first, err := m.deps.Store.ListEvents(ctx, sessionID, 0, 50)
	if err != nil {
		return "", err
	}
	for _, e := range first {
		var d said
		if e.Kind == core.EventUser && json.Unmarshal(e.Data, &d) == nil && !d.Auto && strings.TrimSpace(d.Text) != "" {
			if e.Seq < firstSeq {
				list("The user's first message", []string{clip(d.Text, 6000)})
			}
			break
		}
	}
	list("What the user asked, oldest first (recorded by Galactus)", asked)
	list("The previous agent's last replies, oldest first (recorded by Galactus)", replies)
	return b.String(), nil
}

// clip shortens a text to about n bytes, keeping its beginning and end.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n*2/3], "") + "\n[… cut …]\n" + strings.ToValidUTF8(s[len(s)-n/3:], "")
}

// moveUploads makes the files the user attached available to the successor
// under the same names.
func moveUploads(from, to string) error {
	entries, err := os.ReadDir(from)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		// A second name for the same file: both sessions only read it.
		src, dst := filepath.Join(from, e.Name()), filepath.Join(to, e.Name())
		err := os.Link(src, dst)
		if err != nil && !errors.Is(err, os.ErrExist) {
			// The two sessions can be on different disks.
			err = copyFile(src, dst)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// copyFile copies src to dst, which must not exist, with its permissions.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fi.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err := errors.Join(err, out.Close()); err != nil {
		os.Remove(dst)
		return err
	}
	return nil
}
