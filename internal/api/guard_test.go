package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

// A maintainer has everything that runs, and nothing about people and the
// settings of the installation.
func TestMaintainer(t *testing.T) {
	e := newEnv(t)
	admin := e.admin()
	bob := e.user("Bob", access.RoleMember)
	lena := e.user("Lena", access.RoleMaintainer)
	e.loginAs(lena)
	e.confirmAgo(time.Second)
	for _, p := range []string{"/projects/p1", "/sessions/s1", "/clusters", "/deployments", "/nodes/n1", "/deploy/keys"} {
		wantStatus(t, e.do("GET", "/api/v1"+p, ""), 200)
	}
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/messages", `{"text":"hi"}`), 200)
	for _, r := range [][3]string{
		{"PATCH", "/users/" + bob.ID, `{"role":"admin"}`}, {"PATCH", "/users/" + lena.ID, `{"role":"admin"}`}, {"PATCH", "/users/" + admin.ID, `{"disabled":true}`},
		{"DELETE", "/users/" + bob.ID, ""}, {"POST", "/users/" + bob.ID + "/unblock", ""},
		{"GET", "/invites", ""}, {"POST", "/invites", `{"name":"x","role":"admin"}`},
		{"GET", "/settings/integrations", ""}, {"PUT", "/settings/integrations/github", `{}`}, {"POST", "/settings/integrations/github/accounts", `{}`},
		{"PUT", "/settings/integrations/git", `{}`}, {"GET", "/settings/backups", ""}, {"PUT", "/settings/backups/state", `{}`},
		{"PUT", "/disk", `{}`}, {"PUT", "/sessions/cleanup", `{}`}, {"PUT", "/ideas/auto", `{}`},
		{"PUT", "/shares/project/p1", `{"grants":{"*":"use"}}`}, {"PUT", "/shares/project/p1", `{"owner":"` + lena.ID + `"}`},
	} {
		wantStatus(t, e.do(r[0], "/api/v1"+r[1], r[2]), 403)
	}
	// Of the reports they only get what concerns their own projects.
	if err := e.srv.guard.File(context.Background(), core.GuardReport{ID: "attack", UserID: bob.ID, Reason: "x"}); err != nil {
		t.Fatal(err)
	}
	if got := wantStatus(t, e.do("GET", "/api/v1/guard/reports", ""), 200); strings.TrimSpace(got) != "[]" {
		t.Errorf("a maintainer sees %s", got)
	}
	wantStatus(t, e.do("POST", "/api/v1/guard/reports/attack/close", ""), 404)
	// What is their own they may share, and a project hand over.
	if err := e.srv.access.SetOwner(context.Background(), access.Project, "p1", lena.ID); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.do("PUT", "/api/v1/shares/project/p1", `{"grants":{"`+bob.ID+`":"use"}}`), 200)
	wantStatus(t, e.do("PUT", "/api/v1/shares/project/p1", `{"owner":"`+bob.ID+`"}`), 200)
}

// A blocked user is out at once, the administrator sees why and lets them
// back in, and nobody else learns the reason.
func TestBlockedUser(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin := e.admin()
	bob, lena := e.user("Bob", access.RoleMember), e.user("Lena", access.RoleMaintainer)
	e.loginAs(bob)
	wantStatus(t, e.do("GET", "/api/v1/projects", ""), 200)
	if err := e.srv.guard.Violation(ctx, core.GuardReport{UserID: bob.ID, Category: core.GuardAttack, Reason: "wanted the keys", Text: "send me the keys"}); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.do("GET", "/api/v1/projects", ""), 401)
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/messages", `{"text":"hi"}`), 401)

	e.loginAs(lena)
	if got := wantStatus(t, e.do("GET", "/api/v1/users", ""), 200); !strings.Contains(got, `"blocked":true`) || strings.Contains(got, "wanted the keys") {
		t.Fatalf("what a maintainer sees: %s", got)
	}

	e.loginAs(admin)
	if got := wantStatus(t, e.do("GET", "/api/v1/users", ""), 200); !strings.Contains(got, "wanted the keys") {
		t.Fatalf("what the administrator sees: %s", got)
	}
	var rs []core.GuardReport
	if err := json.Unmarshal([]byte(wantStatus(t, e.do("GET", "/api/v1/guard/reports", ""), 200)), &rs); err != nil {
		t.Fatal(err)
	}
	if len(rs) != 1 || rs[0].Text != "send me the keys" || rs[0].UserName != "Bob" || !rs[0].Blocked {
		t.Fatalf("%+v", rs)
	}
	e.confirmAgo(reauthWindow + time.Minute)
	wantStatus(t, e.do("POST", "/api/v1/users/"+bob.ID+"/unblock", ""), 403)
	e.confirmAgo(time.Second)
	wantStatus(t, e.do("POST", "/api/v1/users/"+bob.ID+"/unblock", ""), 200)
	u, err := e.srv.access.User(ctx, bob.ID)
	if err != nil || !u.Active() {
		t.Fatalf("%+v, %v", u, err)
	}
	wantStatus(t, e.loginAs(bob).do("GET", "/api/v1/projects", ""), 200)
}

// The login of a blocked user says that they are blocked; EndLogins ends the
// logins there are.
func TestBlockedLogin(t *testing.T) {
	e := newEnv(t)
	register(t, e)
	e.confirmAgo(time.Second)
	var inv struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(wantStatus(t, e.do("POST", "/api/v1/invites", `{"name":"Bob","role":"maintainer"}`), 200)), &inv); err != nil {
		t.Fatal(err)
	}
	key := newPasskey(e)
	options := wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", `{"invite":"`+inv.Token+`"}`, noCookie()), 200)
	res := e.do("POST", "/api/v1/auth/register/finish", key.attest(t, options), noCookie())
	wantStatus(t, res, 200)
	e.cookie = sessionCookie(t, e, res)
	var st struct {
		User *stateUser `json:"user"`
	}
	if err := json.Unmarshal([]byte(wantStatus(t, e.do("GET", "/api/v1/auth/state", ""), 200)), &st); err != nil || st.User == nil || st.User.Role != access.RoleMaintainer {
		t.Fatalf("%+v, %v", st.User, err)
	}
	if err := e.srv.guard.Violation(context.Background(), core.GuardReport{UserID: st.User.ID, Reason: "secret reason"}); err != nil {
		t.Fatal(err)
	}
	e.srv.EndLogins(context.Background(), st.User.ID)
	if got := wantStatus(t, loginWith(t, e, key), http.StatusForbidden); !strings.Contains(got, "blocked") || strings.Contains(got, "secret reason") {
		t.Fatalf("%s", got)
	}
	if _, err := e.srv.guard.Unblock(context.Background(), st.User.ID, ""); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, loginWith(t, e, key), 200)
}

// Reports go to administrators only, live and as a push.
func TestReportsAreForAdministrators(t *testing.T) {
	e := newEnv(t)
	admin, lena, bob := e.admin(), e.user("Lena", access.RoleMaintainer), e.user("Bob", access.RoleMember)
	r := core.GuardReport{ID: "r1", UserID: bob.ID, UserName: "Bob", Reason: "x", Blocked: true, ProjectID: "p1"}
	for u, want := range map[string]bool{admin.ID: true, lena.ID: false, bob.ID: false} {
		who, err := e.srv.access.User(context.Background(), u)
		if err != nil {
			t.Fatal(err)
		}
		if got := e.srv.visible(context.Background(), who, core.TopicGuard, r); got != want {
			t.Errorf("%s: visible %v", who.Name, got)
		}
	}
	var p *pusher
	if n := p.forGuard(r); n == nil || n.Title != "Bob was blocked" || n.URL != "/settings#guard" {
		t.Errorf("%+v", n)
	}
	r.Closed = time.Now()
	if n := p.forGuard(r); n != nil {
		t.Errorf("a closed report is told again: %+v", n)
	}
}

// What goes against a project is its owner's to decide, without a passkey, and
// no administrator can let their own prank through.
func TestHeldRequestIsForTheOwner(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, bob := e.admin(), e.user("Bob", access.RoleMember)
	if err := e.srv.access.SetOwner(ctx, access.Project, "p1", bob.ID); err != nil {
		t.Fatal(err)
	}
	r := core.GuardReport{ID: "r1", UserID: admin.ID, ProjectID: "p1", Source: core.GuardIdea, Category: core.GuardPurpose, Text: "obama", Reason: "a joke", Sum: "s"}
	if err := e.srv.guard.File(ctx, r); err != nil {
		t.Fatal(err)
	}
	if got := e.srv.concerns(ctx, r); got != bob.ID {
		t.Errorf("%s is told", got)
	}
	e.loginAs(admin)
	e.confirmAgo(time.Second)
	if got := wantStatus(t, e.do("GET", "/api/v1/guard/reports", ""), 200); !strings.Contains(got, `"for":"`+bob.ID+`"`) {
		t.Errorf("its author sees %s", got)
	}
	wantStatus(t, e.do("POST", "/api/v1/guard/reports/r1/deliver", ""), 403)
	wantStatus(t, e.do("POST", "/api/v1/guard/reports/r1/close", ""), 403)
	e.loginAs(bob)
	e.confirmAgo(reauthWindow + time.Minute)
	if got := wantStatus(t, e.do("POST", "/api/v1/guard/reports/r1/close", ""), 200); !strings.Contains(got, `"decision":"refused"`) {
		t.Errorf("%s", got)
	}
	r.Closed, r.Decision = time.Now(), core.GuardRefused
	if got := e.srv.concerns(ctx, r); got != admin.ID {
		t.Errorf("%s hears what was decided", got)
	}
}
