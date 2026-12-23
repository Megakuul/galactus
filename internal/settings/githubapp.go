package settings

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func (s *Store) appKey(id string) string { return filepath.Join(s.dir, "github-app-key-"+id) }

// GitHubAppKey returns the private key of a GitHub App (PEM).
func (s *Store) GitHubAppKey(id string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, err := s.appIndex(id); err != nil {
		return "", err
	}
	k, err := config.Secret(s.appKey(id))
	if err != nil {
		return "", fmt.Errorf("read the key of the GitHub App: %w", err)
	}
	return k, nil
}

func (s *Store) appIndex(id string) (int, error) {
	i, err := s.accountIndex(id)
	if err == nil && s.accounts[i].App == nil {
		return 0, fmt.Errorf("%w: GitHub account %q is not an app", core.ErrInvalid, id)
	}
	return i, err
}

// AddGitHubApp stores an app and its private key.
func (s *Store) AddGitHubApp(name, key string, app core.GitHubApp) (core.GitHubAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.accounts {
		// The same app may come once by its ID and once by its client ID.
		if a.App != nil && (a.App.AppID == app.AppID || a.App.URL == app.URL) {
			return core.GitHubAccount{}, fmt.Errorf("%w: the GitHub App %s is already there", core.ErrConflict, a.Login)
		}
	}
	a := appAccount(core.NewID(), name, app)
	if err := writeAtomic(s.appKey(a.ID), []byte(key+"\n")); err != nil {
		return core.GitHubAccount{}, err
	}
	if err := s.saveAccounts(append(slices.Clone(s.accounts), a)); err != nil {
		os.Remove(s.appKey(a.ID))
		return core.GitHubAccount{}, err
	}
	return a, nil
}

// SetGitHubAppKey replaces the private key of an app.
func (s *Store) SetGitHubAppKey(id, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.appIndex(id); err != nil {
		return err
	}
	return writeAtomic(s.appKey(id), []byte(key+"\n"))
}

// UpdateGitHubApp stores what GitHub says about an app now.
func (s *Store) UpdateGitHubApp(id, name string, app core.GitHubApp) (core.GitHubAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, err := s.appIndex(id)
	if err != nil {
		return core.GitHubAccount{}, err
	}
	a := appAccount(id, name, app)
	if reflect.DeepEqual(a, s.accounts[i]) {
		return a, nil
	}
	next := slices.Clone(s.accounts)
	next[i] = a
	return a, s.saveAccounts(next)
}

func appAccount(id, name string, app core.GitHubApp) core.GitHubAccount {
	a := core.GitHubAccount{ID: id, Login: name, Owners: []string{}, App: &app}
	for _, in := range app.Installations {
		if !in.Suspended {
			a.Owners = append(a.Owners, in.Owner)
		}
	}
	return a
}
