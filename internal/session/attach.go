package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/sandbox"
)

// terminal is a CLI running interactively on a PTY in a sandbox.
type terminal struct {
	p    *sandbox.Process
	once sync.Once
}

var _ core.Terminal = (*terminal)(nil)

func (t *terminal) Read(b []byte) (int, error)  { return t.p.TTY().Read(b) }
func (t *terminal) Write(b []byte) (int, error) { return t.p.TTY().Write(b) }
func (t *terminal) Resize(cols, rows int) error { return t.p.Resize(cols, rows) }

// Close ends the interactive CLI: politely first, so it can finish writing
// its conversation, then for good.
func (t *terminal) Close() error {
	t.once.Do(func() {
		if err := t.p.Terminate(); err != nil {
			t.p.Kill()
			return
		}
		select {
		case <-t.p.Done():
		case <-time.After(3 * time.Second):
			t.p.Kill()
		}
	})
	<-t.p.Done()
	return nil
}

func winsize(cols, rows int) *sandbox.Winsize {
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	return &sandbox.Winsize{Cols: cols, Rows: rows}
}

const resumePrompt = "A terminal was attached to this conversation while you were working, which paused your turn. " +
	"The terminal is detached now. Continue the work you were doing, taking into account anything that was said or done in the terminal session."

// Attach pauses the headless run and opens the CLI's interactive UI on the
// same conversation in the same sandbox. When the terminal is closed (or the
// CLI exits) the headless run continues: queued messages are delivered, and
// a turn the attach interrupted is picked up again.
//
// What is typed there goes to the CLI, or with "!" to a shell, without
// passing the guard. So it is not for users whose messages are checked, and in a
// project of somebody else not for administrators either.
func (m *Manager) Attach(ctx context.Context, sessionID string, cols, rows int) (core.Terminal, error) {
	if g := m.deps.Guard; g != nil && g.Checks(ctx, core.Actor(ctx)) {
		return nil, fmt.Errorf("%w: only administrators can open a session's terminal, because what is typed there cannot be checked", core.ErrForbidden)
	}
	if g := m.deps.Guard; g != nil {
		s, err := m.deps.Store.GetSession(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		if g.Holds(ctx, core.Actor(ctx), s.ProjectID) {
			return nil, fmt.Errorf("%w: only the owner of the project can open this session's terminal, because what is typed there cannot be checked", core.ErrForbidden)
		}
	}
	r, err := m.active(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	if r.closed || r.attached || r.moving {
		closed, moving := r.closed, r.moving
		r.mu.Unlock()
		if moving {
			return nil, fmt.Errorf("session %s is being handed off: %w", sessionID, core.ErrConflict)
		}
		if closed {
			return nil, fmt.Errorf("session %s is closed: %w", sessionID, core.ErrConflict)
		}
		return nil, fmt.Errorf("session %s already has a terminal attached: %w", sessionID, core.ErrConflict)
	}
	if r.meta.Pause != nil {
		r.mu.Unlock()
		return nil, fmt.Errorf("session %s is paused; resume it first: %w", sessionID, core.ErrConflict)
	}
	// From here the loop starts no new turn.
	r.attached = true
	r.mu.Unlock()
	fail := func(err error) (core.Terminal, error) {
		r.mu.Lock()
		r.attached, r.typing = false, ""
		resume := r.resumeAfterAttach
		r.resumeAfterAttach = false
		r.mu.Unlock()
		if resume {
			_, _ = r.enqueue(message{Text: resumePrompt, Auto: true}, true)
		}
		r.kick()
		return nil, err
	}
	// Two processes on one conversation would corrupt it.
	if err := r.interrupt(ctx, true); err != nil {
		return fail(err)
	}
	r.mu.Lock()
	lost := len(r.tasks)
	r.mu.Unlock()
	r.stopProc(true)
	if lost > 0 {
		// They lived in the headless process, which had to make room.
		r.note(fmt.Sprintf("%d background task(s) of the agent were stopped to attach the terminal", lost), map[string]any{"background": false})
		r.background()
	}

	r.mu.Lock()
	r.typing = core.Actor(ctx)
	r.meta.addAsked(core.AskedTerminal, askers(ctx)...)
	err = r.m.saveMeta(ctx, r.id, r.meta)
	r.mu.Unlock()
	if err != nil {
		return fail(fmt.Errorf("who uses the terminal could not be recorded: %w", err))
	}
	if err = r.placeGitConfig(); err != nil {
		return fail(err)
	}
	r.freshLogin()
	cmd, err := r.adapter.Attach(r.agentSession())
	if err != nil {
		return fail(err)
	}
	p, err := r.startProcess(r.spec(cmd.Argv, cmd.Env, winsize(cols, rows)))
	if err != nil {
		return fail(err)
	}
	term := &terminal{p: p}
	r.mu.Lock()
	r.term = term
	r.mu.Unlock()
	r.note("terminal attached; the headless run is paused until it is detached", map[string]any{"attached": true})
	go func() {
		<-p.Done()
		r.detached(term)
	}()
	return term, nil
}

func (r *run) detached(term *terminal) {
	r.mu.Lock()
	if r.term != term {
		r.mu.Unlock()
		return
	}
	r.term = nil
	r.attached, r.typing = false, ""
	resume := r.resumeAfterAttach
	r.resumeAfterAttach = false
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return
	}
	if err := r.placeGitConfig(); err != nil {
		r.m.log.Warn("session: the git identity could not be set back after the terminal", "session", r.id, "err", err)
	}
	r.update(func(*core.Session) {}) // what was done there counts as recent
	r.note("terminal detached; the headless run continues", map[string]any{"attached": false})
	if resume {
		_, _ = r.enqueue(message{Text: resumePrompt, Auto: true}, true)
	}
	r.kick()
}

// Login opens the CLI's interactive login for an account on a terminal. The
// process sees an empty scratch directory and a config directory with the
// account's settings but not its login. The login it leaves there becomes the
// account's; a login that is cancelled changes nothing.
func (m *Manager) Login(ctx context.Context, accountID string, cols, rows int) (core.Terminal, error) {
	if m.isClosed() {
		return nil, errClosing
	}
	account, err := m.deps.Accounts.Get(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("account %q: %w", accountID, err)
	}
	if account.ConfigDir == "" {
		return nil, fmt.Errorf("account %q has no config directory", accountID)
	}
	adapter, err := adapterFor(account.Provider)
	if err != nil {
		return nil, err
	}
	bin, err := resolveBin(m.cfg.Agents[string(account.Provider)])
	if err != nil {
		return nil, fmt.Errorf("the %s CLI (config agents.%s = %q) cannot be found: %w", account.Provider, account.Provider, m.cfg.Agents[string(account.Provider)], err)
	}
	var suffix [4]byte
	_, _ = rand.Read(suffix[:])
	base := filepath.Join(m.cfg.SessionsDir(), "login-"+accountID+"-"+hex.EncodeToString(suffix[:]))
	as := agent.Session{
		Bin:        bin,
		WorkDir:    filepath.Join(base, "work"),
		ConfigDir:  account.ConfigDir,
		InstallDir: filepath.Join(base, "ro"),
		StateDir:   filepath.Join(base, "state"),
	}
	pc, private := adapter.(agent.PrivateConfig)
	if private {
		as.ConfigDir = filepath.Join(base, "config")
	}
	home := filepath.Join(base, "home")
	for _, d := range []string{as.WorkDir, as.InstallDir, as.StateDir, home, as.ConfigDir, account.ConfigDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	cleanup := func() { os.RemoveAll(base) }
	if private {
		if err := pc.SeedConfig(account.ConfigDir, as.ConfigDir); err != nil {
			cleanup()
			return nil, err
		}
	}
	cmd, err := adapter.Login(as)
	if err == nil {
		err = agent.LinkHome(adapter, as, home)
	}
	if err != nil {
		cleanup()
		return nil, err
	}
	var eg *egress
	if m.egress {
		// The login needs the provider's sign-in hosts and nothing else.
		if eg, err = m.newEgress(base, adapter, func(host string) {
			m.log.Warn("session: the proxy refused a connection during a login", "account", accountID, "host", host, "reason", m.egressReason())
		}); err != nil {
			cleanup()
			return nil, fmt.Errorf("egress proxy: %w", err)
		}
		cleanup = func() { eg.close(); os.RemoveAll(base) }
	}
	spec := sandbox.Spec{
		Name:      "login-" + accountID,
		Argv:      cmd.Argv,
		Env:       append(m.baseEnv(true), cmd.Env...),
		WorkDir:   as.WorkDir,
		ConfigDir: as.ConfigDir,
		Home:      home,
		PTY:       winsize(cols, rows),
		Egress:    eg.spec(),
	}
	for _, cand := range []string{bin, evalSymlinks(bin)} {
		if !m.sb.Visible(cand) {
			spec.RO = append(spec.RO, cand)
		}
	}
	p, err := m.sb.Start(spec)
	if err != nil {
		cleanup()
		return nil, err
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		select {
		case <-p.Done():
		case <-m.stop:
			p.Kill()
			<-p.Done()
		}
		loggedIn := !private
		if private {
			var err error
			if loggedIn, err = m.adoptLogin(pc, account, as.ConfigDir); err != nil {
				m.log.Error("session: storing a new login", "account", accountID, "err", err)
			}
			if loggedIn {
				m.setNeedsLogin(account, false, false)
			}
		}
		cleanup()
		// The account may be usable now; let the UI refresh it, and ask the
		// CLI what the login offers and how much of it is used.
		if acc, err := m.deps.Accounts.Get(context.Background(), accountID); err == nil {
			m.deps.Bus.Publish(core.TopicAccount, acc)
		}
		if loggedIn {
			m.checkLogin(accountID)
		}
	}()
	return &terminal{p: p}, nil
}
