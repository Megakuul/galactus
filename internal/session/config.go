package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/agent"
)

// The CLI config directory of a session (finding H2 of the security
// review).
//
// A session does not see its account's config directory. It gets one of its
// own, <sessions>/<id>/config, seeded once with a copy of the owner's
// settings (agent.PrivateConfig.SeedConfig) and kept for the session's
// life, so its conversations resume across the idle stop, a crash and a
// restart of galactusd, and nothing it writes there reaches another session.
// Only the login terminal works in the account's directory itself.
//
// The credential files are the exception, in both directions, because the
// CLIs rewrite them when they refresh an OAuth token: syncCredentials copies
// the account's file in when it is newer and a session's file back when it
// is newer and still looks like a credential file. Nothing else ever goes
// back. Files are copied rather than bound into the sandbox because a CLI
// that replaces the file by rename (Codex does) cannot do that on a mount
// point.

// credSync is how often credential files are carried between a working
// session and its account. A variable so tests can shorten it.
var credSync = 5 * time.Second

// credMu serialises credential copies of all sessions: two sessions of one
// account may refresh at the same moment.
var credMu sync.Mutex

// prepareConfig decides where the session's CLI keeps its files and, for a
// private directory, creates and seeds it on first use.
func (r *run) prepareConfig() error {
	pc, ok := r.adapter.(agent.PrivateConfig)
	if !ok {
		// The CLI needs the account's directory as it is (Antigravity: its
		// credential store is not known well enough to carry files).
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

// syncCredentials carries credential files between the account's directory
// and the session's private one. It is cheap when nothing changed.
func (r *run) syncCredentials() {
	pc, ok := r.adapter.(agent.PrivateConfig)
	if !ok {
		return
	}
	credMu.Lock()
	defer credMu.Unlock()
	// Read under the lock: while the account is changed neither holds.
	account := r.acct()
	for _, name := range pc.CredentialFiles() {
		if err := syncCredential(pc, account.ConfigDir, r.configDir, name); err != nil {
			r.m.log.Warn("session: carrying the credential file", "session", r.id, "file", name, "err", err)
		}
	}
}

type credFile struct {
	data  []byte
	mtime time.Time
	valid bool
	found bool
}

// readCredential reads dir/name without leaving dir: the session's
// directory is written by the agent, which could put a link to another
// account's credentials where its own file should be.
func readCredential(pc agent.PrivateConfig, dir, name string) (credFile, error) {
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
	return credFile{data: data, mtime: fi.ModTime(), found: true, valid: pc.ValidCredential(name, data)}, nil
}

// writeCredential replaces dir/name atomically, without leaving dir, and
// gives the copy the source's time so that the two compare as equal.
func writeCredential(dir, name string, c credFile) error {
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
	_, err = f.Write(c.data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Chtimes(tmp, c.mtime, c.mtime)
	}
	if err == nil {
		err = root.Rename(tmp, name)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

func syncCredential(pc agent.PrivateConfig, account, private, name string) error {
	acc, err := readCredential(pc, account, name)
	if err != nil {
		return fmt.Errorf("account: %w", err)
	}
	own, err := readCredential(pc, private, name)
	if err != nil {
		return fmt.Errorf("session: %w", err)
	}
	switch {
	case acc.valid && own.valid && bytes.Equal(acc.data, own.data):
		return nil
	case acc.valid && (!own.valid || !own.mtime.After(acc.mtime)):
		// The account's login is new to this session: the first start, a
		// login by the owner, or another session refreshed the token. A
		// session file that is no credential file is replaced too.
		return writeCredential(private, name, acc)
	case own.valid && acc.found:
		// This session's CLI refreshed the token; the other sessions of
		// the account need it. Only into an account that has a credential
		// file: one the owner removed is not brought back by a session.
		return writeCredential(account, name, own)
	}
	return nil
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
	if !ok || len(skills) == 0 || r.config() == r.acct().ConfigDir {
		// Only a private directory is written to: the account's own is
		// shared by all its sessions, whatever their project.
		return nil
	}
	rel, err := filepath.Rel(r.configDir, sd.SkillsDir(r.agentSession()))
	if err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("the %s skills directory is not inside the session's config directory", r.s.Agent)
	}
	// Through a root: the agent writes in this directory and could have put
	// a link where a skill goes.
	root, err := os.OpenRoot(r.configDir)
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
