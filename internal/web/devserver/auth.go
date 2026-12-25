package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
)

const (
	cookieName = "galactus_dev"
	// reauthWindow is how long a passkey assertion keeps a login session
	// "confirmed" (docs/API.md, Re-authentication).
	reauthWindow = 5 * time.Minute
)

// errReauth is answered as 403 with "reauth_required": true.
var errReauth = errors.New("this action needs a fresh passkey confirmation")

// loginKey names the caller's login session: the cookie value, or one shared
// session with -demo, where nobody logs in.
func (s *server) loginKey(r *http.Request) string {
	if s.opt.demo {
		return "demo"
	}
	if c, err := r.Cookie(cookieName); err == nil {
		return c.Value
	}
	return ""
}

// loggedInL: locked.
func (s *server) loggedInL(r *http.Request) bool {
	if s.opt.demo {
		return true
	}
	_, ok := s.logins[s.loginKey(r)]
	return ok
}

func (s *server) loggedIn(r *http.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loggedInL(r)
}

// login starts a login session of a user. Logging in is a passkey assertion,
// so the new session is confirmed.
func (s *server) login(w http.ResponseWriter, uid string) {
	v := b64(randBytes(16))
	s.mu.Lock()
	s.logins[v] = time.Now().Add(reauthWindow)
	s.who[v] = uid
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: v, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

// fresh returns errReauth unless the caller's login session was confirmed
// within the window: locked. Handlers call it before they look at the body.
func (s *server) fresh(r *http.Request) error {
	if s.opt.noReauth || s.logins[s.loginKey(r)].After(time.Now()) {
		return nil
	}
	return errReauth
}

func (s *server) authRoutes(mux *http.ServeMux) {
	const p = apiPrefix + "/auth"
	havePasskey := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.passkeys) > 0
	}
	mux.HandleFunc("GET "+p+"/state", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		setup := len(s.passkeys) == 0
		in := !setup && s.loggedInL(r)
		var confirmed any
		if until := s.logins[s.loginKey(r)]; in && until.After(time.Now()) {
			confirmed = until.UTC().Format(time.RFC3339)
		}
		var me any
		if in {
			me = stateUser(s.userL(r))
		}
		s.mu.Unlock()
		writeJSON(w, 200, obj{"setup_needed": setup, "logged_in": in, "confirmed_until": confirmed, "user": me})
	})
	// What an invitation is for, before it is used.
	mux.HandleFunc("POST "+p+"/invite", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Invite string `json:"invite"`
		}
		if err := decode(r, &in); err != nil {
			writeErr(w, err)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		inv := s.lookInvite(in.Invite)
		if inv == nil {
			fail(w, http.StatusNotFound, "this invitation is not valid (any more)")
			return
		}
		writeJSON(w, 200, obj{"name": inv.Name, "role": inv.Role, "expires_at": inv.ExpiresAt, "existing": inv.User != ""})
	})
	mux.HandleFunc("POST "+p+"/register/begin", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			SetupToken string `json:"setup_token"`
			Invite     string `json:"invite"`
			UserName   string `json:"user_name"`
			Name       string `json:"name"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		if in.Invite != "" {
			s.mu.Lock()
			inv, logged := s.lookInvite(in.Invite), s.loggedInL(r)
			s.mu.Unlock()
			if logged {
				fail(w, http.StatusConflict, "log out first: an invitation creates a new user")
				return
			}
			if inv == nil {
				fail(w, http.StatusForbidden, "this invitation is not valid (any more)")
				return
			}
		} else if havePasskey() {
			if !s.loggedIn(r) {
				fail(w, http.StatusUnauthorized, "log in to add a passkey")
				return
			}
			s.mu.Lock()
			err := s.fresh(r)
			s.mu.Unlock()
			if err != nil {
				writeErr(w, err)
				return
			}
		}
		if in.Invite == "" && !havePasskey() && in.SetupToken != setupToken {
			fail(w, http.StatusForbidden, "the setup token is wrong; the devserver printed it when it started")
			return
		}
		name := strings.TrimSpace(in.Name)
		if r := []rune(name); len(r) > 64 {
			name = string(r[:64])
		}
		if name == "" {
			name = "Passkey"
		}
		writeJSON(w, 200, obj{"publicKey": obj{
			"rp":               obj{"name": "Galactus (devserver)", "id": hostOnly(r.Host)},
			"user":             obj{"name": "owner", "displayName": "Owner", "id": b64(randBytes(16))},
			"challenge":        s.newRegistration(challenge{name: name, login: s.loginKey(r), invite: in.Invite, userName: in.UserName}),
			"pubKeyCredParams": []obj{{"type": "public-key", "alg": -7}, {"type": "public-key", "alg": -257}},
			"timeout":          60000,
			"authenticatorSelection": obj{
				"residentKey": "required", "requireResidentKey": true, "userVerification": "preferred",
			},
			"attestation": "none",
		}})
	})
	mux.HandleFunc("POST "+p+"/register/finish", func(w http.ResponseWriter, r *http.Request) {
		var cred map[string]any
		if err := decode(r, &cred); err != nil {
			writeErr(w, err)
			return
		}
		ch, err := s.checkCredential(cred, "webauthn.create")
		if err != nil {
			fail(w, http.StatusBadRequest, "invalid credential: %v", err)
			return
		}
		s.mu.Lock()
		var uid string
		known := s.loggedInL(r)
		switch {
		case ch.invite != "":
			inv := s.lookInvite(ch.invite)
			if inv == nil {
				s.mu.Unlock()
				fail(w, http.StatusForbidden, "this invitation is not valid (any more)")
				return
			}
			delete(s.invites, ch.invite)
			known = false
			if uid = inv.User; uid != "" {
				break
			}
			uid = "u-" + inv.ID
			s.users[uid] = &user{ID: uid, Name: inv.Name, Role: inv.Role, CreatedAt: time.Now().UTC()}
		case known:
			uid = s.who[s.loginKey(r)]
		default:
			uid = userAdmin
			if name, err := cleanName(ch.userName); err == nil {
				s.users[uid].Name = name
			}
		}
		s.passkeys = append(s.passkeys, passkey{ID: cred["id"].(string), Name: ch.name, CreatedAt: time.Now().UTC(), User: uid})
		s.mu.Unlock()
		if !known {
			s.login(w, uid) // a first registration logs in
		}
		writeJSON(w, 200, empty{})
	})
	requestOptions := func(r *http.Request) obj {
		// No allowCredentials: the passkeys are discoverable, and with -demo
		// the browser holds none of the canned ones anyway.
		return obj{"publicKey": obj{
			"challenge": s.newChallenge("", s.loginKey(r)), "timeout": 60000, "rpId": hostOnly(r.Host),
			"userVerification": "preferred", "allowCredentials": []any{},
		}}
	}
	// used records the assertion on the passkey it names, if it is one of ours.
	used := func(cred map[string]any) {
		now := time.Now().UTC()
		s.mu.Lock()
		defer s.mu.Unlock()
		for i := range s.passkeys {
			if s.passkeys[i].ID == cred["id"] || len(s.passkeys) == 1 {
				s.passkeys[i].LastUsedAt = &now
			}
		}
	}
	mux.HandleFunc("POST "+p+"/login/begin", func(w http.ResponseWriter, r *http.Request) {
		if !havePasskey() {
			fail(w, http.StatusConflict, "no passkey is registered yet; set one up first")
			return
		}
		writeJSON(w, 200, requestOptions(r))
	})
	mux.HandleFunc("POST "+p+"/login/finish", func(w http.ResponseWriter, r *http.Request) {
		var cred map[string]any
		if err := decode(r, &cred); err != nil {
			writeErr(w, err)
			return
		}
		if _, err := s.checkCredential(cred, "webauthn.get"); err != nil {
			fail(w, http.StatusBadRequest, "invalid credential: %v", err)
			return
		}
		used(cred)
		s.mu.Lock()
		uid := ""
		for _, k := range s.passkeys {
			if k.ID == cred["id"] {
				uid = k.User
			}
		}
		if s.users[uid] == nil {
			// A passkey this server never saw, from a run before this one.
			if a := s.firstAdmin(); a != nil {
				uid = a.ID
			}
		}
		disabled := s.users[uid] == nil || s.users[uid].Disabled
		s.mu.Unlock()
		if disabled {
			fail(w, http.StatusForbidden, "this user is disabled")
			return
		}
		s.login(w, uid)
		writeJSON(w, 200, empty{})
	})
	mux.HandleFunc("POST "+p+"/reauth/begin", s.authed(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, requestOptions(r))
	}))
	mux.HandleFunc("POST "+p+"/reauth/finish", s.authed(func(w http.ResponseWriter, r *http.Request) {
		var cred map[string]any
		if err := decode(r, &cred); err != nil {
			writeErr(w, err)
			return
		}
		ch, err := s.checkCredential(cred, "webauthn.get")
		if err != nil {
			fail(w, http.StatusBadRequest, "invalid credential: %v", err)
			return
		}
		key := s.loginKey(r)
		if ch.login != key {
			fail(w, http.StatusUnauthorized, "the confirmation was started by another login session")
			return
		}
		used(cred)
		until := time.Now().Add(reauthWindow)
		s.mu.Lock()
		s.logins[key] = until
		s.mu.Unlock()
		writeJSON(w, 200, obj{"confirmed_until": until.UTC().Format(time.RFC3339)})
	}))
	mux.HandleFunc("POST "+p+"/logout", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		delete(s.logins, s.loginKey(r))
		if !s.opt.demo {
			delete(s.who, s.loginKey(r))
		}
		s.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1})
		writeJSON(w, 200, empty{})
	})
	mux.HandleFunc("GET "+p+"/passkeys", s.authed(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		me := s.who[s.loginKey(r)]
		writeJSON(w, 200, keep(s.passkeys, func(k passkey) bool { return k.User == me }))
	}))
	mux.HandleFunc("DELETE "+p+"/passkeys/{id}", s.authed(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := s.fresh(r); err != nil {
			writeErr(w, err)
			return
		}
		mine := s.who[s.loginKey(r)]
		for i, k := range s.passkeys {
			if k.ID != r.PathValue("id") || k.User != mine {
				continue
			}
			if len(keep(s.passkeys, func(k passkey) bool { return k.User == mine })) == 1 {
				fail(w, http.StatusConflict, "this is the last passkey; add another one before removing it")
				return
			}
			s.passkeys = append(s.passkeys[:i:i], s.passkeys[i+1:]...)
			// A passkey is removed because its device is lost: every other
			// login session ends with it.
			me := s.loginKey(r)
			for key := range s.logins {
				if key != me && s.who[key] == mine {
					delete(s.logins, key)
				}
			}
			writeJSON(w, 200, empty{})
			return
		}
		writeErr(w, notFound("passkey"))
	}))
}

// challenge is a ceremony in progress.
type challenge struct {
	expires time.Time
	name    string // passkey name given at register begin
	login   string // login session that began it

	invite   string // invitation the registration accepts
	userName string // what the first user is called
}

func (s *server) newChallenge(name, login string) string {
	return s.newRegistration(challenge{name: name, login: login})
}

// newRegistration files a ceremony and returns its challenge.
func (s *server) newRegistration(ch challenge) string {
	c := b64(randBytes(32))
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, old := range s.challenges {
		if old.expires.Before(now) {
			delete(s.challenges, k)
		}
	}
	ch.expires = now.Add(5 * time.Minute)
	s.challenges[c] = ch
	return c
}

// checkCredential verifies what the browser-side conversion must get right:
// every binary field is base64url without padding, and clientDataJSON is the
// ceremony's JSON echoing a challenge we issued and have not seen back yet.
// Signatures are not verified (this is a fake), so any passkey the browser
// offers is accepted. It returns the ceremony the credential answers.
func (s *server) checkCredential(cred map[string]any, typ string) (challenge, error) {
	dec := func(v any, name string) ([]byte, error) {
		str, ok := v.(string)
		if !ok || str == "" {
			return nil, fmt.Errorf("%s is missing", name)
		}
		if strings.ContainsAny(str, "+/=") {
			return nil, fmt.Errorf("%s is not base64url without padding", name)
		}
		return base64.RawURLEncoding.DecodeString(str)
	}
	if id, _ := cred["id"].(string); id == "" || cred["type"] != "public-key" {
		return challenge{}, errors.New("id or type is missing")
	}
	rawID, err := dec(cred["rawId"], "rawId")
	if err != nil {
		return challenge{}, err
	}
	if b64(rawID) != cred["id"] {
		return challenge{}, errors.New("rawId does not match id")
	}
	resp, _ := cred["response"].(map[string]any)
	if resp == nil {
		return challenge{}, errors.New("response is missing")
	}
	cdj, err := dec(resp["clientDataJSON"], "clientDataJSON")
	if err != nil {
		return challenge{}, err
	}
	var cd struct{ Type, Challenge, Origin string }
	if err := json.Unmarshal(cdj, &cd); err != nil {
		return challenge{}, fmt.Errorf("clientDataJSON: %v", err)
	}
	if cd.Type != typ {
		return challenge{}, fmt.Errorf("clientData type is %q, want %q", cd.Type, typ)
	}
	fields := []string{"attestationObject"}
	if typ == "webauthn.get" {
		fields = []string{"authenticatorData", "signature"}
	}
	for _, f := range fields {
		if _, err := dec(resp[f], f); err != nil {
			return challenge{}, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ch, ok := s.challenges[cd.Challenge]
	if !ok || ch.expires.Before(time.Now()) {
		return challenge{}, errors.New("the ceremony expired or was already used; start again")
	}
	delete(s.challenges, cd.Challenge)
	log.Printf("%s: credential %.8s… from %s accepted (not cryptographically verified)", typ, cred["id"], cd.Origin)
	return ch, nil
}
