package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
)

// maxContinued is how often in a row a turn is continued at once after
// galactusd died. One that never gets to its end may be what brings it down;
// it goes on with the waits of the follow-up (followup.go). An orderly restart
// is not the turn's doing and starts the count again (shutdownIf).
const maxContinued = 5

const restartContinuePrompt = "Galactus was restarted while you were working, which cut off your last turn. The conversation is kept; " +
	"files you already changed are as you left them, and commands that were running may have been stopped. Check the state of the working tree and " +
	"of anything you had started (`galactus jobs` and `galactus questions` list what is still open), start again what was stopped, and continue the work without asking the user about the restart. The message you were working on was:\n\n"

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

// The beginnings of the state events that say galactusd stopped a session at
// work.
const (
	shutdownDetail = "galactusd is shutting down."
	crashDetail    = "galactusd was restarted while the agent was working."
)

// unrecordedMaxAge: work that was cut off without a record in the meta is
// only continued when that happened recently.
const unrecordedMaxAge = 24 * time.Hour

// cutOff returns the message whose turn a restart of galactusd cut off, and
// whether there is such a turn.
func (m *Manager) cutOff(ctx context.Context, s core.Session, meta sessionMeta) (string, bool) {
	if s.State != core.SessionIdle || meta.Continued >= maxContinued {
		return "", false
	}
	q := m.loadQueue(ctx, s.ID)
	if meta.Turn != "" {
		// Still queued: galactusd died between recording and taking it, or it
		// was to continue after an earlier restart and waited for room.
		queued := len(q) > 0 && q[0].Text == meta.Turn || slices.ContainsFunc(q, func(m message) bool { return m.Continues == meta.Turn })
		return meta.Turn, !queued
	}
	if meta.OnlyWaited && len(q) > 0 {
		return "", false // for room; the queue has what it is to do
	}
	// Without a record: the agent's own turn about background work, or a
	// galactusd from before the record existed. The last event tells.
	events, err := m.deps.Store.TailEvents(ctx, s.ID, 0, 500)
	if err != nil || len(events) == 0 {
		return "", false
	}
	last := events[len(events)-1]
	var st stateData
	if last.Kind != core.EventState || json.Unmarshal(last.Data, &st) != nil || time.Since(last.Time) > unrecordedMaxAge ||
		!(strings.HasPrefix(st.Detail, shutdownDetail) || strings.HasPrefix(st.Detail, crashDetail)) {
		return "", false
	}
	for _, e := range slices.Backward(events) {
		var u struct {
			Text string `json:"text"`
		}
		if e.Kind == core.EventUser && json.Unmarshal(e.Data, &u) == nil && u.Text != "" {
			return u.Text, true
		}
	}
	return "(it is further up in this conversation)", true
}

// mayContinue returns why a session must not work without being asked, nil
// if it may.
func (m *Manager) mayContinue(ctx context.Context, s core.Session) error {
	p, err := m.deps.Projects.Get(ctx, s.ProjectID)
	if err != nil {
		return err
	}
	if p.Archived {
		return errors.New("its project is archived")
	}
	a, err := m.deps.Accounts.Get(ctx, s.AccountID)
	if err != nil {
		return err
	}
	if err := refuseAccount(p, a); err != nil {
		return err
	}
	if a.Disabled {
		return errors.New("its account is disabled")
	}
	if acc := m.deps.Access; acc != nil {
		if user := acc.SessionActor(ctx, s.ID); user != "" {
			if !acc.MayUse(ctx, user, core.KindProject, s.ProjectID) || !acc.MayUse(ctx, user, core.KindAccount, s.AccountID) {
				return errors.New("its user may no longer use the project or the account")
			}
			if m.deps.MayDrive != nil {
				return m.deps.MayDrive(ctx, user)
			}
		}
	}
	return nil
}

// dropDelegate ends a delegate that galactusd left behind: the call that
// waited for its answer is gone, and its parent works in the same tree. The
// parent is told and starts it again.
func (m *Manager) dropDelegate(ctx context.Context, s core.Session, parentID string) error {
	m.orphans[parentID] = append(m.orphans[parentID], s)
	return m.close(ctx, s.ID, "closed: Galactus was restarted before it was done, and the session it worked for starts it again", false)
}

// lostDelegates tells the agent which of its delegates a restart ended.
func (m *Manager) lostDelegates(sessionID string) string {
	m.mu.Lock()
	lost := m.orphans[sessionID]
	delete(m.orphans, sessionID)
	m.mu.Unlock()
	if len(lost) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nWhat other agents did for you when Galactus was restarted, and did not finish:\n")
	for _, s := range lost {
		fmt.Fprintf(&b, "- %q\n", s.Title)
		if _, said := m.lastWords(context.Background(), s.ID); said != "" {
			fmt.Fprintf(&b, "  it last said: %s\n", oneLine(said, 600))
		}
	}
	b.WriteString("Look at what they changed in the working tree, and run the command (`galactus delegate`, `galactus check` or `galactus imagine`) again if you still need the result. " +
		"For pictures name the directory that has the finished ones, `galactus imagine --resume DIR`, so that only the missing ones are made.\n")
	return b.String()
}

// cutJobs remembers what became of the jobs on machines that a session had
// started when galactusd went down: nobody told its agent.
func (m *Manager) cutJobs(ctx context.Context, s core.Session) {
	jobs, err := m.deps.Store.ListJobs(ctx, s.ID, 100)
	if err != nil {
		m.log.Warn("session: cannot tell which jobs a restart left behind", "session", s.ID, "err", err)
		return
	}
	var left []core.Job
	for _, j := range slices.Backward(jobs) {
		switch j.State {
		case core.JobRunning, core.JobPreparing:
			if !j.Detach { // of a detached one the agent has the ID
				left = append(left, j)
			}
		case core.JobFailed:
			if j.Exit != nil && j.Exit.Reason == core.JobReasonShutdown && j.EndedAt.After(s.UpdatedAt.Add(-time.Minute)) {
				left = append(left, j)
			}
		}
	}
	if len(left) > 0 {
		m.leftJobs[s.ID] = left
	}
}

// jobsLeft tells the agent about those jobs.
func (m *Manager) jobsLeft(sessionID string) string {
	m.mu.Lock()
	jobs := m.leftJobs[sessionID]
	delete(m.leftJobs, sessionID)
	m.mu.Unlock()
	var on, off strings.Builder
	for _, j := range jobs {
		cmd := oneLine(strings.Join(j.Argv, " "), 200)
		if j.State == core.JobFailed {
			fmt.Fprintf(&off, "- `%s`\n", cmd)
		} else {
			fmt.Fprintf(&on, "- `galactus logs %s -f` for: `%s`\n", j.ID, cmd)
		}
	}
	text := ""
	if on.Len() > 0 {
		text = "\nYour commands on the user's machines went on without interruption. Do not run them again: these print the output from the beginning, wait for the end and exit with the command's exit code:\n" + on.String()
	}
	if off.Len() > 0 {
		text += "\nThese had not begun on a machine, or could not go on; run them again if you still need them:\n" + off.String()
	}
	if m.deps.Deploying != nil {
		if s, err := m.deps.Store.GetSession(context.Background(), sessionID); err == nil {
			if on, _ := m.deps.Deploying(context.Background(), s.ProjectID, []string{sessionID}); on {
				text += "\nThe deployment you started goes on by itself; do not start it again. `galactus deploy-logs latest -f` follows it to its end.\n"
			}
		}
	}
	return text
}

// Continuing reports whether the session was cut off by a restart of
// galactusd and is about to be continued.
func (m *Manager) Continuing(sessionID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.continuing[sessionID]
	return ok
}

// resumeWaits are the waits between attempts to start a session after a
// restart: what it needs may not be up yet.
var resumeWaits = []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute}

// resume puts a session back to work after a restart: the turn that was cut
// off first, then the queued messages.
func (m *Manager) resume(sessionID string) {
	defer m.wg.Done()
	m.mu.Lock()
	turn, wasCut := m.continuing[sessionID]
	m.mu.Unlock()
	// A stop of the user meanwhile is seen to here (Interrupt); after the last
	// time it is Interrupt's again.
	stopped := func(last bool) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		stop := m.dontContinue[sessionID]
		delete(m.dontContinue, sessionID)
		if last && !stop {
			delete(m.continuing, sessionID)
		}
		return stop && wasCut
	}
	defer func() {
		for last := stopped(true); last; last = stopped(true) {
			m.stopContinuing(sessionID)
			wasCut = false
		}
		m.mu.Lock()
		delete(m.continuing, sessionID)
		delete(m.dontContinue, sessionID)
		m.mu.Unlock()
	}()
	var err error
	for i := 0; ; i++ {
		if stopped(false) {
			m.stopContinuing(sessionID)
			wasCut = false
		}
		var r *run
		r, err = m.active(context.Background(), sessionID)
		if err == nil && wasCut {
			err = r.continueTurn(turn)
		}
		if err == nil {
			r.kick()
			return
		}
		if m.isClosed() {
			return // the next galactusd tries again
		}
		if s, gerr := m.deps.Store.GetSession(context.Background(), sessionID); gerr == nil && s.State == core.SessionClosed || errors.Is(gerr, core.ErrNotFound) {
			return // the user closed it meanwhile
		}
		if i == len(resumeWaits) {
			break // the follow-up tries on, for about a day
		}
		m.log.Warn("session: cannot continue after the restart yet", "session", sessionID, "err", err, "next_try_in", resumeWaits[i])
		select {
		case <-time.After(resumeWaits[i]):
		case <-m.stop:
			return
		}
	}
	m.log.Error("session: cannot continue after the restart", "session", sessionID, "err", err)
	if wasCut {
		m.record(context.Background(), sessionID, core.EventError, map[string]string{
			"message": "the session could not be continued after the restart of galactusd: " + err.Error() + ". It is tried again later."})
	}
}

// stopContinuing stops the turn a restart cut off, whether it is still to be
// continued or is already.
func (m *Manager) stopContinuing(sessionID string) {
	ctx := context.Background()
	r := m.lookup(sessionID)
	if r != nil {
		<-r.ready
	}
	if r == nil || r.err != nil {
		if err := m.changeMeta(ctx, sessionID, func(meta *sessionMeta) { meta.Turn, meta.Continued = "", 0 }); err != nil {
			m.log.Error("session: cannot store session meta", "session", sessionID, "err", err)
		}
		m.recordState(ctx, sessionID, core.SessionIdle, interruptedDetail, nil)
		return
	}
	if r.dropContinuing(true) {
		return
	}
	if err := r.interrupt(ctx, false); err != nil {
		m.log.Warn("session: cannot stop the turn", "session", sessionID, "err", err)
	}
}

// dropContinuing takes back a cut off turn that is to be continued and has not
// begun. unqueued: it may not even be in the queue yet. It returns false when
// there is none.
func (r *run) dropContinuing(unqueued bool) bool {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.mu.Lock()
	queued := len(r.queue) > 0 && r.queue[0].Continues != ""
	if r.turn != nil || !queued && !(unqueued && len(r.queue) == 0) {
		r.mu.Unlock()
		return false
	}
	if queued {
		r.queue = r.queue[1:]
		r.saveQueueLocked()
	}
	r.turnOverLocked()
	more := len(r.queue) > 0
	r.mu.Unlock()
	if more {
		r.note("turn interrupted; continuing with the queued message", nil)
	} else {
		r.setState(core.SessionIdle, interruptedDetail)
	}
	return true
}

// continueTurn picks up the turn a restart cut off, on the same
// conversation, unless something else happened in the session meanwhile.
func (r *run) continueTurn(turn string) error {
	r.mu.Lock()
	if r.closed || r.attached || r.moving || r.hold || r.turn != nil || r.s.State != core.SessionIdle {
		r.mu.Unlock()
		return nil
	}
	msg := message{Text: turn, Continues: turn, Auto: true}
	if r.s.AgentRef != "" && r.meta.RefCreated {
		msg.Text = restartContinuePrompt + turn
	} // else the agent never saw the message
	known := msg.Text != turn
	r.meta.Continued++
	r.saveMetaLocked()
	r.mu.Unlock()
	if known {
		if lost := r.lostAgents(); lost != "" {
			msg.Text += "\n" + lost
		}
		msg.Text += r.m.lostDelegates(r.id) + r.m.jobsLeft(r.id)
	}
	r.note("galactusd is back; the session continues automatically", map[string]any{"resumed": true})
	_, err := r.enqueue(msg, true)
	return err
}

// keepPrompt stores the first message of a session that was created while
// galactusd shuts down; the next galactusd delivers it.
func (m *Manager) keepPrompt(ctx context.Context, sessionID string, msg message) error {
	if strings.TrimSpace(msg.Text) == "" {
		return nil
	}
	msg.ID, msg.Time = core.NewID(), time.Now()
	b, err := json.Marshal([]message{msg})
	if err != nil {
		return err
	}
	if err := m.deps.Store.KVPut(context.WithoutCancel(ctx), kvNamespace, "queue/"+sessionID, b); err != nil {
		return fmt.Errorf("session %s: keeping its first message for after the restart: %w", sessionID, err)
	}
	return nil
}
