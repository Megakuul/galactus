package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/settings"
)

// fakeApps is GitHub for apps: the key "good" is right.
type fakeApps struct {
	st        *settings.Store
	installed []core.GitHubInstallation
	down      bool
	refreshed int
}

func (f *fakeApps) ask(key string) (core.GitHubApp, error) {
	switch {
	case f.down:
		return core.GitHubApp{}, errors.New("no route to GitHub")
	case key != "good":
		return core.GitHubApp{}, fmt.Errorf("%w: GitHub did not accept it", core.ErrInvalid)
	}
	return core.GitHubApp{AppID: "1", URL: "https://github.test/apps/g", Installations: f.installed}, nil
}

func (f *fakeApps) AddGitHubApp(_ context.Context, _, key string) (core.GitHubAccount, error) {
	app, err := f.ask(key)
	if err != nil {
		return core.GitHubAccount{}, err
	}
	return f.st.AddGitHubApp("g", key, app)
}

func (f *fakeApps) SetGitHubAppKey(_ context.Context, id, key string) error {
	if _, err := f.ask(key); err != nil {
		return err
	}
	return f.st.SetGitHubAppKey(id, key)
}

func (f *fakeApps) RefreshGitHubApp(_ context.Context, id string) (core.GitHubAccount, error) {
	f.refreshed++
	app, err := f.ask("good")
	if err != nil {
		return core.GitHubAccount{}, err
	}
	return f.st.UpdateGitHubApp(id, "g", app)
}

func TestGitHubAppRoutes(t *testing.T) {
	e, st, _ := gitEnv(t)
	apps := &fakeApps{st: st, installed: []core.GitHubInstallation{}}
	in := e.srv.deps.Integrations
	in.Apps = apps
	owner := ""
	in.Identity = func() (string, string, string) { return owner, "", "" }
	in.SetOwner = func(o string) error { owner = o; return nil }
	e.login()
	path := integPath + "/github/accounts"
	const good = `{"app_id":"1","private_key":"good"}`
	e.confirmAgo(reauthWindow + time.Minute)
	wantStatus(t, e.do("POST", path, good), 403)
	e.confirmAgo(time.Second)
	for _, bad := range []string{`{"app_id":"1"}`, `{"private_key":"good"}`, `{"app_id":"1","private_key":"SECRET-wrong"}`, `{"app_id":"1","private_key":"good","owners":["acme"]}`} {
		if body := wantStatus(t, e.do("POST", path, bad), 400); strings.Contains(body, "SECRET") {
			t.Errorf("the refusal repeats the key: %s", body)
		}
	}
	e.srv.integ.limit = newIntegLimiter(e.srv.now)
	e.confirmAgo(time.Second)
	apps.down = true
	wantStatus(t, e.do("POST", path, good), 502)
	apps.down = false

	// Installed nowhere: stored, but nothing is connected yet.
	v := decodeInteg(t, wantStatus(t, e.do("POST", path, good), 200))
	if len(v.GitHub.Accounts) != 1 || v.GitHub.Accounts[0].App == nil {
		t.Fatalf("after adding: %+v", v.GitHub)
	}
	id := v.GitHub.Accounts[0].ID
	if meta := wantStatus(t, e.do("GET", "/api/v1/meta", ""), 200); !strings.Contains(meta, `"github_configured":false`) {
		t.Errorf("meta: %s", meta)
	}
	// The answer is remembered until it is asked for.
	apps.installed = []core.GitHubInstallation{{ID: 1, Owner: "ada", Personal: true}, {ID: 2, Owner: "acme"}}
	if e.do("GET", integPath, ""); apps.refreshed != 0 {
		t.Errorf("asked %d times", apps.refreshed)
	}
	v = decodeInteg(t, wantStatus(t, e.do("PUT", path+"/"+id, `{}`), 200))
	if got := strings.Join(v.GitHub.Accounts[0].Owners, ","); got != "ada,acme" || apps.refreshed != 1 {
		t.Fatalf("owners %q after %d questions", got, apps.refreshed)
	}
	meta := wantStatus(t, e.do("GET", "/api/v1/meta", ""), 200)
	if !strings.Contains(meta, `"github_configured":true`) || !strings.Contains(meta, `"github_owners":["acme"]`) {
		t.Errorf("meta: %s", meta)
	}
	wantStatus(t, e.do("PUT", path+"/"+id, `{"owners":["x"]}`), 400)
	wantStatus(t, e.do("PUT", path+"/"+id, `{"private_key":"wrong"}`), 400)
	body := wantStatus(t, e.do("PUT", path+"/"+id, `{"private_key":"good"}`), 200)
	if strings.Contains(body, "good") {
		t.Errorf("the key is returned: %s", body)
	}
	wantStatus(t, e.do("DELETE", path+"/"+id, ""), 200)

	// The first app gives new repositories their owner.
	e.srv.integ.limit = newIntegLimiter(e.srv.now)
	e.confirmAgo(time.Second)
	wantStatus(t, e.do("POST", path, good), 200)
	if owner != "acme" {
		t.Errorf("owner of new repositories: %q", owner)
	}
	e.loginAs(e.user("bob", access.RoleMember))
	wantStatus(t, e.do("POST", path, good), 403)
}
