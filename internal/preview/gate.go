package preview

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"net/http"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// The gate answers "may this browser see this preview". The login lives on
// the UI origin and its cookie is never sent here, so access is handed over:
//
//  1. The UI origin (internal/api, /api/v1/previews/{id}/open, login
//     required) asks OpenURL for a one-time token bound to one preview and to
//     the login session, and redirects the browser to
//     https://<id>.<domain>/__galactus/auth?t=<token>.
//  2. The preview host exchanges the token for a cookie that only this host
//     receives and that only opens this preview, and redirects to "/".
//
// A deployed project that the user opened to everyone has no gate: its
// requests are passed on without a grant (attachPublic).
//
// Tokens and cookies are kept in memory, as SHA-256 hashes. A restart of
// galactusd therefore ends every preview login; the browser is sent through
// step 1 again on its next navigation.

const (
	authPath       = "/__galactus/auth"
	reservedPrefix = "/__galactus"

	// tokenTTL covers one redirect. The token shows up in the reverse proxy's
	// access log; by the time anyone reads it there it is used or expired.
	tokenTTL = time.Minute
	// grantTTL is how long a preview cookie works. Renewal is a redirect
	// through the UI origin, invisible while the user is logged in there.
	grantTTL = 12 * time.Hour

	maxTokens = 1024
	maxGrants = 8192
)

// ticket is a token or a cookie: what it opens, for which login, until when.
type ticket struct {
	preview string
	// project of the preview. The name of a deployed project can pass to
	// another one, which the ticket does not open.
	project string
	login   string
	// user is whose login it is, for Withdraw.
	user    string
	expires time.Time
}

type liveConn struct {
	preview string
	project string
	// login and user are empty for a request to a public project.
	login  string
	user   string
	cancel context.CancelFunc
}

func randomSecret() (string, error) {
	var b [32]byte
	if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func hashSecret(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])
}

// put stores t in m, which holds at most max entries: expired ones go first,
// then the one closest to its end.
func put(m map[string]ticket, key string, t ticket, max int, now time.Time) {
	if len(m) >= max {
		for k, old := range m {
			if !now.Before(old.expires) {
				delete(m, k)
			}
		}
	}
	for len(m) >= max {
		var oldestKey string
		var oldest time.Time
		for k, old := range m {
			if oldestKey == "" || old.expires.Before(oldest) {
				oldestKey, oldest = k, old.expires
			}
		}
		delete(m, oldestKey)
	}
	m[key] = t
}

// OpenURL returns the address that logs the browser of the given login
// session in to one preview. login identifies the login session on the UI
// origin (an opaque, non-empty string; RevokeLogin takes the same value),
// and ctx acts for its user (core.WithActor), whom Withdraw asks about.
// The caller must have authenticated that session; the URL must only be
// handed to its browser, as a redirect.
func (s *Service) OpenURL(ctx context.Context, previewID, login string) (string, error) {
	if login == "" {
		return "", invalid("a login session is required")
	}
	p, ok := s.lookup(previewID)
	if !ok {
		return "", fmt.Errorf("preview %q: %w", previewID, core.ErrNotFound)
	}
	tok, err := randomSecret()
	if err != nil {
		return "", err
	}
	now := s.now()
	s.mu.Lock()
	put(s.tokens, hashSecret(tok), ticket{preview: previewID, project: p.ProjectID, login: login, user: core.Actor(ctx), expires: now.Add(tokenTTL)}, maxTokens, now)
	s.mu.Unlock()
	return p.URL + authPath + "?t=" + tok, nil
}

// RevokeLogin ends everything that was handed to a login session: pending
// tokens, preview cookies and open connections. internal/api calls it on
// logout and when a login session expires.
func (s *Service) RevokeLogin(login string) {
	if login == "" {
		return
	}
	s.mu.Lock()
	for k, t := range s.tokens {
		if t.login == login {
			delete(s.tokens, k)
		}
	}
	for k, g := range s.grants {
		if g.login == login {
			delete(s.grants, k)
		}
	}
	var cancels []context.CancelFunc
	for k, c := range s.live {
		if c.login == login {
			cancels = append(cancels, c.cancel)
			delete(s.live, k)
		}
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// Withdraw ends what was handed to users who may not see a preview any more:
// pending tokens, cookies and open connections. internal/api calls it when
// access may have shrunk, and may answers for the state after that. Everybody
// else keeps theirs.
func (s *Service) Withdraw(may func(userID string, p core.Preview) bool) {
	type holding struct{ user, preview, project string }
	held := map[holding]bool{} // whether it is lost
	s.mu.RLock()
	for _, m := range []map[string]ticket{s.tokens, s.grants} {
		for _, t := range m {
			held[holding{t.user, t.preview, t.project}] = false
		}
	}
	for _, c := range s.live {
		if c.login != "" {
			held[holding{c.user, c.preview, c.project}] = false
		}
	}
	s.mu.RUnlock()
	// Asked without the lock: the answer may need the store.
	for h := range held {
		// A name that passed to another project opens nothing for h anyway.
		if p, ok := s.lookup(h.preview); ok && p.ProjectID == h.project {
			held[h] = !may(h.user, p)
		}
	}
	s.mu.Lock()
	for _, m := range []map[string]ticket{s.tokens, s.grants} {
		for k, t := range m {
			if held[holding{t.user, t.preview, t.project}] {
				delete(m, k)
			}
		}
	}
	var cancels []context.CancelFunc
	for k, c := range s.live {
		if c.login != "" && held[holding{c.user, c.preview, c.project}] {
			cancels = append(cancels, c.cancel)
			delete(s.live, k)
		}
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (s *Service) revokeAll() {
	s.mu.Lock()
	live := s.live
	s.live = map[uint64]liveConn{}
	s.tokens = map[string]ticket{}
	s.grants = map[string]ticket{}
	s.mu.Unlock()
	for _, c := range live {
		c.cancel()
	}
}

// sweep forgets expired tokens and cookies.
func (s *Service) sweep() {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range []map[string]ticket{s.tokens, s.grants} {
		for k, t := range m {
			if !now.Before(t.expires) {
				delete(m, k)
			}
		}
	}
}

// redeem exchanges a token for the cookie of the preview. Every token can be
// presented once, whether or not it fits.
//
// Both happen under one lock: whoever withdraws access finds the token or the
// grant, never neither.
func (s *Service) redeem(w http.ResponseWriter, tok string, p core.Preview) bool {
	if len(tok) != 43 {
		return false
	}
	value, err := randomSecret()
	if err != nil {
		return false
	}
	now := s.now()
	_, app := s.appNamed(p.ID)
	key := hashSecret(tok)
	s.mu.Lock()
	t, ok := s.tokens[key]
	delete(s.tokens, key)
	// The preview may have been deleted since the request came in.
	_, exists := s.previews[p.ID]
	ok = ok && (exists || app) && t.preview == p.ID && t.project == p.ProjectID && now.Before(t.expires)
	if ok {
		t.expires = now.Add(grantTTL)
		put(s.grants, hashSecret(value), t, maxGrants, now)
	}
	s.mu.Unlock()
	if !ok {
		return false
	}
	http.SetCookie(w, &http.Cookie{
		Name:  s.cookieName,
		Value: value,
		Path:  "/",
		// No Domain: the cookie belongs to this one host. Lax, because a
		// preview link followed from a chat or a pull request must work;
		// what other sites may do with the cookie is decided in checkRequest.
		MaxAge:   int(math.Ceil(grantTTL.Seconds())),
		HttpOnly: true,
		Secure:   s.secure,
		SameSite: http.SameSiteLaxMode,
	})
	return true
}

// authorize returns the grant a request carries for the preview, if any. The
// cookie of another preview, or of the UI, opens nothing here.
func (s *Service) authorize(r *http.Request, p core.Preview) (key string, g ticket, ok bool) {
	now := s.now()
	for _, c := range r.CookiesNamed(s.cookieName) {
		if len(c.Value) != 43 {
			continue
		}
		key := hashSecret(c.Value)
		s.mu.RLock()
		g, ok := s.grants[key]
		s.mu.RUnlock()
		if !ok || g.preview != p.ID || g.project != p.ProjectID {
			continue
		}
		if !now.Before(g.expires) {
			s.mu.Lock()
			delete(s.grants, key)
			s.mu.Unlock()
			continue
		}
		return key, g, true
	}
	return "", ticket{}, false
}

// attach ties a proxied request to its grant: the context ends when the
// login is revoked, the preview is deleted or the grant runs out, which is
// what closes WebSockets and streams of a logged-out user. It reports false
// when the grant was withdrawn since authorize saw it.
func (s *Service) attach(ctx context.Context, key string, g ticket) (context.Context, func(), bool) {
	s.mu.Lock()
	// Checked under the lock that RevokeLogin and Delete take, so a request
	// cannot slip in between "cookie valid" and "registered as live".
	if _, ok := s.grants[key]; !ok || s.ctx.Err() != nil {
		s.mu.Unlock()
		return ctx, func() {}, false
	}
	ctx, cancel := context.WithDeadline(ctx, g.expires)
	s.liveSeq++
	id := s.liveSeq
	s.live[id] = liveConn{preview: g.preview, project: g.project, login: g.login, user: g.user, cancel: cancel}
	s.mu.Unlock()
	return ctx, func() {
		s.mu.Lock()
		delete(s.live, id)
		s.mu.Unlock()
		cancel()
	}, true
}

// attachPublic registers a request to a project that is open to everyone, so
// that it ends when the project is closed again. It reports false when the
// project is not open.
func (s *Service) attachPublic(ctx context.Context, p core.Preview) (context.Context, func(), bool) {
	if !s.isPublic(p) {
		return ctx, func() {}, false
	}
	ctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.liveSeq++
	id := s.liveSeq
	s.live[id] = liveConn{preview: p.ID, project: p.ProjectID, cancel: cancel}
	s.mu.Unlock()
	done := func() {
		s.mu.Lock()
		delete(s.live, id)
		s.mu.Unlock()
		cancel()
	}
	// Asked again now that cutClosed sees the request: it may have been
	// closed in between.
	if s.ctx.Err() != nil || !s.isPublic(p) {
		done()
		return ctx, func() {}, false
	}
	return ctx, done, true
}

// cutClosed ends the requests without a login to projects that are not open
// to everyone any more.
func (s *Service) cutClosed() {
	s.mu.RLock()
	var open []liveConn
	for _, c := range s.live {
		if c.login == "" {
			open = append(open, c)
		}
	}
	s.mu.RUnlock()
	for _, c := range open {
		if !s.isPublic(core.Preview{ID: c.preview, ProjectID: c.project}) {
			c.cancel()
		}
	}
}
