package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

const (
	nsAuth     = "api.auth"
	nsPasskeys = "api.passkeys"
	nsSessions = "api.sessions"

	keyUserID = "user_id"

	// A login session ends after sessionIdle without a request and at the
	// latest sessionMax after the login. Logging in again is one touch of
	// the passkey, so there is no reason for very long lifetimes.
	sessionIdle = 14 * 24 * time.Hour
	sessionMax  = 90 * 24 * time.Hour
	// The idle deadline is pushed forward at most this often, to spare a
	// database write and a Set-Cookie on every request.
	sessionTouch = time.Hour

	// reauthWindow is how long a passkey confirmation (a login or an explicit
	// re-authentication) allows destructive operations.
	reauthWindow = 5 * time.Minute

	ceremonyTTL   = 5 * time.Minute
	maxCeremonies = 1024
	maxAuthBody   = 64 << 10
)

type sessionRecord struct {
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`
	// Confirmed is when a passkey was last presented in this session.
	Confirmed time.Time `json:"confirmed"`
	// User is who logged in.
	User string `json:"user"`
}

// session is a validated login session of the current request.
type session struct {
	// hash is the KV key. The cookie value itself is never stored, so a
	// leaked database does not contain usable cookies.
	hash string
	rec  sessionRecord
	// user is the record's user as of this request: role changes and
	// disabling take effect on the next one.
	user access.User
}

type storedPasskey struct {
	Credential webauthn.Credential `json:"credential"`
	Name       string              `json:"name"`
	CreatedAt  time.Time           `json:"created_at"`
	LastUsedAt time.Time           `json:"last_used_at"`
	// User is whose passkey this is.
	User string `json:"user"`
}

type ceremonyKind int

const (
	ceremonyLogin ceremonyKind = iota
	ceremonyRegister
	ceremonyReauth
)

// ceremony is the server-side half of a WebAuthn exchange between begin and
// finish. It is looked up by its challenge, which is random, single use and
// signed by the authenticator, so no extra cookie is needed to find it.
type ceremony struct {
	data webauthn.SessionData
	kind ceremonyKind
	// name is what the user called the passkey being registered.
	name string
	// viaToken marks a registration that was authorised by the setup token.
	viaToken bool
	// owner is the login session that started an "add passkey" registration
	// or a re-authentication;
	// only that session may finish it.
	owner string
	// handle and userName are the WebAuthn user the registration is for:
	// an existing user's, or those of the user it will create.
	handle   []byte
	userName string
	// invite is the invitation token a registration redeems.
	invite  string
	expires time.Time
}

type auth struct {
	s  *Server
	wa *webauthn.WebAuthn

	cookieName string

	mu         sync.Mutex
	setupToken []byte // SHA-256 of the token; nil when none is valid
	ceremonies map[string]*ceremony
	live       map[string]map[uint64]context.CancelFunc
	liveSeq    uint64

	// regMu makes "no passkey exists yet" and "store the first passkey" one
	// step, so the setup token cannot register two passkeys in a race.
	regMu sync.Mutex

	strict *limiter // begin/finish: the endpoints that cost work and state
	loose  *limiter // state and logout, which the UI calls on every load
}

// waUser is a user as the WebAuthn library wants to see one.
type waUser struct {
	id    []byte
	name  string
	creds []webauthn.Credential
}

func (u *waUser) WebAuthnID() []byte                         { return u.id }
func (u *waUser) WebAuthnName() string                       { return u.name }
func (u *waUser) WebAuthnDisplayName() string                { return u.name }
func (u *waUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func newAuth(s *Server) (*auth, error) {
	wa, err := webauthn.New(&webauthn.Config{
		RPID:                  s.originURL.Hostname(),
		RPDisplayName:         "Galactus",
		RPOrigins:             []string{s.origin},
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			RequireResidentKey: protocol.ResidentKeyRequired(),
			UserVerification:   protocol.VerificationRequired,
		},
		Timeouts: webauthn.TimeoutsConfig{
			Login:        webauthn.TimeoutConfig{Enforce: true, Timeout: ceremonyTTL, TimeoutUVD: ceremonyTTL},
			Registration: webauthn.TimeoutConfig{Enforce: true, Timeout: ceremonyTTL, TimeoutUVD: ceremonyTTL},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("api: webauthn: %w", err)
	}
	a := &auth{
		s:          s,
		wa:         wa,
		cookieName: "galactus_session",
		ceremonies: map[string]*ceremony{},
		live:       map[string]map[uint64]context.CancelFunc{},
		strict:     newLimiter(s.now, 10, 6*time.Second, 200, 100*time.Millisecond),
		loose:      newLimiter(s.now, 120, 500*time.Millisecond, 2000, 5*time.Millisecond),
	}
	if s.secure {
		// The __Host- prefix makes browsers refuse the cookie unless it is
		// Secure, host-only and for Path=/, which stops a sibling subdomain
		// or a plain-http response from planting one.
		a.cookieName = "__Host-galactus_session"
	}

	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	keys, err := a.passkeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("api: loading passkeys: %w", err)
	}
	if err := a.adopt(ctx, keys); err != nil {
		return nil, fmt.Errorf("api: moving the existing login to a user: %w", err)
	}
	if len(keys) == 0 {
		token, err := randomToken()
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256([]byte(token))
		a.setupToken = sum[:]
		// The log is the out-of-band channel to the person who installed
		// the server; whoever can read it owns the machine anyway.
		s.log.Warn("api: no passkey registered yet; open the UI and register one with this setup token",
			"setup_token", token, "url", s.origin)
	}
	return a, nil
}

func (a *auth) start() {
	a.s.wg.Add(1)
	go func() {
		defer a.s.wg.Done()
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			a.sweep()
			select {
			case <-a.s.ctx.Done():
				a.revokeAll()
				return
			case <-t.C:
			}
		}
	}()
}

// sweep removes expired sessions and ceremonies.
func (a *auth) sweep() {
	now := a.s.now()
	a.mu.Lock()
	for k, c := range a.ceremonies {
		if now.After(c.expires) {
			delete(a.ceremonies, k)
		}
	}
	a.mu.Unlock()

	ctx, cancel := context.WithTimeout(a.s.ctx, 30*time.Second)
	defer cancel()
	all, err := a.s.deps.Store.KVList(ctx, nsSessions)
	if err != nil {
		if ctx.Err() == nil {
			a.s.log.Warn("api: listing sessions for cleanup failed", "err", err)
		}
		return
	}
	for k, v := range all {
		var rec sessionRecord
		if json.Unmarshal(v, &rec) != nil || !rec.valid(now) {
			_ = a.s.deps.Store.KVDelete(ctx, nsSessions, k)
			a.revoke(k)
		}
	}
}

func randomToken() (string, error) {
	var b [20]byte
	if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
		return "", err
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:])), nil
}

// ------------------------------------------------------------------ storage

func (a *auth) passkeys(ctx context.Context) ([]storedPasskey, error) {
	all, err := a.s.deps.Store.KVList(ctx, nsPasskeys)
	if err != nil {
		return nil, err
	}
	out := make([]storedPasskey, 0, len(all))
	for k, v := range all {
		var p storedPasskey
		if err := json.Unmarshal(v, &p); err != nil {
			return nil, fmt.Errorf("passkey %s: %w", k, err)
		}
		out = append(out, p)
	}
	return out, nil
}

func (a *auth) putPasskey(ctx context.Context, p storedPasskey) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return a.s.deps.Store.KVPut(ctx, nsPasskeys, base64.RawURLEncoding.EncodeToString(p.Credential.ID), b)
}

// adopt turns an installation from before there were users into one with a
// single administrator: the passkeys and logins that belong to nobody become
// theirs. The administrator keeps the old user handle, which is what the
// existing passkeys answer with at login.
func (a *auth) adopt(ctx context.Context, keys []storedPasskey) error {
	var orphans []storedPasskey
	for _, k := range keys {
		if k.User == "" {
			orphans = append(orphans, k)
		}
	}
	if len(orphans) == 0 {
		return nil
	}
	handle, err := a.legacyHandle(ctx)
	if err != nil {
		return err
	}
	if handle == nil {
		return errors.New("passkeys without a user exist, but the user handle they were registered for is gone")
	}
	owner, err := a.s.access.UserByHandle(ctx, handle)
	if errors.Is(err, core.ErrNotFound) {
		owner, err = a.s.access.CreateUser(ctx, "Admin", access.RoleAdmin, handle)
	}
	if err != nil {
		return err
	}
	for _, k := range orphans {
		k.User = owner.ID
		if err := a.putPasskey(ctx, k); err != nil {
			return err
		}
	}
	all, err := a.s.deps.Store.KVList(ctx, nsSessions)
	if err != nil {
		return err
	}
	for hash, raw := range all {
		var rec sessionRecord
		if json.Unmarshal(raw, &rec) != nil || rec.User != "" {
			continue
		}
		rec.User = owner.ID
		if b, err := json.Marshal(rec); err == nil {
			if err := a.s.deps.Store.KVPut(ctx, nsSessions, hash, b); err != nil {
				return err
			}
		}
	}
	a.s.log.Info("api: the existing passkeys now belong to the first administrator", "user", owner.ID, "passkeys", len(orphans))
	return nil
}

// legacyHandle is the user handle of the installation's single user from
// before there were users, nil when there never was one.
func (a *auth) legacyHandle(ctx context.Context) ([]byte, error) {
	id, err := a.s.deps.Store.KVGet(ctx, nsAuth, keyUserID)
	if errors.Is(err, core.ErrNotFound) || (err == nil && len(id) == 0) {
		return nil, nil
	}
	return id, err
}

// passkeysOf returns one user's passkeys.
func (a *auth) passkeysOf(ctx context.Context, userID string) ([]storedPasskey, error) {
	all, err := a.passkeys(ctx)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, k := range all {
		if k.User == userID {
			out = append(out, k)
		}
	}
	return out, nil
}

// waFor is the user with their passkeys, for a ceremony.
func (a *auth) waFor(ctx context.Context, u access.User) (*waUser, error) {
	keys, err := a.passkeysOf(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	w := &waUser{id: u.Handle, name: u.Name}
	for _, k := range keys {
		w.creds = append(w.creds, k.Credential)
	}
	return w, nil
}

func (rec sessionRecord) valid(now time.Time) bool {
	return now.Before(rec.Expires) && now.Before(rec.Created.Add(sessionMax))
}

func hashCookie(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// ----------------------------------------------------------------- sessions

// authenticate returns the login session of the request, or nil. It slides
// the idle deadline and refreshes the cookie when due.
func (a *auth) authenticate(w http.ResponseWriter, r *http.Request) (*session, error) {
	now := a.s.now()
	// A page on another path of this host could have planted additional
	// cookies with our name; only one that names a real session counts.
	for _, c := range r.CookiesNamed(a.cookieName) {
		if len(c.Value) != 43 {
			continue
		}
		hash := hashCookie(c.Value)
		raw, err := a.s.deps.Store.KVGet(r.Context(), nsSessions, hash)
		if errors.Is(err, core.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var rec sessionRecord
		if json.Unmarshal(raw, &rec) != nil || !rec.valid(now) {
			_ = a.s.deps.Store.KVDelete(r.Context(), nsSessions, hash)
			a.revoke(hash)
			continue
		}
		// A login is only as good as its user: removed, disabled or blocked, and it
		// is over, whatever the cookie says.
		user, err := a.s.access.User(r.Context(), rec.User)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return nil, err
		}
		if err != nil || !user.Active() {
			_ = a.s.deps.Store.KVDelete(r.Context(), nsSessions, hash)
			a.revoke(hash)
			continue
		}
		if rec.Expires.Sub(now) < sessionIdle-sessionTouch {
			rec.Expires = now.Add(sessionIdle)
			if b, err := json.Marshal(rec); err == nil {
				if err := a.s.deps.Store.KVPut(r.Context(), nsSessions, hash, b); err != nil {
					// The session is still valid; it just was not extended.
					a.s.log.Warn("api: extending session failed", "err", err)
				} else if w != nil {
					a.setCookie(w, c.Value, rec)
				}
			}
		}
		return &session{hash: hash, rec: rec, user: user}, nil
	}
	return nil, nil
}

func (a *auth) setCookie(w http.ResponseWriter, value string, rec sessionRecord) {
	end := rec.Expires
	if abs := rec.Created.Add(sessionMax); abs.Before(end) {
		end = abs
	}
	maxAge := int(math.Ceil(end.Sub(a.s.now()).Seconds()))
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(w, &http.Cookie{
		Name:     a.cookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   a.s.secure,
		SameSite: http.SameSiteStrictMode,
	})
}

func (a *auth) clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     a.cookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   a.s.secure,
		SameSite: http.SameSiteStrictMode,
	})
}

// login creates a fresh session. The ID is always new, so a cookie planted
// before the login never becomes a logged-in one.
func (a *auth) login(ctx context.Context, w http.ResponseWriter, userID string) error {
	var raw [32]byte
	if _, err := io.ReadFull(rand.Reader, raw[:]); err != nil {
		return err
	}
	value := base64.RawURLEncoding.EncodeToString(raw[:])
	now := a.s.now()
	// A login is itself a fresh passkey assertion.
	rec := sessionRecord{Created: now, Expires: now.Add(sessionIdle), Confirmed: now, User: userID}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := a.s.deps.Store.KVPut(ctx, nsSessions, hashCookie(value), b); err != nil {
		return err
	}
	a.setCookie(w, value, rec)
	return nil
}

// attach ties the request to its login session: the returned context ends
// when the session is logged out or reaches its absolute end, which is what
// closes event streams, terminals and preview sockets of a revoked session.
func (a *auth) attach(ctx context.Context, sess *session) (context.Context, func()) {
	ctx, cancel := context.WithDeadline(ctx, sess.rec.Created.Add(sessionMax))
	a.mu.Lock()
	a.liveSeq++
	id := a.liveSeq
	m := a.live[sess.hash]
	if m == nil {
		m = map[uint64]context.CancelFunc{}
		a.live[sess.hash] = m
	}
	m[id] = cancel
	a.mu.Unlock()
	return ctx, func() {
		a.mu.Lock()
		if m := a.live[sess.hash]; m != nil {
			delete(m, id)
			if len(m) == 0 {
				delete(a.live, sess.hash)
			}
		}
		a.mu.Unlock()
		cancel()
	}
}

// lives reports whether a login session has not been ended since the request
// was let in. What stays open asks once it is attached: from then on revoke
// finds it.
func (a *auth) lives(ctx context.Context, sess *session) bool {
	_, err := a.s.deps.Store.KVGet(ctx, nsSessions, sess.hash)
	return err == nil
}

// revoke ends everything that runs on a login session: streams and terminals
// of this server, and the preview logins that were handed out to it.
func (a *auth) revoke(hash string) {
	a.mu.Lock()
	m := a.live[hash]
	delete(a.live, hash)
	a.mu.Unlock()
	for _, cancel := range m {
		cancel()
	}
	if a.s.gate != nil {
		a.s.gate.RevokeLogin(hash)
	}
}

func (a *auth) revokeAll() {
	a.mu.Lock()
	live := a.live
	a.live = map[string]map[uint64]context.CancelFunc{}
	a.mu.Unlock()
	for _, m := range live {
		for _, cancel := range m {
			cancel()
		}
	}
}

// --------------------------------------------------------------- ceremonies

func (a *auth) putCeremony(c *ceremony) {
	now := a.s.now()
	c.expires = now.Add(ceremonyTTL)
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.ceremonies) >= maxCeremonies {
		for k, old := range a.ceremonies {
			if now.After(old.expires) {
				delete(a.ceremonies, k)
			}
		}
	}
	if len(a.ceremonies) >= maxCeremonies {
		// Under a flood the oldest pending ceremony goes. Memory stays
		// bounded; the rate limit keeps one address from causing this.
		var oldestKey string
		var oldest time.Time
		for k, old := range a.ceremonies {
			if oldestKey == "" || old.expires.Before(oldest) {
				oldestKey, oldest = k, old.expires
			}
		}
		delete(a.ceremonies, oldestKey)
	}
	a.ceremonies[c.data.Challenge] = c
}

// takeCeremony removes and returns the ceremony for a challenge: every
// challenge can be answered once, whether the answer is right or wrong.
func (a *auth) takeCeremony(challenge string, kind ceremonyKind) *ceremony {
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.ceremonies[challenge]
	if c == nil || c.kind != kind {
		return nil
	}
	delete(a.ceremonies, challenge)
	if a.s.now().After(c.expires) {
		return nil
	}
	return c
}

func (a *auth) checkSetupToken(token string) bool {
	sum := sha256.Sum256([]byte(token))
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.setupToken != nil && subtle.ConstantTimeCompare(sum[:], a.setupToken) == 1
}

// ----------------------------------------------------------------- handlers

func (a *auth) limited(l *limiter, w http.ResponseWriter, r *http.Request) bool {
	ok, wait := l.allow(a.s.clientIP(r))
	if ok {
		return false
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
	httpError(w, http.StatusTooManyRequests, "too many requests, try again later")
	return true
}

// confirmed reports whether the login session proved possession of a
// passkey recently enough for a destructive operation.
func (a *auth) confirmed(sess *session) bool {
	if sess == nil || sess.rec.Confirmed.IsZero() {
		return false
	}
	age := a.s.now().Sub(sess.rec.Confirmed)
	return age >= 0 && age < reauthWindow
}

type reauthBody struct {
	Error          string `json:"error"`
	ReauthRequired bool   `json:"reauth_required"`
}

func writeReauthRequired(w http.ResponseWriter) {
	writeJSON(w, http.StatusForbidden, reauthBody{
		Error:          "this action needs a fresh passkey confirmation",
		ReauthRequired: true,
	})
}

// requireFresh guards the destructive routes: a login cookie alone, which
// may be weeks old or sit in an unattended browser, is not enough for them.
// It answers 403 with "reauth_required" and returns false when the passkey
// was not presented within reauthWindow.
func (s *Server) requireFresh(w http.ResponseWriter, r *http.Request) bool {
	if s.auth.confirmed(loginSession(r)) {
		return true
	}
	writeReauthRequired(w)
	return false
}

func (a *auth) handleState(w http.ResponseWriter, r *http.Request) {
	if a.limited(a.loose, w, r) {
		return
	}
	keys, err := a.passkeys(r.Context())
	if err != nil {
		a.s.log.Error("api: loading passkeys failed", "err", err)
		httpError(w, http.StatusInternalServerError, "auth state unavailable")
		return
	}
	sess, err := a.authenticate(w, r)
	if err != nil {
		a.s.log.Error("api: session lookup failed", "err", err)
		httpError(w, http.StatusInternalServerError, "auth state unavailable")
		return
	}
	out := struct {
		SetupNeeded bool `json:"setup_needed"`
		LoggedIn    bool `json:"logged_in"`
		// ConfirmedUntil is when the passkey has to be presented again for
		// destructive actions; null when that is now.
		ConfirmedUntil *time.Time `json:"confirmed_until"`
		// User is who is logged in, with what their role allows; null
		// when nobody is.
		User *stateUser `json:"user"`
	}{SetupNeeded: len(keys) == 0, LoggedIn: sess != nil}
	if sess != nil {
		out.User = &stateUser{ID: sess.user.ID, Name: sess.user.Name, Role: sess.user.Role, Permissions: access.Permissions(sess.user.Role)}
	}
	if a.confirmed(sess) {
		t := sess.rec.Confirmed.Add(reauthWindow).UTC()
		out.ConfirmedUntil = &t
	}
	writeJSON(w, http.StatusOK, out)
}

type stateUser struct {
	ID          string              `json:"id"`
	Name        string              `json:"name"`
	Role        access.Role         `json:"role"`
	Permissions []access.Permission `json:"permissions"`
}

// handleInvite tells the holder of an invitation whom it is for, so the
// page can greet them before they create a passkey. It does not use it up.
func (a *auth) handleInvite(w http.ResponseWriter, r *http.Request) {
	if a.limited(a.strict, w, r) {
		return
	}
	var in struct {
		Invite string `json:"invite"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	inv, err := a.s.access.LookInvite(r.Context(), in.Invite)
	if err != nil {
		httpError(w, http.StatusNotFound, "this invitation is not valid any more; ask for a new one")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": inv.Name, "role": inv.Role, "expires_at": inv.Expires, "existing": inv.User != ""})
}

func passkeyName(name string) string {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		return "Passkey"
	}
	return truncate(name, 64)
}

func (a *auth) handleRegisterBegin(w http.ResponseWriter, r *http.Request) {
	if a.limited(a.strict, w, r) {
		return
	}
	var in struct {
		SetupToken string `json:"setup_token"`
		// Invite is an invitation token: the registration creates the
		// invited user, or adds a passkey to the one it is for.
		Invite string `json:"invite"`
		Name   string `json:"name"`
		// UserName is what the first user is called; "Admin" when empty.
		UserName string `json:"user_name"`
	}
	if !readJSON(w, r, &in, true) {
		return
	}
	sess, err := a.authenticate(w, r)
	if err != nil {
		a.fail(w, "session lookup", err)
		return
	}
	all, err := a.passkeys(r.Context())
	if err != nil {
		a.fail(w, "loading passkeys", err)
		return
	}

	c := &ceremony{kind: ceremonyRegister, name: passkeyName(in.Name)}
	user := &waUser{}
	switch {
	case in.Invite != "":
		if sess != nil {
			httpError(w, http.StatusConflict, "you are logged in; log out to accept an invitation for someone else")
			return
		}
		inv, err := a.s.access.LookInvite(r.Context(), in.Invite)
		if err != nil {
			httpError(w, http.StatusForbidden, "this invitation is not valid any more; ask for a new one")
			return
		}
		c.invite, c.userName = in.Invite, inv.Name
		if inv.User != "" {
			u, err := a.s.access.User(r.Context(), inv.User)
			if err == nil {
				user, err = a.waFor(r.Context(), u)
			}
			if err != nil {
				a.fail(w, "loading user", err)
				return
			}
			c.handle = user.id
		}
	case sess != nil:
		// A new passkey is a permanent way in. Whoever holds only the
		// session cookie must not be able to create one.
		if user, err = a.waFor(r.Context(), sess.user); err != nil {
			a.fail(w, "loading user", err)
			return
		}
		if len(user.creds) > 0 && !a.confirmed(sess) {
			writeReauthRequired(w)
			return
		}
		c.owner, c.handle, c.userName = sess.hash, user.id, user.name
	case len(all) == 0:
		if !a.checkSetupToken(in.SetupToken) {
			httpError(w, http.StatusForbidden, "invalid setup token")
			return
		}
		c.viaToken = true
		c.userName = strings.Join(strings.Fields(in.UserName), " ")
		if c.userName == "" {
			c.userName = "Admin"
		}
		c.userName = truncate(c.userName, 64)
	default:
		// A passkey exists: the setup token is void. A new one is added by
		// its user, logged in, or comes with an invitation.
		httpError(w, http.StatusUnauthorized, "login required")
		return
	}
	if c.handle == nil {
		// A user that does not exist yet: the handle its passkey will
		// answer with is chosen now and becomes the user's at the finish.
		c.handle = make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, c.handle); err != nil {
			a.fail(w, "random", err)
			return
		}
		user = &waUser{id: c.handle, name: c.userName}
	}

	opts, data, err := a.wa.BeginRegistration(user,
		webauthn.WithExclusions(webauthn.Credentials(user.creds).CredentialDescriptors()))
	if err != nil {
		a.fail(w, "begin registration", err)
		return
	}
	c.data = *data
	a.putCeremony(c)
	writeJSON(w, http.StatusOK, opts)
}

func (a *auth) handleRegisterFinish(w http.ResponseWriter, r *http.Request) {
	if a.limited(a.strict, w, r) {
		return
	}
	body, ok := readAuthBody(w, r)
	if !ok {
		return
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(body)
	if err != nil {
		a.reject(w, http.StatusBadRequest, "invalid registration response", err)
		return
	}
	c := a.takeCeremony(parsed.Response.CollectedClientData.Challenge, ceremonyRegister)
	if c == nil {
		httpError(w, http.StatusBadRequest, "registration expired, start again")
		return
	}
	sess, err := a.authenticate(w, r)
	if err != nil {
		a.fail(w, "session lookup", err)
		return
	}
	if c.owner != "" && (sess == nil || sess.hash != c.owner) {
		httpError(w, http.StatusUnauthorized, "login required")
		return
	}
	if c.owner == "" && sess != nil {
		httpError(w, http.StatusConflict, "you are logged in; log out to register as someone else")
		return
	}
	cred, err := a.wa.CreateCredential(&waUser{id: c.handle, name: c.userName}, c.data, parsed)
	if err != nil {
		a.reject(w, http.StatusBadRequest, "registration failed", err)
		return
	}
	if !cred.Flags.UserVerified {
		// CreateCredential enforces this already; the server's whole login
		// rests on it, so it is asserted once more where it is stored.
		httpError(w, http.StatusBadRequest, "registration failed: user verification is required")
		return
	}

	// Whose passkey it is. For the setup token and an invitation the user
	// is created here, after the passkey proved to be good, and under the
	// lock: both are good for exactly one user.
	a.regMu.Lock()
	var user access.User
	switch {
	case c.viaToken:
		existing, err := a.passkeys(r.Context())
		if err != nil {
			a.regMu.Unlock()
			a.fail(w, "loading passkeys", err)
			return
		}
		a.mu.Lock()
		tokenValid := a.setupToken != nil
		a.mu.Unlock()
		if len(existing) > 0 || !tokenValid {
			a.regMu.Unlock()
			httpError(w, http.StatusForbidden, "setup token already used")
			return
		}
		user, err = a.s.access.CreateUser(r.Context(), c.userName, access.RoleAdmin, c.handle)
		if err != nil {
			a.regMu.Unlock()
			a.fail(w, "creating the first user", err)
			return
		}
	case c.invite != "":
		user, err = a.s.access.Redeem(r.Context(), c.invite, c.handle)
		if err != nil {
			a.regMu.Unlock()
			if errors.Is(err, core.ErrNotFound) {
				httpError(w, http.StatusForbidden, "this invitation is not valid any more; ask for a new one")
				return
			}
			a.fail(w, "redeeming invitation", err)
			return
		}
	default:
		user = sess.user
	}
	err = a.putPasskey(r.Context(), storedPasskey{Credential: *cred, Name: c.name, CreatedAt: a.s.now(), User: user.ID})
	if err == nil && c.viaToken {
		a.mu.Lock()
		a.setupToken = nil
		a.mu.Unlock()
	}
	a.regMu.Unlock()
	if err != nil {
		a.fail(w, "storing passkey", err)
		return
	}
	a.s.log.Info("api: passkey registered", "user", user.ID, "first", c.viaToken, "invited", c.invite != "", "client", a.s.clientIP(r))

	if sess == nil {
		if err := a.login(r.Context(), w, user.ID); err != nil {
			a.fail(w, "creating session", err)
			return
		}
	}
	writeJSON(w, http.StatusOK, empty)
}

func (a *auth) handleLoginBegin(w http.ResponseWriter, r *http.Request) {
	if a.limited(a.strict, w, r) {
		return
	}
	a.beginAssertion(w, r, &ceremony{kind: ceremonyLogin})
}

// beginAssertion starts a login or a re-authentication.
func (a *auth) beginAssertion(w http.ResponseWriter, r *http.Request, c *ceremony) {
	keys, err := a.passkeys(r.Context())
	if err != nil {
		a.fail(w, "loading passkeys", err)
		return
	}
	if len(keys) == 0 {
		httpError(w, http.StatusConflict, "no passkey registered yet, setup needed")
		return
	}
	// Discoverable login: no credential list is sent, so an anonymous caller
	// learns nothing about the registered passkeys.
	opts, data, err := a.wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		a.fail(w, "begin login", err)
		return
	}
	c.data = *data
	a.putCeremony(c)
	writeJSON(w, http.StatusOK, opts)
}

// finishAssertion verifies the answer to a login or re-authentication
// challenge and records the passkey's use. It has written the response when
// it returns false.
func (a *auth) finishAssertion(w http.ResponseWriter, r *http.Request, kind ceremonyKind, owner func(c *ceremony) bool) (access.User, bool) {
	var who access.User
	body, ok := readAuthBody(w, r)
	if !ok {
		return who, false
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(body)
	if err != nil {
		a.reject(w, http.StatusBadRequest, "invalid login response", err)
		return who, false
	}
	c := a.takeCeremony(parsed.Response.CollectedClientData.Challenge, kind)
	if c == nil {
		httpError(w, http.StatusBadRequest, "login expired, start again")
		return who, false
	}
	if !owner(c) {
		httpError(w, http.StatusUnauthorized, "login required")
		return who, false
	}
	// The passkey says whose it is; the signature is then checked against
	// that user's passkeys only.
	find := func(rawID, userHandle []byte) (webauthn.User, error) {
		u, err := a.s.access.UserByHandle(r.Context(), userHandle)
		if err != nil {
			return nil, errors.New("unknown user handle")
		}
		if u.Disabled {
			return nil, errors.New("the user is disabled")
		}
		who = u
		return a.waFor(r.Context(), u)
	}
	_, cred, err := a.wa.ValidatePasskeyLogin(find, c.data, parsed)
	if err != nil {
		// One message for every reason: a caller without a valid passkey
		// learns nothing about why it was refused.
		a.reject(w, http.StatusUnauthorized, "login failed", err)
		return who, false
	}
	if who.Blocked() {
		// Said only to who has just proved to be that user.
		a.s.log.Warn("api: login of a blocked user refused", "user", who.ID, "client", a.s.clientIP(r))
		httpError(w, http.StatusForbidden, "your account is blocked. The administrators know why and can unblock it")
		return who, false
	}
	if !cred.Flags.UserVerified {
		a.reject(w, http.StatusUnauthorized, "login failed", errors.New("user verification flag not set"))
		return who, false
	}
	if cred.Authenticator.CloneWarning {
		// The signature counter went backwards: two copies of the key are in
		// use. Refuse, and do not store the warning, so the genuine
		// authenticator (the one with the higher counter) keeps working.
		a.s.log.Error("api: passkey signature counter went backwards, login refused (possible cloned authenticator)", "client", a.s.clientIP(r))
		httpError(w, http.StatusUnauthorized, "login failed")
		return who, false
	}
	for _, k := range mustPasskeys(a, r.Context()) {
		if k.User == who.ID && bytes.Equal(k.Credential.ID, cred.ID) {
			k.Credential = *cred
			k.LastUsedAt = a.s.now()
			if err := a.putPasskey(r.Context(), k); err != nil {
				// Without the new counter stored, clone detection would
				// silently stop working, so the login fails instead.
				a.fail(w, "storing passkey counter", err)
				return who, false
			}
		}
	}
	return who, true
}

func (a *auth) handleLoginFinish(w http.ResponseWriter, r *http.Request) {
	if a.limited(a.strict, w, r) {
		return
	}
	who, ok := a.finishAssertion(w, r, ceremonyLogin, func(*ceremony) bool { return true })
	if !ok {
		return
	}
	if err := a.login(r.Context(), w, who.ID); err != nil {
		a.fail(w, "creating session", err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func mustPasskeys(a *auth, ctx context.Context) []storedPasskey {
	keys, err := a.passkeys(ctx)
	if err != nil {
		a.s.log.Error("api: loading passkeys failed", "err", err)
	}
	return keys
}

// handleReauthBegin and handleReauthFinish are the re-authentication step in
// front of destructive operations: the same passkey ceremony as a login, but
// it confirms the existing login session instead of creating one.
func (a *auth) handleReauthBegin(w http.ResponseWriter, r *http.Request) {
	if a.limited(a.strict, w, r) {
		return
	}
	sess, ok := a.need(w, r)
	if !ok {
		return
	}
	a.beginAssertion(w, r, &ceremony{kind: ceremonyReauth, owner: sess.hash})
}

func (a *auth) handleReauthFinish(w http.ResponseWriter, r *http.Request) {
	if a.limited(a.strict, w, r) {
		return
	}
	sess, ok := a.need(w, r)
	if !ok {
		return
	}
	// Only the login session that asked for the challenge is confirmed by
	// its answer.
	who, ok := a.finishAssertion(w, r, ceremonyReauth, func(c *ceremony) bool { return c.owner == sess.hash })
	if !ok {
		return
	}
	if who.ID != sess.user.ID {
		// Somebody else's passkey, however valid, confirms nothing here.
		httpError(w, http.StatusUnauthorized, "login failed")
		return
	}
	sess.rec.Confirmed = a.s.now()
	b, err := json.Marshal(sess.rec)
	if err == nil {
		err = a.s.deps.Store.KVPut(r.Context(), nsSessions, sess.hash, b)
	}
	if err != nil {
		a.fail(w, "storing confirmation", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]time.Time{
		"confirmed_until": sess.rec.Confirmed.Add(reauthWindow).UTC(),
	})
}

// need returns the login session of a request to an /auth route that is not
// public. Those routes are outside the mux that checks the login for
// everything else.
func (a *auth) need(w http.ResponseWriter, r *http.Request) (*session, bool) {
	sess, err := a.authenticate(w, r)
	if err != nil {
		a.fail(w, "session lookup", err)
		return nil, false
	}
	if sess == nil {
		httpError(w, http.StatusUnauthorized, "login required")
		return nil, false
	}
	return sess, true
}

type passkeyInfo struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

func passkeyID(p storedPasskey) string {
	return base64.RawURLEncoding.EncodeToString(p.Credential.ID)
}

func (a *auth) handlePasskeys(w http.ResponseWriter, r *http.Request) {
	if a.limited(a.loose, w, r) {
		return
	}
	sess, ok := a.need(w, r)
	if !ok {
		return
	}
	keys, err := a.passkeysOf(r.Context(), sess.user.ID)
	if err != nil {
		a.fail(w, "loading passkeys", err)
		return
	}
	out := make([]passkeyInfo, 0, len(keys))
	for _, k := range keys {
		info := passkeyInfo{ID: passkeyID(k), Name: passkeyName(k.Name), CreatedAt: k.CreatedAt}
		if !k.LastUsedAt.IsZero() {
			t := k.LastUsedAt
			info.LastUsedAt = &t
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	writeJSON(w, http.StatusOK, out)
}

func (a *auth) handlePasskeyDelete(w http.ResponseWriter, r *http.Request) {
	if a.limited(a.strict, w, r) {
		return
	}
	sess, ok := a.need(w, r)
	if !ok {
		return
	}
	if !a.confirmed(sess) {
		writeReauthRequired(w)
		return
	}
	id := r.PathValue("id")

	// Under the registration lock, so that two deletions cannot each see
	// "one other passkey left" and together remove the last way in.
	a.regMu.Lock()
	keys, err := a.passkeysOf(r.Context(), sess.user.ID)
	if err != nil {
		a.regMu.Unlock()
		a.fail(w, "loading passkeys", err)
		return
	}
	found := false
	for _, k := range keys {
		found = found || passkeyID(k) == id
	}
	switch {
	case !found:
		a.regMu.Unlock()
		httpError(w, http.StatusNotFound, "no such passkey")
		return
	case len(keys) <= 1:
		a.regMu.Unlock()
		httpError(w, http.StatusConflict, "your last passkey cannot be deleted: you could not log in any more")
		return
	}
	err = a.s.deps.Store.KVDelete(r.Context(), nsPasskeys, id)
	a.regMu.Unlock()
	if err != nil {
		a.fail(w, "deleting passkey", err)
		return
	}
	a.s.log.Info("api: passkey deleted", "client", a.s.clientIP(r))

	// A passkey is deleted because its device is gone or not trusted any
	// more. Logins made with it must not outlive it, and since sessions do
	// not record which passkey made them, every other session of the user
	// ends. So do the notifications to every browser but this one: they
	// need no login, and show questions on a lost device.
	if err := a.endUserSessions(r.Context(), sess.user.ID, sess.hash); err != nil {
		a.fail(w, "ending other sessions", err)
		return
	}
	if err := a.s.push.dropOthers(r.Context(), sess.user.ID, sess.hash); err != nil {
		a.fail(w, "ending the notifications of other devices", err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// endUserSessions ends the logins of a user, except keep.
func (a *auth) endUserSessions(ctx context.Context, userID, keep string) error {
	all, err := a.s.deps.Store.KVList(ctx, nsSessions)
	if err != nil {
		return err
	}
	var errs []error
	for hash, raw := range all {
		var rec sessionRecord
		if hash == keep || (json.Unmarshal(raw, &rec) == nil && rec.User != userID) {
			continue
		}
		if err := a.s.deps.Store.KVDelete(ctx, nsSessions, hash); err != nil && !errors.Is(err, core.ErrNotFound) {
			errs = append(errs, err)
		}
		// Also when that failed: what is open does not look at the user again.
		a.revoke(hash)
	}
	return errors.Join(errs...)
}

// deleteUserPasskeys removes every passkey of a user who was removed.
func (a *auth) deleteUserPasskeys(ctx context.Context, userID string) error {
	a.regMu.Lock()
	defer a.regMu.Unlock()
	keys, err := a.passkeysOf(ctx, userID)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if err := a.s.deps.Store.KVDelete(ctx, nsPasskeys, passkeyID(k)); err != nil && !errors.Is(err, core.ErrNotFound) {
			return err
		}
	}
	return nil
}

func (a *auth) handleLogout(w http.ResponseWriter, r *http.Request) {
	if a.limited(a.loose, w, r) {
		return
	}
	for _, c := range r.CookiesNamed(a.cookieName) {
		hash := hashCookie(c.Value)
		if err := a.s.deps.Store.KVDelete(r.Context(), nsSessions, hash); err != nil && !errors.Is(err, core.ErrNotFound) {
			// Saying "logged out" while the session lives on would be a lie
			// the user relies on.
			a.fail(w, "deleting session", err)
			return
		}
		a.revoke(hash)
	}
	a.clearCookie(w)
	writeJSON(w, http.StatusOK, empty)
}

// fail reports a server-side fault without detail; the endpoint is public.
func (a *auth) fail(w http.ResponseWriter, what string, err error) {
	a.s.log.Error("api: auth: "+what+" failed", "err", err)
	httpError(w, http.StatusInternalServerError, "internal error")
}

// reject reports a refused ceremony. The reason goes to the log only.
func (a *auth) reject(w http.ResponseWriter, status int, msg string, err error) {
	var pe *protocol.Error
	if errors.As(err, &pe) {
		a.s.log.Warn("api: auth: "+msg, "type", pe.Type, "details", pe.Details, "info", pe.DevInfo)
	} else {
		a.s.log.Warn("api: auth: "+msg, "err", err)
	}
	httpError(w, status, msg)
}

func readAuthBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		httpError(w, http.StatusUnsupportedMediaType, "content type must be application/json")
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAuthBody))
	if err != nil {
		httpError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return nil, false
	}
	return body, true
}
