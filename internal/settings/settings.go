// Package settings stores what the owner changes at runtime from the web
// console, under <DataDir>/settings/:
//
//	github-token   a secret, one file each, mode 0600
//	settings.json  the values that are not secret
//
// and beside them further GitHub tokens and apps (github.go, githubapp.go) and the users' commit
// identities (usergit.go).
//
// A value set here wins over the configuration file; while it is unset the
// configuration file's value applies, so an installation that was set up
// with files keeps working untouched.
package settings

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

const (
	tokenFile  = "github-token"
	valuesFile = "settings.json"
)

// oldFiles held the login to an image-to-3D service until D198. New deletes them.
var oldFiles = []string{"model3d-login", "model3d-key"}

// Where a value comes from.
const (
	SourceConsole = "console"
	SourceConfig  = "config"
	SourceNone    = "none"
)

// Values are the settings that are not secret. An empty field is unset.
type Values struct {
	GitHubOwner string `json:"github_owner"`
	GitName     string `json:"git_name"`
	GitEmail    string `json:"git_email"`
	// GalactusEmail is an address of Galactus's GitHub account, for the line
	// that names it as co-author.
	GalactusEmail string `json:"galactus_email,omitempty"`
	// Checks have to pass before work of any project is delivered.
	Checks []core.DeliveryCheck `json:"checks,omitempty"`
	// Rules is what every agent is told in every project, written by the
	// owner. RulesRepo is the "owner/name" of a repository with more of them
	// (internal/project/instructions.go), unless the configuration names one.
	Rules     string `json:"rules,omitempty"`
	RulesRepo string `json:"rules_repo,omitempty"`
}

// Dir is the directory the store of cfg lives in.
func Dir(cfg config.Config) string { return filepath.Join(cfg.DataDir, "settings") }

// Store is safe for concurrent use. Readers of the files it writes never
// see a half-written one: every write is a temporary file renamed into place.
type Store struct {
	cfg config.Config
	dir string

	mu     sync.RWMutex
	values Values // as stored, without the configuration file's values
	// accounts and users are replaced, never changed in place.
	accounts []core.GitHubAccount
	users    map[string]core.UserGit
}

// New creates the directory (0700) and loads settings.json.
func New(cfg config.Config) (*Store, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("settings: config has no data_dir")
	}
	s := &Store{cfg: cfg, dir: Dir(cfg)}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, fmt.Errorf("settings: %w", err)
	}
	// MkdirAll leaves an existing directory's mode alone.
	if err := os.Chmod(s.dir, 0o700); err != nil {
		return nil, fmt.Errorf("settings: %w", err)
	}
	if err := readJSON(filepath.Join(s.dir, valuesFile), &s.values); err != nil {
		return nil, err
	}
	for _, name := range oldFiles {
		if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("settings: %w", err)
		}
	}
	if err := s.loadAccounts(); err != nil {
		return nil, err
	}
	if err := s.loadUsers(); err != nil {
		return nil, err
	}
	return s, nil
}

// GitHubToken is the token in force: the one set in the console, otherwise
// the one in the configuration's github_token_file, otherwise "".
func (s *Store) GitHubToken() (string, error) {
	token, _, err := s.gitHubToken()
	return token, err
}

// GitHubTokenSource says where GitHubToken comes from: SourceConsole,
// SourceConfig or SourceNone.
func (s *Store) GitHubTokenSource() (string, error) {
	_, source, err := s.gitHubToken()
	return source, err
}

func (s *Store) gitHubToken() (token, source string, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	token, err = config.Secret(filepath.Join(s.dir, tokenFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", SourceNone, fmt.Errorf("read GitHub token: %w", err)
	}
	if token != "" {
		return token, SourceConsole, nil
	}
	if s.cfg.GitHubTokenFile == "" {
		return "", SourceNone, nil
	}
	token, err = config.Secret(s.cfg.GitHubTokenFile)
	if err != nil {
		return "", SourceNone, fmt.Errorf("read GitHub token: %w", err)
	}
	if token == "" {
		return "", SourceNone, nil
	}
	return token, SourceConfig, nil
}

// SetGitHubToken stores the console's token; "" removes it, after which the
// configuration file's token (if any) applies again.
func (s *Store) SetGitHubToken(token string) error {
	token = strings.TrimSpace(token)
	if strings.ContainsAny(token, "\r\n") {
		return errors.New("settings: a token is a single line")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(s.dir, tokenFile)
	if token == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("settings: %w", err)
		}
		return nil
	}
	return writeAtomic(path, []byte(token+"\n"))
}

// Get returns the values in force: what was set here, and the configuration
// file's value for every field that was not.
func (s *Store) Get() Values {
	s.mu.RLock()
	v := s.values
	s.mu.RUnlock()
	if v.GitHubOwner == "" {
		v.GitHubOwner = s.cfg.GitHubOwner
	}
	if v.GitName == "" {
		v.GitName = s.cfg.GitName
	}
	if v.GitEmail == "" {
		v.GitEmail = s.cfg.GitEmail
	}
	return v
}

// Set replaces the stored values. An empty field is unset: the
// configuration file's value applies to it again.
func (s *Store) Set(v Values) error {
	return s.Update(func(cur *Values) { *cur = v })
}

// Update changes the stored values (not the ones in force: fields the
// console never set are empty) as one step, so two writers of different
// fields do not undo each other.
func (s *Store) Update(change func(*Values)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.values
	change(&v)
	v.GitHubOwner = strings.TrimSpace(v.GitHubOwner)
	v.GitName = strings.TrimSpace(v.GitName)
	v.GitEmail = strings.TrimSpace(v.GitEmail)
	v.GalactusEmail = strings.TrimSpace(v.GalactusEmail)
	if err := writeJSON(filepath.Join(s.dir, valuesFile), v); err != nil {
		return err
	}
	s.values = v
	return nil
}

// writeAtomic writes data to a temporary file in the same directory (0600
// from creation, so the content is never readable by others) and renames it
// over path.
func writeAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-")
	if err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	tmp := f.Name()
	fail := func(err error) error {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("settings: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		return fail(err)
	}
	if _, err := f.Write(data); err != nil {
		return fail(err)
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("settings: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("settings: %w", err)
	}
	return nil
}
