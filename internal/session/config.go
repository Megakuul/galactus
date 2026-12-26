package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/sandbox"
)

// The CLI config directory of a session (finding H2 of the security
// review).
//
// A session does not see its account's config directory. It gets one of its
// own, <sessions>/<id>/config, seeded once with a copy of the owner's
// settings (agent.PrivateConfig.SeedConfig) and kept for the session's
// life, so its conversations resume across the idle stop, a crash and a
// restart of galactusd, and nothing it writes there reaches another session.
//
// The exception is the login: a session has a credential file with the
// account's access token but not its refresh token, so its CLI cannot renew
// the login, and nothing a session writes ever reaches the account
// (credentials.go). The file is copied rather than bound into the sandbox
// because a CLI that replaces it by rename (Codex does) cannot do that on a
// mount point.

// credSync is how often working sessions are given their account's current
// login, and logins looked at for renewal. A variable so tests can shorten it.
var credSync = 5 * time.Second

// credMu serialises reading and writing credential files.
var credMu sync.Mutex

// prepareConfig decides where the session's CLI keeps its files and, for a
// private directory, creates and seeds it on first use.
func (r *run) prepareConfig() error {
	pc, ok := r.adapter.(agent.PrivateConfig)
	if !ok {
		// The CLI needs the account's directory as it is (Antigravity: the
		// sandbox mounts the session's own over it, agent.PrivateDirs).
		r.configDir = r.account.ConfigDir
		return os.MkdirAll(r.configDir, 0o700)
	}
	r.configDir = filepath.Join(r.base, "config")
	if _, err := os.Stat(r.configDir); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	// Built next to the final place and renamed: a half-seeded directory
	// must not pass for the session's config after a crash.
	tmp := r.configDir + ".seeding"
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	if err := pc.SeedConfig(r.account.ConfigDir, tmp); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	return os.Rename(tmp, r.configDir)
}

// syncCredentials gives the session the access token its account has now. It
// is cheap when nothing changed.
func (r *run) syncCredentials() {
	pc, ok := r.adapter.(agent.PrivateConfig)
	if !ok {
		if lf, ok := r.adapter.(agent.LoginFile); ok {
			if _, err := r.m.accountCredential(lf, r.acct()); err != nil { // restores a backup
				r.m.log.Warn("session: reading the account's login", "session", r.id, "err", err)
			}
		}
		if pd, ok := r.adapter.(agent.PrivateDirs); ok && r.m.sb.Enabled() {
			credMu.Lock()
			defer credMu.Unlock()
			if err := agent.SyncPrivateLogin(pd, r.acct().ConfigDir, filepath.Join(r.base, "private")); err != nil {
				r.m.log.Warn("session: copying the account's login", "session", r.id, "err", err)
			}
		}
		return
	}
	if _, err := r.m.accountCredential(pc, r.acct()); err != nil { // restores a backup
		r.m.log.Warn("session: reading the account's login", "session", r.id, "err", err)
	}
	credMu.Lock()
	defer credMu.Unlock()
	// Read under the lock: while the account is changed neither holds.
	if err := syncCredential(pc, r.acct().ConfigDir, r.config()); err != nil {
		r.m.log.Warn("session: copying the account's login", "session", r.id, "err", err)
	}
}

// bindPrivateDirs gives the CLI of a provider without private configuration a
// copy of the account's settings and has it write its conversations below the
// session's directory (agent.PrivateDirs).
// ref is the conversation it goes on with, if any. Without a sandbox there
// are no mounts, and they stay in the account's directory.
func (r *run) bindPrivateDirs(ref string) error {
	pd, ok := r.adapter.(agent.PrivateDirs)
	if !ok || !r.m.sb.Enabled() {
		return nil
	}
	mounts, err := agent.PreparePrivateDirs(pd, r.config(), filepath.Join(r.base, "private"), ref)
	if err != nil {
		return fmt.Errorf("the session's own %s directories: %w", r.adapter.Kind(), err)
	}
	var binds []sandbox.Bind
	for _, m := range mounts {
		binds = append(binds, sandbox.Bind{Source: m[0], Target: m[1]})
	}
	r.mu.Lock()
	r.binds = binds
	r.mu.Unlock()
	return nil
}

type credFile struct {
	data  []byte
	valid bool
	found bool
}

// readCredential reads dir/name without leaving dir: the session's
// directory is written by the agent, which could put a link to another
// account's credentials where its own file should be.
func readCredential(pc agent.LoginFile, dir, name string) (credFile, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return credFile{}, err
	}
	defer root.Close()
	fi, err := root.Lstat(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return credFile{}, nil
		}
		return credFile{}, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > agent.MaxCredentialSize {
		return credFile{found: true}, nil
	}
	f, err := root.Open(name)
	if err != nil {
		return credFile{found: true}, nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, agent.MaxCredentialSize+1))
	if err != nil || len(data) > agent.MaxCredentialSize {
		return credFile{found: true}, nil
	}
	return credFile{data: data, found: true, valid: pc.ValidCredential(data)}, nil
}

// writeCredential replaces dir/name atomically and durably, without leaving
// dir.
func writeCredential(dir, name string, data []byte) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if sub := filepath.Dir(name); sub != "." {
		if err := root.MkdirAll(sub, 0o700); err != nil {
			return err
		}
	}
	tmp := name + ".galactus-tmp"
	_ = root.Remove(tmp)
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, name)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

func syncCredential(pc agent.PrivateConfig, account, private string) error {
	name := pc.CredentialFile()
	acc, err := readCredential(pc, account, name)
	if err != nil {
		return fmt.Errorf("account: %w", err)
	}
	if !acc.valid {
		return nil
	}
	own, err := readCredential(pc, private, name)
	if err != nil {
		return fmt.Errorf("session: %w", err)
	}
	if !own.valid {
		own.data = nil
	}
	want := pc.SessionCredential(acc.data, own.data)
	if own.valid && pc.ReadCredential(own.data) == pc.ReadCredential(want) {
		return nil
	}
	return writeCredential(private, name, want)
}

// applyPolicy fetches the project's settings for its sessions' CLIs and
// writes the skills of its audience profile into the session's private
// config directory. It runs at every activation, so a session picks up a
// changed setting the next time its process starts.
func (r *run) applyPolicy(ctx context.Context) error {
	if r.m.deps.AgentPolicy == nil {
		return nil
	}
	pol, err := r.m.deps.AgentPolicy(ctx, r.s.ProjectID)
	if err != nil {
		return fmt.Errorf("project settings for the agent: %w", err)
	}
	r.mu.Lock()
	r.noAttribution = !pol.Attribution
	r.mu.Unlock()
	// A skill that cannot be written does not keep the session from
	// working; the profile's instructions reach the agent either way.
	if err := r.writeSkills(pol.Skills); err != nil {
		r.m.log.Warn("session: writing the skills of the project's profile", "session", r.id, "err", err)
	}
	return nil
}

func (r *run) writeSkills(skills []SkillFile) error {
	sd, ok := r.adapter.(agent.SkillsDir)
	if !ok || len(skills) == 0 {
		return nil
	}
	as := r.agentSession()
	dir := as.Home
	rel, err := filepath.Rel(dir, sd.SkillsDir(as))
	if err != nil || !filepath.IsLocal(rel) {
		if as.ConfigDir == r.acct().ConfigDir {
			// Only a private directory is written to: the account's own is
			// shared by all its sessions, whatever their project.
			return nil
		}
		dir = as.ConfigDir
		if rel, err = filepath.Rel(dir, sd.SkillsDir(as)); err != nil || !filepath.IsLocal(rel) {
			return fmt.Errorf("the %s skills directory is not inside the session's own directories", r.s.Agent)
		}
	}
	// Through a root: the agent writes in this directory and could have put
	// a link where a skill goes.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, f := range skills {
		if !filepath.IsLocal(f.RelPath) {
			return fmt.Errorf("skill file %q of the project's profile is not a relative path", f.RelPath)
		}
		name := filepath.Join(rel, filepath.FromSlash(f.RelPath))
		if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			return fmt.Errorf("skill %s: %w", f.RelPath, err)
		}
		if err := root.WriteFile(name, []byte(f.Content), 0o600); err != nil {
			return fmt.Errorf("skill %s: %w", f.RelPath, err)
		}
	}
	return nil
}
