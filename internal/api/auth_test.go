package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/descope/virtualwebauthn"

	"github.com/megakuul/galactus/internal/config"
)

// passkey is a software authenticator holding one credential.
type passkey struct {
	rp   virtualwebauthn.RelyingParty
	auth virtualwebauthn.Authenticator
	cred virtualwebauthn.Credential
}

func newPasskey(e *env) *passkey {
	return &passkey{
		rp:   virtualwebauthn.RelyingParty{Name: "Galactus", ID: "localhost", Origin: e.origin},
		auth: virtualwebauthn.NewAuthenticator(),
		cred: virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2),
	}
}

// attest answers creation options the way a browser would.
func (p *passkey) attest(t *testing.T, options string) string {
	t.Helper()
	opts, err := virtualwebauthn.ParseAttestationOptions(options)
	if err != nil {
		t.Fatalf("creation options: %v\n%s", err, options)
	}
	// A discoverable credential remembers the user handle it was made for.
	p.auth.Options.UserHandle = []byte(opts.UserID)
	return virtualwebauthn.CreateAttestationResponse(p.rp, p.auth, p.cred, *opts)
}

func (p *passkey) assert(t *testing.T, options string) string {
	t.Helper()
	opts, err := virtualwebauthn.ParseAssertionOptions(options)
	if err != nil {
		t.Fatalf("request options: %v\n%s", err, options)
	}
	return virtualwebauthn.CreateAssertionResponse(p.rp, p.auth, p.cred, *opts)
}

func sessionCookie(t *testing.T, e *env, res *http.Response) *http.Cookie {
	t.Helper()
	for _, c := range res.Cookies() {
		if c.Name == e.srv.auth.cookieName {
			return c
		}
	}
	t.Fatalf("no session cookie set; headers: %v", res.Header)
	return nil
}

func authState(t *testing.T, e *env) (setupNeeded, loggedIn bool) {
	t.Helper()
	var st struct {
		SetupNeeded bool `json:"setup_needed"`
		LoggedIn    bool `json:"logged_in"`
	}
	body := wantStatus(t, e.do("GET", "/api/v1/auth/state", ""), 200)
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	return st.SetupNeeded, st.LoggedIn
}

// register performs the first-run registration and leaves e logged in.
func register(t *testing.T, e *env) *passkey {
	t.Helper()
	pk := newPasskey(e)
	body, _ := json.Marshal(map[string]string{"setup_token": e.setupToken()})
	options := wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", string(body)), 200)
	res := e.do("POST", "/api/v1/auth/register/finish", pk.attest(t, options))
	wantStatus(t, res, 200)
	e.cookie = sessionCookie(t, e, res)
	return pk
}

func loginWith(t *testing.T, e *env, pk *passkey) *http.Response {
	t.Helper()
	options := wantStatus(t, e.do("POST", "/api/v1/auth/login/begin", "", noCookie()), 200)
	return e.do("POST", "/api/v1/auth/login/finish", pk.assert(t, options), noCookie())
}

func TestAuthFlow(t *testing.T) {
	e := newEnv(t)

	if setup, in := authState(t, e); !setup || in {
		t.Fatalf("fresh server: setup_needed=%v logged_in=%v", setup, in)
	}
	// Nothing can be logged into before a passkey exists.
	wantStatus(t, e.do("POST", "/api/v1/auth/login/begin", ""), 409)

	// Registration needs the setup token.
	wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", ""), 403)
	wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", `{"setup_token":"wrong"}`), 403)

	pk := newPasskey(e)
	tok, _ := json.Marshal(map[string]string{"setup_token": e.setupToken()})
	options := wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", string(tok)), 200)
	if !strings.Contains(options, `"userVerification":"required"`) || !strings.Contains(options, `"residentKey":"required"`) {
		t.Fatalf("creation options do not require user verification and a discoverable credential: %s", options)
	}
	attestation := pk.attest(t, options)
	res := e.do("POST", "/api/v1/auth/register/finish", attestation)
	if body := wantStatus(t, res, 200); strings.TrimSpace(body) != "{}" {
		t.Fatalf("finish body %q", body)
	}
	c := sessionCookie(t, e, res)
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.MaxAge <= 0 || len(c.Value) != 43 {
		t.Fatalf("session cookie attributes: %+v", c)
	}
	e.cookie = c
	if setup, in := authState(t, e); setup || !in {
		t.Fatalf("after registration: setup_needed=%v logged_in=%v", setup, in)
	}
	wantStatus(t, e.do("GET", "/api/v1/projects", ""), 200)

	// The server keeps only a hash of the cookie.
	if _, err := e.store.KVGet(context.Background(), nsSessions, c.Value); err == nil {
		t.Fatal("session stored under the raw cookie value")
	}

	// A finished ceremony cannot be replayed.
	wantStatus(t, e.do("POST", "/api/v1/auth/register/finish", attestation, noCookie()), 400)

	// The setup token is used up: without a login nobody registers again.
	wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", string(tok), noCookie()), 401)

	// Logout ends the session on the server, not just in the browser.
	res = e.do("POST", "/api/v1/auth/logout", "")
	wantStatus(t, res, 200)
	if cleared := sessionCookie(t, e, res); cleared.MaxAge >= 0 {
		t.Fatalf("logout did not clear the cookie: %+v", cleared)
	}
	wantStatus(t, e.do("GET", "/api/v1/projects", ""), 401)
	if _, in := authState(t, e); in {
		t.Fatal("still logged in after logout")
	}

	// Login with the passkey.
	options = wantStatus(t, e.do("POST", "/api/v1/auth/login/begin", "", noCookie()), 200)
	if !strings.Contains(options, `"userVerification":"required"`) || strings.Contains(options, "allowCredentials") {
		t.Fatalf("request options: %s", options)
	}
	assertion := pk.assert(t, options)
	res = e.do("POST", "/api/v1/auth/login/finish", assertion, noCookie())
	wantStatus(t, res, 200)
	c2 := sessionCookie(t, e, res)
	if c2.Value == c.Value {
		t.Fatal("login reused the old session ID")
	}
	e.cookie = c2
	wantStatus(t, e.do("GET", "/api/v1/projects", ""), 200)
	// The same assertion does not log in twice.
	wantStatus(t, e.do("POST", "/api/v1/auth/login/finish", assertion, noCookie()), 400)

	// A second passkey can be added while logged in, without a token.
	pk2 := newPasskey(e)
	options = wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", ""), 200)
	// ... but only by the session that began it.
	wantStatus(t, e.do("POST", "/api/v1/auth/register/finish", pk2.attest(t, options), noCookie()), 401)
	options = wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", ""), 200)
	wantStatus(t, e.do("POST", "/api/v1/auth/register/finish", pk2.attest(t, options)), 200)
	if n := e.store.count(nsPasskeys); n != 2 {
		t.Fatalf("%d passkeys stored, want 2", n)
	}
	res = loginWith(t, e, pk2)
	wantStatus(t, res, 200)
}

func TestLoginRejections(t *testing.T) {
	e := newEnv(t)
	pk := register(t, e)

	t.Run("unknown passkey", func(t *testing.T) {
		stranger := newPasskey(e)
		stranger.auth.Options.UserHandle = pk.auth.Options.UserHandle
		wantStatus(t, loginWith(t, e, stranger), 401)
	})
	t.Run("right credential id, wrong key", func(t *testing.T) {
		forged := newPasskey(e)
		forged.auth.Options.UserHandle = pk.auth.Options.UserHandle
		forged.cred.ID = pk.cred.ID
		wantStatus(t, loginWith(t, e, forged), 401)
	})
	t.Run("without user verification", func(t *testing.T) {
		weak := *pk
		weak.auth.Options.UserNotVerified = true
		wantStatus(t, loginWith(t, e, &weak), 401)
	})
	t.Run("wrong origin in client data", func(t *testing.T) {
		phished := *pk
		phished.rp.Origin = "https://evil.example"
		wantStatus(t, loginWith(t, e, &phished), 401)
	})
	t.Run("challenge of another ceremony", func(t *testing.T) {
		wantStatus(t, e.do("POST", "/api/v1/auth/login/begin", "", noCookie()), 200)
		made := pk.assert(t, `{"publicKey":{"challenge":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","rpId":"localhost"}}`)
		wantStatus(t, e.do("POST", "/api/v1/auth/login/finish", made, noCookie()), 400)
	})
	t.Run("registration without user verification", func(t *testing.T) {
		weak := newPasskey(e)
		weak.auth.Options.UserNotVerified = true
		options := wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", ""), 200)
		wantStatus(t, e.do("POST", "/api/v1/auth/register/finish", weak.attest(t, options)), 400)
	})
	t.Run("the genuine passkey still works", func(t *testing.T) {
		wantStatus(t, loginWith(t, e, pk), 200)
	})
	if n := e.store.count(nsPasskeys); n != 1 {
		t.Fatalf("%d passkeys stored, want 1", n)
	}
}

func TestSetupTokenRegistersOnePasskey(t *testing.T) {
	e := newEnv(t)
	tok, _ := json.Marshal(map[string]string{"setup_token": e.setupToken()})

	// Two ceremonies are begun with the token before either finishes.
	a, b := newPasskey(e), newPasskey(e)
	optsA := wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", string(tok)), 200)
	optsB := wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", string(tok)), 200)
	wantStatus(t, e.do("POST", "/api/v1/auth/register/finish", a.attest(t, optsA)), 200)
	wantStatus(t, e.do("POST", "/api/v1/auth/register/finish", b.attest(t, optsB)), 403)
	if n := e.store.count(nsPasskeys); n != 1 {
		t.Fatalf("%d passkeys stored, want 1", n)
	}
}

func TestSetupTokenOnlyWhileNoPasskeyExists(t *testing.T) {
	e := newEnv(t)
	first := e.setupToken()
	register(t, e)

	// A restart with a passkey in the store prints no token; one without
	// prints a new one.
	logs := &syncBuffer{}
	e2 := newEnv(t, func(s *envSetup) { s.deps.Store = e.store; s.deps.Log = newTextLogger(logs) })
	if setupTokenRe.MatchString(logs.String()) {
		t.Fatal("setup token printed although a passkey exists")
	}
	if setup, _ := authState(t, e2); setup {
		t.Fatal("setup_needed although a passkey exists")
	}
	e3 := newEnv(t)
	if e3.setupToken() == first {
		t.Fatal("setup token was not regenerated")
	}
}

func TestSessionExpiry(t *testing.T) {
	clk := &clock{t: time.Now()}
	e := newEnv(t, func(s *envSetup) { s.now = clk.now })
	e.login()

	res := e.do("GET", "/api/v1/projects", "")
	wantStatus(t, res, 200)
	if len(res.Cookies()) != 0 {
		t.Fatal("cookie refreshed on a fresh session")
	}

	// Activity pushes the idle deadline forward and renews the cookie.
	clk.advance(sessionIdle - time.Hour)
	res = e.do("GET", "/api/v1/projects", "")
	wantStatus(t, res, 200)
	if c := sessionCookie(t, e, res); c.Value != e.cookie.Value || c.MaxAge < int((sessionIdle-time.Minute).Seconds()) {
		t.Fatalf("sliding refresh cookie: %+v", c)
	}
	clk.advance(sessionIdle - time.Hour)
	wantStatus(t, e.do("GET", "/api/v1/projects", ""), 200)

	// Without activity it ends.
	clk.advance(sessionIdle + time.Minute)
	wantStatus(t, e.do("GET", "/api/v1/projects", ""), 401)
	if n := e.store.count(nsSessions); n != 0 {
		t.Fatalf("expired session still stored (%d)", n)
	}

	// However active, a session ends at its absolute lifetime.
	e.login()
	for used := time.Duration(0); used < sessionMax-sessionIdle; used += sessionIdle / 2 {
		clk.advance(sessionIdle / 2)
		wantStatus(t, e.do("GET", "/api/v1/projects", ""), 200)
	}
	// Still inside the idle window, but past the absolute end.
	clk.advance(sessionIdle - time.Hour)
	wantStatus(t, e.do("GET", "/api/v1/projects", ""), 401)
}

func TestSecureCookieOnHTTPS(t *testing.T) {
	e := newEnv(t, func(s *envSetup) { s.cfg.PublicURL = "https://galactus.example" })
	rr := httptest.NewRecorder()
	if err := e.srv.auth.login(context.Background(), rr, e.admin().ID); err != nil {
		t.Fatal(err)
	}
	c := rr.Result().Cookies()[0]
	if c.Name != "__Host-galactus_session" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" {
		t.Fatalf("cookie on https: %+v", c)
	}
	// HSTS is only promised on https.
	rr = httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rr, httptest.NewRequest("GET", "/", nil))
	if rr.Header().Get("Strict-Transport-Security") == "" {
		t.Fatal("no HSTS header on https")
	}
}

func hammerLogin(t *testing.T, e *env, opts ...reqOpt) (limited bool) {
	t.Helper()
	for i := 0; i < 20; i++ {
		res := e.do("POST", "/api/v1/auth/login/begin", "", append([]reqOpt{noCookie()}, opts...)...)
		if res.StatusCode == http.StatusTooManyRequests {
			if res.Header.Get("Retry-After") == "" {
				t.Fatal("429 without Retry-After")
			}
			return true
		}
		wantStatus(t, res, 200)
	}
	return false
}

func TestAuthRateLimit(t *testing.T) {
	// Behind the reverse proxy (trust_proxy): the client is the last
	// X-Forwarded-For element, the one the proxy wrote.
	e := newEnv(t, func(s *envSetup) { s.cfg.TrustProxy = true })
	register(t, e)
	e.srv.auth.strict = newLimiter(time.Now, 10, 6*time.Second, 200, 100*time.Millisecond)
	if !hammerLogin(t, e, header("X-Forwarded-For", "198.51.100.7")) {
		t.Fatal("20 login attempts in a row were all accepted")
	}
	// Another client is not affected, and a client cannot escape its own
	// limit by prepending addresses.
	wantStatus(t, e.do("POST", "/api/v1/auth/login/begin", "", noCookie(), header("X-Forwarded-For", "203.0.113.9")), 200)
	wantStatus(t, e.do("POST", "/api/v1/auth/login/begin", "", noCookie(), header("X-Forwarded-For", "203.0.113.10, 198.51.100.7")), 429)
	wantStatus(t, e.do("POST", "/api/v1/auth/login/begin", "", noCookie(), header("X-Forwarded-For", "198.51.100.7, 203.0.113.11")), 200)
}

// Without trust_proxy the header is the client's own claim and is ignored:
// rotating it must not buy fresh attempts.
func TestRateLimitIgnoresForwardedForUnlessTrusted(t *testing.T) {
	e := newEnv(t)
	register(t, e)
	e.srv.auth.strict = newLimiter(time.Now, 10, 6*time.Second, 200, 100*time.Millisecond)
	limited := false
	for i := 0; i < 20 && !limited; i++ {
		res := e.do("POST", "/api/v1/auth/login/begin", "", noCookie(), header("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i)))
		readBody(t, res)
		limited = res.StatusCode == http.StatusTooManyRequests
	}
	if !limited {
		t.Fatal("a client that rotates X-Forwarded-For is never limited")
	}

	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "192.0.2.5:4711"
	req.Header.Set("X-Forwarded-For", "10.1.2.3")
	if got := e.srv.clientIP(req); got != "192.0.2.5" {
		t.Fatalf("client address %q taken from a header without trust_proxy", got)
	}
	req.RemoteAddr = "[2001:db8:1:2:3:4:5:6]:4711"
	if got := e.srv.clientIP(req); got != "2001:db8:1:2::" {
		t.Fatalf("IPv6 client address %q, want its /64", got)
	}
}

// ------------------------------------------------- passkeys and re-auth

func listPasskeys(t *testing.T, e *env) []passkeyInfo {
	t.Helper()
	var out []passkeyInfo
	body := wantStatus(t, e.do("GET", "/api/v1/auth/passkeys", ""), 200)
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return out
}

func wantReauth(t *testing.T, res *http.Response) {
	t.Helper()
	body := wantStatus(t, res, 403)
	var rb reauthBody
	if err := json.Unmarshal([]byte(body), &rb); err != nil || !rb.ReauthRequired || rb.Error == "" {
		t.Fatalf("%s %s: body %q does not ask for re-authentication", res.Request.Method, res.Request.URL.Path, body)
	}
}

// reauth runs the re-authentication ceremony with a passkey.
func reauth(t *testing.T, e *env, pk *passkey) *http.Response {
	t.Helper()
	options := wantStatus(t, e.do("POST", "/api/v1/auth/reauth/begin", ""), 200)
	return e.do("POST", "/api/v1/auth/reauth/finish", pk.assert(t, options))
}

func addPasskey(t *testing.T, e *env, name string) *passkey {
	t.Helper()
	pk := newPasskey(e)
	body, _ := json.Marshal(map[string]string{"name": name})
	options := wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", string(body)), 200)
	wantStatus(t, e.do("POST", "/api/v1/auth/register/finish", pk.attest(t, options)), 200)
	return pk
}

func TestPasskeyNamesListAndDelete(t *testing.T) {
	clk := &clock{t: time.Now()}
	e := newEnv(t, func(s *envSetup) { s.now = clk.now })

	pk := newPasskey(e)
	body, _ := json.Marshal(map[string]string{"setup_token": e.setupToken(), "name": "  Phone \n of Linus  "})
	options := wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", string(body)), 200)
	if !strings.HasPrefix(options, `{"publicKey":{`) {
		t.Fatalf("begin response is not {\"publicKey\": ...}: %s", options)
	}
	res := e.do("POST", "/api/v1/auth/register/finish", pk.attest(t, options))
	wantStatus(t, res, 200)
	e.cookie = sessionCookie(t, e, res)

	keys := listPasskeys(t, e)
	if len(keys) != 1 || keys[0].Name != "Phone of Linus" || keys[0].ID == "" || keys[0].LastUsedAt != nil || !keys[0].CreatedAt.Equal(clk.now()) {
		t.Fatalf("passkeys after setup: %+v", keys)
	}
	// The list says nothing that would help to forge a credential.
	raw := wantStatus(t, e.do("GET", "/api/v1/auth/passkeys", ""), 200)
	for _, secret := range []string{"publicKey", "public_key", "credential", "signCount", "aaguid"} {
		if strings.Contains(raw, secret) {
			t.Errorf("passkey list leaks %q: %s", secret, raw)
		}
	}

	// The only passkey cannot be deleted.
	wantStatus(t, e.do("DELETE", "/api/v1/auth/passkeys/"+keys[0].ID, ""), 409)
	wantStatus(t, e.do("DELETE", "/api/v1/auth/passkeys/nope", ""), 404)

	clk.advance(time.Minute)
	pk2 := addPasskey(t, e, "")
	keys = listPasskeys(t, e)
	if len(keys) != 2 || keys[0].Name != "Phone of Linus" || keys[1].Name != "Passkey" {
		t.Fatalf("passkeys after adding one: %+v", keys)
	}

	// Logging in with a passkey records its use.
	clk.advance(time.Minute)
	res = loginWith(t, e, pk2)
	wantStatus(t, res, 200)
	other := sessionCookie(t, e, res)
	keys = listPasskeys(t, e)
	if keys[1].LastUsedAt == nil || !keys[1].LastUsedAt.Equal(clk.now()) || keys[0].LastUsedAt != nil {
		t.Fatalf("last_used_at: %+v", keys)
	}

	// Deleting a passkey ends every other login session, since any of them
	// may have been made with it; the deleting session stays.
	wantStatus(t, e.do("DELETE", "/api/v1/auth/passkeys/"+keys[1].ID, ""), 200)
	if keys = listPasskeys(t, e); len(keys) != 1 || keys[0].Name != "Phone of Linus" {
		t.Fatalf("passkeys after delete: %+v", keys)
	}
	wantStatus(t, e.do("GET", "/api/v1/projects", "", noCookie(), func(r *http.Request) { r.AddCookie(other) }), 401)
	wantStatus(t, e.do("GET", "/api/v1/projects", ""), 200)
	if revoked := e.previews.revocations(); len(revoked) != 1 || revoked[0] != hashCookie(other.Value) {
		t.Fatalf("preview logins revoked: %v", revoked)
	}
	// The deleted passkey no longer logs in; the remaining one does.
	wantStatus(t, loginWith(t, e, pk2), 401)
	wantStatus(t, loginWith(t, e, pk), 200)
}

func TestConcurrentDeletesKeepOnePasskey(t *testing.T) {
	e := newEnv(t)
	register(t, e)
	addPasskey(t, e, "second")
	keys := listPasskeys(t, e)
	codes := make(chan int, 2)
	for _, k := range keys {
		go func() {
			res := e.do("DELETE", "/api/v1/auth/passkeys/"+k.ID, "")
			codes <- res.StatusCode
		}()
	}
	a, b := <-codes, <-codes
	if !((a == 200 && b == 409) || (a == 409 && b == 200)) {
		t.Fatalf("two concurrent deletes answered %d and %d", a, b)
	}
	if n := e.store.count(nsPasskeys); n != 1 {
		t.Fatalf("%d passkeys left, want 1", n)
	}
}

// destructive are the routes that need a fresh passkey confirmation.
var destructive = []route{
	{method: "POST", path: "/clusters/c1/machines", body: `{"name":"two","host":"h","key_id":"k1"}`, call: "Cluster.Join c1 two h k1"},
	{method: "PUT", path: "/clusters/c1/domain", body: `{"domain":"apps.example"}`, call: `Cluster.SetDomain c1 "apps.example"`},
	{method: "PUT", path: "/clusters/c1/projects/p1/secrets", body: `{"values":{"A":"b"}}`, call: "Cluster.SetSecrets c1 p1 map[A:b]"},
	{method: "DELETE", path: "/clusters/c1/projects/p1/secrets/A", call: "Cluster.DeleteSecret c1 p1 A"},
	{method: "DELETE", path: "/clusters/machines/cm1", call: "Cluster.RemoveMachine cm1"},
	{method: "DELETE", path: "/clusters/services/cs1", call: "Cluster.RemoveService cs1"},
	{method: "DELETE", path: "/clusters/leftovers/cs1", call: "Cluster.DeleteLeftover cs1"},
	{method: "POST", path: "/clusters/services/cs1/restore", body: `{"snapshot_id":"snap1"}`, call: "Cluster.Restore cs1 snap1"},
	{method: "POST", path: "/machines", body: `{"host":"h","key_id":"k1","name":"box","disk":"/dev/sda"}`, call: "Machines.Install h box /dev/sda "},
	{method: "PUT", path: "/projects/p1/repository", body: `{"github_repo":"o/new"}`, call: "Projects.SetRepository p1 o/new"},
	{method: "DELETE", path: "/deploy/keys/k1", call: "Deploy.DeleteKey k1"},
}

func TestReauthForDestructiveRoutes(t *testing.T) {
	clk := &clock{t: time.Now()}
	e := newEnv(t, func(s *envSetup) { s.now = clk.now })
	pk := register(t, e)

	// A login is a fresh confirmation ...
	if _, in := authState(t, e); !in {
		t.Fatal("not logged in")
	}
	for _, rt := range destructive {
		wantStatus(t, e.do(rt.method, "/api/v1"+rt.path, rt.body), 200)
	}
	// ... for a few minutes.
	clk.advance(reauthWindow + time.Second)
	e.rec.calls = nil
	for _, rt := range destructive {
		wantReauth(t, e.do(rt.method, "/api/v1"+rt.path, rt.body))
		// Not even the body is looked at before the confirmation.
		wantReauth(t, e.do(rt.method, "/api/v1"+rt.path, `{"nonsense":`))
	}
	// Moving a service from its backup gives up what it wrote since.
	wantReauth(t, e.do("POST", "/api/v1/clusters/services/cs1/move", `{"from_backup":true}`))
	// Opening a service to everyone; closing it needs none.
	wantReauth(t, e.do("POST", "/api/v1/clusters/services/cs1/publish", `{"public":true}`))
	wantReauth(t, e.do("PUT", "/api/v1/clusters/services/cs1/failover", `{"minutes":15}`))
	wantReauth(t, e.do("PUT", "/api/v1/clusters/services/cs1/failover", `{"loss_minutes":1}`))
	wantReauth(t, e.do("PUT", "/api/v1/clusters/c1/dns", `{"provider":"hetzner","token":"secret"}`))
	wantReauth(t, e.do("POST", "/api/v1/auth/register/begin", `{"name":"backdoor"}`))
	keys := listPasskeys(t, e)
	wantReauth(t, e.do("DELETE", "/api/v1/auth/passkeys/"+keys[0].ID, ""))
	if calls := e.rec.all(); calls != "" {
		t.Fatalf("destructive calls without confirmation:\n%s", calls)
	}
	// Everything else works as before.
	wantStatus(t, e.do("POST", "/api/v1/clusters/services/cs1/move", `{"machine_id":"cm2"}`), 200)
	wantStatus(t, e.do("POST", "/api/v1/clusters/services/cs1/publish", `{"public":false}`), 200)
	wantStatus(t, e.do("PUT", "/api/v1/clusters/services/cs1/failover", `{"minutes":0}`), 200)
	wantStatus(t, e.do("PUT", "/api/v1/clusters/c1/dns", `{"provider":""}`), 200)
	wantStatus(t, e.do("GET", "/api/v1/clusters", ""), 200)
	wantStatus(t, e.do("POST", "/api/v1/deployments", `{"project_id":"p1","cluster":"main"}`), 200)
	// A project that does not say what it runs is left to a session.
	if body := wantStatus(t, e.do("POST", "/api/v1/deployments", `{"project_id":"undeclared","cluster":"main"}`), 202); !strings.Contains(body, `"session":{"id":`) {
		t.Errorf("no session: %s", body)
	}
	wantStatus(t, e.do("POST", "/api/v1/deployments", `{"project_id":"undeclared","cluster":"main","ref":"v1"}`), 400)
	// One that lacks a secret names it, for the console to ask.
	if body := wantStatus(t, e.do("POST", "/api/v1/deployments", `{"project_id":"keyless","cluster":"main"}`), 400); !strings.Contains(body, `"missing_secrets":["STRIPE_KEY"]`) {
		t.Errorf("a missing secret: %s", body)
	}
	wantStatus(t, e.do("POST", "/api/v1/deployments/rollback", `{"project_id":"p1","cluster_id":"c1"}`), 200)
	e.rec.calls = nil

	// Confirming with the passkey opens the window again.
	res := reauth(t, e, pk)
	var out struct {
		ConfirmedUntil time.Time `json:"confirmed_until"`
	}
	if err := json.Unmarshal([]byte(wantStatus(t, res, 200)), &out); err != nil || !out.ConfirmedUntil.Equal(clk.now().Add(reauthWindow)) {
		t.Fatalf("confirmed_until %v (%v), want %v", out.ConfirmedUntil, err, clk.now().Add(reauthWindow))
	}
	if len(res.Cookies()) != 0 {
		t.Fatalf("re-authentication set a cookie: %v", res.Cookies())
	}
	for _, rt := range destructive {
		wantStatus(t, e.do(rt.method, "/api/v1"+rt.path, rt.body), 200)
		if !e.rec.has(rt.call) {
			t.Errorf("%s %s: call %q not made:\n%s", rt.method, rt.path, rt.call, e.rec.all())
		}
	}
	addPasskey(t, e, "after confirmation")

	// The state endpoint tells the UI where it stands.
	var st struct {
		ConfirmedUntil *time.Time `json:"confirmed_until"`
	}
	json.Unmarshal([]byte(wantStatus(t, e.do("GET", "/api/v1/auth/state", ""), 200)), &st)
	if st.ConfirmedUntil == nil || !st.ConfirmedUntil.Equal(clk.now().Add(reauthWindow)) {
		t.Fatalf("state confirmed_until %v", st.ConfirmedUntil)
	}
	clk.advance(reauthWindow)
	json.Unmarshal([]byte(wantStatus(t, e.do("GET", "/api/v1/auth/state", ""), 200)), &st)
	if st.ConfirmedUntil != nil {
		t.Fatalf("state confirmed_until %v after the window", st.ConfirmedUntil)
	}
	wantReauth(t, e.do("DELETE", "/api/v1/deploy/keys/k1", ""))
	// A confirmation dated in the future (clock set back, forged record)
	// does not count either.
	e.confirmAgo(-time.Hour)
	wantReauth(t, e.do("DELETE", "/api/v1/deploy/keys/k1", ""))
}

func TestReauthRejections(t *testing.T) {
	clk := &clock{t: time.Now()}
	e := newEnv(t, func(s *envSetup) { s.now = clk.now })
	pk := register(t, e)
	first := e.cookie
	clk.advance(reauthWindow + time.Second)
	restore := func() *http.Response {
		return e.do("POST", "/api/v1/clusters/services/cs1/restore", `{"snapshot_id":"snap1"}`)
	}

	t.Run("needs a login", func(t *testing.T) {
		wantStatus(t, e.do("POST", "/api/v1/auth/reauth/begin", "", noCookie()), 401)
		options := wantStatus(t, e.do("POST", "/api/v1/auth/reauth/begin", ""), 200)
		wantStatus(t, e.do("POST", "/api/v1/auth/reauth/finish", pk.assert(t, options), noCookie()), 401)
	})
	t.Run("unknown passkey", func(t *testing.T) {
		stranger := newPasskey(e)
		stranger.auth.Options.UserHandle = pk.auth.Options.UserHandle
		wantStatus(t, reauth(t, e, stranger), 401)
	})
	t.Run("without user verification", func(t *testing.T) {
		weak := *pk
		weak.auth.Options.UserNotVerified = true
		wantStatus(t, reauth(t, e, &weak), 401)
	})
	t.Run("a login challenge does not confirm", func(t *testing.T) {
		options := wantStatus(t, e.do("POST", "/api/v1/auth/login/begin", "", noCookie()), 200)
		wantStatus(t, e.do("POST", "/api/v1/auth/reauth/finish", pk.assert(t, options)), 400)
	})
	t.Run("a confirmation challenge does not log in", func(t *testing.T) {
		options := wantStatus(t, e.do("POST", "/api/v1/auth/reauth/begin", ""), 200)
		wantStatus(t, e.do("POST", "/api/v1/auth/login/finish", pk.assert(t, options), noCookie()), 400)
	})
	t.Run("another session's challenge", func(t *testing.T) {
		res := loginWith(t, e, pk)
		wantStatus(t, res, 200)
		second := sessionCookie(t, e, res)
		// Begun by the second session, answered on the first.
		options := wantStatus(t, e.do("POST", "/api/v1/auth/reauth/begin", "", noCookie(), func(r *http.Request) { r.AddCookie(second) }), 200)
		wantStatus(t, e.do("POST", "/api/v1/auth/reauth/finish", pk.assert(t, options)), 401)
		// The second session logged in just now and is confirmed; that does
		// not rub off on the first.
		wantStatus(t, e.do("DELETE", "/api/v1/deploy/keys/k1", "", noCookie(), func(r *http.Request) { r.AddCookie(second) }), 200)
		e.cookie = first
	})
	t.Run("replayed assertion", func(t *testing.T) {
		options := wantStatus(t, e.do("POST", "/api/v1/auth/reauth/begin", ""), 200)
		assertion := pk.assert(t, options)
		wantStatus(t, e.do("POST", "/api/v1/auth/reauth/finish", assertion), 200)
		clk.advance(reauthWindow + time.Second)
		wantStatus(t, e.do("POST", "/api/v1/auth/reauth/finish", assertion), 400)
	})
	e.rec.calls = nil
	wantReauth(t, restore())
	if e.rec.has("Cluster.Restore cs1 snap1") {
		t.Fatal("restore ran without a valid confirmation")
	}
	wantStatus(t, reauth(t, e, pk), 200)
	wantStatus(t, restore(), 200)
}

func TestNewRejectsBadPublicURL(t *testing.T) {
	for _, u := range []string{"", "galactus.example", "ftp://x", "https://x/path", "https://user@x", "https://x?q=1"} {
		cfg := config.Default()
		cfg.PublicURL = u
		e := &env{store: newFakeStore(), rec: &recorder{}, bus: newFakeBus()}
		_, err := New(cfg, Deps{
			Store: e.store, Projects: &fakeProjects{}, Sessions: &fakeSessions{}, Accounts: &fakeAccounts{},
			Nodes: &fakeNodes{}, Inbox: &fakeInbox{}, Bus: e.bus, Static: http.NotFoundHandler(),
		})
		if err == nil {
			t.Errorf("public_url %q accepted", u)
		}
	}
}
