package model3d

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// OAuth is where a service lets a user log in. Galactus registers itself
// there as a public client, so there is no secret to configure.
type OAuth struct {
	Authorize, Token, Register, Revoke string
	Resource, Scope                    string
}

const (
	// loginWithin is how long the way over the service's page may take.
	loginWithin = 20 * time.Minute
	// renewAfter keeps a login that nobody uses from running out, and finds
	// out early when it has ended.
	renewAfter = 24 * time.Hour
)

// ErrNoLogin: nobody is logged in to the service, or the login has ended.
var ErrNoLogin = fmt.Errorf("%w: nobody is logged in to the image-to-3D service", ErrUnavailable)

// login is what Settings keeps. A refresh token is good for one use: what
// comes back is stored before anything else happens.
type login struct {
	Client  string    `json:"client,omitempty"`
	Access  string    `json:"access,omitempty"`
	Refresh string    `json:"refresh,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
	Renewed time.Time `json:"renewed,omitzero"`
	Since   time.Time `json:"since,omitzero"` // when the user logged in
	// Scope is what the user allowed. Empty: from before it was noted.
	Scope string `json:"scope,omitempty"`
	// Ended is why the login is over, until somebody logs in or out.
	Ended   string   `json:"ended,omitempty"`
	Pending *pending `json:"pending,omitempty"`
}

// pending is a login somebody has begun. It outlives a restart.
type pending struct {
	State    string    `json:"state"`
	Verifier string    `json:"verifier"`
	Client   string    `json:"client"`
	Scope    string    `json:"scope,omitempty"`
	Redirect string    `json:"redirect"`
	User     string    `json:"user"`
	Until    time.Time `json:"until"`
}

func (s *Service) login() (l login, err error) {
	b, err := s.Settings.Model3DLogin()
	if err != nil || len(b) == 0 {
		return l, err
	}
	if err := json.Unmarshal(b, &l); err != nil {
		return l, errors.New("the stored login for 3D models cannot be read; log in again")
	}
	return l, nil
}

func (s *Service) keepLogin(l login) error {
	if l == (login{}) {
		return s.Settings.SetModel3DLogin(nil)
	}
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return s.Settings.SetModel3DLogin(b)
}

// since is when the login in force began. What went wrong before says nothing
// about it: it may be another account.
func (s *Service) since() time.Time {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	l, _ := s.login()
	return l.Since
}

// partial: the user has not allowed all that Galactus asks for today, because
// the login is from before or something was left out.
func (l login) partial(wanted string) bool {
	has := strings.Fields(l.Scope)
	return slices.ContainsFunc(strings.Fields(wanted), func(s string) bool { return !slices.Contains(has, s) })
}

func random() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// BeginLogin returns the page of the service where user logs in. It leads
// back to redirect. A login that is in force stays until the new one is done.
func (s *Service) BeginLogin(ctx context.Context, user, redirect string) (string, error) {
	o := s.Maker.OAuth()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// Registered each time: a client the service has forgotten would show the
	// user an error page that no button here could get rid of.
	body, _ := json.Marshal(map[string]any{
		"client_name": "Galactus", "redirect_uris": []string{redirect}, "token_endpoint_auth_method": "none",
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}, "scope": o.Scope,
	})
	var reg struct {
		ID string `json:"client_id"`
	}
	if err := oauthCall(ctx, o.Register, "application/json", body, &reg); err != nil {
		return "", fmt.Errorf("%w: %s did not let Galactus register for a login: %w", ErrUnavailable, s.Maker.Name(), err)
	}
	if reg.ID == "" {
		return "", fmt.Errorf("%w: %s registered Galactus without an ID", ErrUnavailable, s.Maker.Name())
	}
	p := &pending{State: random(), Verifier: random(), Client: reg.ID, Scope: o.Scope, Redirect: redirect, User: user, Until: s.now().Add(loginWithin)}
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	l, err := s.login()
	if err != nil {
		l = login{}
	}
	l.Pending = p
	if err := s.keepLogin(l); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(p.Verifier))
	return o.Authorize + "?" + url.Values{
		"response_type": {"code"}, "client_id": {p.Client}, "redirect_uri": {redirect}, "scope": {o.Scope}, "state": {p.State},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "resource": {o.Resource},
	}.Encode(), nil
}

// FinishLogin takes what the service sent the user back with: a code, or why
// there is none.
func (s *Service) FinishLogin(ctx context.Context, user, state, code, refused string) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", core.ErrInvalid, fmt.Sprintf(format, args...))
	}
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	l, err := s.login()
	if err != nil {
		return err
	}
	p := l.Pending
	if p == nil || p.User != user || subtle.ConstantTimeCompare([]byte(p.State), []byte(state)) != 1 {
		return bad("this is not the login that was begun last; press the button again")
	}
	l.Pending = nil // a code is good for one try
	if err := s.keepLogin(l); err != nil {
		return err
	}
	switch {
	case s.now().After(p.Until):
		return bad("the login took too long; press the button again")
	case refused != "" || code == "":
		return bad("%s did not log you in: %s", s.Maker.Name(), cmp.Or(clip(refused, 200), "it sent no code"))
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	next, err := s.tokens(ctx, p.Client, "", url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {p.Redirect}, "code_verifier": {p.Verifier}})
	if errors.Is(err, ErrRefused) {
		return bad("%s did not complete the login: %s", s.Maker.Name(), err)
	} else if err != nil {
		return fmt.Errorf("%w: %s did not complete the login: %w", ErrUnavailable, s.Maker.Name(), err)
	}
	next.Since = next.Renewed
	next.Scope = cmp.Or(next.Scope, p.Scope) // unsaid means: all that was asked for
	if err := s.keepLogin(next); err != nil {
		return err
	}
	s.held = login{}
	slog.Info("model3d: logged in", "service", s.Maker.Name(), "user", user)
	return nil
}

// Logout forgets the login, and tells the service to.
func (s *Service) Logout(ctx context.Context) error {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	l, _ := s.login()
	if err := s.keepLogin(login{}); err != nil {
		return err
	}
	s.held = login{}
	if l.Refresh != "" {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		form := url.Values{"token": {l.Refresh}, "token_type_hint": {"refresh_token"}, "client_id": {l.Client}}
		if err := oauthCall(ctx, s.Maker.OAuth().Revoke, "application/x-www-form-urlencoded", []byte(form.Encode()), nil); err != nil {
			slog.Warn("model3d: the login is forgotten here, but the service was not told", "err", err)
		}
	}
	return nil
}

// token returns an access token, a new one when the last is over or equals
// refused.
func (s *Service) token(ctx context.Context, refused string) (string, error) {
	return s.renew(ctx, func(l login) bool {
		return l.Access == refused || s.now().After(l.Expires.Add(-2*time.Minute))
	})
}

func (s *Service) renew(ctx context.Context, due func(login) bool) (string, error) {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	l, err := s.login()
	if err != nil {
		return "", err
	}
	if s.held.Refresh != "" {
		// It could not be stored when it came; what is stored is used up.
		s.held.Pending = l.Pending
		l = s.held
		if s.keepLogin(l) == nil {
			s.held = login{}
		}
	}
	if l.Refresh == "" {
		why := ""
		if l.Ended != "" {
			why = ", because the last login has ended"
		}
		return "", fmt.Errorf("%w%s (an administrator logs in under Settings > Integrations > 3D models)", ErrNoLogin, why)
	}
	if !due(l) {
		return l.Access, nil
	}
	// The old token is void once this arrives, whoever has gone meanwhile.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	next, err := s.tokens(rctx, l.Client, l.Refresh, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {l.Refresh}})
	switch {
	case errors.Is(err, errGrant):
		if err := s.keepLogin(login{Ended: err.Error(), Pending: l.Pending}); err != nil {
			return "", err
		}
		slog.Warn("model3d: the login has ended", "service", s.Maker.Name(), "err", err)
		if s.LoginLost != nil {
			go s.LoginLost(s.Maker.Name())
		}
		return "", fmt.Errorf("%w, because the last login has ended (an administrator logs in again under Settings > Integrations > 3D models)", ErrNoLogin)
	case err != nil:
		return "", fmt.Errorf("%w: %s did not renew the login: %w", ErrUnavailable, s.Maker.Name(), err)
	}
	next.Pending, next.Since, next.Scope = l.Pending, l.Since, cmp.Or(next.Scope, l.Scope)
	if err := s.keepLogin(next); err != nil {
		slog.Error("model3d: the renewed login could not be stored; it is kept in memory", "err", err)
		s.held = next
	}
	return next.Access, nil
}

// retryFile asks once more for a file that was refused. The reason may be gone
// with an update of Galactus or another plan, and the card should not go on
// giving it until somebody orders something.
func (s *Service) retryFile(ctx context.Context) {
	all, err := s.models(ctx)
	if err != nil {
		slog.Warn("model3d: the models cannot be read", "err", err)
		return
	}
	if m := withoutFile(all, s.since(), s.now()); m != nil {
		s.fileAgain(ctx, *m)
	}
}

// KeepLogin renews a login that is not used, until ctx ends.
func (s *Service) KeepLogin(ctx context.Context) {
	for {
		_, err := s.renew(ctx, func(l login) bool { return s.now().Sub(l.Renewed) > renewAfter })
		if err != nil && !errors.Is(err, ErrNoLogin) {
			slog.Warn("model3d: the login was not renewed; it is tried again", "err", err)
		}
		if err == nil {
			s.retryFile(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}

// errGrant: the service does not know this login any more.
var errGrant = fmt.Errorf("%w: the login is not valid any more", ErrRefused)

func (s *Service) tokens(ctx context.Context, client, refresh string, form url.Values) (login, error) {
	o := s.Maker.OAuth()
	form.Set("client_id", client)
	form.Set("resource", o.Resource)
	var out struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Expires int    `json:"expires_in"`
		Scope   string `json:"scope"`
	}
	if err := oauthCall(ctx, o.Token, "application/x-www-form-urlencoded", []byte(form.Encode()), &out); err != nil {
		return login{}, err
	}
	l := login{Client: client, Access: out.Access, Refresh: cmp.Or(out.Refresh, refresh), Renewed: s.now(), Scope: out.Scope}
	if l.Access == "" || l.Refresh == "" {
		return login{}, fmt.Errorf("%w: it gave no lasting login", ErrRefused)
	}
	if out.Expires <= 0 {
		out.Expires = 600
	}
	l.Expires = l.Renewed.Add(time.Duration(out.Expires) * time.Second)
	return l, nil
}

// oauthCall posts body. No error repeats it.
func oauthCall(ctx context.Context, address, contentType string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, "POST", address, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "galactus")
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("it cannot be reached: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
			Text  string `json:"error_description"`
		}
		json.Unmarshal(b, &e)
		said := cmp.Or(clip(e.Text, 200), clip(e.Error, 200), resp.Status)
		switch {
		case e.Error == "invalid_grant" || e.Error == "invalid_client":
			return fmt.Errorf("%w: %s", errGrant, said)
		case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
			return errors.New("it answered: " + said)
		}
		return fmt.Errorf("%w: %s", ErrRefused, said)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

// clip makes one short line of what a service said.
func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n]) + "…"
	}
	return s
}
