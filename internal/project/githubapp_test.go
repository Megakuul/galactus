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
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/settings"
)

// appGitHub is what GitHub offers to an app, in front of another fake. A
// token it made is good for the repositories of its owner only.
type appGitHub struct {
	next http.Handler
	key  *rsa.PrivateKey

	mu        sync.Mutex
	down      bool
	life      time.Duration
	installed map[int64]map[string]any
	tokens    map[string]string // token -> owner
	minted    int
	lists     int
}

func (g *appGitHub) install(id int64, owner, kind string, perms map[string]string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.installed[id] = map[string]any{"id": id, "account": map[string]any{"login": owner, "type": kind}, "permissions": perms, "suspended_at": nil, "updated_at": fmt.Sprint(len(perms))}
}

func (g *appGitHub) signedByApp(jwt string) bool {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return false
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(&g.key.PublicKey, crypto.SHA256, sum[:], sig) != nil {
		return false
	}
	var c struct {
		Iss      string
		Iat, Exp int64
	}
	b, _ := base64.RawURLEncoding.DecodeString(parts[1])
	json.Unmarshal(b, &c)
	now := time.Now().Unix()
	return c.Iss == "4711" && c.Iat <= now && c.Exp > now && c.Exp-now <= 600
}

func (g *appGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	fail := func(status int, msg string) {
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"message":%q}`, msg)
	}
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if g.down {
		fail(503, "down")
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/app") {
		if owner, ok := g.tokens[auth]; ok {
			parts := strings.Split(r.URL.Path, "/")
			switch {
			case r.URL.Path == "/user" || r.URL.Path == "/user/repos":
				fail(403, "Resource not accessible by integration")
				return
			case parts[2] != owner:
				fail(404, "Not Found")
				return
			}
			r.Header.Set("Authorization", "Bearer "+testToken)
		}
		g.next.ServeHTTP(w, r)
		return
	}
	if !g.signedByApp(auth) {
		fail(401, "A JSON web token could not be decoded")
		return
	}
	switch {
	case r.URL.Path == "/app":
		fmt.Fprint(w, `{"name":"my-galactus","html_url":"https://github.test/apps/my-galactus"}`)
	case r.URL.Path == "/app/installations":
		g.lists++
		list := []any{}
		// Two pages, to see that the second is read.
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page == 1 {
			for i := range 100 {
				list = append(list, map[string]any{"id": 1000 + i, "account": map[string]any{"login": fmt.Sprintf("other-%d", i), "type": "User"}})
			}
		} else {
			for _, in := range g.installed {
				list = append(list, in)
			}
		}
		json.NewEncoder(w).Encode(list)
	default:
		var id int64
		fmt.Sscanf(r.URL.Path, "/app/installations/%d/access_tokens", &id)
		in, ok := g.installed[id]
		if !ok || r.Method != "POST" {
			fail(404, "Not Found")
			return
		}
		g.minted++
		tok := fmt.Sprintf("ghs_%d", g.minted)
		g.tokens[tok] = in["account"].(map[string]any)["login"].(string)
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"token": tok, "expires_at": time.Now().Add(g.life).UTC().Format(time.RFC3339)})
	}
}

var testAppKey = sync.OnceValue(func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
})

func pemKey(k *rsa.PrivateKey) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
}

var allPerms = map[string]string{"contents": "write", "pull_requests": "write", "metadata": "read"}

func newAppEnv(t *testing.T, mainToken bool) (*env, *appGitHub, *settings.Store) {
	t.Helper()
	e := newEnv(t, func(c *config.Config) {
		if !mainToken {
			c.GitHubTokenFile = ""
		}
	})
	g := &appGitHub{next: e.gh, key: testAppKey(), life: time.Hour, installed: map[int64]map[string]any{}, tokens: map[string]string{}}
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	st, err := settings.New(e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	e.svc.GitHubAPI, e.svc.HTTPClient = srv.URL, srv.Client()
	e.svc.TokenSource, e.svc.TokenFor, e.svc.Apps = st.GitHubToken, st.GitHubTokenFor, st
	return e, g, st
}

func (g *appGitHub) counts() (minted, lists int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.minted, g.lists
}

// forgetLookups lets the next unknown owner ask GitHub at once.
func (s *Service) forgetLookups() {
	s.apps.mu.Lock()
	defer s.apps.mu.Unlock()
	s.apps.lookups = nil
}

// An app alone is enough to create a project in an organisation, clone and
// open a pull request.
func TestGitHubAppAlone(t *testing.T) {
	e, g, _ := newAppEnv(t, false)
	ctx := context.Background()
	g.install(7, "Acme", "Organization", allPerms)
	a, err := e.svc.AddGitHubApp(ctx, "4711", pemKey(g.key)+"\n")
	if err != nil {
		t.Fatal(err)
	}
	if a.Login != "my-galactus" || len(a.App.Installations) != 101 || a.Owners[100] != "Acme" || len(a.App.Installations[100].Missing) != 0 {
		t.Fatalf("the app: %s, %d installations", a.Login, len(a.App.Installations))
	}
	if _, err := e.svc.AddGitHubApp(ctx, "4711", pemKey(g.key)); !errors.Is(err, core.ErrConflict) {
		t.Errorf("the same app again: %v", err)
	}
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "Rocket", CreateRemote: true, GitHubOwner: "Acme"})
	if err != nil || p.GitHubRepo != "Acme/rocket" {
		t.Fatalf("create: %+v, %v", p, err)
	}
	gh, err := e.svc.github(ctx, "acme/rocket")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gh.upsertPR(ctx, "Acme/rocket", "work/x", "main", "T", "B"); err != nil {
		t.Fatal(err)
	}
	if minted, _ := g.counts(); minted != 1 {
		t.Errorf("%d tokens for one installation, want one that is used again", minted)
	}
	_, tok, err := e.svc.gitEnv(ctx, "acme/rocket")
	if err != nil || tok != "ghs_1" {
		t.Errorf("git's token: %q, %v", tok, err)
	}

	// In a personal account an app cannot create one, and the message says
	// what to do.
	g.install(8, "me", "User", allPerms)
	if _, err := e.svc.Create(ctx, core.CreateProject{Name: "Mine", CreateRemote: true}); err == nil {
		t.Error("created before the app was known to be there")
	}
	e.svc.forgetLookups()
	if _, err := e.svc.Create(ctx, core.CreateProject{Name: "Mine", CreateRemote: true}); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "personal") {
		t.Errorf("a personal repository: %v", err)
	}
}

func TestGitHubAppRefused(t *testing.T) {
	e, g, st := newAppEnv(t, false)
	ctx := context.Background()
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	for name, c := range map[string][2]string{
		"no key":      {"4711", "ghp_token"},
		"other key":   {"4711", pemKey(other)},
		"another app": {"4712", pemKey(g.key)},
		"no ID":       {"47/11", pemKey(g.key)},
	} {
		_, err := e.svc.AddGitHubApp(ctx, c[0], c[1])
		if !errors.Is(err, core.ErrInvalid) || strings.Contains(err.Error(), "PRIVATE KEY-----\n") {
			t.Errorf("%s: %v", name, err)
		}
	}
	g.down = true
	if _, err := e.svc.AddGitHubApp(ctx, "4711", pemKey(g.key)); err == nil || errors.Is(err, core.ErrInvalid) {
		t.Errorf("GitHub down: %v", err)
	}
	if n := len(st.GitHubAccounts()); n != 0 {
		t.Errorf("%d apps stored", n)
	}
}

// A token named for an owner goes first, then an app installed there, then
// the main token.
func TestGitHubAppOrder(t *testing.T) {
	e, g, st := newAppEnv(t, true)
	ctx := context.Background()
	want := func(owner, token string) {
		t.Helper()
		if got, err := e.svc.token(ctx, owner+"/x"); err != nil || got != token {
			t.Fatalf("token for %s: %q, %v; want %q", owner, got, err, token)
		}
	}
	want("acme", testToken)
	g.install(7, "acme", "Organization", map[string]string{"contents": "read"})
	g.install(8, "me", "User", allPerms)
	a, err := e.svc.AddGitHubApp(ctx, "4711", pemKey(g.key))
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range a.App.Installations {
		if in.Owner == "acme" && len(in.Missing) != 2 {
			t.Errorf("missing permissions: %v", in.Missing)
		}
	}
	want("ACME", "ghs_1")
	want("acme", "ghs_1")
	named, err := st.AddGitHubAccount("ghp_named", "ada", []string{"acme"})
	if err != nil {
		t.Fatalf("a token for an owner of the app: %v", err)
	}
	want("acme", "ghp_named")
	if err := st.RemoveGitHubAccount(named.ID); err != nil {
		t.Fatal(err)
	}
	want("acme", "ghs_1")

	// Personal repositories are created with the main token.
	if p, err := e.svc.Create(ctx, core.CreateProject{Name: "Mine", CreateRemote: true}); err != nil || p.GitHubRepo != "me/mine" {
		t.Errorf("personal repository: %+v, %v", p, err)
	}

	// Somebody without the app: the main token, and GitHub is not asked
	// every time.
	want("stranger", testToken)
	_, before := g.counts()
	want("stranger", testToken)
	if _, after := g.counts(); after != before {
		t.Error("asked again at once where the app is installed")
	}

	// New permissions need a new token.
	g.install(7, "acme", "Organization", allPerms)
	if _, err := e.svc.RefreshGitHubApp(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	minted, _ := g.counts()
	want("acme", fmt.Sprintf("ghs_%d", minted+1))

	// Installed anew under another ID, then no longer.
	g.mu.Lock()
	delete(g.installed, 7)
	g.life = time.Minute // each token is as good as expired
	g.mu.Unlock()
	g.install(9, "acme", "Organization", map[string]string{"contents": "write"})
	e.svc.apps.tokens = nil
	e.svc.forgetLookups()
	want("acme", fmt.Sprintf("ghs_%d", minted+2))
	want("acme", fmt.Sprintf("ghs_%d", minted+3))
	g.mu.Lock()
	delete(g.installed, 9)
	g.mu.Unlock()
	e.svc.forgetLookups()
	want("acme", testToken)

	// GitHub down: with a main token that one is tried.
	g.mu.Lock()
	g.down = true
	g.mu.Unlock()
	e.svc.forgetLookups()
	want("stranger", testToken)

	if err := st.RemoveGitHubAccount(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GitHubAppKey(a.ID); err == nil {
		t.Error("the key is still there")
	}
	want("me", testToken)
}
