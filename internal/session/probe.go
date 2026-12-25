package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/sandbox"
	"github.com/megakuul/galactus/internal/usageprobe"
)

// Asking an account's CLI what it offers and how much of the subscription is
// used (internal/usageprobe). Nothing here starts a model turn.
//
// An account is asked
//   - when its login terminal closes, so a fresh login shows its plan, models
//     and usage without a first session,
//   - before it may be chosen for a new session, if what is known is old,
//   - when the owner asks (CheckAccount, "Check now" in the UI),
//   - in the background, as often as usageprobe's schedule allows for the
//     provider (never for a provider whose policy forbids it, except once
//     for an account nothing is known about).
//
// GALACTUS_ACCOUNT_CHECKS=manual leaves only what the owner asks for: no request is then
// made that the owner did not ask for.

const (
	// probeTimeout bounds one CLI command of a check.
	probeTimeout = 60 * time.Second
	// probeOutputLimit bounds what is kept of a command's output.
	probeOutputLimit = 4 << 20
	// infoMaxAge is how long a catalogue stands before it is read again:
	// models change with CLI releases, not by the hour.
	infoMaxAge = 6 * time.Hour
	// probePoll is how often the background schedule is looked at.
	probePoll = time.Minute
	// probeStartDelay keeps the first background checks out of the start.
	probeStartDelay = 10 * time.Second
)

// killGrace is how long a command of an account check may go on after it was
// cancelled. A variable so tests can shorten it.
var killGrace = 5 * time.Second

// probes is the bookkeeping of account checks.
type probes struct {
	mu sync.Mutex
	// attempts is when each account's usage was last asked for, successful
	// or not; usageprobe's schedule keeps its floor by it.
	attempts map[string]time.Time
	// infoAttempts is the same for the catalogue.
	infoAttempts map[string]time.Time
	// busy holds the accounts being checked right now.
	busy map[string]chan struct{}
}

// accountRunner runs CLI commands for one account the way its login runs:
// in the sandbox, seeing the config directory it is given (credentials.go) and
// an empty scratch directory, behind the egress proxy where sessions are.
type accountRunner struct {
	m       *Manager
	account core.Account
	adapter agent.Adapter
	bin     string
}

var _ usageprobe.Runner = (*accountRunner)(nil)

var _ usageprobe.TerminalRunner = (*accountRunner)(nil)

func (ar *accountRunner) Run(ctx context.Context, argv []string, env map[string]string, stdin []byte) (stdout, stderr []byte, exitCode int, err error) {
	return ar.run(ctx, argv, env, stdin, nil)
}

// RunTerminal runs argv on a terminal nobody types into.
func (ar *accountRunner) RunTerminal(ctx context.Context, argv []string, env map[string]string) ([]byte, error) {
	out, _, _, err := ar.run(ctx, argv, env, nil, &sandbox.Winsize{Cols: 120, Rows: 40})
	return out, err
}

func (ar *accountRunner) run(ctx context.Context, argv []string, env map[string]string, stdin []byte, pty *sandbox.Winsize) (stdout, stderr []byte, exitCode int, err error) {
	m := ar.m
	if m.isClosed() {
		return nil, nil, 0, errors.New("galactusd is shutting down")
	}
	var suffix [4]byte
	_, _ = rand.Read(suffix[:])
	base := filepath.Join(m.cfg.SessionsDir(), "probe-"+ar.account.ID+"-"+hex.EncodeToString(suffix[:]))
	as := agent.Session{
		Bin:        ar.bin,
		WorkDir:    filepath.Join(base, "work"),
		ConfigDir:  ar.account.ConfigDir,
		InstallDir: filepath.Join(base, "ro"),
		StateDir:   filepath.Join(base, "state"),
	}
	home := filepath.Join(base, "home")
	for _, d := range []string{as.WorkDir, as.InstallDir, as.StateDir, home, ar.account.ConfigDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, nil, 0, err
		}
	}
	defer os.RemoveAll(base)
	if err := agent.LinkHome(ar.adapter, as, home); err != nil {
		return nil, nil, 0, err
	}
	var eg *egress
	if m.egress {
		if eg, err = m.newEgress(base, ar.adapter, func(host string) {
			m.log.Warn("session: the proxy refused a connection during an account check", "account", ar.account.ID, "host", host, "reason", m.egressReason())
		}); err != nil {
			return nil, nil, 0, fmt.Errorf("egress proxy: %w", err)
		}
		defer eg.close()
	}
	procEnv := m.baseEnv(false)
	for k, v := range env {
		procEnv = append(procEnv, k+"="+v)
	}
	procEnv = append(procEnv, testAgentEnv...)
	spec := sandbox.Spec{
		Name:      "probe-" + ar.account.ID,
		Argv:      argv,
		Env:       procEnv,
		WorkDir:   as.WorkDir,
		ConfigDir: ar.account.ConfigDir,
		Home:      home,
		Egress:    eg.spec(),
		PTY:       pty,
	}
	for _, cand := range []string{ar.bin, evalSymlinks(ar.bin)} {
		if cand != "" && !m.sb.Visible(cand) {
			spec.RO = append(spec.RO, cand)
		}
	}
	p, err := m.sb.Start(spec)
	if err != nil {
		return nil, nil, 0, err
	}
	if pty == nil {
		go func() {
			if len(stdin) > 0 {
				_, _ = p.Stdin().Write(stdin)
			}
			p.Stdin().Close()
		}()
	}
	read := func(r io.Reader) chan []byte {
		c := make(chan []byte, 1)
		go func() {
			b, _ := io.ReadAll(io.LimitReader(r, probeOutputLimit))
			_, _ = io.Copy(io.Discard, r)
			c <- b
		}()
		return c
	}
	var outc, errc chan []byte
	if pty == nil {
		outc, errc = read(p.Stdout()), read(p.Stderr())
	} else {
		outc, errc = read(p.TTY()), read(strings.NewReader(""))
	}
	timeout := time.NewTimer(probeTimeout)
	defer timeout.Stop()
	var killed error
	select {
	case <-p.Done():
	case <-ctx.Done():
		killed = ctx.Err()
	case <-timeout.C:
		killed = fmt.Errorf("no answer within %s", probeTimeout)
	case <-m.stop:
		killed = errors.New("galactusd is shutting down")
	}
	if killed != nil {
		if ctx.Err() != nil || m.isClosed() {
			// It may be renewing the login: the old one is spent then, and the
			// new one lost unless the CLI gets to write it down.
			select {
			case <-p.Done():
			case <-time.After(killGrace):
			}
		}
		p.Kill()
		<-p.Done()
	}
	stdout, stderr = <-outc, <-errc
	if killed != nil {
		return stdout, stderr, -1, killed
	}
	exit, _ := p.Wait()
	return stdout, stderr, exit.Code, nil
}

// runnerFor returns the Runner for an account, or why its CLI cannot run.
func (m *Manager) runnerFor(account core.Account) (*accountRunner, error) {
	if account.ConfigDir == "" {
		return nil, fmt.Errorf("account %q has no config directory", account.ID)
	}
	adapter, err := adapterFor(account.Provider)
	if err != nil {
		return nil, err
	}
	bin, err := resolveBin(m.cfg.Agents[string(account.Provider)])
	if err != nil {
		return nil, fmt.Errorf("the %s CLI (config agents.%s = %q) cannot be found: %w", account.Provider, account.Provider, m.cfg.Agents[string(account.Provider)], err)
	}
	return &accountRunner{m: m, account: account, adapter: adapter, bin: bin}, nil
}

// probeHooks lets tests replace the CLIs' answers.
var (
	informerFor = usageprobe.InformerFor
	proberFor   = usageprobe.ProberFor
	renewerFor  = usageprobe.RenewerFor
)

// errRefused is what a renewal the provider refused fails with, where the
// credential file does not show it.
var errRefused = usageprobe.ErrRefused

// CheckAccount asks the account's CLI for its catalogue and its usage now,
// whatever the schedule says, and returns the account as it stands
// afterwards. A CLI that is not signed in is not an error: the account then
// says so in Info.Error. Two checks of one account never run at once; the
// second waits for the first and returns its result.
func (m *Manager) CheckAccount(ctx context.Context, accountID string) (core.Account, error) {
	account, err := m.deps.Accounts.Get(ctx, accountID)
	if err != nil {
		return core.Account{}, err
	}
	m.probes.mu.Lock()
	if wait, ok := m.probes.busy[accountID]; ok {
		m.probes.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return core.Account{}, ctx.Err()
		}
		return m.deps.Accounts.Get(ctx, accountID)
	}
	done := make(chan struct{})
	m.probes.busy[accountID] = done
	m.probes.mu.Unlock()
	defer func() {
		m.probes.mu.Lock()
		delete(m.probes.busy, accountID)
		m.probes.mu.Unlock()
		close(done)
	}()

	infoErr := m.checkInfo(ctx, account)
	// Without a login the usage request can only fail, slowly for some CLIs.
	if after, err := m.deps.Accounts.Get(ctx, accountID); err == nil && (after.Info.LoggedIn || infoErr != nil) {
		if err := m.checkUsage(ctx, after); err != nil && infoErr == nil &&
			!errors.Is(err, usageprobe.ErrNoData) && !errors.Is(err, usageprobe.ErrNotAvailable) && !errors.Is(err, usageprobe.ErrNotLoggedIn) {
			infoErr = err
		}
	}
	account, err = m.deps.Accounts.Get(ctx, accountID)
	if err != nil {
		return core.Account{}, err
	}
	return account, infoErr
}

// checkInfo reads the catalogue of one account and stores it. A check that
// could not run is stored as such, so the UI can say why nothing is known.
func (m *Manager) checkInfo(ctx context.Context, account core.Account) error {
	now := time.Now()
	m.probes.mu.Lock()
	m.probes.infoAttempts[account.ID] = now
	m.probes.mu.Unlock()

	inf, ok := informerFor(account.Provider, "")
	if !ok {
		return nil
	}
	var info core.AgentInfo
	err := m.askAccount(ctx, account, func(account core.Account, run *accountRunner) (err error) {
		inf, _ = informerFor(account.Provider, run.bin)
		info, err = inf.Info(ctx, account, run)
		return err
	})
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		m.log.Warn("session: reading an account's models failed", "account", account.ID, "provider", account.Provider, "err", err)
		// Keep what the last good check said about the login: one failed
		// command does not sign anybody out.
		info = core.AgentInfo{CheckedAt: now, LoggedIn: account.Info.LoggedIn, Error: err.Error()}
	}
	if err == nil && !info.LoggedIn {
		// An account that never had a login is no news.
		m.setNeedsLogin(account, true, account.Info.LoggedIn)
	}
	if rerr := m.deps.Accounts.ReportInfo(ctx, account.ID, info); rerr != nil {
		return rerr
	}
	return err
}

// freshUsageWait bounds how long a new session waits for freshUsage.
const freshUsageWait = 8 * time.Second

// freshUsage reads the usage of a provider's accounts again where it is old,
// before one of them is chosen: somebody may have used them outside of
// Galactus. It waits up to freshUsageWait; a check that takes longer goes on by
// itself, since ending a CLI that renews its login could lose the login.
func (m *Manager) freshUsage(ctx context.Context, kind core.AgentKind) {
	if !m.autoChecks || m.isClosed() {
		return
	}
	accounts, err := m.deps.Accounts.List(ctx)
	if err != nil {
		return
	}
	allowed := core.AccountFilter(ctx)
	m.probes.mu.Lock()
	attempts := maps.Clone(m.probes.attempts)
	m.probes.mu.Unlock()
	due := map[string]bool{}
	for _, d := range usageprobe.OnSessionStart(accounts, kind, time.Now(), attempts) {
		due[d.AccountID] = true
	}
	done := make(chan struct{}, len(accounts))
	waiting := 0
	for _, a := range accounts {
		if !due[a.ID] || a.NeedsLogin || allowed != nil && !allowed(a.ID) {
			continue
		}
		waiting++
		m.wg.Go(func() {
			ctx, cancel := m.stopContext()
			defer cancel()
			_ = m.checkUsage(ctx, a)
			done <- struct{}{}
		})
	}
	timeout := time.NewTimer(freshUsageWait)
	defer timeout.Stop()
	for ; waiting > 0; waiting-- {
		select {
		case <-done:
		case <-timeout.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

// checkUsage reads the subscription usage of one account and stores it.
func (m *Manager) checkUsage(ctx context.Context, account core.Account) error {
	m.probes.mu.Lock()
	m.probes.attempts[account.ID] = time.Now()
	m.probes.mu.Unlock()

	if _, ok := proberFor(account.Provider, ""); !ok {
		return nil
	}
	var u core.Usage
	err := m.askAccount(ctx, account, func(account core.Account, run *accountRunner) (err error) {
		prober, _ := proberFor(account.Provider, run.bin)
		u, err = prober.Probe(ctx, account, run)
		return err
	})
	if err != nil {
		if ctx.Err() == nil {
			m.log.Info("session: reading an account's usage told nothing", "account", account.ID, "provider", account.Provider, "err", err)
			if errors.Is(err, usageprobe.ErrNotLoggedIn) {
				// The usage request itself may have cost the login. A login
				// that merely may not read the usage looks the same, so the
				// CLI is asked before the account is marked.
				_ = m.checkInfo(ctx, account)
			}
		}
		return err
	}
	return m.deps.Accounts.ReportUsage(ctx, account.ID, u)
}

// checkLogin looks in the background at what a login terminal has achieved.
func (m *Manager) checkLogin(accountID string) {
	if m.isClosed() {
		return
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		ctx, cancel := m.stopContext()
		defer cancel()
		m.loginEnded(ctx, accountID)
	}()
}

// stopContext is a context that ends when the manager stops.
func (m *Manager) stopContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-m.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// watchAccounts is the background schedule: catalogues that were never read
// or are old, and usage as usageprobe.Schedule plans it. Providers whose
// policy allows no background requests are only asked after a login, after a
// turn and on request.
func (m *Manager) watchAccounts(poll, startDelay time.Duration) {
	defer m.wg.Done()
	ctx, cancel := m.stopContext()
	defer cancel()
	timer := time.NewTimer(startDelay)
	defer timer.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-timer.C:
		}
		timer.Reset(poll)
		accounts, err := m.deps.Accounts.List(ctx)
		if err != nil {
			continue
		}
		now := time.Now()
		m.probes.mu.Lock()
		attempts := make(map[string]time.Time, len(m.probes.attempts))
		for k, v := range m.probes.attempts {
			attempts[k] = v
		}
		infoAttempts := make(map[string]time.Time, len(m.probes.infoAttempts))
		for k, v := range m.probes.infoAttempts {
			infoAttempts[k] = v
		}
		m.probes.mu.Unlock()

		due := map[string]bool{}
		for _, d := range usageprobe.ScheduleAttempts(accounts, now, attempts) {
			if !d.At.After(now) {
				due[d.AccountID] = true
			}
		}
		for _, a := range accounts {
			if d, ok := usageprobe.DuringWork(a, now, attempts); ok && m.accountBusy(a.ID) {
				due[d.AccountID] = true
			}
		}
		for _, a := range accounts {
			if ctx.Err() != nil {
				return
			}
			m.keepWindow(ctx, a)
			pol, ok := usageprobe.PolicyFor(a.Provider)
			if !ok || a.Disabled || a.NeedsLogin {
				continue
			}
			// An account nothing was ever read from (a login older than
			// this schedule) is asked once whatever the provider's policy.
			// So is one whose plan was never read, once per start of
			// galactusd: its size decides which account gets the work.
			noPlan := a.Info.LoggedIn && a.Info.Plan == "" && infoAttempts[a.ID].IsZero()
			if !pol.Background && !a.Info.CheckedAt.IsZero() && !noPlan {
				continue
			}
			// A catalogue that could not be read is tried again like one
			// that is old, not every minute.
			last := infoAttempts[a.ID]
			if a.Info.CheckedAt.After(last) {
				last = a.Info.CheckedAt
			}
			wantInfo := now.Sub(last) >= infoMaxAge
			if !wantInfo && !(due[a.ID] && a.Info.LoggedIn) {
				continue
			}
			if wantInfo {
				_, _ = m.CheckAccount(ctx, a.ID)
			} else {
				_ = m.checkUsage(ctx, a)
			}
		}
	}
}
