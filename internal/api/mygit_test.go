package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/settings"
)

func gitEnv(t *testing.T) (*env, *settings.Store, *int) {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	st, err := settings.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeInteg{owner: "octocat", name: "Inst", email: "inst@example.org"}
	changed := new(int)
	e := newEnv(t, func(s *envSetup) {
		s.deps.Integrations = f.deps()
		s.deps.Integrations.Accounts, s.deps.Integrations.Users = st, st
		s.deps.Integrations.IdentityChanged = func() { *changed++ }
	})
	return e, st, changed
}

func TestGitHubAccountRoutes(t *testing.T) {
	e, st, _ := gitEnv(t)
	e.login()
	path := integPath + "/github/accounts"
	e.confirmAgo(reauthWindow + time.Minute)
	wantStatus(t, e.do("POST", path, `{"token":"`+goodToken+`"}`), 403)
	e.confirmAgo(time.Second)
	wantStatus(t, e.do("POST", path, `{"owners":["acme"]}`), 400)
	if body := wantStatus(t, e.do("POST", path, `{"token":"`+badToken+`","owners":["acme"]}`), 400); strings.Contains(body, badToken) {
		t.Fatalf("the refusal repeats the token: %s", body)
	}
	body := wantStatus(t, e.do("POST", path, `{"token":"`+goodToken+`","owners":["acme"]}`), 200)
	v := decodeInteg(t, body)
	if len(v.GitHub.Accounts) != 1 || v.GitHub.TokenSet || strings.Contains(body, goodToken) {
		t.Fatalf("after adding: %s", body)
	}
	a := v.GitHub.Accounts[0]
	if a.Login != "octocat" || a.CheckedAt == nil || a.Error != nil || strings.Join(a.Owners, ",") != "acme" {
		t.Fatalf("the account: %s", body)
	}
	meta := wantStatus(t, e.do("GET", "/api/v1/meta", ""), 200)
	if !strings.Contains(meta, `"github_owners":["octocat","acme"]`) || !strings.Contains(meta, `"github_configured":true`) {
		t.Errorf("meta: %s", meta)
	}
	wantStatus(t, e.do("POST", path, `{"token":"`+goodToken+`","owners":["Acme"]}`), 409)
	wantStatus(t, e.do("PUT", path+"/nope", `{"owners":["x"]}`), 404)
	v = decodeInteg(t, wantStatus(t, e.do("PUT", path+"/"+a.ID, `{"owners":["acme","widgets"]}`), 200))
	if got := v.GitHub.Accounts[0].Owners; len(got) != 2 {
		t.Fatalf("owners %v", got)
	}
	if tok, err := st.GitHubTokenFor("widgets"); err != nil || tok != goodToken {
		t.Fatalf("token for widgets: %q, %v", tok, err)
	}
	v = decodeInteg(t, wantStatus(t, e.do("DELETE", path+"/"+a.ID, ""), 200))
	if len(v.GitHub.Accounts) != 0 {
		t.Fatalf("after removing: %+v", v.GitHub.Accounts)
	}

	e.loginAs(e.user("bob", access.RoleMember))
	wantStatus(t, e.do("POST", path, `{"token":"`+goodToken+`"}`), 403)
	e.loginAs(e.user("gus", access.RoleGuest))
	if meta := wantStatus(t, e.do("GET", "/api/v1/meta", ""), 200); !strings.Contains(meta, `"github_owners":[]`) {
		t.Errorf("meta for a guest: %s", meta)
	}
}

// Each user has an identity of their own and sees nobody else's.
func TestMyGit(t *testing.T) {
	e, st, changed := gitEnv(t)
	e.login()
	const path = "/api/v1/me/git"
	get := func(body string) (v myGit) {
		t.Helper()
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	wantStatus(t, e.do("GET", path, "", noCookie()), 401)
	bob := e.user("bob", access.RoleMember)
	e.loginAs(bob)
	if v := get(wantStatus(t, e.do("GET", path, ""), 200)); v.Email != "" || v.Default.Email != "inst@example.org" {
		t.Fatalf("nothing set: %+v", v)
	}
	for _, bad := range []string{`{"name":"Bob"}`, `{"name":"Bob <b>","email":"b@example.org"}`, `{"name":"Bob","email":"b@example.org","sign":true}`} {
		wantStatus(t, e.do("PUT", path, bad), 400)
	}
	wantStatus(t, e.do("PUT", path, `{"name":"Bob","email":"b@example.org"}`), 200)
	e.confirmAgo(reauthWindow + time.Minute)
	wantStatus(t, e.do("POST", path+"/key", ""), 403)
	e.confirmAgo(time.Second)
	body := wantStatus(t, e.do("POST", path+"/key", ""), 200)
	if v := get(body); !strings.HasPrefix(v.PublicKey, "ssh-ed25519 ") || strings.Contains(body, "PRIVATE") {
		t.Fatalf("new key: %s", body)
	}
	if v := get(wantStatus(t, e.do("PUT", path, `{"name":"Bob","email":"b@example.org","sign":true}`), 200)); !v.Sign {
		t.Fatalf("signing: %+v", v)
	}
	if *changed != 3 {
		t.Errorf("running sessions were told %d times, want 3", *changed)
	}

	e.loginAs(e.user("eve", access.RoleGuest))
	if v := get(wantStatus(t, e.do("GET", path, ""), 200)); v.Email != "" || v.PublicKey != "" {
		t.Fatalf("eve sees %+v", v)
	}
	wantStatus(t, e.do("PUT", path, `{"name":"Bob","email":"b@example.org"}`), 409)

	// Nothing of a removed user stays.
	e.loginAs(e.admin())
	e.confirmAgo(time.Second)
	wantStatus(t, e.do("DELETE", "/api/v1/users/"+bob.ID, ""), 200)
	if u := st.UserGit(bob.ID); u.Email != "" || u.PublicKey != "" {
		t.Errorf("left of a removed user: %+v", u)
	}
}
