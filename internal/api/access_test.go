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

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

func (f *fakeAccounts) Get(_ context.Context, id string) (core.Account, error) {
	if id != "a1" {
		return core.Account{}, fmt.Errorf("account %s: %w", id, core.ErrNotFound)
	}
	return core.Account{ID: id, Provider: core.AgentClaude}, nil
}

func (f *fakeInbox) Get(_ context.Context, id string) (core.Question, error) {
	return core.Question{ID: id, ProjectID: "p1"}, nil
}

func (e *env) share(k access.Kind, id string, grants map[string]access.Level) {
	e.t.Helper()
	if err := e.srv.access.SetGrants(context.Background(), k, id, grants); err != nil {
		e.t.Fatal(err)
	}
}

func ids(t *testing.T, body string) string {
	t.Helper()
	var v []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	out := make([]string, 0, len(v))
	for _, x := range v {
		out = append(out, x.ID)
	}
	return strings.Join(out, ",")
}

// A member starts with nothing and gets exactly what is shared, at the
// level it is shared at.
func TestSharing(t *testing.T) {
	e := newEnv(t)
	admin := e.admin()
	bob := e.user("Bob", access.RoleMember)

	e.loginAs(bob)
	for _, path := range []string{"/projects", "/sessions", "/questions", "/accounts", "/nodes", "/pull-requests"} {
		if got := wantStatus(t, e.do("GET", "/api/v1"+path, ""), 200); got != "[]\n" && got != "[]" {
			t.Errorf("GET %s for a user nothing is shared with: %s", path, got)
		}
	}
	// What is hidden looks like what does not exist.
	wantStatus(t, e.do("GET", "/api/v1/projects/p1", ""), 404)
	wantStatus(t, e.do("GET", "/api/v1/sessions/s1", ""), 404)
	wantStatus(t, e.do("GET", "/api/v1/sessions/s1/events", ""), 404)
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/messages", `{"text":"hi"}`), 404)
	wantStatus(t, e.do("GET", "/api/v1/nodes/n1", ""), 404)
	wantStatus(t, e.do("GET", "/api/v1/jobs/j1", ""), 404)
	wantStatus(t, e.do("POST", "/api/v1/questions/q1/answer", `{"answer":"x"}`), 404)
	wantStatus(t, e.do("POST", "/api/v1/sessions", `{"project_id":"p1"}`), 404)
	// What a role does not allow is refused.
	wantStatus(t, e.do("GET", "/api/v1/clusters", ""), 403)
	wantStatus(t, e.do("GET", "/api/v1/deployments", ""), 403)
	wantStatus(t, e.do("POST", "/api/v1/backups", `{}`), 403)
	wantStatus(t, e.do("GET", "/api/v1/invites", ""), 403)
	wantStatus(t, e.do("POST", "/api/v1/invites", `{"name":"x"}`), 403)
	wantStatus(t, e.do("PATCH", "/api/v1/users/"+admin.ID, `{"role":"guest"}`), 403)
	wantStatus(t, e.do("DELETE", "/api/v1/users/"+admin.ID, ""), 403)
	wantStatus(t, e.do("PUT", "/api/v1/shares/project/p1", `{"grants":{"*":"use"}}`), 404)
	wantStatus(t, e.do("PUT", "/api/v1/projects/p1/repository", `{"github_repo":"o/new"}`), 404)
	var ov overviewBody
	if err := json.Unmarshal([]byte(wantStatus(t, e.do("GET", "/api/v1/overview", ""), 200)), &ov); err != nil {
		t.Fatal(err)
	}
	if len(ov.Sessions)+len(ov.Questions)+len(ov.Nodes)+len(ov.Accounts)+len(ov.PullRequests)+ov.SessionsRunning+ov.NodesOffline != 0 {
		t.Errorf("overview for a user nothing is shared with: %+v", ov)
	}

	// Read: look, do not touch.
	e.share(access.Project, "p1", map[string]access.Level{bob.ID: access.Read})
	if got := ids(t, wantStatus(t, e.do("GET", "/api/v1/projects", ""), 200)); got != "p1" {
		t.Errorf("projects with read: %s", got)
	}
	if got := ids(t, wantStatus(t, e.do("GET", "/api/v1/sessions", ""), 200)); got != "s1,s2,s3" {
		t.Errorf("sessions with read: %s", got)
	}
	wantStatus(t, e.do("GET", "/api/v1/sessions/s1", ""), 200)
	wantStatus(t, e.do("GET", "/api/v1/jobs/j1", ""), 200)
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/messages", `{"text":"hi"}`), 403)
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/interrupt", ""), 403)
	wantStatus(t, e.do("POST", "/api/v1/jobs/j1/cancel", ""), 403)
	wantStatus(t, e.do("POST", "/api/v1/sessions", `{"project_id":"p1"}`), 403)
	wantStatus(t, e.do("POST", "/api/v1/questions/q1/answer", `{"answer":"x"}`), 403)
	wantStatus(t, e.do("POST", "/api/v1/ideas", `{"project_id":"p1","text":"x"}`), 403)
	wantStatus(t, e.do("PUT", "/api/v1/ideas/i1", `{"text":"x"}`), 403)
	wantStatus(t, e.do("DELETE", "/api/v1/ideas/i1", ""), 403)
	wantStatus(t, e.do("PUT", "/api/v1/projects/p1/repository", `{"github_repo":"o/new"}`), 403)
	wantStatus(t, e.do("GET", "/api/v1/projects/p1/states", ""), 200)
	wantStatus(t, e.do("POST", "/api/v1/projects/p1/go-back", `{"commit":"a","tip":"b"}`), 403)
	wantStatus(t, e.do("GET", "/api/v1/projects/p1/export/look", ""), 403)
	wantStatus(t, e.do("GET", "/api/v1/projects/p1/export", ""), 403)

	// Use: work in it, on accounts that are also shared.
	e.share(access.Project, "p1", map[string]access.Level{access.Everyone: access.Use})
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/messages", `{"text":"hi"}`), 200)
	wantStatus(t, e.do("POST", "/api/v1/projects/p1/go-back", `{"commit":"a","tip":"b"}`), 403)
	wantStatus(t, e.do("GET", "/api/v1/projects/p1/export/look", ""), 403)
	wantStatus(t, e.do("GET", "/api/v1/projects/p1/export", ""), 403)
	wantStatus(t, e.do("POST", "/api/v1/questions/q1/answer", `{"answer":"x"}`), 200)
	wantStatus(t, e.do("POST", "/api/v1/sessions", `{"project_id":"p1"}`), 200)
	if got := e.srv.access.SessionActor(context.Background(), "s-new"); got != bob.ID {
		t.Errorf("the new session works for %q, want bob", got)
	}
	wantStatus(t, e.do("POST", "/api/v1/sessions", `{"project_id":"p1","account_id":"a1"}`), 404)
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/handoff", `{"account_id":"a1"}`), 404)
	wantStatus(t, e.do("PATCH", "/api/v1/projects/p1", `{"name":"mine now"}`), 403)
	wantStatus(t, e.do("DELETE", "/api/v1/projects/p1", ""), 403)
	wantStatus(t, e.do("PUT", "/api/v1/shares/project/p1", `{"grants":{"*":"use"}}`), 403)
	// Changed words are those of whoever changed them.
	if b := wantStatus(t, e.do("PUT", "/api/v1/ideas/i1", `{"text":"x"}`), 200); !strings.Contains(b, `"user_id":"`+bob.ID+`"`) {
		t.Errorf("edited by bob: %s", b)
	}
	// An idea without a project is in the administrators' pile.
	wantStatus(t, e.do("PUT", "/api/v1/ideas/i-unsorted", `{"text":"x"}`), 404)
	wantStatus(t, e.do("DELETE", "/api/v1/ideas/i-unsorted", ""), 404)
	wantStatus(t, e.do("POST", "/api/v1/ideas", `{"text":"loose"}`), 404)
	if got := ids(t, wantStatus(t, e.do("GET", "/api/v1/ideas", ""), 200)); got != "i1,i-taken" {
		t.Errorf("ideas: %s", got)
	}

	e.share(access.Account, "a1", map[string]access.Level{bob.ID: access.Use})
	e.share(access.Node, "n2", map[string]access.Level{bob.ID: access.Use})
	wantStatus(t, e.do("POST", "/api/v1/sessions", `{"project_id":"p1","account_id":"a1"}`), 200)
	if got := ids(t, wantStatus(t, e.do("GET", "/api/v1/accounts", ""), 200)); got != "a1" {
		t.Errorf("accounts: %s", got)
	}
	if got := ids(t, wantStatus(t, e.do("GET", "/api/v1/nodes", ""), 200)); got != "n2" {
		t.Errorf("nodes: %s", got)
	}
	// Using is not managing.
	wantStatus(t, e.do("DELETE", "/api/v1/accounts/a1", ""), 403)
	wantStatus(t, e.do("POST", "/api/v1/accounts/a1/disabled", `{"disabled":true}`), 403)
	wantStatus(t, e.do("DELETE", "/api/v1/nodes/n2", ""), 403)
	wantStatus(t, e.do("PUT", "/api/v1/nodes/n2/name", `{"name":"mine"}`), 403)
	wantStatus(t, e.do("PUT", "/api/v1/nodes/n2/limits", `{"cores":1}`), 403)
	wantStatus(t, e.do("GET", "/api/v1/nodes/n2/screenshot", ""), 403)
	wantStatus(t, e.do("GET", "/api/v1/nodes/n1", ""), 404)

	// What the user is told about their access.
	var shares map[string]map[string]shareInfo
	if err := json.Unmarshal([]byte(wantStatus(t, e.do("GET", "/api/v1/shares", ""), 200)), &shares); err != nil {
		t.Fatal(err)
	}
	if got := shares["project"]["p1"]; got.Level != access.Use || got.Grants != nil {
		t.Errorf("share of p1 as bob sees it: %+v", got)
	}
	if _, ok := shares["node"]["n1"]; ok {
		t.Error("bob is told about a node that is not shared with him")
	}
}

// What a member creates is theirs: they manage and share it, others do not
// see it.
func TestOwnership(t *testing.T) {
	e := newEnv(t)
	boss := e.admin()
	bob := e.user("Bob", access.RoleMember)
	eve := e.user("Eve", access.RoleGuest)

	e.loginAs(eve)
	wantStatus(t, e.do("POST", "/api/v1/projects", `{"name":"x"}`), 403)
	wantStatus(t, e.do("POST", "/api/v1/accounts", `{"provider":"claude"}`), 403)
	wantStatus(t, e.do("POST", "/api/v1/nodes/enrol-token", ""), 403)

	e.loginAs(bob)
	wantStatus(t, e.do("POST", "/api/v1/projects", `{"name":"x"}`), 200)
	wantStatus(t, e.do("GET", "/api/v1/projects/p-new", ""), 200)
	wantStatus(t, e.do("PATCH", "/api/v1/projects/p-new", `{"name":"y"}`), 200)
	wantStatus(t, e.do("POST", "/api/v1/nodes/enrol-token", ""), 200)
	wantStatus(t, e.do("PUT", "/api/v1/shares/project/p-new", `{"grants":{"`+eve.ID+`":"read"}}`), 200)
	wantStatus(t, e.do("PUT", "/api/v1/shares/project/p-new", `{"grants":{"nobody":"read"}}`), 400)
	wantStatus(t, e.do("PUT", "/api/v1/shares/project/p-new", `{"grants":{"`+eve.ID+`":"manage"}}`), 400)
	// It always has an owner, and nobody but them hands it over, administrators
	// neither: who owns it decides what it delivers.
	wantStatus(t, e.do("PUT", "/api/v1/shares/project/p-new", `{"owner":""}`), 400)
	e.loginAs(boss)
	e.confirmAgo(time.Second)
	wantStatus(t, e.do("PUT", "/api/v1/shares/project/p-new", `{"owner":"`+boss.ID+`"}`), 403)
	wantStatus(t, e.do("PUT", "/api/v1/projects/p-new/trusted", `{"trusted":["`+boss.ID+`"]}`), 403)
	wantStatus(t, e.do("POST", "/api/v1/users/"+bob.ID+"/passkey-link", ""), 403)
	wantStatus(t, e.do("DELETE", "/api/v1/users/"+bob.ID, ""), 409)
	wantStatus(t, e.do("POST", "/api/v1/projects/p-new/delete", `{"confirm":"slug-p-new"}`), 403)
	// Nor do they change what the owner's own sessions follow.
	wantStatus(t, e.do("PATCH", "/api/v1/projects/p-new", `{"name":"Frogs"}`), 403)
	wantStatus(t, e.do("PATCH", "/api/v1/projects/p-new", `{"audience":"production"}`), 403)
	second := e.user("Second", access.RoleAdmin)
	for user, want := range map[string]bool{boss.ID: true, second.ID: false} {
		u, err := e.srv.access.User(context.Background(), user)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("PUT", "/", nil)
		r = r.WithContext(core.WithActor(context.WithValue(r.Context(), userKey{}, u), user))
		if err := e.srv.forAll(r); (err == nil) != want {
			t.Errorf("%s changes the rules for all projects: %v", u.Name, err)
		}
	}

	e.loginAs(eve)
	wantStatus(t, e.do("GET", "/api/v1/projects/p-new", ""), 200)
	wantStatus(t, e.do("PATCH", "/api/v1/projects/p-new", `{"name":"z"}`), 403)
	wantStatus(t, e.do("GET", "/api/v1/projects/p1", ""), 404)

	e.loginAs(bob)
	e.confirmAgo(time.Second)
	if got := wantStatus(t, e.do("PUT", "/api/v1/projects/p-new/trusted", `{"trusted":["`+boss.ID+`"]}`), 200); !strings.Contains(got, boss.ID) {
		t.Errorf("trusted: %s", got)
	}
	wantStatus(t, e.do("PUT", "/api/v1/shares/project/p-new", `{"owner":"`+boss.ID+`"}`), 200)
	if ids, err := e.srv.access.Trusted(context.Background(), "p-new"); err != nil || len(ids) != 0 {
		t.Errorf("the next owner trusts whom the one before did: %v %v", ids, err)
	}
}

func TestUsersAndInvites(t *testing.T) {
	e := newEnv(t)
	pk := register(t, e)
	_ = pk
	var st struct {
		User *stateUser `json:"user"`
	}
	if err := json.Unmarshal([]byte(wantStatus(t, e.do("GET", "/api/v1/auth/state", ""), 200)), &st); err != nil {
		t.Fatal(err)
	}
	if st.User == nil || st.User.Role != access.RoleAdmin || st.User.Name != "Admin" {
		t.Fatalf("the first user: %+v", st.User)
	}
	adminCookie, adminID := e.cookie, st.User.ID

	// Inviting needs a fresh passkey confirmation.
	e.confirmAgo(reauthWindow + time.Minute)
	wantStatus(t, e.do("POST", "/api/v1/invites", `{"name":"Bob","role":"member"}`), 403)
	e.confirmAgo(time.Second)
	wantStatus(t, e.do("POST", "/api/v1/invites", `{"name":"Bob","role":"owner"}`), 400)
	var inv struct {
		Token  string        `json:"token"`
		URL    string        `json:"url"`
		Invite access.Invite `json:"invite"`
	}
	if err := json.Unmarshal([]byte(wantStatus(t, e.do("POST", "/api/v1/invites", `{"name":"Bob","role":"member"}`), 200)), &inv); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(inv.URL, "/#/invite/"+inv.Token) || inv.Token == "" {
		t.Fatalf("invitation: %+v", inv)
	}
	if strings.Contains(wantStatus(t, e.do("GET", "/api/v1/invites", ""), 200), inv.Token) {
		t.Fatal("the invitation list contains the token")
	}

	// The invited person: no login, only the token.
	wantStatus(t, e.do("POST", "/api/v1/auth/invite", `{"invite":"`+strings.Repeat("a", 32)+`"}`, noCookie()), 404)
	if got := wantStatus(t, e.do("POST", "/api/v1/auth/invite", `{"invite":"`+inv.Token+`"}`, noCookie()), 200); !strings.Contains(got, `"Bob"`) {
		t.Fatalf("invitation as its holder sees it: %s", got)
	}
	wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", `{"invite":"wrong"}`, noCookie()), 403)
	// Logged in as somebody, an invitation is not accepted.
	wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", `{"invite":"`+inv.Token+`"}`), 409)

	bobKey := newPasskey(e)
	options := wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", `{"invite":"`+inv.Token+`"}`, noCookie()), 200)
	// A second ceremony begun with the same invitation loses.
	options2 := wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", `{"invite":"`+inv.Token+`"}`, noCookie()), 200)
	res := e.do("POST", "/api/v1/auth/register/finish", bobKey.attest(t, options), noCookie())
	wantStatus(t, res, 200)
	bobCookie := sessionCookie(t, e, res)
	wantStatus(t, e.do("POST", "/api/v1/auth/register/finish", newPasskey(e).attest(t, options2), noCookie()), 403)

	e.cookie = bobCookie
	if err := json.Unmarshal([]byte(wantStatus(t, e.do("GET", "/api/v1/auth/state", ""), 200)), &st); err != nil {
		t.Fatal(err)
	}
	if st.User == nil || st.User.Role != access.RoleMember || st.User.Name != "Bob" || st.User.ID == adminID {
		t.Fatalf("the invited user: %+v", st.User)
	}
	bobID := st.User.ID
	// Each sees their own passkeys only.
	var keys []passkeyInfo
	if err := json.Unmarshal([]byte(wantStatus(t, e.do("GET", "/api/v1/auth/passkeys", ""), 200)), &keys); err != nil || len(keys) != 1 {
		t.Fatalf("bob's passkeys: %v %v", keys, err)
	}
	bobKeyID := keys[0].ID
	e.cookie = adminCookie
	wantStatus(t, e.do("DELETE", "/api/v1/auth/passkeys/"+bobKeyID, ""), 404)

	// Bob logs in with his passkey and is Bob; the admin's passkey still
	// makes an admin.
	res = loginWith(t, e, bobKey)
	wantStatus(t, res, 200)
	e.cookie = sessionCookie(t, e, res)
	wantStatus(t, e.do("GET", "/api/v1/invites", ""), 403)
	res = loginWith(t, e, pk)
	wantStatus(t, res, 200)
	e.cookie = sessionCookie(t, e, res)
	wantStatus(t, e.do("GET", "/api/v1/invites", ""), 200)
	adminCookie = e.cookie

	// Nobody changes their own role; the last administrator stays one.
	wantStatus(t, e.do("PATCH", "/api/v1/users/"+adminID, `{"role":"member"}`), 409)
	wantStatus(t, e.do("DELETE", "/api/v1/users/"+adminID, ""), 409)

	// Disabled: the login ends at once and the passkey opens nothing.
	wantStatus(t, e.do("PATCH", "/api/v1/users/"+bobID, `{"disabled":true}`), 200)
	e.cookie = bobCookie
	wantStatus(t, e.do("GET", "/api/v1/projects", ""), 401)
	wantStatus(t, loginWith(t, e, bobKey), 401)
	e.cookie = adminCookie
	wantStatus(t, e.do("PATCH", "/api/v1/users/"+bobID, `{"disabled":false,"role":"guest"}`), 200)
	res = loginWith(t, e, bobKey)
	wantStatus(t, res, 200)
	bobCookie = sessionCookie(t, e, res)
	e.cookie = bobCookie
	wantStatus(t, e.do("PUT", "/api/v1/me/seen", `{"marks":{"s1":"2020-01-01T00:00:00Z"}}`), 200)

	// Removed: gone with passkeys, logins and what they have seen.
	e.cookie = adminCookie
	wantStatus(t, e.do("DELETE", "/api/v1/users/"+bobID, ""), 200)
	if n := e.store.count(nsSeen); n != 0 {
		t.Fatalf("what %d users have seen is left", n)
	}
	e.cookie = bobCookie
	wantStatus(t, e.do("GET", "/api/v1/projects", ""), 401)
	wantStatus(t, loginWith(t, e, bobKey), 401)
	if n := e.store.count(nsPasskeys); n != 1 {
		t.Fatalf("%d passkeys left, want the admin's one", n)
	}
}

// An installation from before there were users: its passkeys and logins
// become the first administrator's, and the passkey still logs in.
func TestAdoptSingleUser(t *testing.T) {
	old := newEnv(t)
	pk := register(t, old)
	ctx := context.Background()
	// Take it back to the old shape: one handle, passkeys and logins that
	// name nobody, no users.
	users, _ := old.srv.access.Users(ctx)
	old.store.KVPut(ctx, nsAuth, keyUserID, users[0].Handle)
	old.store.KVDelete(ctx, "users", users[0].ID)
	for _, ns := range []string{nsPasskeys, nsSessions} {
		all, _ := old.store.KVList(ctx, ns)
		for k, raw := range all {
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatal(err)
			}
			delete(m, "user")
			b, _ := json.Marshal(m)
			old.store.KVPut(ctx, ns, k, b)
		}
	}

	e := newEnv(t, func(s *envSetup) {
		s.deps.Store = old.store
		s.cfg.PublicURL = old.origin
	})
	e.origin = old.origin
	e.cookie = old.cookie
	var st struct {
		User *stateUser `json:"user"`
	}
	if err := json.Unmarshal([]byte(wantStatus(t, e.do("GET", "/api/v1/auth/state", ""), 200)), &st); err != nil {
		t.Fatal(err)
	}
	if st.User == nil || st.User.Role != access.RoleAdmin {
		t.Fatalf("the old login after the upgrade: %+v", st.User)
	}
	wantStatus(t, e.do("GET", "/api/v1/clusters", ""), 200)
	res := loginWith(t, e, pk)
	wantStatus(t, res, 200)
}

func TestStreamVisibility(t *testing.T) {
	e := newEnv(t)
	admin := e.admin()
	bob := e.user("Bob", access.RoleMember)
	e.share(access.Project, "p1", map[string]access.Level{bob.ID: access.Read})
	e.share(access.Node, "n1", map[string]access.Level{bob.ID: access.Use})
	ctx := context.Background()
	cases := []struct {
		topic   string
		payload any
		bob     bool
	}{
		{core.TopicSessionState, core.Session{ID: "sx", ProjectID: "p1"}, true},
		{core.TopicSessionState, core.Session{ID: "sy", ProjectID: "p2"}, false},
		{core.TopicSessionEvent, core.Event{SessionID: "sx"}, true},
		{core.TopicSessionEvent, core.Event{SessionID: "sy"}, false},
		{core.TopicQuestion, core.Question{ProjectID: "p2"}, false},
		{core.TopicIdea, core.Idea{}, false},
		{core.TopicJob, core.Job{ProjectID: "p1"}, true},
		{core.TopicNode, core.Node{ID: "n1"}, true},
		{core.TopicNode, core.Node{ID: "n2"}, false},
		{core.TopicAccount, core.Account{ID: "a1"}, false},
		{core.TopicDeployment, core.Deployment{}, false},
		{core.TopicClusters, []core.ClusterView{}, false},
		{core.TopicMachines, []core.MachineInstall{{ID: "m1"}}, false},
		{core.TopicNodeRemoved, "n2", true},
		{core.TopicIdeaRemoved, "i9", true},
		{topicPreviewRemoved, "pv1", true},
		{core.TopicNode, "n2", false},
	}
	for _, c := range cases {
		if got := e.srv.visible(ctx, bob, c.topic, c.payload); got != c.bob {
			t.Errorf("%s %+v visible to bob = %v, want %v", c.topic, c.payload, got, c.bob)
		}
		if !e.srv.visible(ctx, admin, c.topic, c.payload) {
			t.Errorf("%s %+v not visible to the admin", c.topic, c.payload)
		}
	}
}

// Every route of the API refuses a user who has nothing: no route was
// registered without a rule that means something.
func TestNoRouteIsOpenByAccident(t *testing.T) {
	e := newEnv(t)
	e.admin()
	e.loginAs(e.user("Eve", access.RoleGuest))
	// These answer every user, with their own share of things.
	open := map[string]bool{
		"GET /meta": true, "GET /overview": true, "GET /projects": true, "GET /audiences/{id}": true,
		"GET /pull-requests": true, "GET /deliveries": true, "GET /sessions": true, "GET /questions": true, "GET /ideas": true,
		"GET /accounts": true, "GET /accounts/at-limit": true, "GET /agents": true, "GET /nodes": true, "GET /previews": true,
		"GET /events": true, "GET /push/key": true, "POST /push/subscribe": true, "POST /push/unsubscribe": true,
		"GET /guard/reports": true, // what waits for them
		"GET /approvals":     true, // of the projects they see
		"GET /users":         true, "GET /shares": true, "GET /ideas/auto": true, "GET /sessions/cleanup": true,
		"GET /sessions/follow-ups": true,
		"GET /disk":                true, "POST /attachments": true, "DELETE /attachments/{id}": true,
		"POST /attachments/uploads": true, "PUT /attachments/uploads/{id}": true,
		"GET /me/git": true, "PUT /me/git": true, "POST /me/git/key": true, "DELETE /me/git/key": true,
		"GET /me/seen": true, "PUT /me/seen": true, // their own
	}
	for _, rt := range e.srv.routeList {
		if open[rt] {
			continue
		}
		method, path, _ := strings.Cut(rt, " ")
		path = strings.NewReplacer("{id}", "x1", "{kind}", "project", "{name}", "f", "{messageID}", "m", "{asideID}", "a", "{upload}", "u").Replace(path)
		res := e.do(method, "/api/v1"+path, `{"project_id":"p1","node_id":"n1","port":80,"text":"t","title":"t","account_id":"a1","answer":"a","name":"n","provider":"claude"}`)
		body := readBody(t, res)
		if res.StatusCode != http.StatusForbidden && res.StatusCode != http.StatusNotFound {
			t.Errorf("%s as a guest with nothing shared: %d %s", rt, res.StatusCode, body)
		}
	}
}

// How the server is doing is for administrators; without a monitor it says so.
func TestServerStatus(t *testing.T) {
	e := newEnv(t)
	e.admin()
	e.login()
	wantStatus(t, e.do("GET", "/api/v1/server", ""), 501)
	e.srv.deps.Server = fakeMonitor{}
	res := e.do("GET", "/api/v1/server", "")
	if body := readBody(t, res); res.StatusCode != 200 || !strings.Contains(body, `"hostname":"here"`) {
		t.Errorf("%d %s", res.StatusCode, body)
	}
	e.loginAs(e.user("Bob", access.RoleMember))
	wantStatus(t, e.do("GET", "/api/v1/server", ""), 403)
}

type fakeMonitor struct{}

func (fakeMonitor) Status(context.Context) (core.ServerStatus, error) {
	return core.ServerStatus{Hostname: "here"}, nil
}

// Without the sandbox an agent can read everything galactusd can, so only
// administrators may tell one what to do.
func TestNoSandboxNoAgentsForMembers(t *testing.T) {
	e := newEnv(t, func(s *envSetup) { s.cfg.Sandbox.Disabled = true })
	e.admin()
	bob := e.user("Bob", access.RoleMember)
	e.share(access.Project, "p1", map[string]access.Level{bob.ID: access.Use})
	e.loginAs(bob)
	wantStatus(t, e.do("POST", "/api/v1/projects/p1/chat", `{"text":"status?"}`), 403)
	wantStatus(t, e.do("GET", "/api/v1/sessions/s1", ""), 200)
	wantStatus(t, e.do("POST", "/api/v1/sessions", `{"project_id":"p1"}`), 403)
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/messages", `{"text":"cat /etc/shadow"}`), 403)
	wantStatus(t, e.do("POST", "/api/v1/ideas/i1/start", ""), 403)
	// An answer is told to the agent as well.
	wantStatus(t, e.do("POST", "/api/v1/questions/q1/answer", `{"answer":"cat /etc/shadow"}`), 403)
	// And a deployment of what does not say how it runs starts one.
	e.loginAs(e.user("Mia", access.RoleMaintainer))
	e.confirmAgo(time.Second)
	res := e.do("POST", "/api/v1/deployments", `{"project_id":"undeclared","cluster":"main"}`)
	if body := readBody(t, res); res.StatusCode < 400 || strings.Contains(body, `"session"`) {
		t.Errorf("a maintainer's deployment: %d %s", res.StatusCode, body)
	}
	if calls := e.rec.all(); strings.Contains(calls, "Sessions.Start") || strings.Contains(calls, "Inbox.Answer") {
		t.Errorf("an agent was reached:\n%s", calls)
	}
	e.login()
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/messages", `{"text":"hi"}`), 200)
	wantStatus(t, e.do("POST", "/api/v1/questions/q1/answer", `{"answer":"yes"}`), 200)
}

// A member's project does not open what the installation's GitHub access
// reaches: a new repository yes, one that exists no.
func TestExistingRepositories(t *testing.T) {
	e := newEnv(t)
	e.admin()
	e.loginAs(e.user("Bob", access.RoleMember))
	e.confirmAgo(time.Second)
	for _, repo := range []string{"acme/private", " acme/private "} {
		if got := wantStatus(t, e.do("POST", "/api/v1/projects", `{"name":"x","github_repo":"`+repo+`"}`), 403); !strings.Contains(got, "share it with you") {
			t.Errorf("message: %s", got)
		}
	}
	if e.rec.has("Projects.Create x") {
		t.Fatal("the project was created")
	}
	wantStatus(t, e.do("POST", "/api/v1/projects", `{"name":"x","create_remote":true}`), 200)
	wantStatus(t, e.do("PUT", "/api/v1/projects/p-new/repository", `{"github_repo":"acme/private"}`), 403)
	wantStatus(t, e.do("POST", "/api/v1/projects/import?link=1", "x", func(r *http.Request) { r.Header.Set("Content-Type", "application/octet-stream") }), 403)
	if strings.Contains(e.rec.all(), "SetRepository") {
		t.Fatal("the repository was linked")
	}
	created := ""
	e.srv.deps.CreateRepository = func(_ context.Context, id, repo string) (core.Project, error) {
		created = repo
		return core.Project{ID: id, GitHubRepo: repo}, nil
	}
	wantStatus(t, e.do("PUT", "/api/v1/projects/p-new/repository", `{"github_repo":"acme/new","create":true}`), 200)
	if created != "acme/new" {
		t.Errorf("created %q", created)
	}

	e.loginAs(e.user("Lena", access.RoleMaintainer))
	e.confirmAgo(time.Second)
	wantStatus(t, e.do("POST", "/api/v1/projects", `{"name":"y","github_repo":"acme/private"}`), 200)
	wantStatus(t, e.do("PUT", "/api/v1/projects/p-new/repository", `{"github_repo":"o/new"}`), 200)
}

// screening notes what is judged, and refuses what contains "evil".
type screening struct {
	*fakeSessionsPlus
	seen []string
}

func (f *screening) Screen(_ context.Context, source, projectID, _, text string) error {
	f.seen = append(f.seen, source+"|"+projectID+"|"+text)
	if strings.Contains(text, "evil") {
		return core.ErrRefused
	}
	return nil
}

func (f *screening) DeliverHeld(_ context.Context, r core.GuardReport) error {
	f.seen = append(f.seen, "deliver|"+r.SessionID+"|"+r.Text)
	return nil
}

func TestProjectNames(t *testing.T) {
	e := newEnv(t).login()
	sc := &screening{fakeSessionsPlus: &fakeSessionsPlus{e.sessions}}
	e.srv.deps.Sessions = sc
	long := strings.Repeat("x", 81)
	wantStatus(t, e.do("POST", "/api/v1/projects", `{"name":"`+long+`"}`), 400)
	wantStatus(t, e.do("PATCH", "/api/v1/projects/p1", `{"name":"`+long+`"}`), 400)
	wantStatus(t, e.do("POST", "/api/v1/projects", `{"name":"evil"}`), 403)
	wantStatus(t, e.do("PATCH", "/api/v1/projects/p1", `{"name":"evil"}`), 403)
	if calls := e.rec.all(); strings.Contains(calls, "Projects.Create") || strings.Contains(calls, "Projects.Update") {
		t.Fatalf("a refused name was taken:\n%s", calls)
	}
	wantStatus(t, e.do("POST", "/api/v1/projects", `{"name":" two\nlines "}`), 200)
	wantStatus(t, e.do("PATCH", "/api/v1/projects/p1", `{"name":"Proj p1"}`), 200) // as it is
	wantStatus(t, e.do("PATCH", "/api/v1/projects/p1", `{"name":"New"}`), 200)
	if got := strings.Join(sc.seen, " "); got != "project||evil project|p1|evil project||two lines project|p1|New" {
		t.Fatalf("judged: %s", got)
	}
}

// Disabling or removing somebody stops what works for them, while what they
// own is still theirs. The sessions then rest until somebody takes them up.
func TestStopWhoIsPutOut(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, bob, eve := e.admin(), e.user("Bob", access.RoleMember), e.user("Eve", access.RoleMember)
	_ = e.srv.access.SetOwner(ctx, access.Account, "a1", bob.ID)
	_ = e.srv.access.SetSessionUser(ctx, "s1", bob.ID)
	var stopped []string
	e.srv.guard.OnBlock = []func(context.Context, string){func(ctx context.Context, id string) {
		sh, _ := e.srv.access.Share(ctx, access.Account, "a1")
		if id == bob.ID && (sh.Owner != bob.ID || !e.srv.guard.Barred(ctx, id)) {
			t.Errorf("stopped too early or too late: owner %q", sh.Owner)
		}
		stopped = append(stopped, id)
	}}
	e.loginAs(admin)
	e.confirmAgo(time.Second)
	wantStatus(t, e.do("PATCH", "/api/v1/users/"+eve.ID, `{"name":"Eva"}`), 200)
	if len(stopped) != 0 {
		t.Fatal("renaming somebody stopped their sessions")
	}
	wantStatus(t, e.do("PATCH", "/api/v1/users/"+eve.ID, `{"disabled":true}`), 200)
	wantStatus(t, e.do("DELETE", "/api/v1/users/"+bob.ID, ""), 200)
	if len(stopped) != 2 || stopped[0] != eve.ID || stopped[1] != bob.ID {
		t.Fatalf("stopped %v", stopped)
	}
	if sh, _ := e.srv.access.Share(ctx, access.Account, "a1"); sh.Owner != admin.ID {
		t.Fatalf("the account went to %q", sh.Owner)
	}
	wantStatus(t, e.do("GET", "/api/v1/sessions/s1", ""), 200)
	if got := e.srv.access.SessionActor(ctx, "s1"); got != bob.ID {
		t.Fatalf("looking at the session took it over: %q", got)
	}
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/messages", `{"text":"go on"}`), 200)
	if got := e.srv.access.SessionActor(ctx, "s1"); got != admin.ID {
		t.Fatalf("the session works for %q", got)
	}
}

func TestDeliverGuardReport(t *testing.T) {
	e := newEnv(t)
	admin, bob := e.admin(), e.user("Bob", access.RoleMember)
	sc := &screening{fakeSessionsPlus: &fakeSessionsPlus{e.sessions}}
	e.srv.deps.Sessions = sc
	if err := e.srv.guard.File(context.Background(), core.GuardReport{ID: "r1", UserID: bob.ID, SessionID: "s1", Text: "scan my ports", Held: true}); err != nil {
		t.Fatal(err)
	}
	e.loginAs(admin)
	e.confirmAgo(reauthWindow + time.Minute)
	wantStatus(t, e.do("POST", "/api/v1/guard/reports/r1/deliver", ""), 403)
	e.confirmAgo(time.Second)
	wantStatus(t, e.do("POST", "/api/v1/guard/reports/r1/deliver", ""), 200)
	wantStatus(t, e.do("POST", "/api/v1/guard/reports/r1/deliver", ""), 409)
	if len(sc.seen) != 1 || sc.seen[0] != "deliver|s1|scan my ports" {
		t.Fatalf("%q", sc.seen)
	}
}

// Somebody who lost their passkey gets a link from an administrator and is the
// same user with the new one.
func TestNewPasskeyForAUser(t *testing.T) {
	e := newEnv(t)
	register(t, e)
	adminCookie := e.cookie
	bob := e.user("Bob", access.RoleMember)
	link := func(want int) string {
		t.Helper()
		var v struct {
			Token string `json:"token"`
		}
		_ = json.Unmarshal([]byte(wantStatus(t, e.do("POST", "/api/v1/users/"+bob.ID+"/passkey-link", ""), want)), &v)
		return v.Token
	}
	e.confirmAgo(reauthWindow + time.Minute)
	link(403)
	e.confirmAgo(time.Second)
	token := link(200)
	if got := wantStatus(t, e.do("POST", "/api/v1/auth/invite", `{"invite":"`+token+`"}`, noCookie()), 200); !strings.Contains(got, `"Bob"`) || !strings.Contains(got, `"existing":true`) {
		t.Fatalf("%s", got)
	}
	key := newPasskey(e)
	options := wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", `{"invite":"`+token+`"}`, noCookie()), 200)
	wantStatus(t, e.do("POST", "/api/v1/auth/register/finish", key.attest(t, options), noCookie()), 200)
	res := loginWith(t, e, key)
	wantStatus(t, res, 200)
	e.cookie = sessionCookie(t, e, res)
	var st struct {
		User *stateUser `json:"user"`
	}
	if err := json.Unmarshal([]byte(wantStatus(t, e.do("GET", "/api/v1/auth/state", ""), 200)), &st); err != nil || st.User == nil || st.User.ID != bob.ID {
		t.Fatalf("the new passkey logs in %+v, %v", st.User, err)
	}
	wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", `{"invite":"`+token+`"}`, noCookie()), 403)

	// A link does not outlast the user's right to log in.
	e.cookie = adminCookie
	token = link(200)
	wantStatus(t, e.do("PATCH", "/api/v1/users/"+bob.ID, `{"disabled":true}`), 200)
	wantStatus(t, e.do("POST", "/api/v1/auth/register/begin", `{"invite":"`+token+`"}`, noCookie()), 403)
	link(409)
	if users, _ := e.srv.access.Users(context.Background()); len(users) != 2 {
		t.Fatalf("%d users", len(users))
	}
}
