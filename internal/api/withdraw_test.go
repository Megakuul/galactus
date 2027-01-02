package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// What was opened while it was allowed must not outlast the permission, and
// must not end for anybody who still has it.

func (e *env) setRole(u access.User, body string) {
	e.t.Helper()
	mine := e.cookie
	defer func() { e.cookie = mine }()
	e.login().confirmAgo(time.Second)
	wantStatus(e.t, e.do("PATCH", "/api/v1/users/"+u.ID, body), 200)
}

func (e *env) putShare(kind, id, body string) {
	e.t.Helper()
	mine := e.cookie
	defer func() { e.cookie = mine }()
	e.login().confirmAgo(time.Second)
	wantStatus(e.t, e.do("PUT", "/api/v1/shares/"+kind+"/"+id, body), 200)
}

// handOver is what the owner of a project, whoever that is, can do alone.
func (e *env) handOver(project, owner, grants string) {
	e.t.Helper()
	var next map[string]access.Level
	if err := json.Unmarshal([]byte(grants), &next); err != nil {
		e.t.Fatal(err)
	}
	if err := e.srv.access.SetShare(context.Background(), access.Project, project, &owner, next); err != nil {
		e.t.Fatal(err)
	}
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	case <-time.After(100 * time.Millisecond):
		return false
	}
}

func TestLowerRoleEndsWhatIsOpen(t *testing.T) {
	for _, c := range []struct {
		from  access.Role
		patch string
		ends  bool
	}{
		{access.RoleAdmin, `{"role":"member"}`, true},
		{access.RoleMaintainer, `{"role":"member"}`, true},
		{access.RoleMember, `{"role":"guest"}`, true},
		{access.RoleMember, `{"role":"maintainer"}`, false},
		{access.RoleMaintainer, `{"role":"admin"}`, false},
		{access.RoleMember, `{"role":"member"}`, false},
		{access.RoleMember, `{"name":"Bobby"}`, false},
	} {
		t.Run(string(c.from)+c.patch, func(t *testing.T) {
			e := newEnv(t)
			e.admin()
			bob, eve := e.user("Bob", c.from), e.user("Eve", access.RoleMember)
			e.share(access.Project, "p1", map[string]access.Level{bob.ID: access.Use, eve.ID: access.Use})

			e.loginAs(eve)
			dialWS(t, e, "/api/v1/sessions/s1/terminal")
			hers := e.sessions.lastTerm()
			e.loginAs(bob)
			conn := dialWS(t, e, "/api/v1/sessions/s1/terminal")
			his := e.sessions.lastTerm()
			res, _ := openSSE(t, e, "")
			events, comments := readSSE(res.Body)
			recv(t, comments, "opening comment")

			e.setRole(bob, c.patch)

			if c.ends {
				waitClosed(t, his.closed, "the end of the terminal")
				if !socketClosed(conn) {
					t.Error("the socket is still open")
				}
				select {
				case _, ok := <-events:
					if ok {
						t.Error("an event after the role was lowered")
					}
				case <-time.After(5 * time.Second):
					t.Error("the event stream is still open")
				}
				wantStatus(t, e.do("GET", "/api/v1/projects", ""), 401)
			} else {
				if isClosed(his.closed) {
					t.Error("the terminal was closed")
				}
				e.bus.Publish(core.TopicSessionState, core.Session{ID: "s1", ProjectID: "p1"})
				recv(t, events, "an event after the change")
				wantStatus(t, e.do("GET", "/api/v1/projects", ""), 200)
			}
			if isClosed(hers.closed) {
				t.Error("somebody else's terminal was closed")
			}
		})
	}
}

// The stream that stays open shows what the user may see now.
func TestStreamFollowsRoleAndShares(t *testing.T) {
	e := newEnv(t)
	e.admin()
	bob := e.user("Bob", access.RoleMember)
	e.share(access.Project, "p1", map[string]access.Level{bob.ID: access.Read})
	e.loginAs(bob)
	res, _ := openSSE(t, e, "")
	events, comments := readSSE(res.Body)
	recv(t, comments, "opening comment")
	say := func(session, project string) {
		e.bus.Publish(core.TopicSessionState, core.Session{ID: session, ProjectID: project})
	}
	next := func(want string) {
		t.Helper()
		if ev := recv(t, events, want); !strings.Contains(ev.data, `"`+want+`"`) {
			t.Fatalf("got %q, want the session %s", ev.data, want)
		}
	}
	say("a", "p1")
	next("a")
	e.share(access.Project, "p1", nil)
	say("b", "p1")
	e.setRole(bob, `{"role":"admin"}`)
	say("c", "p1")
	next("c")
}

func TestLessSharingEndsTerminals(t *testing.T) {
	e := newEnv(t)
	admin := e.admin()
	bob, eve := e.user("Bob", access.RoleMember), e.user("Eve", access.RoleMember)
	open := func(u access.User, path string) *fakeTerm {
		t.Helper()
		e.loginAs(u)
		dialWS(t, e, path)
		return e.sessions.lastTerm()
	}
	const terminal = "/api/v1/sessions/s1/terminal"
	both := `{"grants":{"` + bob.ID + `":"use","` + eve.ID + `":"use"}}`
	for name, change := range map[string]string{
		"withdrawn": `{"grants":{"` + eve.ID + `":"use"}}`,
		"lowered":   `{"grants":{"` + bob.ID + `":"read","` + eve.ID + `":"use"}}`,
	} {
		e.putShare("project", "p1", both)
		his, hers := open(bob, terminal), open(eve, terminal)
		e.putShare("project", "p1", both)
		if isClosed(his.closed) {
			t.Fatalf("%s: a change that took nothing closed the terminal", name)
		}
		e.putShare("project", "p1", change)
		waitClosed(t, his.closed, name+": the end of the terminal")
		if isClosed(hers.closed) {
			t.Fatalf("%s: the other user's terminal was closed", name)
		}
	}

	// Another owner. The one before keeps what they are given with it.
	for _, keeps := range []bool{false, true} {
		e.handOver("p1", bob.ID, `{}`)
		his := open(bob, terminal)
		grants := "{}"
		if keeps {
			grants = `{"` + bob.ID + `":"use"}`
		}
		e.handOver("p1", admin.ID, grants)
		if keeps {
			if isClosed(his.closed) {
				t.Fatal("an owner who kept a share lost their terminal")
			}
			continue
		}
		waitClosed(t, his.closed, "the end of the former owner's terminal")
	}
}

type held struct {
	cookie *http.Cookie
	conn   *websocket.Conn
}

func TestLessAccessEndsPreviews(t *testing.T) {
	x := newE2E(t)
	admin := x.admin()
	bob, eve := x.user("Bob", access.RoleMember), x.user("Eve", access.RoleMember)
	grants := func(ids ...string) string {
		m := map[string]string{}
		for _, id := range ids {
			m[id] = "read"
		}
		raw, _ := json.Marshal(m)
		return string(raw)
	}
	app := x.create(3000)
	x.nodes.app(t, proto.ScreenPort, "S")
	screen, err := x.svc.Create(context.Background(), core.Preview{NodeID: "n1", Port: proto.ScreenPort})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name          string
		p             core.Preview
		before, after func()
		eve           bool // has access too, and keeps it
	}{
		{"share withdrawn", app,
			func() { x.putShare("project", "p1", `{"grants":`+grants(bob.ID, eve.ID)+`}`) },
			func() { x.putShare("project", "p1", `{"grants":`+grants(eve.ID)+`}`) }, true},
		{"no longer shared with everyone", app,
			func() { x.putShare("project", "p1", `{"grants":`+grants(access.Everyone, eve.ID)+`}`) },
			func() { x.putShare("project", "p1", `{"grants":`+grants(eve.ID)+`}`) }, true},
		{"another owner", app,
			func() { x.handOver("p1", bob.ID, grants(eve.ID)) },
			func() { x.handOver("p1", admin.ID, grants(eve.ID)) }, true},
		{"another owner of the machine", screen,
			func() { x.putShare("node", "n1", `{"owner":"`+bob.ID+`"}`) },
			func() { x.putShare("node", "n1", `{"owner":"`+admin.ID+`"}`) }, false},
		{"lower role", app,
			func() {
				x.setRole(bob, `{"role":"admin"}`)
				x.putShare("project", "p1", `{"grants":`+grants(eve.ID)+`}`)
			},
			func() { x.setRole(bob, `{"role":"member"}`) }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			x.t = t
			c.before()
			enter := func(u access.User) held {
				t.Helper()
				x.loginAs(u)
				h := held{cookie: x.open(c.p, x.cookie)}
				if h.conn, err = x.ws(c.p, h.cookie); err != nil {
					t.Fatal(err)
				}
				return h
			}
			keeper := admin
			if c.eve {
				keeper = eve
			}
			hers := enter(keeper)
			his := enter(bob)
			// An address that was handed out and not used yet.
			res := x.do("GET", "/api/v1/previews/"+c.p.ID+"/open", "", nav("same-origin")...)
			wantStatus(t, res, http.StatusFound)
			pending, _ := url.Parse(res.Header.Get("Location"))

			c.after()

			wantStatus(t, x.get(c.p, "/", withCookie(his.cookie)), 401)
			if !socketClosed(his.conn) {
				t.Error("the open WebSocket survived")
			}
			if late := x.get(c.p, pending.RequestURI(), nav("cross-site")...); late.StatusCode != http.StatusForbidden || len(late.Cookies()) != 0 {
				t.Errorf("the pending address: %d %v", late.StatusCode, late.Cookies())
			}
			if res := x.do("GET", "/api/v1/previews/"+c.p.ID+"/open", "", nav("same-origin")...); res.StatusCode == http.StatusFound {
				t.Error("a new address was handed out")
			}

			wantStatus(t, x.get(c.p, "/", withCookie(hers.cookie)), 200)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = hers.conn.Write(ctx, websocket.MessageText, []byte("still"))
			if _, data, err := hers.conn.Read(ctx); err != nil || !strings.HasSuffix(string(data), ":still") {
				t.Errorf("the WebSocket of one who kept access: %q %v", data, err)
			}
		})
	}
}

func TestDeletedPasskeyEndsOtherDevicesPush(t *testing.T) {
	e := newEnv(t)
	register(t, e)
	addPasskey(t, e, "lost phone")
	lost, mine, others := newBrowser(t), newBrowser(t), newBrowser(t)
	e.srv.push.client = lost.ts.Client()
	e.srv.push.allowInsecureEndpoint = true
	here := e.cookie
	as := func(c *http.Cookie, b *browser) *http.Response {
		e.cookie = c
		return e.do("POST", "/api/v1/push/subscribe", b.subscription())
	}
	wantStatus(t, as(here, mine), 200)
	phone := e.login().cookie
	wantStatus(t, as(phone, lost), 200)
	eve := e.loginAs(e.user("Eve", access.RoleAdmin)).cookie
	wantStatus(t, as(eve, others), 200)

	e.cookie = here
	keys := listPasskeys(t, e)
	wantStatus(t, e.do("DELETE", "/api/v1/auth/passkeys/"+keys[1].ID, ""), 200)

	wantStatus(t, as(phone, lost), 401)
	e.bus.Publish(core.TopicQuestion, core.Question{ID: "q1", Text: "the secret plan?"})
	mine.next("the browser that deleted the passkey")
	others.next("another user's browser")
	lost.none("the device whose passkey was deleted")
}

// A request that was let in before the login ended must not bring the
// subscription back after it.
func TestEndedLoginCannotSubscribe(t *testing.T) {
	e, b := pushEnv(t)
	raw, err := e.store.KVGet(context.Background(), nsSessions, hashCookie(e.cookie.Value))
	if err != nil {
		t.Fatal(err)
	}
	rec := decodeSession(t, raw)
	if err := e.srv.auth.endUserSessions(context.Background(), rec.User, ""); err != nil {
		t.Fatal(err)
	}
	if err := e.srv.push.dropOthers(context.Background(), rec.User, ""); err != nil {
		t.Fatal(err)
	}
	// Past the check of the login, which it had passed.
	r := httptest.NewRequest("POST", "/api/v1/push/subscribe", strings.NewReader(b.subscription()))
	r.Header.Set("Content-Type", "application/json")
	sess := &session{hash: hashCookie(e.cookie.Value), user: e.admin()}
	w := httptest.NewRecorder()
	e.srv.push.handleSubscribe(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, sess)))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("status %d: %s", w.Code, w.Body)
	}
	if n := e.store.count(nsPushSubs); n != 0 {
		t.Fatalf("%d subscriptions", n)
	}
}

func TestPushLimitIsPerUser(t *testing.T) {
	e, b := pushEnv(t)
	add := func(name string) *http.Response {
		return e.do("POST", "/api/v1/push/subscribe", strings.Replace(b.subscription(), "device1", name, 1))
	}
	bob, eve := e.user("Bob", access.RoleGuest), e.user("Eve", access.RoleMember)
	e.loginAs(bob)
	for i := range maxPushSubscriptions {
		wantStatus(t, add("bob"+string(rune('a'+i))), 200)
	}
	wantStatus(t, add("one-more"), 409)
	wantStatus(t, add("boba"), 200) // it has that one
	e.loginAs(eve)
	wantStatus(t, add("eve"), 200)
}
