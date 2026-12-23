package project

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// A GitHub App proves who it is with a JWT signed by its private key. With
// that it lists where it is installed, and gets a token for one installation
// at a time that GitHub lets expire after an hour.

// AppStore holds the GitHub Apps (*settings.Store).
type AppStore interface {
	GitHubAccounts() []core.GitHubAccount
	GitHubAppKey(id string) (string, error)
	AddGitHubApp(name, key string, app core.GitHubApp) (core.GitHubAccount, error)
	SetGitHubAppKey(id, key string) error
	UpdateGitHubApp(id, name string, app core.GitHubApp) (core.GitHubAccount, error)
}

const (
	// appTimeout bounds the requests one operation makes about an app.
	appTimeout = 30 * time.Second
	// A token is replaced this long before it expires, so that what starts
	// with it also ends with it.
	appTokenMargin = 15 * time.Minute
	// How often GitHub is asked where an app is installed because of a
	// repository that no app is known for.
	appLookupInterval = time.Minute
)

// appState is what is known about apps beyond what is stored. Tokens are
// kept in memory only.
type appState struct {
	mu      sync.Mutex
	tokens  map[tokenKey]appToken
	lookups map[string]appLookup // by account ID
}

// tokenKey changes with the permissions of an installation: a token keeps
// those it was made with.
type tokenKey struct {
	account      string
	installation int64
	updatedAt    string
}

type appToken struct {
	token   string
	expires time.Time
}

type appLookup struct {
	at  time.Time
	err error
}

// appInstallation is an installation and the account of its app.
type appInstallation struct {
	core.GitHubInstallation
	account core.GitHubAccount
}

func (s *Service) hasApps() bool {
	return s.Apps != nil && slices.ContainsFunc(s.Apps.GitHubAccounts(), func(a core.GitHubAccount) bool { return a.App != nil })
}

// installationFor is the installation whose token reaches the repositories of
// owner; nil if there is none or a token is named for the owner. When no app
// is known to be installed there GitHub is asked again, now and then; the
// error says why it could not be.
func (s *Service) installationFor(ctx context.Context, owner string) (*appInstallation, error) {
	if owner == "" || !s.hasApps() {
		return nil, nil
	}
	accounts := s.Apps.GitHubAccounts()
	for _, a := range accounts {
		if a.App == nil && slices.ContainsFunc(a.Owners, func(o string) bool { return strings.EqualFold(o, owner) }) {
			return nil, nil
		}
	}
	if in := findInstallation(accounts, owner); in != nil {
		return in, nil
	}
	return s.lookUpInstallation(ctx, owner)
}

func findInstallation(accounts []core.GitHubAccount, owner string) *appInstallation {
	for _, a := range accounts {
		if a.App == nil {
			continue
		}
		for _, in := range a.App.Installations {
			if !in.Suspended && strings.EqualFold(in.Owner, owner) {
				return &appInstallation{in, a}
			}
		}
	}
	return nil
}

// lookUpInstallation asks GitHub where the apps are installed, unless that
// was done a moment ago, and looks again.
func (s *Service) lookUpInstallation(ctx context.Context, owner string) (*appInstallation, error) {
	var errs []error
	for _, a := range s.Apps.GitHubAccounts() {
		if a.App == nil {
			continue
		}
		s.apps.mu.Lock()
		last, ok := s.apps.lookups[a.ID]
		s.apps.mu.Unlock()
		if !ok || time.Since(last.at) >= appLookupInterval {
			_, last.err = s.RefreshGitHubApp(ctx, a.ID)
		}
		if last.err != nil {
			errs = append(errs, last.err)
		}
	}
	if in := findInstallation(s.Apps.GitHubAccounts(), owner); in != nil {
		return in, nil
	}
	return nil, errors.Join(errs...)
}

// installationToken returns a token for an installation. When GitHub no
// longer knows the installation it looks for a newer one, and without one
// falls back to the token somebody entered.
func (s *Service) installationToken(ctx context.Context, owner string, in appInstallation) (string, error) {
	tok, err := s.mintToken(ctx, in)
	var ae *apiError
	if err == nil || !errors.As(err, &ae) || ae.Status != http.StatusNotFound && ae.Status != http.StatusForbidden {
		return tok, err
	}
	next, lookupErr := s.lookUpInstallation(ctx, owner)
	switch {
	case lookupErr != nil:
		return "", err
	case next == nil:
		return s.ownToken(owner)
	case next.ID == in.ID:
		return "", err
	}
	return s.mintToken(ctx, *next)
}

func (s *Service) mintToken(ctx context.Context, in appInstallation) (string, error) {
	key := tokenKey{in.account.ID, in.ID, in.UpdatedAt}
	s.apps.mu.Lock()
	t, ok := s.apps.tokens[key]
	s.apps.mu.Unlock()
	if ok && time.Until(t.expires) > appTokenMargin {
		return t.token, nil
	}
	pemKey, err := s.Apps.GitHubAppKey(in.account.ID)
	if err != nil {
		return "", err
	}
	gh, err := s.githubAsApp(in.account.App.AppID, pemKey)
	if err != nil {
		return "", err
	}
	ctx, done := context.WithTimeout(ctx, appTimeout)
	defer done()
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := gh.do(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", in.ID), nil, &out); err != nil {
		return "", fmt.Errorf("get a token of the GitHub App %s for %s: %w", in.account.Login, in.Owner, err)
	}
	if out.Token == "" {
		return "", fmt.Errorf("get a token of the GitHub App %s for %s: GitHub sent none", in.account.Login, in.Owner)
	}
	s.apps.mu.Lock()
	defer s.apps.mu.Unlock()
	if s.apps.tokens == nil {
		s.apps.tokens = map[tokenKey]appToken{}
	}
	for k, t := range s.apps.tokens {
		if time.Until(t.expires) <= 0 {
			delete(s.apps.tokens, k)
		}
	}
	s.apps.tokens[key] = appToken{out.Token, out.ExpiresAt}
	return out.Token, nil
}

// githubToCreate is the client that creates a repository under owner. GitHub
// has no way for an app to do that in a personal account, so there a token
// somebody entered goes first.
func (s *Service) githubToCreate(ctx context.Context, owner string) (*githubClient, error) {
	in, _ := s.installationFor(ctx, owner)
	if in == nil {
		return s.github(ctx, owner)
	}
	if in.Personal {
		if tok, err := s.ownToken(owner); err == nil && tok != "" {
			return s.githubWith(tok), nil
		}
	}
	gh, err := s.github(ctx, owner)
	if err != nil {
		return nil, err
	}
	gh.installation = &in.GitHubInstallation
	return gh, nil
}

// AddGitHubApp asks GitHub about an app and stores it. What GitHub refuses is
// an error that wraps core.ErrInvalid.
func (s *Service) AddGitHubApp(ctx context.Context, appID, key string) (core.GitHubAccount, error) {
	key = strings.TrimSpace(key)
	name, app, err := s.askApp(ctx, appID, key)
	if err != nil {
		return core.GitHubAccount{}, err
	}
	return s.Apps.AddGitHubApp(name, key, app)
}

// SetGitHubAppKey replaces the private key of an app after GitHub took it.
func (s *Service) SetGitHubAppKey(ctx context.Context, id, key string) error {
	a, err := s.appAccount(id)
	if err != nil {
		return err
	}
	key = strings.TrimSpace(key)
	if _, _, err := s.askApp(ctx, a.App.AppID, key); err != nil {
		return err
	}
	return s.Apps.SetGitHubAppKey(id, key)
}

func (s *Service) appAccount(id string) (core.GitHubAccount, error) {
	for _, a := range s.Apps.GitHubAccounts() {
		if a.ID == id && a.App != nil {
			return a, nil
		}
	}
	return core.GitHubAccount{}, fmt.Errorf("GitHub App %q: %w", id, core.ErrNotFound)
}

// RefreshGitHubApp asks GitHub where an app is installed now.
func (s *Service) RefreshGitHubApp(ctx context.Context, id string) (core.GitHubAccount, error) {
	a, err := s.refreshApp(ctx, id)
	// A caller that went away says nothing about the app.
	if ctx.Err() == nil {
		s.apps.mu.Lock()
		if s.apps.lookups == nil {
			s.apps.lookups = map[string]appLookup{}
		}
		s.apps.lookups[id] = appLookup{time.Now(), err}
		s.apps.mu.Unlock()
	}
	return a, err
}

func (s *Service) refreshApp(ctx context.Context, id string) (core.GitHubAccount, error) {
	a, err := s.appAccount(id)
	if err != nil {
		return a, err
	}
	key, err := s.Apps.GitHubAppKey(id)
	if err != nil {
		return a, err
	}
	name, app, err := s.askApp(ctx, a.App.AppID, key)
	if err != nil {
		return a, err
	}
	return s.Apps.UpdateGitHubApp(id, name, app)
}

var appIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// askApp asks GitHub who an app is and where it is installed.
func (s *Service) askApp(ctx context.Context, appID, key string) (name string, app core.GitHubApp, err error) {
	if !appIDRe.MatchString(appID) {
		return "", app, invalid("that is not the ID of a GitHub App: its page on GitHub shows it as App ID or Client ID")
	}
	gh, err := s.githubAsApp(appID, key)
	if err != nil {
		return "", app, err
	}
	ctx, done := context.WithTimeout(ctx, appTimeout)
	defer done()
	var me struct {
		Name    string `json:"name"`
		HTMLURL string `json:"html_url"`
	}
	if err := gh.do(ctx, http.MethodGet, "/app", nil, &me); err != nil {
		var ae *apiError
		if errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden || ae.Status == http.StatusNotFound) {
			return "", app, invalid("GitHub did not accept the app's ID with this private key: %s", ae.Message)
		}
		return "", app, err
	}
	if me.Name == "" {
		return "", app, errors.New("github: GET /app returned no name")
	}
	app = core.GitHubApp{AppID: appID, URL: me.HTMLURL, Installations: []core.GitHubInstallation{}}
	const perPage = 100
	for page := 1; ; page++ {
		var list []struct {
			ID      int64 `json:"id"`
			Account struct {
				Login string `json:"login"`
				Type  string `json:"type"`
			} `json:"account"`
			Permissions map[string]string `json:"permissions"`
			SuspendedAt *string           `json:"suspended_at"`
			UpdatedAt   string            `json:"updated_at"`
		}
		if err := gh.do(ctx, http.MethodGet, fmt.Sprintf("/app/installations?per_page=%d&page=%d", perPage, page), nil, &list); err != nil {
			return "", app, err
		}
		for _, in := range list {
			if in.Account.Login == "" {
				continue // an enterprise, which has no repositories of its own
			}
			app.Installations = append(app.Installations, core.GitHubInstallation{
				ID: in.ID, Owner: in.Account.Login, Personal: in.Account.Type == "User",
				Suspended: in.SuspendedAt != nil, Missing: missingPermissions(in.Permissions), UpdatedAt: in.UpdatedAt,
			})
		}
		if len(list) < perPage {
			return me.Name, app, nil
		}
	}
}

func missingPermissions(have map[string]string) []string {
	out := []string{}
	for _, p := range [][2]string{{"contents", "Contents"}, {"pull_requests", "Pull requests"}} {
		if have[p[0]] != "write" {
			out = append(out, p[1]+": read and write")
		}
	}
	return out
}

// githubAsApp is a client that speaks for the app itself.
func (s *Service) githubAsApp(appID, key string) (*githubClient, error) {
	k, err := parseAppKey(key)
	if err != nil {
		return nil, err
	}
	jwt, err := appJWT(appID, k, time.Now())
	if err != nil {
		return nil, err
	}
	return s.githubWith(jwt), nil
}

func parseAppKey(key string) (*rsa.PrivateKey, error) {
	bad := invalid("that is not the private key of a GitHub App: it is the whole content of the .pem file GitHub gives you, from -----BEGIN to the last line")
	block, _ := pem.Decode([]byte(key))
	if block == nil {
		return nil, bad
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		if k, ok := k.(*rsa.PrivateKey); ok {
			return k, nil
		}
	}
	return nil, bad
}

// appJWT is valid from a minute ago, for clocks that differ, and for less
// than the ten minutes GitHub allows.
func appJWT(appID string, key *rsa.PrivateKey, now time.Time) (string, error) {
	claims, err := json.Marshal(map[string]any{"iss": appID, "iat": now.Add(-time.Minute).Unix(), "exp": now.Add(8 * time.Minute).Unix()})
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	msg := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", fmt.Errorf("sign as the GitHub App: %w", err)
	}
	return msg + "." + enc.EncodeToString(sig), nil
}
