package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

// Previews are served by internal/preview on their own host names. This file
// is the UI origin's part: the registry routes, the handoff of the login to
// a preview host, and the question a reverse proxy asks before it requests a
// certificate for one.

func (s *Server) previews(w http.ResponseWriter) core.Previews {
	if s.deps.Previews == nil {
		missing(w, "the preview service")
		return nil
	}
	return s.deps.Previews
}

func (s *Server) listPreviews(w http.ResponseWriter, r *http.Request) {
	p := s.previews(w)
	if p == nil {
		return
	}
	v, err := p.List(r.Context(), r.URL.Query().Get("session"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	me := currentUser(r)
	writeJSON(w, http.StatusOK, keep(v, func(x core.Preview) bool {
		return s.previewLevel(r.Context(), me, x) >= access.Read
	}))
}

func (s *Server) createPreview(w http.ResponseWriter, r *http.Request) {
	p := s.previews(w)
	if p == nil {
		return
	}
	var in struct {
		NodeID    string `json:"node_id"`
		JobID     string `json:"job_id"`
		Port      int    `json:"port"`
		SessionID string `json:"session_id"`
		ProjectID string `json:"project_id"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.NodeID == "" || in.Port < 1 || in.Port > 65535 {
		httpError(w, http.StatusBadRequest, "node_id and a port between 1 and 65535 are required")
		return
	}
	// ID, URL and CreatedAt are the service's to assign.
	// A preview opens a port of a node to the browser, so the node must be
	// the user's to use, and what it is filed under theirs to work in.
	if !s.allow(w, r, access.Node, in.NodeID, access.Use) {
		return
	}
	me := currentUser(r)
	if in.SessionID != "" {
		if err := atLeast(s.sessionLevel(r.Context(), me, in.SessionID), access.Use); err != nil {
			s.writeErr(w, r, err)
			return
		}
	}
	if in.ProjectID != "" && !s.allow(w, r, access.Project, in.ProjectID, access.Use) {
		return
	}
	if (in.SessionID == "" && in.ProjectID == "" || ownScreen(core.Preview{JobID: in.JobID, Port: in.Port})) && !s.allow(w, r, access.Node, in.NodeID, access.Manage) {
		// Filed under nothing, it is a window into the node itself.
		return
	}
	out, err := p.Create(r.Context(), core.Preview{
		NodeID: in.NodeID, JobID: in.JobID, Port: in.Port, SessionID: in.SessionID, ProjectID: in.ProjectID,
	})
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deletePreview(w http.ResponseWriter, r *http.Request) {
	p := s.previews(w)
	if p == nil {
		return
	}
	if err := p.Delete(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// page writes a minimal HTML page. It is used where a browser tab, not the
// UI's fetch, is the client. The UI's policy applies: no script, no style.
func page(w http.ResponseWriter, status int, text string, links ...[2]string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	var b strings.Builder
	b.WriteString("<!doctype html>\n<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>Galactus preview</title>\n")
	fmt.Fprintf(&b, "<p>%s</p>\n", html.EscapeString(text))
	for _, l := range links {
		fmt.Fprintf(&b, "<p><a href=\"%s\">%s</a></p>\n", html.EscapeString(l[0]), html.EscapeString(l[1]))
	}
	_, _ = w.Write([]byte(b.String()))
}

// openPreview is GET /api/v1/previews/{id}/open: the one API address that is
// opened as a page. It hands the login over to a preview host by redirecting
// to a one-time address there (see internal/preview/gate.go).
//
// The request checks differ from the rest of the API because the client is a
// navigating tab:
//
//   - Only top-level navigations are answered. A frame, an image or a fetch
//     never gets a token.
//   - The session cookie is SameSite=Strict, so it is absent when the
//     navigation started on another site, which includes the redirect from
//     a preview host whose access ran out. That request, and any navigation
//     the browser reports as not started by the UI or the user, gets a page
//     with a link instead of the redirect. Following the link is a
//     same-origin navigation. No other page can therefore send the user's
//     tab into a preview, or bounce it between the two origins in a loop.
//
// id has been matched against the preview ID syntax by the caller.
func (s *Server) openPreview(w http.ResponseWriter, r *http.Request, id string) {
	h := w.Header()
	// The response's Location carries a token; nothing about it may be
	// passed on.
	h.Set("Referrer-Policy", "no-referrer")
	self := apiPrefix + "/previews/" + id + "/open"

	if r.Method != http.MethodGet {
		h.Set("Allow", "GET")
		httpError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if isWebSocketUpgrade(r) {
		httpError(w, http.StatusForbidden, "previews are opened as a page")
		return
	}
	mode, dest := r.Header.Get("Sec-Fetch-Mode"), r.Header.Get("Sec-Fetch-Dest")
	if (mode != "" && mode != "navigate") || (dest != "" && dest != "document") {
		httpError(w, http.StatusForbidden, "previews are opened as a page: link to this address, do not fetch or embed it")
		return
	}

	sess, err := s.auth.authenticate(w, r)
	if err != nil {
		s.log.Error("api: session lookup failed", "err", err)
		httpError(w, http.StatusInternalServerError, "session lookup failed")
		return
	}
	if sess == nil {
		page(w, http.StatusUnauthorized, "This preview needs your Galactus login.",
			[2]string{self, "Continue to the preview"}, [2]string{"/", "Log in to Galactus"})
		return
	}
	if s.deps.Previews == nil || s.gate == nil {
		missing(w, "opening previews")
		return
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
	default:
		page(w, http.StatusOK, "Open this preview? It shows what an agent built.",
			[2]string{self, "Open the preview"})
		return
	}

	// The same answer for a preview that is not the user's as for one that
	// does not exist.
	if pv, err := s.deps.Previews.Get(r.Context(), id); err != nil || s.previewLevel(r.Context(), sess.user, pv) < access.Read {
		page(w, http.StatusNotFound, "There is no such preview, or it is not shared with you.", [2]string{"/", "Back to Galactus"})
		return
	}
	target, err := s.gate.OpenURL(r.Context(), id, sess.hash)
	if err != nil {
		if errors.Is(err, core.ErrNotFound) {
			page(w, http.StatusNotFound, "This preview does not exist any more. Its job has ended or it was removed.",
				[2]string{"/", "Back to Galactus"})
			return
		}
		s.writeErr(w, r, err)
		return
	}
	h.Set("Location", target)
	w.WriteHeader(http.StatusFound)
}

// serveInternal answers the reverse proxy that terminates TLS on this
// machine. The only route is
//
//	GET /internal/tls-check?domain=<host name>
//
// with 200 when the name is the host of an existing preview and 404
// otherwise, which is the contract of Caddy's on-demand TLS "ask" endpoint.
//
// It needs no login and is closed to the internet instead: the reverse
// proxy forwards public requests over the same loopback connection, so the
// peer address alone proves nothing. A request counts as the proxy's own
// only if it comes from loopback, addresses the listener by a loopback name
// (a forwarded request carries the public Host) and has none of the headers
// a proxy adds when it forwards. A proxy configuration that rewrites Host
// to the upstream address and adds no forwarding header would defeat this;
// docs/API.md therefore also asks for /internal/ to be blocked there. What
// leaks in that case is one bit about a name the caller already knows.
func (s *Server) serveInternal(w http.ResponseWriter, r *http.Request) {
	s.uiHeaders(w.Header())
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path != internalPrefix+"tls-check" || r.Method != http.MethodGet || !isLocalProxyRequest(r) {
		httpError(w, http.StatusNotFound, "not found")
		return
	}
	host := hostOnly(r.URL.Query().Get("domain"))
	if s.gate == nil || !s.gate.HostAllowed(host) {
		httpError(w, http.StatusNotFound, "no certificate for this name")
		return
	}
	if ok, wait := s.tls.approve(r.Context(), s, host); !ok {
		s.log.Warn("api: certificate for a preview host refused, the issuance budget is used up", "host", host, "retry_in", wait.Round(time.Minute))
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		httpError(w, http.StatusTooManyRequests, "too many new preview certificates; try again later")
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

var forwardingHeaders = []string{
	"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "Forwarded", "X-Real-Ip", "Via",
}

func isLocalProxyRequest(r *http.Request) bool {
	ip := peerIP(r)
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	if !isLoopbackHost(hostOnly(r.Host)) {
		return false
	}
	for _, name := range forwardingHeaders {
		if len(r.Header.Values(name)) > 0 {
			return false
		}
	}
	return true
}

// Certificates for preview hosts are issued on demand, one per host, and the
// certificate authority counts them: Let's Encrypt issues 50 per registered
// domain and week. The reverse proxy does not limit this itself, so
// approvals are budgeted here. A host that was approved stays approved for
// tlsApprovalTTL without using the budget again (the proxy asks again when
// an issuance failed or it restarted without its storage); a host that was
// not seen yet takes one token.
//
// With these numbers at most tlsBurst + 7d/tlsRefill = 6 + 37 = 43 new
// hosts are approved in any week, which leaves room for the UI's own
// certificate under the same registered domain.
const (
	nsTLS  = "api.tls"
	keyTLS = "approvals"

	tlsBurst       = 6
	tlsRefill      = 4*time.Hour + 30*time.Minute
	tlsApprovalTTL = 24 * time.Hour
	// maxTLSApproved bounds the remembered hosts; it cannot be reached
	// within the TTL at the rate above and only guards the stored record.
	maxTLSApproved = 1024
)

type tlsState struct {
	Tokens   float64              `json:"tokens"`
	Last     time.Time            `json:"last"`
	Approved map[string]time.Time `json:"approved"`
}

// tlsBudget is persisted, so that restarting galactusd does not hand out a
// fresh budget.
type tlsBudget struct {
	mu     sync.Mutex
	loaded bool
	st     tlsState
}

// approve reports whether a certificate may be obtained for host, which the
// caller has checked to be an existing preview. When it refuses it returns
// how long until the next approval.
func (b *tlsBudget) approve(ctx context.Context, s *Server, host string) (bool, time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := s.now()
	if !b.loaded {
		raw, err := s.deps.Store.KVGet(ctx, nsTLS, keyTLS)
		switch {
		case err == nil:
			if json.Unmarshal(raw, &b.st) != nil {
				b.st = tlsState{}
			}
		case errors.Is(err, core.ErrNotFound):
			b.st = tlsState{Tokens: tlsBurst, Last: now}
		default:
			// Without the record nobody knows what was already spent.
			s.log.Error("api: loading the certificate budget failed", "err", err)
			return false, time.Minute
		}
		if b.st.Approved == nil {
			b.st.Approved = map[string]time.Time{}
		}
		b.loaded = true
	}
	for h, at := range b.st.Approved {
		if age := now.Sub(at); age >= tlsApprovalTTL || age < 0 {
			delete(b.st.Approved, h)
		}
	}
	if _, ok := b.st.Approved[host]; ok {
		return true, 0
	}
	if elapsed := now.Sub(b.st.Last); elapsed > 0 {
		b.st.Tokens = math.Min(tlsBurst, b.st.Tokens+elapsed.Seconds()/tlsRefill.Seconds())
	}
	b.st.Last = now
	if b.st.Tokens < 1 || len(b.st.Approved) >= maxTLSApproved {
		return false, max(time.Minute, time.Duration((1-b.st.Tokens)*float64(tlsRefill)))
	}
	b.st.Tokens--
	b.st.Approved[host] = now
	raw, err := json.Marshal(b.st)
	if err == nil {
		err = s.deps.Store.KVPut(ctx, nsTLS, keyTLS, raw)
	}
	if err != nil {
		// An approval that is not recorded would be free after a restart.
		s.log.Error("api: storing the certificate budget failed", "err", err)
		b.st.Tokens++
		delete(b.st.Approved, host)
		return false, time.Minute
	}
	return true, 0
}
