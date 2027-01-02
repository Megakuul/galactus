package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
)

// Pausing a session (decision D56). The turn in progress is stopped, the
// agent writes down exactly where it and its sub-agents are, every process
// of the session ends, and the session stays paused, also over a restart of
// galactusd, until the user resumes it. Then the agent gets its own note
// back and continues from there. Messages sent meanwhile wait in the queue.
//
// The note is the agent's last message, kept in the session's meta record
// and in the event that announces the pause. It is not a file: nothing of it
// can end up in a commit, and galactusd reads nothing the agent placed.

// pauseRecord is what a paused session needs to continue.
type pauseRecord struct {
	Since time.Time `json:"since"`
	// Settled: every process has ended. Until then the agent is still
	// writing its status.
	Settled bool `json:"settled,omitempty"`
	// Working: the pause cut work off, so resuming picks it up. Otherwise
	// the session was at rest and goes back to that.
	Working bool `json:"working,omitempty"`
	// Status is the agent's own note; empty when it could not write one, for
	// the reason in NoStatus.
	Status   string `json:"status,omitempty"`
	NoStatus string `json:"no_status,omitempty"`
	// Agents are the sub-agents that were at work, as the event stream
	// shows them; Tasks the background commands that were stopped.
	Agents []pausedAgent `json:"agents,omitempty"`
	Tasks  []string      `json:"tasks,omitempty"`
	// Limited and Failed: what the session goes back to when resumed.
	Limited      bool      `json:"limited,omitempty"`
	LimitedUntil time.Time `json:"limited_until,omitzero"`
	Failed       bool      `json:"failed,omitempty"`
	// Nagged: the memory check was silenced for the status turn.
	Nagged bool `json:"nagged,omitempty"`
}

// pausedAgent is one sub-agent the pause stopped.
type pausedAgent struct {
	ID          string `json:"id"`
	Description string `json:"description,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Prompt      string `json:"prompt,omitempty"`
	Background  bool   `json:"background,omitempty"`
	// Steps counts its tool calls; Recent are the last of them and Said is
	// the last thing it wrote.
	Steps  int      `json:"steps"`
	Recent []string `json:"recent,omitempty"`
	Said   string   `json:"said,omitempty"`
}

const pauseCutOff = "galactusd was restarted before the agent had written down its status; what Raincall recorded is used instead."

const (
	pauseEventWindow = 5000 // events looked through for sub-agents
	pauseRecentSteps = 6
	pauseMaxStatus   = 64 << 10
)

// Pause stops a session so that it can continue later where it is. It
// returns once the pause is under way: writing the status takes the agent a
// moment, and the session is in state paused when that is done. Pausing a
// paused session does nothing.
func (m *Manager) Pause(ctx context.Context, sessionID string) error {
	r, err := m.active(ctx, sessionID)
	if err != nil {
		return err
	}
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.mu.Lock()
	switch {
	case r.closed:
		r.mu.Unlock()
		return fmt.Errorf("session %s is closed: %w", sessionID, core.ErrConflict)
	case r.attached:
		r.mu.Unlock()
		return fmt.Errorf("session %s has a terminal attached; detach it first: %w", sessionID, core.ErrConflict)
	case r.moving:
		r.mu.Unlock()
		return fmt.Errorf("session %s is being handed off: %w", sessionID, core.ErrConflict)
	case r.meta.DelegateOf != "":
		r.mu.Unlock()
		return fmt.Errorf("session %s does a task for session %s, which waits for it; pause that one: %w", sessionID, r.meta.DelegateOf, core.ErrConflict)
	case r.meta.Pause != nil:
		r.mu.Unlock()
		return nil
	}
	rec := &pauseRecord{
		Since:   time.Now(),
		Working: r.turn != nil || len(r.tasks) > 0 || r.selfTurn,
		Limited: r.s.State == core.SessionLimited, LimitedUntil: r.s.LimitedUntil,
		Failed: r.s.State == core.SessionFailed,
	}
	tasks := append([]agent.Task(nil), r.tasks...)
	// From here the loop starts no turn but the status turn.
	r.meta.Pause = rec
	held := r.hold
	if r.settle != nil {
		r.settle.Stop()
		r.settle = nil
	}
	r.mu.Unlock()
	r.saveMeta()

	if !rec.Working {
		r.settlePauseLocked("")
		return nil
	}
	r.note("pausing: the agent is stopped and writes down where it is, then its processes and sub-agents end", map[string]any{"pausing": true})
	go r.pause(rec, tasks, held)
	return nil
}

// pause does the work of Pause: interrupt, status turn, end of processes. A
// shutdown in between is settled by shutdown itself.
func (r *run) pause(rec *pauseRecord, tasks []agent.Task, held bool) {
	// Which sub-agents are at work has to be read before the interrupt: it
	// makes the CLI report a result for their calls.
	found := r.openAgents(tasks)
	ictx, cancel := context.WithTimeout(context.Background(), 3*r.m.interruptGrace)
	err := r.interrupt(ictx, false)
	cancel()
	if err != nil {
		r.m.log.Warn("session: the turn did not stop for the pause", "session", r.id, "err", err)
	}
	r.describeAgents(found)
	r.mu.Lock()
	rec.Agents = found
	for _, t := range tasks {
		if !agentTask(t.Kind) {
			rec.Tasks = append(rec.Tasks, firstNonEmpty(t.Description, t.ID))
		}
	}
	// The turn that was stopped may have run into the limit before.
	limited := rec.Limited
	r.mu.Unlock()

	var status, why string
	switch {
	case held:
		// Only background work was left, on an account that cannot answer.
		why = "the account could not run another turn"
	case limited:
		why = "the account had reached its usage limit"
	default:
		status, why = r.askStatus(rec)
	}
	select {
	case <-r.stopped:
		return
	default:
	}
	r.mu.Lock()
	rec.Status, rec.NoStatus = status, why
	r.mu.Unlock()
	r.stopProc(true)
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.settlePauseLocked("")
}

// askStatus runs the turn in which the agent writes its status and returns
// what it wrote, or why there is none.
func (r *run) askStatus(rec *pauseRecord) (status, why string) {
	r.silenceMemoryCheck(rec)
	mark := r.lastEvent()
	done := make(chan agent.TurnEnd, 1)
	if _, err := r.enqueue(message{Text: pausePrompt(rec), Auto: true, NoMemory: true, Pause: true, done: done}, true); err != nil {
		return "", "the agent could not be asked: " + err.Error()
	}
	timeout := time.NewTimer(r.m.pauseTimeout)
	defer timeout.Stop()
	var end agent.TurnEnd
	select {
	case end = <-done:
	case <-r.stopped:
		return "", "galactusd was stopped"
	case <-timeout.C:
		ictx, cancel := context.WithTimeout(context.Background(), 3*r.m.interruptGrace)
		defer cancel()
		_ = r.interrupt(ictx, false)
		return r.lastReply(mark), fmt.Sprintf("the agent did not finish it within %s", r.m.pauseTimeout)
	}
	status = r.lastReply(mark)
	switch {
	case end.Limit != nil:
		return "", "the account reached its usage limit"
	case end.NotLoggedIn:
		return "", "the account has lost its login"
	case end.Interrupted:
		return status, "it was interrupted"
	case end.Failed:
		return status, firstNonEmpty(end.Message, "the turn failed")
	case status == "":
		return "", "the agent wrote nothing"
	}
	return status, ""
}

// settlePauseLocked ends a pause: from here the session is paused. The
// caller holds stateMu; nothing of the session is running any more.
func (r *run) settlePauseLocked(detail string) {
	r.mu.Lock()
	rec := r.meta.Pause
	if rec == nil || rec.Settled {
		r.mu.Unlock()
		return
	}
	rec.Settled = true
	// The pause holds what is left to do, not the record of a cut off turn.
	r.meta.Turn, r.meta.Continued = "", 0
	extra := map[string]any{"paused": true, "working": rec.Working}
	if rec.Status != "" {
		extra["status"] = rec.Status
	}
	if len(rec.Agents) > 0 {
		extra["agents"] = rec.Agents
	}
	if detail == "" {
		detail = "Every process of the session has ended; resume it to continue"
		if n := len(rec.Agents); n > 0 {
			detail += fmt.Sprintf(", with the %d sub-agent(s) that were at work", n)
		}
		detail += ". Messages sent until then are kept."
		if rec.Working && rec.NoStatus != "" {
			detail += " The agent's own status is missing or incomplete (" + rec.NoStatus + "); what Raincall recorded is used instead."
		}
	}
	r.mu.Unlock()
	r.saveMeta()
	r.setStateWith(core.SessionPaused, detail, extra)
}

// Resume continues a paused session: work the pause cut off is picked up
// with the agent's own note, then the queue is delivered. A session whose
// account was at its limit goes back to waiting for the limit to lift. On a
// session that waits for a limit it means "try now".
func (m *Manager) Resume(ctx context.Context, sessionID string) error {
	if m.packed(sessionID) != nil {
		return m.unpack(sessionID) // which resumes it then
	}
	r, err := m.active(ctx, sessionID)
	if err != nil {
		return err
	}
	if r.session().State == core.SessionLimited {
		if !r.resumeAfterLimit(true) {
			r.kick() // nothing to continue; the session is idle now
		}
		return nil
	}
	r.stateMu.Lock()
	r.mu.Lock()
	rec := r.meta.Pause
	switch {
	case r.closed:
		err = fmt.Errorf("session %s is closed: %w", sessionID, core.ErrConflict)
	case rec == nil:
		err = fmt.Errorf("session %s is not paused: %w", sessionID, core.ErrConflict)
	case !rec.Settled:
		err = fmt.Errorf("session %s is still writing down its status; resume it when it is paused: %w", sessionID, core.ErrConflict)
	}
	if err != nil {
		r.mu.Unlock()
		r.stateMu.Unlock()
		return err
	}
	prompt := message{Text: resumeWorkPrompt(rec, time.Now()), Auto: true, ID: core.NewID(), Time: time.Now()}
	if rec.Working {
		// In one step with the end of the pause: a crash in between must
		// not lose the work. Beyond maxQueue on purpose, it is one more.
		r.queue = append([]message{prompt}, r.queue...)
		r.saveQueueLocked()
		r.meta.LimitedMidTurn = false // the prompt covers it
	}
	r.meta.Pause = nil
	waiting := len(r.queue)
	r.hold = rec.Limited || rec.Failed && waiting == 0
	r.mu.Unlock()
	if rec.Nagged {
		_ = os.Remove(r.naggedFile())
	}
	r.saveMeta()
	extra := map[string]any{"paused": false}
	switch {
	case rec.Limited:
		r.update(func(s *core.Session) { s.State, s.LimitedUntil = core.SessionLimited, rec.LimitedUntil })
		r.note("resumed. The account is still at its usage limit as far as is known; the session continues when it has lifted.", extra)
	case waiting > 0:
		r.setStateWith(core.SessionRunning, "resumed", extra)
	case rec.Failed:
		r.setStateWith(core.SessionFailed, "resumed; the last turn before the pause had failed (send a message to try again)", extra)
	default:
		r.setStateWith(core.SessionIdle, "resumed", extra)
	}
	r.stateMu.Unlock()
	r.syncQueued()
	r.kick()
	return nil
}

// pausedLimit records that the account ran dry while the session was being
// paused. The caller holds stateMu.
func (r *run) pausedLimit(end agent.TurnEnd) {
	until, _ := r.limitLifts(end)
	r.mu.Lock()
	if rec := r.meta.Pause; rec != nil {
		rec.Limited, rec.LimitedUntil = true, until
	}
	r.mu.Unlock()
	r.saveMeta()
	r.reportLimit(end.Limit.Model, until)
}

// silenceMemoryCheck keeps the end-of-turn memory check out of the status
// turn: the agent is told to change nothing in it. The check runs as usual
// in the turn after the pause.
func (r *run) silenceMemoryCheck(rec *pauseRecord) {
	f, err := os.OpenFile(r.naggedFile(), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if !errors.Is(err, os.ErrExist) {
			r.m.log.Debug("session: cannot silence the memory check", "session", r.id, "err", err)
		}
		return
	}
	f.Close()
	r.mu.Lock()
	rec.Nagged = true
	r.mu.Unlock()
}

// naggedFile is hook.sh's marker that the reminder was given for this turn.
func (r *run) naggedFile() string { return filepath.Join(r.base, "state", "nagged") }

// -------------------------------------------------------------- sub-agents

func agentTool(name string) bool { return name == "Agent" || name == "Task" }

// agentTask reports whether a background task is a sub-agent, in the CLI's
// words (local_agent, remote_agent).
func agentTask(kind string) bool { return strings.Contains(kind, "agent") }

func (r *run) tail() []core.Event {
	evs, err := r.m.deps.Store.TailEvents(context.Background(), r.id, 0, pauseEventWindow)
	if err != nil {
		r.m.log.Warn("session: cannot read the session's events for the pause", "session", r.id, "err", err)
	}
	return evs
}

func (r *run) lastEvent() int64 {
	evs, err := r.m.deps.Store.TailEvents(context.Background(), r.id, 0, 1)
	if err != nil || len(evs) == 0 {
		return 0
	}
	return evs[len(evs)-1].Seq
}

// lastReply is the last message the agent itself wrote after mark.
func (r *run) lastReply(mark int64) string {
	evs := r.tail()
	for i := len(evs) - 1; i >= 0 && evs[i].Seq > mark; i-- {
		var d struct {
			Text   string `json:"text"`
			Parent string `json:"parent_tool_use_id"`
		}
		if evs[i].Kind == core.EventAssistant && json.Unmarshal(evs[i].Data, &d) == nil && d.Parent == "" && strings.TrimSpace(d.Text) != "" {
			return cut(strings.TrimSpace(d.Text), pauseMaxStatus)
		}
	}
	return ""
}

// openAgents returns the sub-agents at work: calls of the current turn
// without a result, and those among the CLI's background tasks.
func (r *run) openAgents(tasks []agent.Task) []pausedAgent {
	return agentsAtWork(r.tail(), tasks, false)
}

// lostAgents tells the agent which sub-agents ended with its processes, ""
// if there were none. Only the events know, as the processes are gone.
func (r *run) lostAgents() string {
	found := agentsAtWork(r.tail(), nil, true)
	r.describeAgents(found)
	var b strings.Builder
	writeStopped(&b, found)
	return b.String()
}

// writeStopped names sub-agents to be started again.
func writeStopped(b *strings.Builder, agents []pausedAgent) {
	if len(agents) == 0 {
		return
	}
	b.WriteString("\nSub-agents that were stopped, as Galactus saw them:\n")
	for _, a := range agents {
		a.lines(b)
	}
	b.WriteString("Start each of them again with what is left of its task, telling it what was already found or changed, unless its work is no longer needed.\n")
}

// agentsAtWork reads the sub-agents at work from a session's events. With
// recorded, the events also say which background tasks were in flight.
func agentsAtWork(events []core.Event, tasks []agent.Task, recorded bool) []pausedAgent {
	inFlight := map[string]bool{}
	for _, t := range tasks {
		if agentTask(t.Kind) {
			inFlight[t.ID] = true
		}
	}
	type call struct {
		pausedAgent
		open bool
	}
	calls := map[string]*call{}
	var order []string
	stopped := false // the session came to rest: nothing outlived that
	for _, e := range events {
		var d struct {
			ID    string `json:"id"`
			State string `json:"state"`
			Name  string `json:"name"`
			Input struct {
				Description string `json:"description"`
				Prompt      string `json:"prompt"`
				Kind        string `json:"subagent_type"`
			} `json:"input"`
			Parent    string `json:"parent_tool_use_id"`
			Synthetic bool   `json:"synthetic"`
			Task      struct {
				ID     string `json:"id"`
				Call   string `json:"tool_use_id"`
				Status string `json:"status"`
			} `json:"task"`
		}
		// Inputs of other tools need not fit; those fields stay empty.
		_ = json.Unmarshal(e.Data, &d)
		switch e.Kind {
		case core.EventUser:
			if !d.Synthetic && d.Parent == "" {
				// A new turn: whatever an earlier one left open is gone.
				for _, c := range calls {
					c.open = false
					if recorded && stopped {
						c.Background = false
					}
				}
				stopped = false
			}
		case core.EventToolUse:
			if d.Parent == "" && agentTool(d.Name) && calls[d.ID] == nil {
				calls[d.ID] = &call{open: true, pausedAgent: pausedAgent{ID: d.ID, Description: d.Input.Description, Prompt: d.Input.Prompt, Kind: d.Input.Kind}}
				order = append(order, d.ID)
			}
		case core.EventToolResult:
			if c := calls[d.ID]; c != nil {
				c.open = false
			}
		case core.EventState:
			if c := calls[d.Task.Call]; c != nil {
				c.Background = inFlight[d.Task.ID] || recorded && d.Task.Status == "started"
			}
			switch core.SessionState(d.State) {
			case core.SessionIdle, core.SessionLimited, core.SessionFailed, core.SessionPaused, core.SessionClosed:
				stopped = true
			}
		}
	}
	var out []pausedAgent
	for _, id := range order {
		if c := calls[id]; c.open || c.Background {
			out = append(out, c.pausedAgent)
		}
	}
	return out
}

// describeAgents fills in how far each sub-agent got.
func (r *run) describeAgents(agents []pausedAgent) {
	if len(agents) == 0 {
		return
	}
	byID := map[string]*pausedAgent{}
	for i := range agents {
		byID[agents[i].ID] = &agents[i]
	}
	for _, e := range r.tail() {
		if e.Kind != core.EventAssistant && e.Kind != core.EventToolUse {
			continue
		}
		var d struct {
			Text   string          `json:"text"`
			Name   string          `json:"name"`
			Input  json.RawMessage `json:"input"`
			Parent string          `json:"parent_tool_use_id"`
		}
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		a := byID[d.Parent]
		if a == nil {
			continue
		}
		if e.Kind == core.EventAssistant {
			if t := strings.TrimSpace(d.Text); t != "" {
				a.Said = cut(t, 2000)
			}
			continue
		}
		a.Steps++
		a.Recent = append(a.Recent, d.Name+" "+cut(string(d.Input), 200))
		if len(a.Recent) > pauseRecentSteps {
			a.Recent = a.Recent[1:]
		}
	}
}

// cut shortens s to about n bytes without splitting a character.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

// ----------------------------------------------------------------- prompts

func (a pausedAgent) lines(b *strings.Builder) {
	fmt.Fprintf(b, "- %q", firstNonEmpty(a.Description, "sub-agent"))
	if a.Kind != "" {
		fmt.Fprintf(b, " (%s)", a.Kind)
	}
	if a.Background {
		b.WriteString(", in the background")
	}
	fmt.Fprintf(b, ", call %s, %d steps so far\n", a.ID, a.Steps)
	if a.Prompt != "" {
		fmt.Fprintf(b, "  its task: %s\n", quoteBlock(cut(a.Prompt, 2000)))
	}
	if a.Said != "" {
		fmt.Fprintf(b, "  it last said: %s\n", quoteBlock(a.Said))
	}
	for _, s := range a.Recent {
		fmt.Fprintf(b, "  step: %s\n", quoteBlock(s))
	}
}

func quoteBlock(s string) string { return strings.ReplaceAll(s, "\n", "\n    ") }

func pausePrompt(rec *pauseRecord) string {
	var b strings.Builder
	b.WriteString("The user pauses this session. Your turn was stopped, and as soon as you have answered this message every process of the session ends, " +
		"sub-agents and background commands included. Do not continue the work now, do not start anything and do not change any file; looking at the working tree is fine.\n")
	if len(rec.Agents) > 0 {
		b.WriteString("\nThese sub-agents were at work. This is what Galactus saw of them:\n")
		for _, a := range rec.Agents {
			a.lines(&b)
		}
		b.WriteString("If one of them is still running and you can reach it, ask it for its exact status first, wait for the answer for at most a minute, then stop it.\n")
	}
	if len(rec.Tasks) > 0 {
		b.WriteString("\nBackground commands that will be stopped:\n")
		for _, t := range rec.Tasks {
			fmt.Fprintf(&b, "- %s\n", quoteBlock(cut(t, 300)))
		}
	}
	b.WriteString("\nReply with one message: your exact status, written so that you can continue from it alone at precisely this point. You get it back when the user resumes the session. Say\n" +
		"1. what you are working on and what the user asked for,\n" +
		"2. what is finished and checked,\n" +
		"3. the step you were in the middle of, with files and commands,\n" +
		"4. what is half-done or uncommitted in the working tree,\n" +
		"5. for every sub-agent: its task, what it has found or changed, what is left of it,\n" +
		"6. what still runs elsewhere or is open: detached jobs, questions to the user,\n" +
		"7. the next steps, in order.")
	return b.String()
}

func resumeWorkPrompt(rec *pauseRecord, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The user has resumed this session. It was paused at %s, %s ago. All its processes ended then: sub-agents and background commands are gone, "+
		"jobs that were not detached were stopped, and time has passed for everything outside.\n", rec.Since.UTC().Format(time.RFC3339), now.Sub(rec.Since).Round(time.Second))
	if rec.Status != "" {
		b.WriteString("\nThe status you wrote down before the pause:\n\n" + rec.Status + "\n")
	}
	if rec.Status == "" || rec.NoStatus != "" {
		b.WriteString("\nYour own status is missing or incomplete (" + firstNonEmpty(rec.NoStatus, "unknown reason") + "). Work out from this conversation and the working tree where you were.\n")
	}
	writeStopped(&b, rec.Agents)
	if len(rec.Tasks) > 0 {
		b.WriteString("\nBackground commands that were stopped; start again those you still need:\n")
		for _, t := range rec.Tasks {
			fmt.Fprintf(&b, "- %s\n", quoteBlock(cut(t, 300)))
		}
	}
	b.WriteString("\nLook at the working tree briefly to see that it is as you left it, then continue exactly where you stopped.")
	return b.String()
}
