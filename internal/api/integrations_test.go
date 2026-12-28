package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// fakeInteg stands in for internal/settings and the GitHub check of
// internal/project. Tokens starting with "good" belong to "octocat".
type fakeInteg struct {
	mu          sync.Mutex
	console     string // token set through the API
	config      string // token of the configuration file
	owner       string
	name, email string
	galactus    string
	checks      []string
	checkErr    error
}

func (f *fakeInteg) deps() *Integrations {
	return &Integrations{
		TokenSource: func() (string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			switch {
			case f.console != "":
				return "console", nil
			case f.config != "":
				return "config", nil
			}
			return "none", nil
		},
		SetToken: func(t string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.console = t
			return nil
		},
		CheckToken: func(_ context.Context, t string) (string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			given := t != ""
			if !given {
				if t = f.console; t == "" {
					t = f.config
				}
			}
			f.checks = append(f.checks, t)
			if f.checkErr != nil {
				return "", f.checkErr
			}
			if !strings.HasPrefix(t, "good") {
				if !given {
					return "", fmt.Errorf("%w: GitHub did not accept the token: Bad credentials", core.ErrInvalid)
				}
				// The real check scrubs; this one deliberately repeats a
				// token it was handed, to prove the handler does not pass
				// it on.
				return "", fmt.Errorf("%w: GitHub did not accept the token: Bad credentials (%s)", core.ErrInvalid, t)
			}
			return "octocat", nil
		},
		Identity: func() (string, string, string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.owner, f.name, f.email
		},
		SetOwner: func(o string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.owner = o
			return nil
		},
		SetGitIdentity: func(n, e string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.name, f.email = n, e
			return nil
		},
		GalactusEmail: func() string {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.galactus
		},
		SetGalactusEmail: func(email string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.galactus = email
			return nil
		},
	}
}

func (f *fakeInteg) state() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fmt.Sprintf("token=%q owner=%q git=%q <%s>", f.console, f.owner, f.name, f.email)
}

func integEnv(t *testing.T, f *fakeInteg, opts ...envOpt) *env {
	return newEnv(t, append([]envOpt{func(s *envSetup) { s.deps.Integrations = f.deps() }}, opts...)...)
}

func decodeInteg(t *testing.T, body string) integrationsBody {
	t.Helper()
	var v integrationsBody
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return v
}

const (
	integPath  = "/api/v1/settings/integrations"
	goodToken  = "good_github_pat_11AAAAAAA0secretsecretsecret"
	badToken   = "bad_github_pat_11BBBBBBB0wrongwrongwrong"
	otherToken = "good_ghp_second0000000000000000000000000000"
)

func TestIntegrationsNeedLogin(t *testing.T) {
	f := &fakeInteg{name: "galactus", email: "galactus@localhost"}
	e := integEnv(t, f)
	wantStatus(t, e.do("GET", integPath, ""), 401)
	wantStatus(t, e.do("PUT", integPath+"/github", `{"token":"`+goodToken+`"}`), 401)
	wantStatus(t, e.do("PUT", integPath+"/git", `{"name":"Eve","email":"eve@example.org"}`), 401)
	if got := f.state(); got != `token="" owner="" git="galactus" <galactus@localhost>` || len(f.checks) != 0 {
		t.Fatalf("an anonymous request changed or checked something: %s, checks %v", got, f.checks)
	}
}

func TestIntegrationsNotWired(t *testing.T) {
	e := newEnv(t, func(s *envSetup) { s.cfg.GitHubTokenFile = "/run/secrets/github" }).login()
	wantStatus(t, e.do("GET", integPath, ""), 501)
	wantStatus(t, e.do("PUT", integPath+"/github", `{"token":"x"}`), 501)
	wantStatus(t, e.do("PUT", integPath+"/git", `{"name":"Eve","email":"eve@example.org"}`), 501)
	if meta := wantStatus(t, e.do("GET", "/api/v1/meta", ""), 200); !strings.Contains(meta, `"github_configured":true`) {
		t.Errorf("meta: %s", meta)
	}
	e2 := newEnv(t).login()
	if meta := wantStatus(t, e2.do("GET", "/api/v1/meta", ""), 200); !strings.Contains(meta, `"github_configured":false`) {
		t.Errorf("meta of a bare server: %s", meta)
	}
}

func TestGitHubTokenNeedsFreshPasskey(t *testing.T) {
	f := &fakeInteg{}
	e := integEnv(t, f).login()
	e.confirmAgo(time.Hour)
	wantReauth(t, e.do("PUT", integPath+"/github", `{"token":"`+goodToken+`","owner":"acme"}`))
	// Not even the body is looked at before the confirmation.
	wantReauth(t, e.do("PUT", integPath+"/github", `{"nonsense":`))
	wantReauth(t, e.do("PUT", integPath+"/github", `{"token":""}`))
	if got := f.state(); got != `token="" owner="" git="" <>` || len(f.checks) != 0 {
		t.Fatalf("stored or checked without a confirmation: %s, checks %v", got, f.checks)
	}
	// Reading stays possible, and so does the confirmed request.
	wantStatus(t, e.do("GET", integPath, ""), 200)
	e.confirmAgo(time.Second)
	wantStatus(t, e.do("PUT", integPath+"/github", `{"token":"`+goodToken+`"}`), 200)
}

// The token must not leave the settings store: not in a response, a log
// line or a bus message, whether it was accepted or refused.
func TestGitHubToken(t *testing.T) {
	f := &fakeInteg{name: "galactus", email: "galactus@localhost"}
	e := integEnv(t, f).login()
	msgs, cancel := e.bus.Subscribe()
	defer cancel()
	var bodies []string
	do := func(status int, method, path, body string) string {
		t.Helper()
		b := wantStatus(t, e.do(method, path, body), status)
		bodies = append(bodies, b)
		return b
	}

	v := decodeInteg(t, do(200, "GET", integPath, ""))
	if v.GitHub.TokenSet || v.GitHub.TokenSource != "none" || v.GitHub.Login != "" || v.GitHub.CheckedAt != nil || v.GitHub.Error != nil || v.Git.Name != "galactus" {
		t.Fatalf("bare: %+v", v)
	}
	if len(f.checks) != 0 {
		t.Fatal("GitHub was asked about a token that does not exist")
	}

	// A token GitHub refuses: 400 with its message, nothing stored, the
	// owner sent along included.
	body := do(400, "PUT", integPath+"/github", `{"token":"`+badToken+`","owner":"acme"}`)
	if !strings.Contains(body, "Bad credentials") {
		t.Errorf("GitHub's message is missing: %s", body)
	}
	if got := f.state(); got != `token="" owner="" git="galactus" <galactus@localhost>` {
		t.Fatalf("a refused token changed something: %s", got)
	}
	// GitHub unreachable is not the user's mistake, and stores nothing either.
	f.checkErr = errors.New("github GET /user: dial tcp: connection refused")
	do(502, "PUT", integPath+"/github", `{"token":"`+goodToken+`"}`)
	f.checkErr = nil
	if got := f.state(); !strings.HasPrefix(got, `token="" owner=""`) {
		t.Fatalf("an unchecked token was stored: %s", got)
	}
	for _, bad := range []string{`{}`, `{"token":"two words"}`, `{"token":"line\nbreak"}`, `{"token":"` + strings.Repeat("a", maxTokenLen+1) + `"}`, `{"owner":"not/a name"}`, `{"token":"` + goodToken + `","owner":"-x"}`} {
		do(400, "PUT", integPath+"/github", bad)
	}
	if got := f.state(); !strings.HasPrefix(got, `token="" owner=""`) {
		t.Fatalf("a refused request changed something: %s", got)
	}

	// A good one is stored, and the owner defaults to its login.
	v = decodeInteg(t, do(200, "PUT", integPath+"/github", `{"token":" `+goodToken+`\n"}`))
	if !v.GitHub.TokenSet || v.GitHub.TokenSource != "console" || v.GitHub.Login != "octocat" || v.GitHub.Owner != "octocat" || v.GitHub.CheckedAt == nil || v.GitHub.Error != nil {
		t.Fatalf("after storing: %+v", v)
	}
	if got := f.state(); !strings.HasPrefix(got, `token="`+goodToken+`" owner="octocat"`) {
		t.Fatalf("stored: %s", got)
	}
	if meta := do(200, "GET", "/api/v1/meta", ""); !strings.Contains(meta, `"github_configured":true`) {
		t.Errorf("meta: %s", meta)
	}
	// The stored check is reused: reading does not ask GitHub again.
	n := len(f.checks)
	if v = decodeInteg(t, do(200, "GET", integPath, "")); v.GitHub.Login != "octocat" || len(f.checks) != n {
		t.Fatalf("GET: %+v, %d new checks", v.GitHub, len(f.checks)-n)
	}

	// The owner alone; an owner that is set is not replaced by a login.
	v = decodeInteg(t, do(200, "PUT", integPath+"/github", `{"owner":"acme"}`))
	if v.GitHub.Owner != "acme" || !v.GitHub.TokenSet || f.console != goodToken {
		t.Fatalf("owner only: %+v, %s", v.GitHub, f.state())
	}
	v = decodeInteg(t, do(200, "PUT", integPath+"/github", `{"token":"`+otherToken+`"}`))
	if v.GitHub.Owner != "acme" || f.console != otherToken {
		t.Fatalf("second token: %+v, %s", v.GitHub, f.state())
	}

	// Removing it brings the configuration file's token back, which is
	// checked when it is first shown.
	f.mu.Lock()
	f.config = "bad-config-token-000000000000"
	f.mu.Unlock()
	v = decodeInteg(t, do(200, "PUT", integPath+"/github", `{"token":""}`))
	if f.console != "" || v.GitHub.TokenSource != "config" || !v.GitHub.TokenSet || v.GitHub.Login != "" || v.GitHub.Error == nil || v.GitHub.CheckedAt == nil {
		t.Fatalf("after removing: %+v, %s", v.GitHub, f.state())
	}

	logs := e.logs.String()
	var published []string
drain:
	for {
		select {
		case m := <-msgs:
			b, _ := json.Marshal(m.Payload)
			published = append(published, m.Topic+" "+string(b))
		default:
			break drain
		}
	}
	for _, secret := range []string{goodToken, badToken, otherToken, f.config, goodToken[len(goodToken)-12:], badToken[:14]} {
		for _, b := range bodies {
			if strings.Contains(b, secret) {
				t.Errorf("a response repeats the token: %s", b)
			}
		}
		if strings.Contains(logs, secret) {
			t.Errorf("the log repeats the token:\n%s", logs)
		}
		if strings.Contains(strings.Join(published, "\n"), secret) {
			t.Errorf("the bus carries the token: %v", published)
		}
	}
	if !strings.Contains(logs, "GitHub token set from the console") {
		t.Errorf("setting the token left no log line:\n%s", logs)
	}
}

func TestGitHubTokenRateLimit(t *testing.T) {
	f := &fakeInteg{}
	e := integEnv(t, f).login()
	// The limit of a real server; newEnv lifts it for the other tests.
	e.srv.integ.limit = newIntegLimiter(time.Now)
	var last *http.Response
	for range 7 {
		last = e.do("PUT", integPath+"/github", `{"token":"`+badToken+`"}`)
	}
	wantStatus(t, last, 429)
	if last.Header.Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	if len(f.checks) != 6 {
		t.Errorf("GitHub was asked %d times, want 6", len(f.checks))
	}
}

func TestGitIdentity(t *testing.T) {
	f := &fakeInteg{name: "galactus", email: "galactus@localhost"}
	e := integEnv(t, f).login()
	// No passkey confirmation for this one.
	e.confirmAgo(time.Hour)
	for _, bad := range []string{
		`{"name":"","email":"ada@example.org"}`, `{"name":"   ","email":"ada@example.org"}`,
		`{"name":"Ada","email":""}`, `{"name":"Ada","email":"ada"}`, `{"name":"Ada","email":"ada@"}`, `{"name":"Ada","email":"a b@example.org"}`,
		`{"name":"Ada\nCo-Authored-By: x","email":"ada@example.org"}`, `{"name":"Ada <x>","email":"ada@example.org"}`,
		`{"name":"Ada","email":"<ada@example.org>"}`, `{"name":"Ada","email":"ada@example.org\n"}`, `{"name":"Ada\u0000","email":"ada@example.org"}`,
		`{"name":"` + strings.Repeat("a", 101) + `","email":"ada@example.org"}`, `{"email":"ada@example.org"}`,
		`{"name":"Ada","email":"ada@example.org","galactus_email":"bot"}`, `{"name":"Ada","email":"ada@example.org","galactus_email":"b@example.org\nX: y"}`,
	} {
		if body := wantStatus(t, e.do("PUT", integPath+"/git", bad), 400); !strings.Contains(body, `"error":"`) {
			t.Errorf("%s: no message: %s", bad, body)
		}
	}
	if got := f.state(); !strings.HasSuffix(got, `git="galactus" <galactus@localhost>`) {
		t.Fatalf("a refused identity was stored: %s", got)
	}
	v := decodeInteg(t, wantStatus(t, e.do("PUT", integPath+"/git", `{"name":" Ada Lovelace ","email":" ada@example.org "}`), 200))
	if v.Git.Name != "Ada Lovelace" || v.Git.Email != "ada@example.org" || *v.Git.GalactusEmail != "" || !strings.HasSuffix(f.state(), `git="Ada Lovelace" <ada@example.org>`) {
		t.Fatalf("stored %+v, %s", v.Git, f.state())
	}
	if v = decodeInteg(t, wantStatus(t, e.do("GET", integPath, ""), 200)); v.Git.Name != "Ada Lovelace" {
		t.Fatalf("GET: %+v", v.Git)
	}
	// The address of Galactus's account comes with the identity, and is left
	// alone by a request that does not mention it.
	const ada = `{"name":"Ada Lovelace","email":"ada@example.org"`
	for _, tc := range []struct{ body, want string }{
		{ada + `,"galactus_email":" bot@example.org "}`, "bot@example.org"}, {ada + `}`, "bot@example.org"}, {ada + `,"galactus_email":""}`, ""},
	} {
		if v = decodeInteg(t, wantStatus(t, e.do("PUT", integPath+"/git", tc.body), 200)); *v.Git.GalactusEmail != tc.want {
			t.Fatalf("%s: galactus_email is %q", tc.body, *v.Git.GalactusEmail)
		}
	}
}

// fake3D takes the code "good".
type fake3D struct {
	limit    int
	redirect string
	user     string
}

func (f *fake3D) Status(context.Context) (core.Models3DStatus, error) {
	return core.Models3DStatus{Service: "Tripo", LoggedIn: f.user != "", Limit: f.limit}, nil
}

func (f *fake3D) SetLimit(n int) error {
	if n < 1 {
		return fmt.Errorf("%w: too small", core.ErrInvalid)
	}
	f.limit = n
	return nil
}

func (f *fake3D) BeginLogin(_ context.Context, _, redirect string) (string, error) {
	f.redirect = redirect
	return "https://service.example/auth", nil
}

func (f *fake3D) FinishLogin(_ context.Context, user, state, code, _ string) error {
	switch code {
	case "good":
		f.user = user + state
		return nil
	case "later":
		return errors.New("Tripo could not be asked")
	}
	return fmt.Errorf("%w: refused", core.ErrInvalid)
}

func (f *fake3D) Logout(context.Context) error { f.user = ""; return nil }

func TestModels3DSettings(t *testing.T) {
	m := &fake3D{limit: 500}
	path := integPath + "/models3d"
	e := newEnv(t, func(s *envSetup) {
		s.deps.Integrations = (&fakeInteg{}).deps()
		s.deps.Integrations.Models3D = m
	})
	wantStatus(t, e.do("POST", path+"/login", `{}`), 401)
	e.login()
	e.confirmAgo(time.Hour)
	wantReauth(t, e.do("PUT", path, `{"limit":5000}`))
	wantReauth(t, e.do("POST", path+"/login", `{}`))
	wantReauth(t, e.do("DELETE", path+"/login", ""))
	e.confirmAgo(time.Second)
	wantStatus(t, e.do("PUT", path, `{"limit":0}`), 400)
	if body := wantStatus(t, e.do("PUT", path, `{"limit":300}`), 200); m.limit != 300 || !strings.Contains(body, `"limit":300`) {
		t.Errorf("%s", body)
	}
	if body := wantStatus(t, e.do("POST", path+"/login", `{}`), 200); !strings.Contains(body, "https://service.example/auth") || !strings.HasSuffix(m.redirect, "/settings/3d-login") {
		t.Errorf("%s, back to %s", body, m.redirect)
	}
	wantStatus(t, e.do("PUT", path+"/login", `{"state":"s","code":"wrong"}`), 400)
	wantStatus(t, e.do("PUT", path+"/login", `{"state":"s","code":"later"}`), 502)
	e.confirmAgo(time.Hour) // the way over the service may take a while
	if body := wantStatus(t, e.do("PUT", path+"/login", `{"state":"s","code":"good"}`), 200); !strings.Contains(body, `"logged_in":true`) || len(m.user) < 2 {
		t.Errorf("%s, user %q", body, m.user)
	}
	e.confirmAgo(time.Second)
	if wantStatus(t, e.do("DELETE", path+"/login", ""), 200); m.user != "" {
		t.Error("still logged in")
	}
}
