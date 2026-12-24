package preview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

const (
	dialTimeout = 15 * time.Second
	// dialSuffix makes the transport's connection pool key and dial address
	// out of a preview ID. The name never resolves; dial maps it back.
	dialSuffix = ".preview.invalid"
	maxBody    = 256 << 20
)

type (
	previewKey struct{}
	// publicKey marks a request that nobody had to log in for.
	publicKey struct{}
)

func (s *Service) newProxy() {
	s.transport = &http.Transport{
		// Never the environment's proxy: the address is not a real host.
		Proxy:       nil,
		DialContext: s.dial,
		// Tunnels through a node are not free; idle ones are kept briefly
		// for the burst of requests a page load makes, then released.
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       30 * time.Second,
		ExpectContinueTimeout: time.Second,
		// Pass the upstream's encoding through untouched.
		DisableCompression: true,
	}
	s.proxy = &httputil.ReverseProxy{
		Rewrite:        s.rewrite,
		Transport:      s.transport,
		FlushInterval:  -1, // dev servers stream (SSE, hot reload)
		ModifyResponse: s.modifyResponse,
		ErrorHandler:   s.errorHandler,
		ErrorLog:       slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
}

// Handler serves requests whose Host is <id>.<preview domain>. It must only
// receive such requests (see Hosts and Route); anything else is answered 404.
func (s *Service) Handler() http.Handler {
	return http.HandlerFunc(s.serve)
}

// ownHeaders are for responses this package writes itself (errors,
// redirects, the token exchange). They carry nothing of the previewed app.
func ownHeaders(h http.Header) {
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
}

func fail(w http.ResponseWriter, status int, msg string) {
	ownHeaders(w.Header())
	b, _ := json.Marshal(map[string]string{"error": msg})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}

func isUnsafeMethod(m string) bool {
	return m != http.MethodGet && m != http.MethodHead && m != http.MethodOptions
}

func headerHasToken(h http.Header, key, token string) bool {
	for _, v := range h.Values(key) {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

func isWebSocketUpgrade(r *http.Request) bool {
	return headerHasToken(r.Header, "Connection", "upgrade") && headerHasToken(r.Header, "Upgrade", "websocket")
}

// isTopLevelNavigation: the user's tab is going to this address (a link, the
// address bar, a redirect), as opposed to a page loading or calling it.
func isTopLevelNavigation(r *http.Request) bool {
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) || isWebSocketUpgrade(r) {
		return false
	}
	mode, dest := r.Header.Get("Sec-Fetch-Mode"), r.Header.Get("Sec-Fetch-Dest")
	if mode == "" && dest == "" {
		// A browser without fetch metadata.
		return strings.Contains(r.Header.Get("Accept"), "text/html")
	}
	return mode == "navigate" && (dest == "" || dest == "document")
}

func (s *Service) serve(w http.ResponseWriter, r *http.Request) {
	id, ok := s.hostID(r.Host)
	var p core.Preview
	if ok {
		p, ok = s.lookup(id)
	}
	if !ok {
		fail(w, http.StatusNotFound, "no such preview")
		return
	}
	// The project moved to the domain of its cluster. Links to where it was
	// go on working; not for good, as the domain can be taken away again.
	if own := s.origin(id); isApp(p) && p.URL != own {
		ownHeaders(w.Header())
		w.Header().Set("Location", p.URL+r.URL.RequestURI())
		w.WriteHeader(http.StatusTemporaryRedirect)
		return
	}
	if r, done, ok := s.admit(w, r, p); ok {
		defer done()
		s.forward(w, r, p)
	}
}

// admit decides whether a request may reach p. If not, it has answered it. If
// so, done has to be called when the request is over, and the context of the
// request returned ends earlier when its access does.
func (s *Service) admit(w http.ResponseWriter, r *http.Request, p core.Preview) (_ *http.Request, done func(), ok bool) {
	// Everything under /__galactus belongs to the gate and never reaches the
	// previewed app, so the app cannot be handed a token by any spelling of
	// the path that net/http decodes to it.
	if path := r.URL.Path; path == reservedPrefix || strings.HasPrefix(path, reservedPrefix+"/") {
		if path == authPath {
			s.exchange(w, r, p)
			return nil, nil, false
		}
		fail(w, http.StatusNotFound, "not found")
		return nil, nil, false
	}

	// Open to everyone: there is no access of the user's that another site
	// could abuse (checkRequest), and who may call the app is its own business.
	if ctx, done, ok := s.attachPublic(r.Context(), p); ok {
		return r.WithContext(context.WithValue(ctx, publicKey{}, true)), done, true
	}

	key, g, ok := s.authorize(r, p)
	if !ok {
		s.unauthenticated(w, r, p.ID)
		return nil, nil, false
	}
	if msg := s.checkRequest(r, p.URL); msg != "" {
		fail(w, http.StatusForbidden, msg)
		return nil, nil, false
	}
	ctx, done, ok := s.attach(r.Context(), key, g)
	if !ok {
		s.unauthenticated(w, r, p.ID)
		return nil, nil, false
	}
	return r.WithContext(ctx), done, true
}

// forward passes a request on that may reach p.
func (s *Service) forward(w http.ResponseWriter, r *http.Request, p core.Preview) {
	// WebSocket is the only protocol switch that checkRequest looks at and
	// the only one dev servers need; any other Upgrade is not passed on.
	if !isWebSocketUpgrade(r) {
		r.Header.Del("Upgrade")
	}
	r = r.WithContext(context.WithValue(r.Context(), previewKey{}, p))
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	s.proxy.ServeHTTP(w, r)
}

// openURL is where a browser without access is sent: the UI origin, which
// knows whether the user is logged in.
func (s *Service) openURL(id string) string {
	return s.uiOrigin + "/api/v1/previews/" + id + "/open"
}

func (s *Service) unauthenticated(w http.ResponseWriter, r *http.Request, id string) {
	if !isTopLevelNavigation(r) {
		fail(w, http.StatusUnauthorized, "preview login required: open "+s.openURL(id))
		return
	}
	ownHeaders(w.Header())
	w.Header().Set("Location", s.openURL(id))
	w.WriteHeader(http.StatusFound)
}

// exchange is /__galactus/auth: a one-time token for the cookie of this host.
func (s *Service) exchange(w http.ResponseWriter, r *http.Request, p core.Preview) {
	if r.Method != http.MethodGet {
		ownHeaders(w.Header())
		w.Header().Set("Allow", "GET")
		fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// The exchange is the end of a redirect in the user's own tab. A page
	// that loads this address as a frame, an image or with fetch gets
	// nothing, and neither burns nor redeems the token.
	if !isTopLevelNavigation(r) {
		fail(w, http.StatusForbidden, "the preview login must be opened as a page")
		return
	}
	t, ok := s.redeem(r.URL.Query().Get("t"), p)
	if !ok {
		s.expired(w, p.ID)
		return
	}
	if err := s.grant(w, t); err != nil {
		s.expired(w, p.ID)
		return
	}
	ownHeaders(w.Header())
	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusSeeOther)
}

// expired answers a token that does not open this preview (used, too old,
// made for another preview, or its login is gone). It links to the UI origin
// rather than redirecting there, so that a broken setup cannot loop.
func (s *Service) expired(w http.ResponseWriter, id string) {
	ownHeaders(w.Header())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprintf(w, `<!doctype html>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Galactus preview</title>
<p>This preview link has expired or was already used.</p>
<p><a href="%s">Open the preview again</a></p>
`, html.EscapeString(s.openURL(id)))
}

// checkRequest decides what other origins may do with the user's access to a
// preview. The access cookie is SameSite=Lax, which keeps it off requests
// made by other sites, but previews are siblings under one domain and thus
// the same site to each other: without this check one previewed app could
// include another's scripts, post to it and open WebSockets to it with the
// user's cookie attached.
//
// Allowed: the app's own requests (own is its origin), and top-level navigations from anywhere.
func (s *Service) checkRequest(r *http.Request, own string) string {
	ws := isWebSocketUpgrade(r)
	origin := r.Header.Get("Origin")
	// A WebSocket handshake is not subject to the same-origin policy, and
	// every browser sends Origin with it.
	if ws && !strings.EqualFold(origin, own) {
		return "origin not allowed"
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin":
	case "none":
		// Typed into the address bar; never a state change.
		if isUnsafeMethod(r.Method) {
			return "cross-origin request refused"
		}
	case "":
		// An old browser or not a browser: fall back to the Origin header,
		// which is present on every request that changes state.
		if isUnsafeMethod(r.Method) && !strings.EqualFold(origin, own) {
			return "origin not allowed"
		}
	default: // same-site (a sibling preview, or the UI) and cross-site
		if !isTopLevelNavigation(r) {
			return "cross-origin request refused: a preview only answers its own pages"
		}
	}
	return ""
}

// ------------------------------------------------------------------ tunnel

// tunnelConn adapts the node tunnel to net.Conn for http.Transport.
type tunnelConn struct {
	io.ReadWriteCloser
	release context.CancelFunc
}

type tunnelAddr string

func (a tunnelAddr) Network() string { return "galactus-tunnel" }
func (a tunnelAddr) String() string  { return string(a) }

func (c *tunnelConn) Close() error {
	err := c.ReadWriteCloser.Close()
	c.release()
	return err
}
func (c *tunnelConn) LocalAddr() net.Addr  { return tunnelAddr("galactusd") }
func (c *tunnelConn) RemoteAddr() net.Addr { return tunnelAddr("node") }

// Deadlines are passed on when the tunnel has them. net/http does not rely
// on them for plain HTTP/1.1, so a tunnel without is fine.
func (c *tunnelConn) SetDeadline(t time.Time) error {
	if d, ok := c.ReadWriteCloser.(interface{ SetDeadline(time.Time) error }); ok {
		return d.SetDeadline(t)
	}
	return nil
}
func (c *tunnelConn) SetReadDeadline(t time.Time) error {
	if d, ok := c.ReadWriteCloser.(interface{ SetReadDeadline(time.Time) error }); ok {
		return d.SetReadDeadline(t)
	}
	return nil
}
func (c *tunnelConn) SetWriteDeadline(t time.Time) error {
	if d, ok := c.ReadWriteCloser.(interface{ SetWriteDeadline(time.Time) error }); ok {
		return d.SetWriteDeadline(t)
	}
	return nil
}

func (s *Service) dial(ctx context.Context, _, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	id, ok := strings.CutSuffix(host, dialSuffix)
	if !ok {
		return nil, fmt.Errorf("preview: bad dial address %q", addr)
	}
	id, project, app := strings.Cut(id, ".")
	// Looked up again here: only what the registry holds right now is ever
	// dialled, whatever a pooled connection or a late request refers to.
	p, ok := s.lookup(id)
	if !ok || app != isApp(p) || (app && project != p.ProjectID) {
		return nil, fmt.Errorf("preview %q: %w", id, core.ErrNotFound)
	}

	// The connection is pooled and outlives the request that caused the
	// dial, so it must not hang on that request's context. The request (and
	// a timeout) can only abort the dial itself.
	dctx, release := context.WithCancel(context.WithoutCancel(ctx))
	stopReq := context.AfterFunc(ctx, release)
	timer := time.AfterFunc(dialTimeout, release)
	var rwc io.ReadWriteCloser
	if app {
		rwc, err = s.apps.DialApp(dctx, id)
	} else {
		rwc, err = s.nodes.Dial(dctx, p.NodeID, p.JobID, p.Port)
	}
	timer.Stop()
	stopReq()
	if err != nil {
		release()
		return nil, err
	}
	if dctx.Err() != nil {
		_ = rwc.Close()
		return nil, context.Cause(dctx)
	}
	return &tunnelConn{ReadWriteCloser: rwc, release: release}, nil
}

// ------------------------------------------------------------------- proxy

func upstreamHost(p core.Preview) string { return "localhost:" + strconv.Itoa(p.Port) }

// isGalactusCookie reports whether a cookie name belongs to Galactus (the
// preview access cookie, the UI's session cookie). Those never cross the
// proxy in either direction.
func isGalactusCookie(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.TrimPrefix(n, "__host-")
	n = strings.TrimPrefix(n, "__secure-")
	return strings.HasPrefix(n, "galactus_")
}

func stripGalactusCookies(h http.Header) {
	var keep []string
	for _, line := range h.Values("Cookie") {
		for _, pair := range strings.Split(line, ";") {
			pair = strings.TrimSpace(pair)
			if pair == "" {
				continue
			}
			name, _, _ := strings.Cut(pair, "=")
			if isGalactusCookie(name) {
				continue
			}
			keep = append(keep, pair)
		}
	}
	if len(keep) == 0 {
		h.Del("Cookie")
		return
	}
	h.Set("Cookie", strings.Join(keep, "; "))
}

func (s *Service) rewrite(pr *httputil.ProxyRequest) {
	p := pr.In.Context().Value(previewKey{}).(core.Preview)
	own := s.origin(p.ID)
	out := pr.Out
	// The path and query go through as they came: the app lives at "/".
	out.URL.Scheme = "http"
	out.URL.Host = p.ID + dialSuffix
	h := out.Header
	stripGalactusCookies(h)
	// The app may want to know its public name; the client's address is none
	// of its business (ReverseProxy has already removed the X-Forwarded-*
	// and Forwarded headers the client or the TLS proxy sent).
	h.Del("X-Real-Ip")
	h.Set("X-Forwarded-Host", strings.TrimPrefix(own, s.scheme+"://"))
	h.Set("X-Forwarded-Proto", s.scheme)
	if isApp(p) {
		// The project keeps connections from being reused for the next one
		// that gets the name. What is deployed is told its public name, as
		// by the proxy of its cluster.
		out.URL.Host = p.ID + "." + p.ProjectID + dialSuffix
		out.Host = h.Get("X-Forwarded-Host")
		return
	}
	// Dev servers check Host and Origin against the names they were started
	// with; "localhost:port" is what they expect.
	out.Host = upstreamHost(p)

	if strings.EqualFold(h.Get("Origin"), own) {
		h.Set("Origin", "http://"+upstreamHost(p))
	}
	if ref := h.Get("Referer"); ref != "" {
		if u, err := url.Parse(ref); err == nil && strings.EqualFold(u.Scheme+"://"+u.Host, own) {
			u.Scheme, u.Host = "http", upstreamHost(p)
			h.Set("Referer", u.String())
		}
	}
}

func (s *Service) modifyResponse(res *http.Response) error {
	p := res.Request.Context().Value(previewKey{}).(core.Preview)
	h := res.Header
	if cookies := h.Values("Set-Cookie"); len(cookies) > 0 {
		h.Del("Set-Cookie")
		for _, line := range cookies {
			if v := rewriteSetCookie(line); v != "" {
				h.Add("Set-Cookie", v)
			}
		}
	}
	if loc := h.Get("Location"); loc != "" && !isApp(p) {
		h.Set("Location", s.rewriteLocation(p, loc))
	}
	return nil
}

// rewriteSetCookie makes an upstream cookie host-only and drops cookies that
// use our names. A Domain attribute could name the preview domain and with
// it every other preview, or (when the UI lives under the same registrable
// domain) the UI's host; without one the cookie stays on this preview.
//
// The line is taken apart the way browsers do it (split on ";", attribute
// name up to "=", case-insensitive), so what is checked here is what the
// browser will see. Unknown attributes pass through.
func rewriteSetCookie(line string) string {
	parts := strings.Split(line, ";")
	name, _, hasValue := strings.Cut(parts[0], "=")
	if !hasValue {
		// "Set-Cookie: value" sets a cookie with an empty name.
		name = ""
	}
	if isGalactusCookie(name) {
		return ""
	}
	keep := parts[:1]
	for _, attr := range parts[1:] {
		key, _, _ := strings.Cut(attr, "=")
		if strings.EqualFold(strings.TrimSpace(key), "domain") {
			continue
		}
		keep = append(keep, attr)
	}
	return strings.Join(keep, ";")
}

// rewriteLocation turns a redirect to the upstream's own address
// (http://localhost:3000/x) into one to the preview's public address.
// Everything else is the app's business now that it has its own origin.
func (s *Service) rewriteLocation(p core.Preview, loc string) string {
	u, err := url.Parse(loc)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "") {
		return loc
	}
	host, port := u.Hostname(), u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	if port != strconv.Itoa(p.Port) {
		return loc
	}
	ip := net.ParseIP(host)
	if host != "localhost" && !(ip != nil && (ip.IsLoopback() || ip.IsUnspecified())) {
		return loc
	}
	pub, _ := url.Parse(s.origin(p.ID))
	u.Scheme, u.Host = pub.Scheme, pub.Host
	return u.String()
}

func (s *Service) errorHandler(w http.ResponseWriter, r *http.Request, err error) {
	var tooBig *http.MaxBytesError
	switch {
	case r.Context().Value(publicKey{}) != nil && !errors.As(err, &tooBig) && !errors.Is(err, context.Canceled):
		// Names of machines and services are not for everyone.
		s.log.Debug("preview: a public address does not answer", "host", r.Host, "err", err)
		fail(w, http.StatusServiceUnavailable, "this site is not available right now")
	case errors.Is(err, core.ErrNotFound):
		fail(w, http.StatusNotFound, "preview target not found: "+err.Error())
	case errors.Is(err, core.ErrNoCapacity):
		fail(w, http.StatusServiceUnavailable, err.Error())
	case errors.As(err, &tooBig):
		fail(w, http.StatusRequestEntityTooLarge, "request body too large")
	case errors.Is(err, context.Canceled):
		// The browser went away, or its access ended.
		w.WriteHeader(499)
	default:
		fail(w, http.StatusBadGateway, "preview unavailable: "+err.Error())
	}
}
