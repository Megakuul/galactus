package session

import (
	"context"
	"fmt"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
)

const handoffMemoryPrompt = "This session is being handed over to another agent account. The next agent continues the work on this branch " +
	"and has no access to this conversation. Bring the project memory up to date now: docs/STATUS.md (the current state, what is in progress, " +
	"concrete next steps, anything half-done in the working tree), and docs/DECISIONS.md, docs/REQUIREMENTS.md and docs/IDEA.md where this " +
	"session decided or changed something. Write down what the next agent needs to know and cannot see from the code. " +
	"Then commit all your work, including the memory files. Do not start any new work."

const handoffStartPrompt = "You are taking over the work on this project from another agent session, possibly a different model. " +
	"You have no access to its conversation. Rebuild your context from:\n" +
	"- the project memory files docs/IDEA.md, docs/REQUIREMENTS.md, docs/STATUS.md and docs/DECISIONS.md,\n" +
	"- the repository itself,\n" +
	"- the git log of the current branch, and uncommitted changes in the working tree (git status, git diff).\n" +
	"Do not change any files yet. Reply with a short summary of your understanding of the project and of the state of the work, " +
	"followed by your open questions. The user reads it and confirms before you continue."

// Handoff moves a session's work to another account, possibly of another
// provider (requirements R2.4, R2.5): the old agent brings the memory files
// up to date if its account can still run, a new session starts on the
// target account in the same working tree, and the old session is closed.
// The new session's first turn reports its understanding; the user sees it
// arrive as that turn's reply.
func (m *Manager) Handoff(ctx context.Context, sessionID, toAccountID string) (core.Session, error) {
	old, err := m.active(ctx, sessionID)
	if err != nil {
		return core.Session{}, err
	}
	target, err := m.deps.Accounts.Get(ctx, toAccountID)
	if err != nil {
		return core.Session{}, fmt.Errorf("account %q: %w", toAccountID, err)
	}
	if target.Disabled {
		return core.Session{}, fmt.Errorf("%w: account %q is disabled", core.ErrInvalid, toAccountID)
	}
	if _, err := adapterFor(target.Provider); err != nil {
		return core.Session{}, fmt.Errorf("%w: %w", core.ErrInvalid, err)
	}
	prev := old.session()
	if target.ID == prev.AccountID {
		return core.Session{}, fmt.Errorf("%w: session %s already runs on account %q", core.ErrInvalid, sessionID, toAccountID)
	}
	old.mu.Lock()
	attached := old.attached
	old.mu.Unlock()
	if attached {
		return core.Session{}, fmt.Errorf("session %s has a terminal attached; detach it first: %w", sessionID, core.ErrConflict)
	}
	targetName := fmt.Sprintf("%s account %q", target.Provider, firstNonEmpty(target.Label, target.ID))

	// Step 1: the old agent updates the memory, if it can still run.
	note := m.handoffMemory(ctx, old, prev, targetName)
	if err := ctx.Err(); err != nil {
		return core.Session{}, err
	}

	// Step 2: the new session, created before the old one is closed so a
	// failure here leaves the old session usable.
	in := core.StartSession{ProjectID: prev.ProjectID, Agent: target.Provider, AccountID: target.ID, Title: prev.Title}
	if target.Provider == prev.Agent {
		// Model names mean nothing to another provider's CLI.
		in.Model, in.Effort = prev.Model, prev.Effort
	}
	ns, err := m.start(ctx, in, old, false)
	if err != nil {
		old.emit(core.EventError, map[string]string{"message": "handoff to " + targetName + " failed: " + err.Error()})
		return core.Session{}, fmt.Errorf("handoff: %w", err)
	}

	// Step 3: only one agent may work in the tree.
	if err := m.close(ctx, old.id, fmt.Sprintf("handed off to session %s on the %s", ns.ID, targetName), false); err != nil {
		m.log.Error("session: closing the session after handoff", "session", old.id, "err", err)
	}

	nr, err := m.active(ctx, ns.ID)
	if err != nil {
		return ns, err
	}
	nr.note(fmt.Sprintf("continues session %s (%s) after a handoff, on the same branch and working tree. %s", prev.ID, prev.Agent, note),
		map[string]any{"handoff_from": prev.ID})
	prompt := handoffStartPrompt
	if note != "" {
		prompt += "\n\nNote from Galactus: " + note
	}
	// NoMemory: this turn is asked not to change files.
	if _, err := nr.enqueue(message{Text: prompt, Auto: true, NoMemory: true}, false); err != nil {
		return nr.session(), err
	}
	return nr.session(), nil
}

// handoffMemory runs the old agent's last turn and returns a note for the
// new agent about how reliable the memory files are.
func (m *Manager) handoffMemory(ctx context.Context, old *run, prev core.Session, targetName string) string {
	limited := prev.State == core.SessionLimited
	if acc, err := m.deps.Accounts.Get(ctx, prev.AccountID); err == nil && acc.Usage.LimitedUntil.After(time.Now()) {
		limited = true
	}
	if limited {
		const note = "The previous session's account was at its usage limit, so it could not bring the memory files up to date before the handoff. " +
			"They may be behind the code; trust the repository and the git log where they disagree."
		old.note("handoff to the "+targetName+": this account is at its usage limit, so the memory update is skipped. "+
			"The new session starts from the memory files as they are.", nil)
		return note
	}
	old.note("handoff to the "+targetName+": asking this agent to bring the memory files up to date first", nil)
	done := make(chan agent.TurnEnd, 1)
	old.mu.Lock()
	old.hold = false // a failed session gets this one more turn
	old.mu.Unlock()
	if _, err := old.enqueue(message{Text: handoffMemoryPrompt, Auto: true, NoMemory: true, done: done}, false); err != nil {
		return "The previous session could not be asked to update the memory files (" + err.Error() + "); they may be behind the code."
	}
	timeout := time.NewTimer(m.handoffTimeout)
	defer timeout.Stop()
	var end agent.TurnEnd
	select {
	case end = <-done:
	case <-ctx.Done():
		return ""
	case <-timeout.C:
		ictx, cancel := context.WithTimeout(context.Background(), 2*m.interruptGrace)
		_ = old.interrupt(ictx, false)
		cancel()
		return "The previous session did not finish updating the memory files in time; they may be incomplete. Check them against the repository and the git log."
	}
	switch {
	case end.Limit != nil:
		return "The previous session ran into its usage limit while updating the memory files; they may be incomplete. Check them against the repository and the git log."
	case end.Failed || end.Interrupted:
		return "The previous session's memory update did not complete (" + firstNonEmpty(end.Message, "interrupted") + "); the memory files may be behind the code."
	}
	return ""
}
