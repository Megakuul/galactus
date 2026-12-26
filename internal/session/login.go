package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
)

// An account whose login is gone (core.Account.NeedsLogin). It is marked by
// whatever finds out, a turn, a side question or an account check, and only
// a login clears the mark: no other answer of a CLI proves that a token works,
// since the CLIs' own status commands merely look at the file.

// accountName is how an account is called in what the user reads.
func accountName(a core.Account) string {
	return fmt.Sprintf("%s account %q", agentName(a.Provider), firstNonEmpty(a.Label, a.ID))
}

// agentName is the agent's name as people write it.
func agentName(k core.AgentKind) string {
	switch k {
	case core.AgentClaude:
		return "Claude"
	case core.AgentCodex:
		return "Codex"
	case core.AgentAntigravity:
		return "Antigravity"
	case core.AgentGemini:
		return "Gemini"
	}
	return string(k)
}

// loginLost marks an account a CLI just refused to work with.
func (m *Manager) loginLost(a core.Account) { m.setNeedsLogin(a, true, true) }

func (m *Manager) setNeedsLogin(a core.Account, needs, tell bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.deps.Accounts.SetNeedsLogin(ctx, a.ID, needs, tell); err != nil {
		m.log.Error("session: cannot store whether an account needs a login", "account", a.ID, "needs_login", needs, "err", err)
		return
	}
	if needs {
		m.log.Warn("session: an account has no usable login", "account", a.ID, "provider", a.Provider)
	}
}

// loginEnded finds out what a login terminal that just closed has achieved.
func (m *Manager) loginEnded(ctx context.Context, accountID string) {
	closed := time.Now()
	account, err := m.deps.Accounts.Get(ctx, accountID)
	if err != nil || !m.autoChecks && !account.NeedsLogin {
		return
	}
	for range 2 {
		account, err = m.CheckAccount(ctx, accountID)
		if err != nil {
			if ctx.Err() == nil {
				m.log.Info("session: account check after a login", "account", accountID, "err", err)
			}
			return
		}
		if !account.Info.CheckedAt.Before(closed) {
			break
		}
		// That was a check from before the login ended; ask once more.
	}
	// A login on a stage has cleared the mark already (adoptLogin); where the
	// CLI works in the account's directory its word is all there is.
	adapter, err := adapterFor(account.Provider)
	if err != nil {
		return
	}
	if _, private := adapter.(agent.PrivateConfig); private {
		return
	}
	if account.NeedsLogin && account.Info.LoggedIn && !account.Info.CheckedAt.Before(closed) {
		m.setNeedsLogin(account, false, false)
	}
}

// ------------------------------------------------------------------ switch

const loginContinuePrompt = "Your last turn was cut off because the account you were working on lost its login. The work goes on now. " +
	"Files you already changed are as you left them. Check the state of the working tree, then continue. The message you were working on was:\n\n"

const loginBackgroundPrompt = "The account you were working on lost its login while you were working on your own after your last turn, and background tasks that were running have ended. " +
	"Check where you stopped and what those tasks had got done, then continue the work."

const loginFreshPrompt = "\nThe conversation of that session can no longer be opened. " +
	"Continue the work right away; do not wait for a confirmation. The message being worked on was:\n\n"

// withLogin runs the turn of a message. When the account turns out to have no
// login, it is marked and the turn runs again on another account of the same
// agent, until one works or none is left. In that case retry is what has to
// be delivered once an account can be used again.
func (r *run) withLogin(t *turn, msg message) (end agent.TurnEnd, retry *message) {
	// The turns of a handoff and of a pause belong to the account the session
	// is on; whoever asked for them goes on without.
	stay := msg.handoff || msg.Pause
	prompt := msg.Text + r.briefNote(msg)
	worked := false
	lost := agent.TurnEnd{Failed: true, NotLoggedIn: true, NoRetry: true}
	r.mu.Lock()
	waited, reopened := r.meta.AwaitLogin, r.meta.Reopened
	if waited || reopened {
		r.meta.AwaitLogin, r.meta.Reopened = false, false
		r.saveMetaLocked()
	}
	leave := r.leave
	r.mu.Unlock()
	tried := map[string]bool{}
	moved := !stay && leave.ID != "" && r.moveFromLimit(leave)
	r.mu.Lock()
	r.leave = core.Picked{} // only now: until then the old account's limits must not stop this turn
	r.mu.Unlock()
	switch {
	case moved:
		end = r.resumeElsewhere(t, msg, prompt)
	case !stay && r.needsLogin():
		tried[r.acct().ID] = true
		end = lost
	case waited || msg.Shown || reopened:
		// The last attempt had no login; the CLI may have named a
		// conversation that it never began. Or the session was closed, and
		// its conversation is deleted or belongs to another account.
		end = r.resumeElsewhere(t, msg, prompt)
	default:
		end = r.attempt(t, msg, prompt)
	}
	for end.NotLoggedIn {
		// Most often the token has merely expired, or was renewed meanwhile:
		// once per account the login is renewed and the turn runs again.
		account, state := r.acct(), loginRefused
		if tried[account.ID] {
			r.m.loginLost(account)
		} else {
			state = r.m.loginFailed(account, r.accessToken())
		}
		worked = worked || r.worked.Swap(false)
		if worked && !msg.Auto {
			prompt = loginContinuePrompt + msg.Text
		}
		if stay || stopRequested(t, r) {
			return end, nil
		}
		tried[account.ID] = true
		if state == loginRenewed {
			r.stopProc(true)
			end = r.resumeElsewhere(t, msg, prompt)
			continue
		}
		r.freshAccounts()
		next, err := r.otherAccount(tried)
		if err == nil {
			err = r.changeAccount(next, state)
		}
		if err != nil {
			r.m.log.Warn("session: no account can take over from one without a login", "session", r.id, "err", err)
			again := msg
			again.Text, again.Auto, again.Shown, again.done = prompt, true, true, nil
			again.Continues = firstNonEmpty(msg.Continues, msg.Text)
			return end, &again
		}
		end = r.resumeElsewhere(t, msg, prompt)
	}
	return end, nil
}

// moveFromLimit moves the session to an account with room.
func (r *run) moveFromLimit(to core.Picked) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a, err := r.m.deps.Accounts.Get(ctx, to.ID)
	if err == nil {
		err = r.changeAccount(core.Picked{Account: a, Why: to.Why}, limitReached)
	}
	if err != nil {
		r.m.log.Warn("session: cannot move away from a usage limit", "session", r.id, "account", to.ID, "err", err)
	}
	return err == nil
}

// resumeElsewhere runs the turn on the account the session has just moved to:
// in the same conversation if there is one and the CLI can open it there, else
// in a new one that is given Galactus's record of the old.
func (r *run) resumeElsewhere(t *turn, msg message, prompt string) agent.TurnEnd {
	r.mu.Lock()
	resumable := r.s.AgentRef != "" && r.meta.RefCreated
	r.mu.Unlock()
	if resumable {
		r.trying.Store(true)
		end := r.attempt(t, msg, prompt)
		r.trying.Store(false)
		if !end.Failed || end.NotLoggedIn || end.Limit != nil || r.worked.Load() || stopRequested(t, r) {
			return end
		}
		r.m.log.Info("session: the conversation could not be continued on another account", "session", r.id, "err", end.Message)
		r.stopProc(false)
	}
	r.freshConversation()
	if !r.hasHistory() {
		return r.attempt(t, msg, prompt)
	}
	handover, err := r.m.composeHandover(context.Background(), r, "The conversation itself cannot be opened any more: the session moved to another account, or its files were deleted some days after it was closed.")
	path := filepath.Join(r.base, "ro", handoverFile)
	if err == nil {
		err = os.WriteFile(path, []byte(handover), 0o644)
	}
	if err != nil {
		r.m.log.Error("session: writing the record of the conversation for another account", "session", r.id, "err", err)
		return r.attempt(t, msg, prompt)
	}
	r.note("the conversation could not be opened any more; the agent continues in a new one with Galactus's record of it", nil)
	return r.attempt(t, msg, fmt.Sprintf(handoffStartPrompt, path)+loginFreshPrompt+msg.Text+r.briefNote(msg))
}

// freshConversation makes the next process start a new conversation.
func (r *run) freshConversation() {
	r.mu.Lock()
	r.meta.RefCreated = false
	r.mu.Unlock()
	r.saveMeta()
	r.update(func(s *core.Session) { s.AgentRef = r.adapter.NewRef() })
}

// hasHistory says whether the agent has said or done anything in the session.
func (r *run) hasHistory() bool {
	events, err := r.m.deps.Store.TailEvents(context.Background(), r.id, 0, 500)
	if err != nil {
		return false
	}
	return len(events) == 500 || slices.ContainsFunc(events, func(e core.Event) bool {
		return e.Kind == core.EventAssistant || e.Kind == core.EventToolUse
	})
}

func (r *run) needsLogin() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a, err := r.m.deps.Accounts.Get(ctx, r.acct().ID)
	return err == nil && a.NeedsLogin
}

// asUser restricts ctx to the accounts the session's user may use and its
// project allows.
func (m *Manager) asUser(ctx context.Context, sessionID string) context.Context {
	project, err := m.projectOf(ctx, sessionID)
	ctx = core.NarrowAccounts(ctx, func(id string) bool { return err == nil && project.AllowsAccount(id) })
	acc := m.deps.Access
	if acc == nil {
		return ctx
	}
	user := acc.SessionActor(ctx, sessionID)
	if user == "" {
		return ctx
	}
	return core.NarrowAccounts(ctx, func(id string) bool { return acc.MayUse(ctx, user, core.KindAccount, id) })
}

func (m *Manager) projectOf(ctx context.Context, sessionID string) (core.Project, error) {
	s, err := m.deps.Store.GetSession(ctx, sessionID)
	if err != nil {
		return core.Project{}, err
	}
	return m.deps.Projects.Get(ctx, s.ProjectID)
}

// refuseAccount is the error for an account that an isolated project keeps
// out, nil for one it may be worked on with.
func refuseAccount(p core.Project, a core.Account) error {
	if p.AllowsAccount(a.ID) {
		return nil
	}
	return fmt.Errorf("%w: the project %s is isolated and the account %q is not one of its accounts", core.ErrForbidden, p.Name, firstNonEmpty(a.Label, a.ID))
}

func (r *run) staysOnAccount() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.meta.Pictures
}

// freshAccounts reads the usage of the accounts the session may use again
// where it is old. It belongs before otherAccount when work moves there.
func (r *run) freshAccounts() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*freshUsageWait)
	defer cancel()
	r.m.freshUsage(r.m.asUser(ctx, r.id), r.session().Agent)
}

// otherAccount picks an account of the same agent, except those tried and
// those whose login could not be renewed just now.
func (r *run) otherAccount(tried map[string]bool) (core.Picked, error) {
	if r.staysOnAccount() {
		return core.Picked{}, fmt.Errorf("%w: pictures are made on the account they were begun on", core.ErrNoAccount)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	allowed := core.AccountFilter(r.m.asUser(ctx, r.id))
	return r.m.deps.Accounts.Pick(core.WithAccountFilter(ctx, func(id string) bool {
		return !tried[id] && !r.m.loginUnsure(id) && (allowed == nil || allowed(id))
	}), r.session().Agent, "")
}

// changeAccount moves the session to another account of its agent. Nothing of
// the old account's login may reach the new one, so the session's copy goes
// in the same step.
func (r *run) changeAccount(next core.Picked, why loginState) error {
	from, to := r.acct(), next.Account
	r.stopProc(true)
	if pc, ok := r.adapter.(agent.PrivateConfig); ok {
		if err := r.replaceLogin(pc, to); err != nil {
			return fmt.Errorf("moving to the %s: %w", accountName(to), err)
		}
	} else {
		// The CLI works in the account's own directory, conversations
		// included, so they stay behind.
		home := filepath.Join(r.base, "home")
		if hl, ok := r.adapter.(agent.HomeLinks); ok {
			for name := range hl.HomeLinks(r.agentSession()) {
				if _, err := os.Readlink(filepath.Join(home, name)); err == nil {
					_ = os.Remove(filepath.Join(home, name))
				}
			}
		}
		if err := os.MkdirAll(to.ConfigDir, 0o700); err != nil {
			return err
		}
		r.mu.Lock()
		r.account, r.configDir = to, to.ConfigDir
		r.mu.Unlock()
		if err := agent.LinkHome(r.adapter, r.agentSession(), home); err != nil {
			return err
		}
		if err := r.bindPrivateDirs(""); err != nil {
			return err
		}
		r.freshConversation()
	}
	r.mu.Lock()
	r.meta.HeadroomUsed = nil // it was the other account's
	r.mu.Unlock()
	r.saveMeta()
	lost := fmt.Sprintf("The %s has lost its login.", accountName(from))
	gone := "the account before lost its login"
	switch why {
	case limitReached:
		lost = fmt.Sprintf("The %s has no allowance left for this session.", accountName(from))
		gone = "the account before had no allowance left"
	case loginUnsure:
		lost = fmt.Sprintf("The login of the %s has expired and could not be renewed just now.", accountName(from))
		gone = "the login of the account before could not be renewed"
	}
	r.update(func(s *core.Session) { s.AccountID, s.AccountWhy = to.ID, next.Why+"; "+gone })
	r.note(lost+" The session goes on with the "+accountName(to)+".",
		map[string]any{"account": to.ID, "account_from": from.ID})
	return nil
}

func (r *run) replaceLogin(pc agent.PrivateConfig, to core.Account) error {
	dir := r.config()
	if as, ok := r.adapter.(agent.AccountState); ok {
		if err := as.ChangeAccount(to.ConfigDir, dir); err != nil {
			return err
		}
	}
	credMu.Lock()
	defer credMu.Unlock()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Remove(pc.CredentialFile()); err != nil && !os.IsNotExist(err) {
		return err
	}
	r.mu.Lock()
	r.account = to
	r.mu.Unlock()
	return nil
}

// noLoginText says that a turn had no account to run on. waits: the session
// goes on by itself once there is one.
func (r *run) noLoginText(waits bool) string {
	a := r.acct()
	if !r.needsLogin() {
		text := fmt.Sprintf("The login of the %s has expired and could not be renewed just now: the provider did not answer", accountName(a))
		if waits {
			return text + ". The session tries again by itself."
		}
		return text + ". Send a message to try again."
	}
	text := fmt.Sprintf("The %s has lost its login", accountName(a))
	_, err := r.otherAccount(map[string]bool{a.ID: true})
	var none *core.NoAccountError
	if r.staysOnAccount() {
		text += ", and pictures do not move to another account by themselves"
	} else if errors.As(err, &none) && !none.Until.IsZero() {
		text += fmt.Sprintf(", and every other %s account is at its usage limit until %s", agentName(a.Provider), none.Until.Format(time.RFC3339))
	} else if err != nil {
		text += fmt.Sprintf(", and there is no other %s account that can take over", agentName(a.Provider))
	}
	text += fmt.Sprintf(". Log in to %q under Accounts", firstNonEmpty(a.Label, a.ID))
	if waits {
		return text + "; the session then continues by itself."
	}
	return text + ", then send a message to go on."
}

// selfTurnLostLogin handles a turn the CLI started by itself (background
// work) that found no login. The next turn moves to another account if the
// login cannot be renewed.
func (r *run) selfTurnLostLogin() {
	r.m.loginFailed(r.acct(), r.accessToken())
	r.mu.Lock()
	still := r.turn == nil && !r.closed && !r.attached && r.meta.Pause == nil
	r.mu.Unlock()
	if !still {
		return
	}
	if _, err := r.enqueue(message{Text: loginBackgroundPrompt, Auto: true}, true); err != nil {
		r.m.log.Warn("session: cannot continue after a lost login", "session", r.id, "err", err)
	}
}

// continueLoggedOut continues the sessions that wait for a login, as soon as
// an account they may use has one. It reads the Store, like continueLimited.
func (m *Manager) continueLoggedOut(now time.Time) {
	ctx := context.Background()
	sessions, err := m.deps.Store.ListSessions(ctx, "")
	if err != nil {
		return
	}
	var accounts []core.Account
	for _, s := range sessions {
		if s.State != core.SessionFailed {
			continue
		}
		meta, err := m.loadMeta(ctx, s.ID)
		if err != nil || !meta.AwaitLogin {
			continue
		}
		if accounts == nil {
			if accounts, err = m.deps.Accounts.List(ctx); err != nil {
				return
			}
		}
		allow := core.AccountFilter(m.asUser(ctx, s.ID))
		if !slices.ContainsFunc(accounts, func(a core.Account) bool {
			if a.Provider != s.Agent || a.NeedsLogin || m.loginUnsure(a.ID) {
				return false
			}
			if a.ID == s.AccountID {
				return true
			}
			blocked, _ := a.Spendable(now).Blocked(now)
			return !blocked && !a.Disabled && (allow == nil || allow(a.ID))
		}) {
			continue
		}
		if r, err := m.active(ctx, s.ID); err == nil {
			r.resumeAfterLogin()
		}
	}
}

func (r *run) resumeAfterLogin() {
	r.stateMu.Lock()
	r.mu.Lock()
	ok := !r.closed && !r.attached && !r.moving && r.turn == nil && r.hold && r.meta.AwaitLogin && r.meta.Pause == nil && r.s.State == core.SessionFailed
	if ok {
		r.hold, r.meta.AwaitLogin = false, false
		r.saveMetaLocked()
		ok = len(r.queue) > 0
	}
	r.mu.Unlock()
	if ok {
		r.setState(core.SessionRunning, "the session tries again to continue")
	}
	r.stateMu.Unlock()
	r.kick()
}
