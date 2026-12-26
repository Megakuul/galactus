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
	"github.com/megakuul/galactus/internal/proto"
)

func nav(site string) []reqOpt {
	opts := []reqOpt{header("Sec-Fetch-Mode", "navigate"), header("Sec-Fetch-Dest", "document"), header("Accept", "text/html")}
	if site != "" {
		opts = append(opts, header("Sec-Fetch-Site", site))
	}
	return opts
}

const openPath = "/api/v1/previews/" + fakePreviewID + "/open"

func TestPreviewOpen(t *testing.T) {
	e := newEnv(t).login()

	// A link in the UI, a typed address, a browser without fetch metadata:
	// straight to the preview host with a token.
	for _, site := range []string{"same-origin", "none", ""} {
		res := e.do("GET", openPath, "", nav(site)...)
		wantStatus(t, res, http.StatusFound)
		loc := res.Header.Get("Location")
		if !strings.HasPrefix(loc, "https://"+fakePreviewID+".preview.test/__galactus/auth?t=tok-for-") {
			t.Fatalf("site %q: redirect to %q", site, loc)
		}
		// The token is for the login session of the request.
		if !strings.HasSuffix(loc, hashCookie(e.cookie.Value)[:8]) {
			t.Fatalf("token %q is not bound to the session", loc)
		}
		if res.Header.Get("Referrer-Policy") != "no-referrer" || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("headers %v", res.Header)
		}
	}
	e.rec.calls = nil

	// A navigation that another page started gets a page with a link, never
	// the token: no site can send the user's tab into a preview.
	for _, site := range []string{"same-site", "cross-site"} {
		res := e.do("GET", openPath, "", nav(site)...)
		body := wantStatus(t, res, 200)
		if res.Header.Get("Location") != "" || !strings.Contains(body, `href="`+openPath+`"`) || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
			t.Fatalf("site %q: %v %s", site, res.Header, body)
		}
	}
	// Not logged in (which is also what a redirect from the preview host
	// looks like, the cookie being SameSite=Strict): a page with a link to
	// try again and one to the login.
	res := e.do("GET", openPath, "", append(nav("cross-site"), noCookie())...)
	body := wantStatus(t, res, 401)
	if !strings.Contains(body, `href="`+openPath+`"`) || !strings.Contains(body, `href="/"`) || res.Header.Get("Location") != "" {
		t.Fatalf("login page: %s", body)
	}
	// Only as a page: no fetch, frame, image, script, form, or WebSocket.
	for name, opts := range map[string][]reqOpt{
		"fetch":     {header("Sec-Fetch-Mode", "cors"), header("Sec-Fetch-Dest", "empty"), header("Sec-Fetch-Site", "same-origin")},
		"frame":     {header("Sec-Fetch-Mode", "navigate"), header("Sec-Fetch-Dest", "iframe"), header("Sec-Fetch-Site", "same-origin")},
		"image":     {header("Sec-Fetch-Mode", "no-cors"), header("Sec-Fetch-Dest", "image"), header("Sec-Fetch-Site", "same-origin")},
		"script":    {header("Sec-Fetch-Mode", "no-cors"), header("Sec-Fetch-Dest", "script"), header("Sec-Fetch-Site", "same-site")},
		"websocket": wsHeaders(e),
	} {
		res := e.do("GET", openPath, "", opts...)
		if res.StatusCode != 403 || res.Header.Get("Location") != "" {
			t.Errorf("%s: status %d, Location %q", name, res.StatusCode, res.Header.Get("Location"))
		}
	}
	wantStatus(t, e.do("POST", openPath, ""), 405)
	if calls := e.rec.all(); calls != "" {
		t.Fatalf("tokens were asked for:\n%s", calls)
	}

	// An unknown preview is a page saying so; a malformed ID is not a route.
	res = e.do("GET", "/api/v1/previews/zzzzzzzzzzzzzzzz/open", "", nav("same-origin")...)
	if body := wantStatus(t, res, 404); !strings.Contains(body, "does not exist") {
		t.Fatalf("body %s", body)
	}
	wantStatus(t, e.do("GET", "/api/v1/previews/UPPER/open", "", nav("same-origin")...), 403)
	wantStatus(t, e.do("GET", "/api/v1/previews/"+fakePreviewID+"/open/x", ""), 404)
}

// Logging out, and a login session running out, end the preview logins that
// were handed to it.
func TestLogoutRevokesPreviewLogins(t *testing.T) {
	clk := &clock{t: time.Now()}
	e := newEnv(t, func(s *envSetup) { s.now = clk.now })
	e.login()
	first := hashCookie(e.cookie.Value)
	wantStatus(t, e.do("POST", "/api/v1/auth/logout", ""), 200)
	if got := e.previews.revocations(); len(got) != 1 || got[0] != first {
		t.Fatalf("revoked %v, want %s", got, first)
	}

	e.login()
	second := hashCookie(e.cookie.Value)
	clk.advance(sessionIdle + time.Minute)
	wantStatus(t, e.do("GET", "/api/v1/projects", ""), 401)
	if got := e.previews.revocations(); len(got) != 2 || got[1] != second {
		t.Fatalf("revoked %v after expiry", got)
	}
	// The janitor does the same for sessions nobody presents any more.
	e.login()
	third := hashCookie(e.cookie.Value)
	clk.advance(sessionIdle + time.Minute)
	e.srv.auth.sweep()
	if got := e.previews.revocations(); len(got) != 3 || got[2] != third {
		t.Fatalf("revoked %v after sweep", got)
	}
}

func tlsCheck(e *env, domain string, mod func(*http.Request)) int {
	req := httptest.NewRequest("GET", "/internal/tls-check?domain="+domain, nil)
	req.RemoteAddr = "127.0.0.1:55555"
	req.Host = "127.0.0.1:8420"
	if mod != nil {
		mod(req)
	}
	rr := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rr, req)
	return rr.Code
}

func TestTLSCheck(t *testing.T) {
	e := newEnv(t)
	host := fakePreviewID + ".preview.test"

	// The reverse proxy on this machine asks without a login.
	if got := tlsCheck(e, host, nil); got != 200 {
		t.Fatalf("existing preview host: %d", got)
	}
	wantStatus(t, e.do("GET", "/internal/tls-check?domain="+host, "", noCookie()), 200) // over a real loopback connection
	for _, mod := range []func(*http.Request){
		func(r *http.Request) { r.RemoteAddr = "[::1]:4000"; r.Host = "[::1]:8420" },
		func(r *http.Request) { r.Host = "localhost:8420" },
	} {
		if got := tlsCheck(e, strings.ToUpper(host), mod); got != 200 {
			t.Fatalf("loopback variant: %d", got)
		}
	}
	// Only names of existing previews get a certificate.
	for _, d := range []string{"", "zzzzzzzzzzzzzzzz.preview.test", "preview.test", "localhost", "galactus.example", "x." + host, host + ".evil.example"} {
		if got := tlsCheck(e, d, nil); got != 404 {
			t.Errorf("domain %q: %d, want 404", d, got)
		}
	}

	// Anything that came through the proxy, or from elsewhere, is refused,
	// existing preview or not.
	for name, mod := range map[string]func(*http.Request){
		"remote peer":       func(r *http.Request) { r.RemoteAddr = "203.0.113.5:4000" },
		"private peer":      func(r *http.Request) { r.RemoteAddr = "10.0.0.5:4000" },
		"unparsable peer":   func(r *http.Request) { r.RemoteAddr = "not-an-address" },
		"X-Forwarded-For":   func(r *http.Request) { r.Header.Set("X-Forwarded-For", "203.0.113.5") },
		"empty XFF":         func(r *http.Request) { r.Header.Set("X-Forwarded-For", "") },
		"Forwarded":         func(r *http.Request) { r.Header.Set("Forwarded", "for=203.0.113.5") },
		"X-Forwarded-Host":  func(r *http.Request) { r.Header.Set("X-Forwarded-Host", "galactus.example") },
		"X-Forwarded-Proto": func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") },
		"X-Real-Ip":         func(r *http.Request) { r.Header.Set("X-Real-Ip", "203.0.113.5") },
		"Via":               func(r *http.Request) { r.Header.Set("Via", "1.1 caddy") },
		"public Host":       func(r *http.Request) { r.Host = "galactus.example" },
		"preview Host":      func(r *http.Request) { r.Host = host },
		"POST":              func(r *http.Request) { r.Method = "POST" },
		"other path":        func(r *http.Request) { r.URL.Path = "/internal/tls-check/" },
		"internal root":     func(r *http.Request) { r.URL.Path = "/internal" },
	} {
		if got := tlsCheck(e, host, mod); got != 404 {
			t.Errorf("%s: %d, want 404", name, got)
		}
	}
	// /internal never falls through to the UI.
	if body := wantStatus(t, e.do("GET", "/internal/anything", ""), 404); strings.Contains(body, "ui") {
		t.Fatal("/internal reached the static handler")
	}
}

// Certificates are rationed by the authority, so approvals are too.
func TestTLSCheckBudget(t *testing.T) {
	clk := &clock{t: time.Now()}
	e := newEnv(t, func(s *envSetup) { s.now = clk.now })
	gate := &manyHosts{fakePreviews: e.previews}
	e.srv.gate = gate
	host := func(i int) string { return fmt.Sprintf("p%015d.preview.test", i) }

	for i := 0; i < tlsBurst; i++ {
		if got := tlsCheck(e, host(i), nil); got != 200 {
			t.Fatalf("approval %d: %d", i, got)
		}
	}
	// The budget is used up for new names ...
	req := httptest.NewRequest("GET", "/internal/tls-check?domain="+host(100), nil)
	req.RemoteAddr, req.Host = "127.0.0.1:5", "127.0.0.1:8420"
	rr := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rr, req)
	if rr.Code != 429 || rr.Header().Get("Retry-After") == "" {
		t.Fatalf("over budget: %d %v", rr.Code, rr.Header())
	}
	// ... while names that were approved keep being approved, and asking
	// about names that are not previews costs nothing.
	for i := 0; i < 50; i++ {
		if got := tlsCheck(e, host(i%tlsBurst), nil); got != 200 {
			t.Fatalf("repeat approval: %d", got)
		}
		tlsCheck(e, "zzzzzzzzzzzzzzzz.preview.test", nil)
	}
	// It refills slowly: one name per interval.
	clk.advance(tlsRefill + time.Second)
	if got := tlsCheck(e, host(101), nil); got != 200 {
		t.Fatalf("after refill: %d", got)
	}
	if got := tlsCheck(e, host(102), nil); got != 429 {
		t.Fatalf("second after refill: %d", got)
	}

	// A week of constant asking stays under Let's Encrypt's 50 per week.
	e2 := newEnv(t, func(s *envSetup) { s.now = clk.now })
	e2.srv.gate = &manyHosts{fakePreviews: e2.previews}
	approved := 0
	for step := 0; step < 7*24*4; step++ {
		for j := 0; j < 3; j++ {
			if tlsCheck(e2, host(1000+step*3+j), nil) == 200 {
				approved++
			}
		}
		clk.advance(15 * time.Minute)
	}
	if approved > 45 || approved < 30 {
		t.Fatalf("%d certificates approved in a week", approved)
	}

	// A restart does not hand out a fresh budget: the state is stored.
	e3 := newEnv(t, func(s *envSetup) { s.now = clk.now; s.deps.Store = e2.store })
	e3.srv.gate = &manyHosts{fakePreviews: e3.previews}
	if got := tlsCheck(e3, host(999999), nil); got != 429 {
		t.Fatalf("after restart: %d", got)
	}
	var st tlsState
	raw, err := e2.store.KVGet(context.Background(), nsTLS, keyTLS)
	if err != nil || json.Unmarshal(raw, &st) != nil || len(st.Approved) > maxTLSApproved {
		t.Fatalf("stored state: %v %s", err, raw)
	}
}

// manyHosts treats every well-formed name as an existing preview.
type manyHosts struct{ *fakePreviews }

func (manyHosts) HostAllowed(host string) bool {
	return strings.HasPrefix(host, "p") && strings.HasSuffix(host, ".preview.test")
}

// Should the Host routing in front of the server be missing, preview hosts
// still never get the UI or the API.
func TestPreviewHostsAreNotServedTheUI(t *testing.T) {
	e := newEnv(t, func(s *envSetup) { s.cfg.PreviewDomain = "preview.test:8443" }).login()
	for _, host := range []string{fakePreviewID + ".preview.test", "x.preview.test:8443", "preview.test", "A.B.PREVIEW.TEST.", "preview.test:1"} {
		for _, p := range []string{"/", "/api/v1/projects", "/api/v1/auth/state", "/internal/tls-check?domain=" + fakePreviewID + ".preview.test", openPath} {
			res := e.do("GET", p, "", func(r *http.Request) { r.Host = host })
			if body := wantStatus(t, res, http.StatusMisdirectedRequest); strings.Contains(body, "ui") || strings.Contains(body, "p1") {
				t.Fatalf("%s%s: %s", host, p, body)
			}
		}
	}
	if calls := e.rec.all(); calls != "" {
		t.Fatalf("calls:\n%s", calls)
	}
	// Other hosts are not affected: the server does not otherwise care
	// about the Host header.
	for _, host := range []string{"localhost", "evilpreview.test", "preview.test.evil.example"} {
		wantStatus(t, e.do("GET", "/", "", func(r *http.Request) { r.Host = host }), 200)
	}
}

// TestOwnScreenNeedsTheMachine: a machine's real screen belongs to who
// manages the machine, whatever project the preview is filed under.
func TestOwnScreenNeedsTheMachine(t *testing.T) {
	e := newEnv(t)
	e.admin()
	bob := e.user("Bob", access.RoleMember)
	give := func(k access.Kind, id string, l access.Level) { e.share(k, id, map[string]access.Level{bob.ID: l}) }
	own := func(k access.Kind, id string) {
		t.Helper()
		if err := e.srv.access.SetOwner(context.Background(), k, id, bob.ID); err != nil {
			t.Fatal(err)
		}
	}
	own(access.Project, "p1")
	give(access.Node, "n1", access.Use)
	s := e.srv
	level := func(p core.Preview) access.Level { return s.previewLevel(context.Background(), bob, p) }
	if got := level(core.Preview{ProjectID: "p1", NodeID: "n1", JobID: "j1", Port: proto.ScreenPort}); got != access.Manage {
		t.Errorf("the display of a job of their project: %v", got)
	}
	if got := level(core.Preview{ProjectID: "p1", SessionID: "s1", NodeID: "n1", Port: proto.ScreenPort}); got != access.None {
		t.Errorf("the real screen of a machine they only use: %v", got)
	}
	own(access.Node, "n1")
	if got := level(core.Preview{ProjectID: "p1", SessionID: "s1", NodeID: "n1", Port: proto.ScreenPort}); got != access.Manage {
		t.Errorf("the real screen of a machine they manage: %v", got)
	}
}
