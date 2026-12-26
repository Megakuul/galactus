package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/agentfile"
	"github.com/megakuul/galactus/internal/core"
)

// The login of an account.
//
// A subscription login is an access token of some hours and a refresh token
// that gets the next one and works once. When two processes renew at the
// same time the second is refused, and Claude Code then wipes its login. So
// an account's refresh token is only ever used by one process at a time:
//
//   - Sessions get the access token without the refresh token and cannot
//     renew. Nothing goes back from a session to the account.
//   - Everything that runs with the refresh token (renewals, account checks,
//     the starts of usage windows) holds the account's lock and runs on a copy
//     of the account's settings and login, the stage. What it leaves there
//     becomes the account's login if it is a complete new one, else nothing.
//   - A login terminal also runs on a stage, without any login in it.
//
// galactusd renews the login ahead of its expiry and hands the new access
// token to the running sessions.
//
// Google's logins (Gemini CLI, Antigravity) are an exception: their refresh
// tokens work any number of times, so sessions get the whole login and renew
// their access by themselves.

const (
	// renewAhead is how long before its expiry a login is renewed. Claude
	// Code does it itself with five minutes left.
	renewAhead = 20 * time.Minute
	// previousSuffix names the backup of a credential file.
	previousSuffix = ".previous"
	stagePrefix    = "renew-"
)

// renewFloor is the least time between two tries to renew that the provider
// did not answer. A variable so tests can shorten it.
var renewFloor = 2 * time.Minute

type loginState int

const (
	// loginKept: nothing changed.
	loginKept loginState = iota
	// loginRenewed: the account has a newer login than before.
	loginRenewed
	// loginRefused: the provider does not take the login any more.
	loginRefused
	// loginUnsure: it could not be renewed, but nobody refused it.
	loginUnsure
	// limitReached: nothing is wrong with the login; the account is at a
	// long usage limit.
	limitReached
)

// logins is the bookkeeping of credentials, under Manager.mu.
type logins struct {
	locks map[string]chan struct{}
	// unsure is when a renewal last got no answer.
	unsure map[string]time.Time
	// renewing holds the accounts with a renewal in the background.
	renewing map[string]bool
}

// lockLogin waits for the right to run a process with the account's login.
func (m *Manager) lockLogin(ctx context.Context, accountID string) (unlock func(), err error) {
	m.mu.Lock()
	l := m.logins.locks[accountID]
	if l == nil {
		l = make(chan struct{}, 1)
		m.logins.locks[accountID] = l
	}
	m.mu.Unlock()
	select {
	case l <- struct{}{}:
		return func() { <-l }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *Manager) setUnsure(accountID string, unsure bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.logins.unsure, accountID)
	if unsure {
		m.logins.unsure[accountID] = time.Now()
	}
}

// loginUnsure says whether the account's login could not be renewed a moment
// ago, so that trying again is pointless for now.
func (m *Manager) loginUnsure(accountID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := m.logins.unsure[accountID]
	return ok && time.Since(at) < renewFloor
}

// ---------------------------------------------------------------- the file

// accountCredential reads an account's credential file. One that is there but
// holds no login is replaced by its backup; one the owner removed is not.
func (m *Manager) accountCredential(pc agent.PrivateConfig, account core.Account) (credFile, error) {
	credMu.Lock()
	defer credMu.Unlock()
	name := pc.CredentialFile()
	c, err := readCredential(pc, account.ConfigDir, name)
	if err != nil || c.valid || !c.found {
		return c, err
	}
	previous, err := readCredential(pc, account.ConfigDir, name+previousSuffix)
	if err != nil || !previous.valid {
		return c, err
	}
	if err := writeCredential(account.ConfigDir, name, previous.data); err != nil {
		return c, fmt.Errorf("restoring the previous login: %w", err)
	}
	m.log.Warn("session: the account's credential file held no login; the previous one is back", "account", account.ID)
	return previous, nil
}

// commitCredential makes data the account's login. It is the only thing that
// ever replaces an account's login. The one it replaces is kept as a backup
// unless it was refused, and put back if the new file does not read back as
// the login it should be.
func commitCredential(pc agent.PrivateConfig, accountDir string, data []byte, refused bool) error {
	credMu.Lock()
	defer credMu.Unlock()
	name := pc.CredentialFile()
	if !pc.ValidCredential(data) {
		return errors.New("not a login; the account keeps the one it has")
	}
	old, err := readCredential(pc, accountDir, name)
	if err != nil {
		return err
	}
	if bytes.Equal(old.data, data) {
		return nil
	}
	if old.valid && !refused {
		if err := writeCredential(accountDir, name+previousSuffix, old.data); err != nil {
			return fmt.Errorf("keeping the previous login: %w", err)
		}
	}
	err = writeCredential(accountDir, name, data)
	if err == nil {
		var now credFile
		if now, err = readCredential(pc, accountDir, name); err == nil && (!now.valid || !bytes.Equal(now.data, data)) {
			err = errors.New("the new login does not read back")
		}
	}
	if err != nil && old.valid {
		return errors.Join(err, writeCredential(accountDir, name, old.data))
	}
	return err
}

// ---------------------------------------------------------------- the stage

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// newLogin says whether got is a complete login other than the one it was
// derived from.
func newLogin(pc agent.PrivateConfig, from, got credFile) bool {
	if !got.valid {
		return false
	}
	a, b := pc.ReadCredential(from.data), pc.ReadCredential(got.data)
	if _, ok := pc.(agent.OpaqueLogin); ok {
		// Its layout is not known for certain; a login that could be renewed
		// is not given up for one that cannot.
		return !bytes.Equal(from.data, got.data) && (a.Refresh == "" || b.Refresh != "")
	}
	return b.Access != "" && b.Refresh != "" && (a.Access != b.Access || a.Refresh != b.Refresh)
}

// onStage runs fn with a copy of the account whose config directory is the
// stage, holding the login `with`. The caller holds the account's lock. It
// reports what became of the login; a new one is the account's when it
// returns. force has the CLI renew at once. refused: the account's present
// login is known not to work.
func (m *Manager) onStage(pc agent.PrivateConfig, account core.Account, with credFile, force, refused bool, fn func(core.Account)) (loginState, error) {
	stage := filepath.Join(m.cfg.SessionsDir(), stagePrefix+account.ID)
	if err := m.recoverStage(pc, account, stage); err != nil {
		return loginKept, err
	}
	dir := filepath.Join(stage, "config")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return loginKept, err
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(stage)
		}
	}()
	if err := pc.SeedConfig(account.ConfigDir, dir); err != nil {
		return loginKept, err
	}
	name := pc.CredentialFile()
	if with.valid {
		data := with.data
		if force {
			data = pc.DueCredential(data)
		}
		// Read back by recoverStage after a crash.
		if err := os.WriteFile(filepath.Join(stage, "from"), []byte(digest(with.data)), 0o600); err != nil {
			return loginKept, err
		}
		if err := writeCredential(dir, name, data); err != nil {
			return loginKept, err
		}
	}
	staged := account
	staged.ConfigDir = dir
	fn(staged)
	if !with.valid {
		return loginKept, nil
	}
	got, err := readCredential(pc, dir, name)
	if err != nil {
		return loginKept, err
	}
	switch {
	case newLogin(pc, with, got):
		if err := commitCredential(pc, account.ConfigDir, got.data, refused); err != nil {
			// The refresh token is spent: this copy is the only login left.
			keep = true
			return loginUnsure, fmt.Errorf("storing the renewed login of account %s: %w", account.ID, err)
		}
		m.log.Info("session: an account's login was renewed", "account", account.ID)
		return loginRenewed, nil
	case !got.valid:
		if _, ok := pc.(agent.OpaqueLogin); ok {
			// Nobody saw agy wipe a login that was refused. What it left is
			// thrown away; only its word that it is signed out counts.
			m.log.Warn("session: a check left no login on its copy; the account keeps its own", "account", account.ID)
			return loginKept, nil
		}
		return loginRefused, nil // the CLI wipes a login the provider refused
	}
	return loginKept, nil
}

// recoverStage brings home a login that was renewed on a stage whose
// galactusd did not live to store it, unless the account has another one by
// now.
func (m *Manager) recoverStage(pc agent.PrivateConfig, account core.Account, stage string) error {
	if _, err := os.Stat(stage); os.IsNotExist(err) {
		return nil
	}
	from, _ := os.ReadFile(filepath.Join(stage, "from"))
	got, err := readCredential(pc, filepath.Join(stage, "config"), pc.CredentialFile())
	if err == nil && len(from) > 0 {
		for _, name := range []string{pc.CredentialFile(), pc.CredentialFile() + previousSuffix} {
			old, err := readCredential(pc, account.ConfigDir, name)
			if err != nil || !old.valid || digest(old.data) != string(from) {
				continue
			}
			if name == pc.CredentialFile() && newLogin(pc, old, got) {
				if err := commitCredential(pc, account.ConfigDir, got.data, false); err != nil {
					return err
				}
				m.log.Info("session: a renewed login was recovered after a restart", "account", account.ID)
			}
			break
		}
	}
	return os.RemoveAll(stage)
}

// askAccount runs an account check: fn gets the account and a runner for its
// CLI, alone with the account's login.
func (m *Manager) askAccount(ctx context.Context, account core.Account, fn func(core.Account, *accountRunner) error) error {
	m.keepLogin(ctx, account)
	run, err := m.runnerFor(account)
	if err != nil {
		return err
	}
	unlock, err := m.lockLogin(ctx, account.ID)
	if err != nil {
		return err
	}
	defer unlock()
	pc, ok := run.adapter.(agent.PrivateConfig)
	if !ok {
		return fn(account, run)
	}
	cred, err := m.accountCredential(pc, account)
	if err != nil {
		return err
	}
	var ferr error
	state, err := m.onStage(pc, account, cred, false, false, func(staged core.Account) {
		on := *run
		on.account = staged
		ferr = fn(staged, &on)
	})
	if err != nil {
		m.log.Error("session: the login of an account check", "account", account.ID, "err", err)
	}
	if state == loginRefused {
		m.loginLost(account)
	}
	return ferr
}

// -------------------------------------------------------------- renewing

// loginDue says whether the account's login should be renewed now.
func (m *Manager) loginDue(pc agent.PrivateConfig, account core.Account) bool {
	c, err := m.accountCredential(pc, account)
	if err != nil || !c.valid {
		return false
	}
	info := pc.ReadCredential(c.data)
	return info.Refresh != "" && !info.Expires.IsZero() && time.Until(info.Expires) < renewAhead
}

// keepLogin renews the account's login if it expires soon.
func (m *Manager) keepLogin(ctx context.Context, account core.Account) {
	adapter, err := adapterFor(account.Provider)
	if err != nil {
		return
	}
	pc, ok := adapter.(agent.PrivateConfig)
	if !ok || !m.loginDue(pc, account) || m.loginUnsure(account.ID) {
		return
	}
	if a, err := m.deps.Accounts.Get(ctx, account.ID); err != nil || a.NeedsLogin {
		return // it was refused already; only a login helps
	}
	if m.renewLogin(ctx, account, pc, "") == loginRefused {
		m.loginLost(account)
	}
}

// loginFailed finds out what a refused access token means: that the login is
// gone, which marks the account, or that it has to be renewed, which it does.
func (m *Manager) loginFailed(account core.Account, access string) loginState {
	ctx, cancel := m.stopContext()
	defer cancel()
	state := loginRefused
	if adapter, err := adapterFor(account.Provider); err == nil {
		_, opaque := adapter.(agent.OpaqueLogin) // nothing renews it
		if pc, ok := adapter.(agent.PrivateConfig); ok && !opaque {
			state = m.renewLogin(ctx, account, pc, access)
		}
	}
	if state == loginRefused {
		m.loginLost(account)
	}
	return state
}

// loginFailed is Manager.loginFailed for the login the session's CLI used.
func (r *run) loginFailed() loginState {
	if r.resetLogin() {
		return loginRenewed
	}
	return r.m.loginFailed(r.acct(), r.accessToken())
}

// resetLogin replaces a session's own copy of a whole login (Antigravity) with
// the account's if they differ. The copy may be damaged, or stale; that says
// nothing about the account, whose login has to be refused itself.
func (r *run) resetLogin() bool {
	pc, ok := r.adapter.(agent.PrivateConfig)
	if _, opaque := r.adapter.(agent.OpaqueLogin); !ok || !opaque {
		return false
	}
	account := r.acct()
	c, err := r.m.accountCredential(pc, account)
	if err == nil && c.valid {
		credMu.Lock()
		defer credMu.Unlock()
		var own credFile
		if own, err = readCredential(pc, r.config(), pc.CredentialFile()); err == nil && bytes.Equal(own.data, c.data) {
			return false
		}
		if err = giveLogin(pc, r.config(), c.data); err == nil {
			r.m.log.Info("session: the session's copy of the login was refused; it has the account's again", "session", r.id, "account", account.ID)
			return true
		}
	}
	if err != nil {
		r.m.log.Warn("session: copying the account's login", "session", r.id, "err", err)
	}
	return false
}

// renewLogin has the CLI renew the account's login, once for all who ask at
// the same time. refused is the access token the provider did not take, ""
// for a renewal ahead of time. If the present login is refused and there is
// an earlier one, that is tried as well.
func (m *Manager) renewLogin(ctx context.Context, account core.Account, pc agent.PrivateConfig, refused string) loginState {
	unlock, err := m.lockLogin(ctx, account.ID)
	if err != nil {
		return loginUnsure
	}
	defer unlock()
	cred, err := m.accountCredential(pc, account)
	if err != nil {
		m.log.Error("session: reading an account's login", "account", account.ID, "err", err)
		return loginUnsure
	}
	if !cred.valid {
		return loginRefused
	}
	info := pc.ReadCredential(cred.data)
	if refused != "" && info.Access != refused || refused == "" && !m.loginDue(pc, account) {
		return loginRenewed // while we waited
	}
	if m.loginUnsure(account.ID) {
		return loginUnsure
	}
	state := m.tryRenew(ctx, account, pc, cred, false)
	if state == loginRefused {
		previous, err := readCredential(pc, account.ConfigDir, pc.CredentialFile()+previousSuffix)
		if err == nil && previous.valid && newLogin(pc, cred, previous) {
			if s := m.tryRenew(ctx, account, pc, previous, true); s == loginRenewed {
				m.log.Warn("session: the account's login was refused; the previous one still worked", "account", account.ID)
				state = s
			}
		}
	}
	m.setUnsure(account.ID, state == loginUnsure)
	return state
}

func (m *Manager) tryRenew(ctx context.Context, account core.Account, pc agent.PrivateConfig, cred credFile, refused bool) loginState {
	run, err := m.runnerFor(account)
	if err != nil {
		m.log.Error("session: an account's login cannot be renewed", "account", account.ID, "err", err)
		return loginUnsure
	}
	renew, ok := renewerFor(account.Provider, run.bin)
	if !ok || pc.ReadCredential(cred.data).Refresh == "" {
		return loginRefused // nothing to renew it with
	}
	var rerr error
	state, err := m.onStage(pc, account, cred, true, refused, func(staged core.Account) {
		on := *run
		on.account = staged
		rerr = renew(ctx, staged, &on)
	})
	if err != nil {
		m.log.Error("session: renewing an account's login", "account", account.ID, "err", err)
		return loginUnsure
	}
	if state != loginKept {
		return state
	}
	if errors.Is(rerr, errRefused) {
		return loginRefused
	}
	m.log.Warn("session: an account's login was not renewed", "account", account.ID, "err", rerr)
	return loginUnsure
}

// freshLogin gives the session a login that lasts, before a process starts.
func (r *run) freshLogin() {
	ctx, cancel := r.m.stopContext()
	defer cancel()
	r.m.keepLogin(ctx, r.acct())
	r.syncCredentials()
}

// accessToken is the one the session's CLI has been using.
func (r *run) accessToken() string {
	pc, ok := r.adapter.(agent.PrivateConfig)
	if !ok {
		return ""
	}
	credMu.Lock()
	defer credMu.Unlock()
	c, err := readCredential(pc, r.config(), pc.CredentialFile())
	if err != nil {
		return ""
	}
	return pc.ReadCredential(c.data).Access
}

// watchLogins renews the logins of accounts at work ahead of their expiry,
// and gives running processes the new one.
func (m *Manager) watchLogins(every time.Duration) {
	defer m.wg.Done()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-t.C:
		}
		m.mu.Lock()
		runs := make([]*run, 0, len(m.runs))
		for _, r := range m.runs {
			runs = append(runs, r)
		}
		m.mu.Unlock()
		accounts := map[string]core.Account{}
		for _, r := range runs {
			select {
			case <-r.ready:
			default:
				continue
			}
			if r.err != nil {
				continue
			}
			r.mu.Lock()
			working := !r.closed && (r.proc != nil || r.attached || r.turn != nil)
			account := r.account
			r.mu.Unlock()
			if working {
				r.syncCredentials()
				accounts[account.ID] = account
			}
		}
		for _, a := range accounts {
			m.renewSoon(a)
		}
	}
}

func (m *Manager) renewSoon(account core.Account) {
	adapter, err := adapterFor(account.Provider)
	if err != nil {
		return
	}
	pc, ok := adapter.(agent.PrivateConfig)
	if !ok || !m.loginDue(pc, account) || m.loginUnsure(account.ID) {
		return
	}
	m.mu.Lock()
	busy := m.logins.renewing[account.ID]
	m.logins.renewing[account.ID] = true
	m.mu.Unlock()
	if busy {
		return
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer func() {
			m.mu.Lock()
			delete(m.logins.renewing, account.ID)
			m.mu.Unlock()
		}()
		ctx, cancel := m.stopContext()
		defer cancel()
		m.keepLogin(ctx, account)
	}()
}

// ------------------------------------------------------------------ login

// adoptLogin makes what a login terminal left in dir the account's login,
// with the settings the CLI wrote beside it. It reports whether there was a
// login; without one the account stays as it is.
func (m *Manager) adoptLogin(pc agent.PrivateConfig, account core.Account, dir string) (bool, error) {
	got, err := readCredential(pc, dir, pc.CredentialFile())
	if err != nil || !got.valid {
		return false, err
	}
	// Not in the middle of a check, whose CLI may be renewing the login that
	// goes now. It is bounded by probeTimeout; a login is stored even if
	// galactusd is stopping.
	unlock, err := m.lockLogin(context.Background(), account.ID)
	if err != nil {
		return false, err
	}
	defer unlock()
	if err := commitCredential(pc, account.ConfigDir, got.data, false); err != nil {
		return false, err
	}
	m.setUnsure(account.ID, false)
	settings, err := os.MkdirTemp(filepath.Dir(dir), "settings-")
	if err == nil {
		err = pc.SeedConfig(dir, settings)
	}
	if err == nil {
		err = copyChanged(settings, account.ConfigDir)
	}
	if err != nil {
		m.log.Warn("session: keeping the settings a login wrote", "account", account.ID, "err", err)
	}
	return true, nil
}

// maxSetting is the largest file of settings copyChanged takes, in bytes.
const maxSetting = 16 << 20

// copyChanged copies the regular files of src that differ from those in dst.
// An agent may have left anything in either.
func copyChanged(src, dst string) error {
	from, err := os.OpenRoot(src)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer to.Close()
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		data, err := agentfile.Read(from, rel, maxSetting)
		if err != nil {
			return err
		}
		if old, err := agentfile.Read(to, rel, maxSetting); err == nil && bytes.Equal(old, data) {
			return nil
		}
		return writeCredential(dst, rel, data)
	})
}
