package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/preview"
)

// The preview flow through both packages as cmd/galactusd wires them: one
// listener, requests routed by Host header between this server and the real
// preview service, a fake node behind it.

type previewNodes struct {
	core.Nodes
	mu       sync.Mutex
	backends map[int]string
}

func (n *previewNodes) Get(_ context.Context, id string) (core.Node, error) {
	return core.Node{ID: id}, nil
}
func (n *previewNodes) GetJob(_ context.Context, id string) (core.Job, error) {
	return core.Job{ID: id, NodeID: "n1", SessionID: "s1", ProjectID: "p1", State: core.JobRunning}, nil
}
func (n *previewNodes) Dial(ctx context.Context, nodeID, jobID string, port int) (io.ReadWriteCloser, error) {
	n.mu.Lock()
	addr := n.backends[port]
	n.mu.Unlock()
	if addr == "" {
		return nil, fmt.Errorf("port %d: %w", port, core.ErrNotFound)
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}

// app starts a previewed app that says its name and echoes on /ws.
func (n *previewNodes) app(t *testing.T, port int, name string) {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			typ, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			if conn.Write(r.Context(), typ, append([]byte(name+":"), data...)) != nil {
				return
			}
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "app %s %s cookies=%q", name, r.URL.Path, r.Header.Get("Cookie"))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(func() { ts.CloseClientConnections(); ts.Close() })
	n.mu.Lock()
	n.backends[port] = ts.Listener.Addr().String()
	n.mu.Unlock()
}

type e2e struct {
	*env
	nodes  *previewNodes
	svc    *preview.Service
	domain string // preview.test:<port>
}

func newE2E(t *testing.T) *e2e {
	x := &e2e{nodes: &previewNodes{backends: map[int]string{}}}
	x.env = newEnv(t, func(s *envSetup) {
		u, _ := url.Parse(s.cfg.PublicURL)
		x.domain = "preview.test:" + u.Port()
		s.cfg.PreviewDomain = x.domain
		svc, err := preview.New(*s.cfg, s.deps.Store, x.nodes, s.deps.Bus)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { svc.Close() })
		x.svc = svc
		s.deps.Previews = svc
		s.wrap = svc.Route
	})
	x.nodes.app(t, 3000, "A")
	x.nodes.app(t, 4000, "B")
	return x
}

func (x *e2e) create(port int) core.Preview {
	x.t.Helper()
	body := wantStatus(x.t, x.do("POST", "/api/v1/previews", fmt.Sprintf(`{"node_id":"n1","job_id":"j%d","port":%d}`, port, port)), 200)
	var p core.Preview
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		x.t.Fatal(err)
	}
	if p.URL != "http://"+p.ID+"."+x.domain {
		x.t.Fatalf("preview URL %q", p.URL)
	}
	return p
}

func onHost(p core.Preview) reqOpt {
	return func(r *http.Request) { r.Host = strings.TrimPrefix(p.URL, "http://") }
}

func withCookie(c *http.Cookie) reqOpt {
	return func(r *http.Request) { r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value}) }
}

// get is a browser-like GET on a preview host: no UI cookie unless given.
func (x *e2e) get(p core.Preview, path string, opts ...reqOpt) *http.Response {
	return x.do("GET", path, "", append([]reqOpt{noCookie(), onHost(p)}, opts...)...)
}

// open walks the handoff like a browser tab and returns the preview cookie.
func (x *e2e) open(p core.Preview, session *http.Cookie) *http.Cookie {
	x.t.Helper()
	// 1. The tab goes to the preview and is sent to the UI origin.
	res := x.get(p, "/dashboard", nav("none")...)
	wantStatus(x.t, res, http.StatusFound)
	openURL := res.Header.Get("Location")
	if openURL != x.origin+"/api/v1/previews/"+p.ID+"/open" {
		x.t.Fatalf("preview host redirects to %q", openURL)
	}
	// 2. The UI origin, where the user is logged in, hands out the token.
	res = x.do("GET", strings.TrimPrefix(openURL, x.origin), "", append(nav("same-origin"), noCookie(), withCookie(session))...)
	wantStatus(x.t, res, http.StatusFound)
	u, err := url.Parse(res.Header.Get("Location"))
	if err != nil || "http://"+u.Host != p.URL || u.Path != "/__galactus/auth" {
		x.t.Fatalf("open redirects to %q", res.Header.Get("Location"))
	}
	// 3. The preview host exchanges it for its own cookie.
	res = x.get(p, u.RequestURI(), nav("cross-site")...)
	wantStatus(x.t, res, http.StatusSeeOther)
	if len(res.Cookies()) != 1 {
		x.t.Fatalf("cookies after exchange: %v", res.Cookies())
	}
	c := res.Cookies()[0]
	if c.Name != "galactus_preview" || !c.HttpOnly || c.Domain != "" || c.Path != "/" || c.SameSite != http.SameSiteLaxMode {
		x.t.Fatalf("preview cookie %+v", c)
	}
	// Replaying the address gives nothing.
	replay := x.get(p, u.RequestURI(), nav("cross-site")...)
	if replay.StatusCode != http.StatusForbidden || len(replay.Cookies()) != 0 {
		x.t.Fatalf("token replay: %d %v", replay.StatusCode, replay.Cookies())
	}
	return c
}

func (x *e2e) ws(p core.Preview, c *http.Cookie) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h := http.Header{"Origin": {p.URL}}
	if c != nil {
		h.Set("Cookie", c.Name+"="+c.Value)
	}
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(x.base, "http")+"/ws", &websocket.DialOptions{HTTPHeader: h, Host: strings.TrimPrefix(p.URL, "http://")})
	if err == nil {
		x.t.Cleanup(func() { conn.CloseNow() })
	}
	return conn, err
}

func TestPreviewEndToEnd(t *testing.T) {
	x := newE2E(t)
	x.login()
	session := x.cookie
	a, b := x.create(3000), x.create(4000)
	if a.ID == b.ID || a.SessionID != "s1" {
		t.Fatalf("previews %+v %+v", a, b)
	}
	// The registry routes show them.
	if body := wantStatus(t, x.do("GET", "/api/v1/previews?session=s1", ""), 200); !strings.Contains(body, a.ID) || !strings.Contains(body, b.ID) {
		t.Fatalf("list %s", body)
	}

	ca := x.open(a, session)
	cb := x.open(b, session)

	// Each preview is its own app at "/", and sees neither our cookies nor
	// the other's.
	if body := wantStatus(t, x.get(a, "/dashboard", withCookie(ca)), 200); body != `app A /dashboard cookies=""` {
		t.Fatalf("preview A: %s", body)
	}
	if body := wantStatus(t, x.get(b, "/", header("Cookie", "own=1"), withCookie(cb), withCookie(session)), 200); body != `app B / cookies="own=1"` {
		t.Fatalf("preview B: %s", body)
	}

	// Cookie isolation between previews ...
	wantStatus(t, x.get(b, "/", withCookie(ca)), 401)
	wantStatus(t, x.get(a, "/", withCookie(cb)), 401)
	// ... and from the UI origin, in both directions: the login cookie
	// opens no preview, a preview cookie no API.
	wantStatus(t, x.get(a, "/", withCookie(session)), 401)
	wantStatus(t, x.get(a, "/", cookieOpt{Name: ca.Name, Value: session.Value}.asOpt()), 401)
	wantStatus(t, x.do("GET", "/api/v1/projects", "", noCookie(), withCookie(ca)), 401)
	wantStatus(t, x.do("GET", "/api/v1/projects", "", noCookie(), withCookie(&http.Cookie{Name: session.Name, Value: ca.Value})), 401)

	// Host routing: on a preview host there is no API, UI or tls-check,
	// whatever the path and whoever asks.
	x.rec.calls = nil
	for _, p := range []string{"/api/v1/projects", "/api/v1/auth/state", "/internal/tls-check?domain=" + strings.Split(a.URL, "//")[1]} {
		res := x.get(a, p, withCookie(session))
		if body := wantStatus(t, res, 401); strings.Contains(body, `"p1"`) || strings.Contains(body, "setup_needed") {
			t.Fatalf("%s on a preview host: %s", p, body)
		}
		// With access the path simply belongs to the app.
		if body := wantStatus(t, x.get(a, p, withCookie(ca)), 200); !strings.HasPrefix(body, "app A ") {
			t.Fatalf("%s on a preview host: %s", p, body)
		}
	}
	unknown := core.Preview{URL: "http://zzzzzzzzzzzzzzzz." + x.domain}
	wantStatus(t, x.get(unknown, "/", withCookie(session)), 404)
	wantStatus(t, x.get(core.Preview{URL: "http://" + x.domain}, "/api/v1/projects", withCookie(session)), 404)
	if calls := x.rec.all(); calls != "" {
		t.Fatalf("requests to preview hosts reached the API:\n%s", calls)
	}

	// The certificate question, asked by the proxy on loopback.
	hostA := hostOnly(strings.TrimPrefix(a.URL, "http://"))
	wantStatus(t, x.do("GET", "/internal/tls-check?domain="+hostA, "", noCookie()), 200)
	wantStatus(t, x.do("GET", "/internal/tls-check?domain=zzzzzzzzzzzzzzzz.preview.test", "", noCookie()), 404)
	wantStatus(t, x.do("GET", "/internal/tls-check?domain="+hostA, "", noCookie(), header("X-Forwarded-For", "203.0.113.9")), 404)

	// WebSockets.
	if _, err := x.ws(a, nil); err == nil {
		t.Fatal("websocket without access")
	}
	if _, err := x.ws(a, cb); err == nil {
		t.Fatal("websocket with the other preview's cookie")
	}
	connA, err := x.ws(a, ca)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	connA.Write(ctx, websocket.MessageText, []byte("ping"))
	if _, data, err := connA.Read(ctx); err != nil || string(data) != "A:ping" {
		t.Fatalf("websocket echo: %q %v", data, err)
	}

	// A second login session (another device) has its own access.
	x.login()
	session2 := x.cookie
	ca2 := x.open(a, session2)
	connA2, err := x.ws(a, ca2)
	if err != nil {
		t.Fatal(err)
	}

	// Logging out the first session ends its previews, sockets included,
	// and nothing of the second.
	x.cookie = session
	wantStatus(t, x.do("POST", "/api/v1/auth/logout", ""), 200)
	wantStatus(t, x.get(a, "/", withCookie(ca)), 401)
	wantStatus(t, x.get(b, "/", withCookie(cb)), 401)
	if !socketClosed(connA) {
		t.Fatal("websocket survived the logout")
	}
	wantStatus(t, x.get(a, "/", withCookie(ca2)), 200)
	connA2.Write(ctx, websocket.MessageText, []byte("still"))
	if _, data, err := connA2.Read(ctx); err != nil || string(data) != "A:still" {
		t.Fatalf("second session's websocket: %q %v", data, err)
	}
	// The logged-out browser is asked to log in again, not let through.
	res := x.do("GET", "/api/v1/previews/"+a.ID+"/open", "", append(nav("same-origin"), noCookie(), withCookie(session))...)
	if wantStatus(t, res, 401); res.Header.Get("Location") != "" {
		t.Fatal("a logged-out session got a token")
	}

	// Deleting a preview through the API ends it for everybody.
	x.cookie = session2
	wantStatus(t, x.do("DELETE", "/api/v1/previews/"+a.ID, ""), 200)
	wantStatus(t, x.get(a, "/", withCookie(ca2)), 404)
	wantStatus(t, x.do("GET", "/internal/tls-check?domain="+hostA, "", noCookie()), 404)
	if !socketClosed(connA2) {
		t.Fatal("websocket survived the deletion of its preview")
	}
	res = x.do("GET", "/api/v1/previews/"+a.ID+"/open", "", nav("same-origin")...)
	wantStatus(t, res, 404)
}

// A token is bound to the preview it was made for: handed to another
// preview's host it opens nothing.
func TestPreviewTokenBindingEndToEnd(t *testing.T) {
	x := newE2E(t)
	x.login()
	a, b := x.create(3000), x.create(4000)
	res := x.do("GET", "/api/v1/previews/"+a.ID+"/open", "", nav("same-origin")...)
	wantStatus(t, res, http.StatusFound)
	u, _ := url.Parse(res.Header.Get("Location"))
	wrong := x.get(b, u.RequestURI(), nav("cross-site")...)
	if wrong.StatusCode != http.StatusForbidden || len(wrong.Cookies()) != 0 {
		t.Fatalf("token of A on B: %d %v", wrong.StatusCode, wrong.Cookies())
	}

	// A token whose session logs out before the exchange is dead.
	res = x.do("GET", "/api/v1/previews/"+a.ID+"/open", "", nav("same-origin")...)
	u, _ = url.Parse(res.Header.Get("Location"))
	wantStatus(t, x.do("POST", "/api/v1/auth/logout", ""), 200)
	late := x.get(a, u.RequestURI(), nav("cross-site")...)
	if late.StatusCode != http.StatusForbidden || len(late.Cookies()) != 0 {
		t.Fatalf("token after logout: %d %v", late.StatusCode, late.Cookies())
	}
}
