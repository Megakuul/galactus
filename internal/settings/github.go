package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// Further GitHub tokens and apps beside the main token: github-accounts.json
// says whose repositories each is for, the token is in github-token-<id>, the
// private key of an app in github-app-key-<id>.
const accountsFile = "github-accounts.json"

func (s *Store) accountToken(id string) string { return filepath.Join(s.dir, tokenFile+"-"+id) }

func (s *Store) loadAccounts() error {
	return readJSON(filepath.Join(s.dir, accountsFile), &s.accounts)
}

// HasGitHubAccess reports whether a token or an app was entered in the
// console. It only reads, so it can be asked before a Store is made.
func HasGitHubAccess(cfg config.Config) bool {
	if fi, err := os.Stat(filepath.Join(Dir(cfg), tokenFile)); err == nil && fi.Size() > 0 {
		return true
	}
	var accounts []core.GitHubAccount
	return readJSON(filepath.Join(Dir(cfg), accountsFile), &accounts) == nil && len(accounts) > 0
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("settings: %s: %w", path, err)
	}
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(path, append(b, '\n'))
}

// GitHubAccounts returns the further tokens and apps in the order they were
// added.
func (s *Store) GitHubAccounts() []core.GitHubAccount {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]core.GitHubAccount, len(s.accounts))
	for i, a := range s.accounts {
		a.Owners = slices.Clone(a.Owners)
		out[i] = a
	}
	return out
}

func (s *Store) accountIndex(id string) (int, error) {
	i := slices.IndexFunc(s.accounts, func(a core.GitHubAccount) bool { return a.ID == id })
	if i < 0 {
		return 0, fmt.Errorf("GitHub account %q: %w", id, core.ErrNotFound)
	}
	return i, nil
}

// GitHubAccountToken returns the token of one of GitHubAccounts.
func (s *Store) GitHubAccountToken(id string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if i, err := s.accountIndex(id); err != nil {
		return "", err
	} else if s.accounts[i].App != nil {
		return "", fmt.Errorf("%w: a GitHub App has no token of its own", core.ErrInvalid)
	}
	t, err := config.Secret(s.accountToken(id))
	if err != nil {
		return "", fmt.Errorf("read GitHub token: %w", err)
	}
	if t == "" {
		return "", errors.New("read GitHub token: the file is empty")
	}
	return t, nil
}

// GitHubTokenFor returns the token for the repositories of a GitHub user or
// organisation: the one it was named with, otherwise the main one. Apps are
// not looked at: their tokens come from GitHub (internal/project).
func (s *Store) GitHubTokenFor(owner string) (string, error) {
	s.mu.RLock()
	i := slices.IndexFunc(s.accounts, func(a core.GitHubAccount) bool { return a.App == nil && hasOwner(a.Owners, owner) })
	id := ""
	if i >= 0 {
		id = s.accounts[i].ID
	}
	s.mu.RUnlock()
	if id == "" {
		return s.GitHubToken()
	}
	return s.GitHubAccountToken(id)
}

// GitHub compares names without regard to case.
func hasOwner(owners []string, owner string) bool {
	return slices.ContainsFunc(owners, func(o string) bool { return strings.EqualFold(o, owner) })
}

var ownerRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9_-]{0,99})$`)

// checkOwners tidies the list and refuses an owner that another token has:
// which token is used must not depend on an order. One an app is installed at
// is fine, a token named for an owner goes before any app.
func (s *Store) checkOwners(id string, owners []string) ([]string, error) {
	var out []string
	for _, o := range owners {
		o = strings.TrimSpace(o)
		switch {
		case o == "" || hasOwner(out, o):
			continue
		case !ownerRe.MatchString(o):
			return nil, fmt.Errorf("%w: %q is not a GitHub user or organisation name", core.ErrInvalid, o)
		}
		for _, a := range s.accounts {
			if a.App == nil && a.ID != id && hasOwner(a.Owners, o) {
				return nil, fmt.Errorf("%w: the repositories of %s already use the token of %s", core.ErrConflict, o, a.Login)
			}
		}
		out = append(out, o)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: name at least one user or organisation the token is for", core.ErrInvalid)
	}
	return out, nil
}

// AddGitHubAccount stores a further token of the GitHub user login, for the
// repositories of owners.
func (s *Store) AddGitHubAccount(token, login string, owners []string) (core.GitHubAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	owners, err := s.checkOwners("", owners)
	if err != nil {
		return core.GitHubAccount{}, err
	}
	a := core.GitHubAccount{ID: core.NewID(), Login: login, Owners: owners}
	if err := s.putAccountToken(a.ID, token); err != nil {
		return core.GitHubAccount{}, err
	}
	if err := s.saveAccounts(append(slices.Clone(s.accounts), a)); err != nil {
		os.Remove(s.accountToken(a.ID))
		return core.GitHubAccount{}, err
	}
	return a, nil
}

// UpdateGitHubAccount changes whose repositories a further token is for. With
// a token (and its login) that is replaced too.
func (s *Store) UpdateGitHubAccount(id, token, login string, owners []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, err := s.accountIndex(id)
	if err != nil {
		return err
	}
	if s.accounts[i].App != nil {
		return fmt.Errorf("%w: a GitHub App is used where it is installed; change that on GitHub", core.ErrInvalid)
	}
	next := slices.Clone(s.accounts)
	if next[i].Owners, err = s.checkOwners(id, owners); err != nil {
		return err
	}
	if token != "" {
		if err := s.putAccountToken(id, token); err != nil {
			return err
		}
		next[i].Login = login
	}
	return s.saveAccounts(next)
}

// RemoveGitHubAccount forgets a further token or an app with its key.
func (s *Store) RemoveGitHubAccount(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, err := s.accountIndex(id)
	if err != nil {
		return err
	}
	isApp := s.accounts[i].App != nil
	if err := s.saveAccounts(slices.Delete(slices.Clone(s.accounts), i, i+1)); err != nil {
		return err
	}
	secret := s.accountToken(id)
	if isApp {
		secret = s.appKey(id)
	}
	if err := os.Remove(secret); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("settings: %w", err)
	}
	return nil
}

func (s *Store) putAccountToken(id, token string) error {
	token = strings.TrimSpace(token)
	if token == "" || strings.ContainsAny(token, "\r\n") {
		return errors.New("settings: a token is a single line")
	}
	return writeAtomic(s.accountToken(id), []byte(token+"\n"))
}

func (s *Store) saveAccounts(next []core.GitHubAccount) error {
	if err := writeJSON(filepath.Join(s.dir, accountsFile), next); err != nil {
		return err
	}
	s.accounts = next
	return nil
}
