package preview

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/core"
)

// two previews with an app behind each.
func twoPreviews(t *testing.T) (e *env, a, b core.Preview, seenA, seenB chan seenRequest) {
	e = newEnv(t)
	e.job("j1", "n1")
	seenA = e.backend(3000, "A")
	seenB = e.backend(4000, "B")
	a = e.create("n1", "j1", 3000)
	b = e.create("n2", "", 4000)
	return
}

func TestHandoff(t *testing.T) {
	e, a, _, seenA, _ := twoPreviews(t)
	host := hostOf(a)

	// Without access a tab is sent to the UI origin, which knows the login.
	res := e.do("GET", host, "/some/page?x=1", navigate())
	status(t, res, http.StatusFound)
	if loc := res.Header.Get("Location"); loc != uiOrigin+"/api/v1/previews/"+a.ID+"/open" {
		t.Fatalf("redirect to %q", loc)
	}
	// Anything that is not a tab going there gets a plain refusal.
	for name, opts := range map[string][]reqOpt{
		"fetch":     {header("Sec-Fetch-Mode", "cors"), header("Sec-Fetch-Dest", "empty"), header("Sec-Fetch-Site", "same-origin")},
		"script":    {header("Sec-Fetch-Mode", "no-cors"), header("Sec-Fetch-Dest", "script")},
		"frame":     {header("Sec-Fetch-Mode", "navigate"), header("Sec-Fetch-Dest", "iframe")},
		"no hints":  {},
		"websocket": {header("Connection", "Upgrade"), header("Upgrade", "websocket"), header("Accept", "text/html")},
	} {
		status(t, e.do("GET", host, "/", opts...), http.StatusUnauthorized)
		_ = name
	}
	status(t, e.do("POST", host, "/", navigate()), http.StatusUnauthorized)

	// The handoff.
	path := e.tokenPath(a, "login-1")
	res = e.do("GET", host, path, navigate())
	status(t, res, http.StatusSeeOther)
	var c *http.Cookie
	for _, sc := range res.Cookies() {
		if sc.Name == "__Host-galactus_preview" {
			c = sc
		}
	}
	if c == nil {
		t.Fatalf("no cookie: %v", res.Header)
	}
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" || c.MaxAge <= 0 || len(c.Value) != 43 {
		t.Fatalf("cookie attributes: %+v", c)
	}
	if res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("exchange response headers: %v", res.Header)
	}
	// Neither the token nor the cookie value is kept in clear.
	e.svc.mu.RLock()
	for k := range e.svc.grants {
		if k == c.Value {
			t.Error("cookie stored in clear")
		}
	}
	nTokens := len(e.svc.tokens)
	e.svc.mu.RUnlock()
	if nTokens != 0 {
		t.Fatalf("%d tokens left after use", nTokens)
	}
	select {
	case r := <-seenA:
		t.Fatalf("the app saw a request during the handoff: %+v", r)
	default:
	}

	// With the cookie the app answers, at its own root.
	if body := status(t, e.do("GET", host, "/some/page?x=1", cookie(c), navigate()), 200); body != "app A /some/page" {
		t.Fatalf("body %q", body)
	}
	r := <-seenA
	if r.Path != "/some/page" || r.Query != "x=1" || r.Host != "localhost:3000" {
		t.Fatalf("upstream saw %+v", r)
	}
	if got := e.nodes.dialed(); len(got) != 1 || got[0] != `n1 "j1" 3000` {
		t.Fatalf("dialled %v", got)
	}

	// The token works once.
	res = e.do("GET", host, path, navigate())
	if body := status(t, res, http.StatusForbidden); !strings.Contains(body, uiOrigin+"/api/v1/previews/"+a.ID+"/open") {
		t.Fatalf("expired page does not link to the open URL: %s", body)
	}
	if len(res.Cookies()) != 0 {
		t.Fatal("a used token set a cookie")
	}
}

func TestTokenRules(t *testing.T) {
	e, a, b, _, _ := twoPreviews(t)
	refused := func(what, host, path string, opts ...reqOpt) {
		t.Helper()
		if len(opts) == 0 {
			opts = []reqOpt{navigate()}
		}
		res := e.do("GET", host, path, opts...)
		if res.StatusCode != http.StatusForbidden || len(res.Cookies()) != 0 {
			t.Fatalf("%s: status %d, cookies %v", what, res.StatusCode, res.Cookies())
		}
	}

	t.Run("expiry", func(t *testing.T) {
		path := e.tokenPath(a, "login-1")
		e.clk.advance(tokenTTL)
		refused("expired token", hostOf(a), path)
		path = e.tokenPath(a, "login-1")
		e.clk.advance(tokenTTL - time.Second)
		status(t, e.do("GET", hostOf(a), path, navigate()), http.StatusSeeOther)
	})
	t.Run("bound to the preview", func(t *testing.T) {
		path := e.tokenPath(a, "login-1")
		refused("token of A on B", hostOf(b), path)
		// ... and it is used up by the attempt.
		refused("token of A after being shown to B", hostOf(a), path)
	})
	t.Run("bound to the login", func(t *testing.T) {
		path := e.tokenPath(a, "login-1")
		other := e.tokenPath(a, "login-2")
		e.svc.RevokeLogin("login-1")
		refused("token of a logged-out session", hostOf(a), path)
		status(t, e.do("GET", hostOf(a), other, navigate()), http.StatusSeeOther)
	})
	t.Run("only as a page", func(t *testing.T) {
		path := e.tokenPath(a, "login-1")
		refused("fetch", hostOf(a), path, header("Sec-Fetch-Mode", "cors"), header("Sec-Fetch-Dest", "empty"))
		refused("frame", hostOf(a), path, header("Sec-Fetch-Mode", "navigate"), header("Sec-Fetch-Dest", "iframe"))
		refused("image", hostOf(a), path, header("Sec-Fetch-Mode", "no-cors"), header("Sec-Fetch-Dest", "image"))
		// None of these used the token up.
		status(t, e.do("GET", hostOf(a), path, navigate()), http.StatusSeeOther)
		res := e.do("POST", hostOf(a), e.tokenPath(a, "login-1"), navigate())
		status(t, res, http.StatusMethodNotAllowed)
	})
	t.Run("garbage", func(t *testing.T) {
		for _, p := range []string{"/__galactus/auth", "/__galactus/auth?t=", "/__galactus/auth?t=" + strings.Repeat("A", 43), "/__galactus/auth?t=short"} {
			refused(p, hostOf(a), p)
		}
	})
	t.Run("needs a login and a preview", func(t *testing.T) {
		if _, err := e.svc.OpenURL(context.Background(), a.ID, ""); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("OpenURL without login: %v", err)
		}
		if _, err := e.svc.OpenURL(context.Background(), "abcdefghijklmnop", "login-1"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("OpenURL for unknown preview: %v", err)
		}
	})
	t.Run("deleted preview", func(t *testing.T) {
		e.job("j9", "n1")
		p := e.create("n1", "j9", 3000)
		path := e.tokenPath(p, "login-1")
		e.svc.Delete(context.Background(), p.ID)
		status(t, e.do("GET", hostOf(p), path, navigate()), http.StatusNotFound)
	})
	t.Run("memory is bounded", func(t *testing.T) {
		for i := 0; i < maxTokens+50; i++ {
			e.svc.OpenURL(context.Background(), a.ID, "flood")
		}
		e.svc.mu.RLock()
		n := len(e.svc.tokens)
		e.svc.mu.RUnlock()
		if n > maxTokens {
			t.Fatalf("%d tokens held", n)
		}
	})
}

func TestCookieIsolation(t *testing.T) {
	e, a, b, seenA, seenB := twoPreviews(t)
	ca := e.open(a, "login-1")
	cb := e.open(b, "login-1")
	if ca.Value == cb.Value {
		t.Fatal("two previews share a cookie value")
	}
	status(t, e.do("GET", hostOf(a), "/", cookie(ca)), 200)
	status(t, e.do("GET", hostOf(b), "/", cookie(cb)), 200)
	<-seenA
	<-seenB

	// The cookie of one preview opens no other.
	status(t, e.do("GET", hostOf(b), "/", cookie(ca)), http.StatusUnauthorized)
	status(t, e.do("GET", hostOf(a), "/", cookie(cb)), http.StatusUnauthorized)
	// Sent along with the right one it changes nothing.
	status(t, e.do("GET", hostOf(a), "/", cookie(cb), cookie(ca)), 200)
	<-seenA
	// Cookies of the UI open nothing, under any of its names.
	for _, name := range []string{"__Host-galactus_session", "galactus_session", "galactus_preview"} {
		status(t, e.do("GET", hostOf(a), "/", cookie(&http.Cookie{Name: name, Value: ca.Value})), http.StatusUnauthorized)
	}
	select {
	case r := <-seenA:
		t.Fatalf("app A was reached without access: %+v", r)
	case r := <-seenB:
		t.Fatalf("app B was reached without access: %+v", r)
	default:
	}

	// Expiry.
	e.clk.advance(grantTTL - time.Minute)
	status(t, e.do("GET", hostOf(a), "/", cookie(ca)), 200)
	e.clk.advance(time.Minute)
	status(t, e.do("GET", hostOf(a), "/", cookie(ca), navigate()), http.StatusFound)

	// Logout of the session ends its previews, and only its own.
	ca = e.open(a, "login-1")
	other := e.open(a, "login-2")
	e.svc.RevokeLogin("login-1")
	status(t, e.do("GET", hostOf(a), "/", cookie(ca)), http.StatusUnauthorized)
	status(t, e.do("GET", hostOf(a), "/", cookie(other)), 200)

	// Deleting the preview ends access to it for good, also when its name is
	// used again.
	e.svc.Delete(context.Background(), a.ID)
	status(t, e.do("GET", hostOf(a), "/", cookie(other)), http.StatusNotFound)
	e.job("j2", "n1")
	if again := e.create("n1", "j2", 3000); again.ID == a.ID {
		status(t, e.do("GET", hostOf(again), "/", cookie(other)), http.StatusUnauthorized)
	} else {
		t.Fatalf("expected the session's name to be reused, got %s", again.ID)
	}
}

func TestProxyRewriting(t *testing.T) {
	e, a, _, seenA, _ := twoPreviews(t)
	host := hostOf(a)
	c := e.open(a, "login-1")
	own := "https://" + host

	res := e.do("POST", host, "/api/items?job=7", cookie(c),
		header("Cookie", "theme=dark; "+c.Name+"="+c.Value+"; __Host-galactus_session=stolen; galactus_x=1; sid=abc"),
		header("Origin", own), header("Referer", own+"/page?q=1"), header("Sec-Fetch-Site", "same-origin"),
		header("X-Forwarded-For", "203.0.113.7"), header("X-Real-Ip", "203.0.113.7"), header("Forwarded", "for=203.0.113.7"),
		header("Upgrade", "h2c"), header("Connection", "Upgrade"))
	status(t, res, 200)
	r := <-seenA
	if r.Body != "payload" || r.Path != "/api/items" || r.Query != "job=7" {
		t.Fatalf("upstream saw %+v", r)
	}
	// Our cookies never reach the app; its own do.
	if got := r.Header.Get("Cookie"); got != "theme=dark; sid=abc" {
		t.Fatalf("Cookie passed on: %q", got)
	}
	if r.Header.Get("Origin") != "http://localhost:3000" || r.Header.Get("Referer") != "http://localhost:3000/page?q=1" {
		t.Fatalf("Origin %q, Referer %q", r.Header.Get("Origin"), r.Header.Get("Referer"))
	}
	if r.Header.Get("X-Forwarded-Host") != host || r.Header.Get("X-Forwarded-Proto") != "https" {
		t.Fatalf("forwarded headers: %v", r.Header)
	}
	for _, h := range []string{"X-Forwarded-For", "X-Real-Ip", "Forwarded", "Upgrade"} {
		if r.Header.Get(h) != "" {
			t.Errorf("%s passed on: %q", h, r.Header.Get(h))
		}
	}
	// The app's own response headers are its business now.
	if res.Header.Get("Content-Security-Policy") != "default-src 'self'" || res.Header.Get("X-App") != "A" {
		t.Fatalf("response headers changed: %v", res.Header)
	}

	// Cookies from the app stay on this host and never use our names.
	res = e.do("GET", host, "/cookies", cookie(c))
	status(t, res, 200)
	got := res.Header.Values("Set-Cookie")
	want := []string{"app=1; Path=/; HttpOnly", "wide=1; Path=/", "ui=1;Secure", "exact=1; SameSite=None; Partitioned"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("Set-Cookie:\n got %q\nwant %q", got, want)
	}

	// Redirects to the app's own address point at the preview.
	for to, wantLoc := range map[string]string{
		"http://localhost:3000/next?a=1": own + "/next?a=1",
		"http://127.0.0.1:3000/next":     own + "/next",
		"//localhost:3000/next":          own + "/next",
		"/relative":                      "/relative",
		"http://localhost:3001/other":    "http://localhost:3001/other",
		"https://example.org/away":       "https://example.org/away",
	} {
		res := e.do("GET", host, "/redirect?to="+strings.ReplaceAll(to, "?", "%3F"), cookie(c))
		status(t, res, http.StatusFound)
		if loc := res.Header.Get("Location"); loc != wantLoc {
			t.Errorf("redirect to %q became %q, want %q", to, loc, wantLoc)
		}
	}

	// The reserved path never reaches the app, in any spelling net/http
	// decodes to it.
	for _, p := range []string{"/__galactus", "/__galactus/", "/__galactus/other", "/%5F%5Fgalactus/auth?t=x", "/__galactus/auth/more"} {
		res := e.do("GET", host, p, cookie(c), navigate())
		if res.StatusCode != 404 && res.StatusCode != 403 {
			t.Errorf("%s: status %d", p, res.StatusCode)
		}
	}
	select {
	case r := <-seenA:
		t.Fatalf("the app saw %+v", r)
	default:
	}
}

func TestCrossOriginRequestsAreRefused(t *testing.T) {
	e, a, b, seenA, _ := twoPreviews(t)
	host := hostOf(a)
	c := e.open(a, "login-1")
	own, sibling := "https://"+host, "https://"+hostOf(b)

	allowed := map[string][]reqOpt{
		"own fetch":           {header("Sec-Fetch-Site", "same-origin"), header("Sec-Fetch-Mode", "cors"), header("Sec-Fetch-Dest", "empty")},
		"typed address":       {navigate()},
		"link from the UI":    {navigate(), header("Sec-Fetch-Site", "cross-site")},
		"link from a sibling": {navigate(), header("Sec-Fetch-Site", "same-site")},
		"old browser":         {},
	}
	for name, opts := range allowed {
		status(t, e.do("GET", host, "/", append(opts, cookie(c))...), 200)
		<-seenA
		_ = name
	}
	status(t, e.do("POST", host, "/", cookie(c), header("Sec-Fetch-Site", "same-origin"), header("Origin", "null")), 200)
	<-seenA
	status(t, e.do("POST", host, "/", cookie(c), header("Origin", own)), 200)
	<-seenA

	type req struct {
		method string
		opts   []reqOpt
	}
	for name, r := range map[string]req{
		"sibling script":       {"GET", []reqOpt{header("Sec-Fetch-Site", "same-site"), header("Sec-Fetch-Mode", "no-cors"), header("Sec-Fetch-Dest", "script")}},
		"sibling fetch":        {"GET", []reqOpt{header("Sec-Fetch-Site", "same-site"), header("Sec-Fetch-Mode", "cors"), header("Sec-Fetch-Dest", "empty"), header("Origin", sibling)}},
		"sibling frame":        {"GET", []reqOpt{header("Sec-Fetch-Site", "same-site"), header("Sec-Fetch-Mode", "navigate"), header("Sec-Fetch-Dest", "iframe")}},
		"sibling form":         {"POST", []reqOpt{header("Sec-Fetch-Site", "same-site"), header("Sec-Fetch-Mode", "navigate"), header("Sec-Fetch-Dest", "document"), header("Origin", sibling)}},
		"cross-site image":     {"GET", []reqOpt{header("Sec-Fetch-Site", "cross-site"), header("Sec-Fetch-Mode", "no-cors"), header("Sec-Fetch-Dest", "image")}},
		"typed POST":           {"POST", []reqOpt{header("Sec-Fetch-Site", "none")}},
		"old browser, sibling": {"POST", []reqOpt{header("Origin", sibling)}},
		"old browser, none":    {"POST", nil},
		"old browser, null":    {"POST", []reqOpt{header("Origin", "null")}},
		"websocket, sibling":   {"GET", []reqOpt{header("Connection", "Upgrade"), header("Upgrade", "websocket"), header("Origin", sibling), header("Sec-Fetch-Site", "same-origin")}},
		"websocket, no origin": {"GET", []reqOpt{header("Connection", "Upgrade"), header("Upgrade", "websocket")}},
	} {
		res := e.do(r.method, host, "/ws", append(r.opts, cookie(c))...)
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", name, res.StatusCode)
		}
	}
	select {
	case r := <-seenA:
		t.Fatalf("a refused request reached the app: %+v", r)
	default:
	}
}

func dialWS(t *testing.T, e *env, p core.Preview, c *http.Cookie) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h := http.Header{"Origin": {"https://" + hostOf(p)}}
	if c != nil {
		h.Set("Cookie", c.Name+"="+c.Value)
	}
	conn, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.ts.URL, "http")+"/ws", &websocket.DialOptions{HTTPHeader: h, Host: hostOf(p)})
	if err == nil {
		t.Cleanup(func() { conn.CloseNow() })
	}
	return conn, res, err
}

func echo(t *testing.T, conn *websocket.Conn, msg string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
		t.Fatal(err)
	}
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestWebSocket(t *testing.T) {
	e, a, b, seenA, _ := twoPreviews(t)
	ca := e.open(a, "login-1")
	cb := e.open(b, "login-2")

	if _, res, err := dialWS(t, e, a, nil); err == nil || res == nil || res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("websocket without access: %v", err)
	}
	if _, res, err := dialWS(t, e, a, cb); err == nil || res == nil || res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("websocket with another preview's cookie: %v", err)
	}

	connA, _, err := dialWS(t, e, a, ca)
	if err != nil {
		t.Fatal(err)
	}
	connB, _, err := dialWS(t, e, b, cb)
	if err != nil {
		t.Fatal(err)
	}
	if got := echo(t, connA, "hi"); got != "A:hi" {
		t.Fatalf("echo through preview A: %q", got)
	}
	if got := echo(t, connB, "hi"); got != "B:hi" {
		t.Fatalf("echo through preview B: %q", got)
	}
	r := <-seenA
	if r.Header.Get("Origin") != "http://localhost:3000" || r.Host != "localhost:3000" || strings.Contains(r.Header.Get("Cookie"), "galactus") {
		t.Fatalf("upstream handshake: %+v", r)
	}

	// Logout cuts the socket of that login; the other stays.
	e.svc.RevokeLogin("login-1")
	if !socketClosed(connA) {
		t.Fatal("socket still open after its login was revoked")
	}
	if got := echo(t, connB, "still"); got != "B:still" {
		t.Fatalf("echo after the other login was revoked: %q", got)
	}
	// Deleting the preview cuts it too.
	e.svc.Delete(context.Background(), b.ID)
	if !socketClosed(connB) {
		t.Fatal("socket still open after its preview was deleted")
	}
	eventually(t, "live connections released", func() bool {
		e.svc.mu.RLock()
		defer e.svc.mu.RUnlock()
		return len(e.svc.live) == 0
	})
}

func TestStreamingAndDialErrors(t *testing.T) {
	e, a, b, _, _ := twoPreviews(t)
	ca := e.open(a, "login-1")
	cb := e.open(b, "login-1")

	// A streamed response arrives while the upstream is still writing.
	res := e.do("GET", hostOf(a), "/stream", cookie(ca))
	buf := make([]byte, 64)
	done := make(chan string, 1)
	go func() {
		n, _ := res.Body.Read(buf)
		done <- string(buf[:n])
	}()
	select {
	case got := <-done:
		if got != "data: first\n\n" {
			t.Fatalf("first chunk %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the proxy buffers streamed responses")
	}
	res.Body.Close()

	e.nodes.mu.Lock()
	e.nodes.dialErr = errors.New("node offline")
	e.nodes.mu.Unlock()
	res = e.do("GET", hostOf(b), "/", cookie(cb))
	if body := status(t, res, http.StatusBadGateway); !strings.Contains(body, "node offline") {
		t.Fatalf("body %q", body)
	}
	if !strings.Contains(res.Header.Get("Content-Security-Policy"), "default-src 'none'") || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("error response headers: %v", res.Header)
	}
}

// socketClosed reports whether the peer ended the connection. Running into
// the timeout does not count: that is a socket that is still open.
func socketClosed(conn *websocket.Conn) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _, err := conn.Read(ctx)
	return err != nil && ctx.Err() == nil
}

// A request that passed the cookie check just before its login was revoked
// must not become a live connection that nothing cancels any more.
func TestAttachAfterRevoke(t *testing.T) {
	e, a, _, _, _ := twoPreviews(t)
	c := e.open(a, "login-1")
	req, _ := http.NewRequest("GET", "http://"+hostOf(a)+"/", nil)
	req.AddCookie(c)
	key, g, ok := e.svc.authorize(req, a)
	if !ok {
		t.Fatal("cookie not accepted")
	}
	if _, done, ok := e.svc.attach(context.Background(), key, g); !ok {
		t.Fatal("attach refused a valid grant")
	} else {
		done()
	}
	e.svc.RevokeLogin("login-1")
	if _, _, ok := e.svc.attach(context.Background(), key, g); ok {
		t.Fatal("attach accepted a grant that was revoked in between")
	}
	e.svc.mu.RLock()
	n := len(e.svc.live)
	e.svc.mu.RUnlock()
	if n != 0 {
		t.Fatalf("%d live connections", n)
	}
}

func TestWithdraw(t *testing.T) {
	e, a, b, _, _ := twoPreviews(t)
	token := func(p core.Preview, user string) string {
		t.Helper()
		u, err := e.svc.OpenURL(core.WithActor(context.Background(), user), p.ID, "login-"+user)
		if err != nil {
			t.Fatal(err)
		}
		return u[strings.Index(u, authPath):]
	}
	enter := func(p core.Preview, user string) (*http.Cookie, *websocket.Conn) {
		t.Helper()
		res := e.do("GET", hostOf(p), token(p, user), navigate())
		status(t, res, http.StatusSeeOther)
		c := res.Cookies()[0]
		conn, _, err := dialWS(t, e, p, c)
		if err != nil {
			t.Fatal(err)
		}
		return c, conn
	}
	bobA, bobConnA := enter(a, "bob")
	bobB, bobConnB := enter(b, "bob")
	eveA, eveConnA := enter(a, "eve")
	bobLate, eveLate := token(a, "bob"), token(a, "eve")

	e.svc.Withdraw(func(user string, p core.Preview) bool { return user != "bob" || p.ID != a.ID })

	status(t, e.do("GET", hostOf(a), "/", cookie(bobA)), http.StatusUnauthorized)
	if !socketClosed(bobConnA) {
		t.Error("the socket survived")
	}
	status(t, e.do("GET", hostOf(a), bobLate, navigate()), http.StatusForbidden)

	status(t, e.do("GET", hostOf(b), "/", cookie(bobB)), http.StatusOK)
	status(t, e.do("GET", hostOf(a), "/", cookie(eveA)), http.StatusOK)
	status(t, e.do("GET", hostOf(a), eveLate, navigate()), http.StatusSeeOther)
	for _, conn := range []*websocket.Conn{bobConnB, eveConnA} {
		if got := echo(t, conn, "still"); !strings.HasSuffix(got, "still") {
			t.Errorf("echo %q", got)
		}
	}
}
