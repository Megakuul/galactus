// Package api is the HTTP server of galactusd: passkey login, the JSON API of
// docs/API.md, the live event stream, terminal WebSockets and Web Push. It is
// the only part of Galactus, next to internal/preview, that faces the public
// internet, so every request passes the checks in this file before it reaches
// a handler.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/approval"
	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/deploysetup"
	"github.com/megakuul/galactus/internal/guard"
)

const (
	apiPrefix  = "/api/v1"
	authPrefix = apiPrefix + "/auth/"
	// internalPrefix is for the reverse proxy on the same machine, never for
	// browsers. See serveInternal.
	internalPrefix = "/internal/"

	maxJSONBody = 1 << 20
	// maxUploadBody bounds one request that carries a file or a piece of one.
	// A file may be larger (attach.DefaultLimits): then it comes in pieces.
	maxUploadBody = 64 << 20
	// maxImportBody bounds a project somebody imports, with all its code.
	maxImportBody = 8 << 30
	importPath    = apiPrefix + "/projects/import"
)

// DiskRoom is what the API needs of *diskroom.Service.
type DiskRoom interface {
	Usage(ctx context.Context, refresh bool) (core.DiskUsage, error)
	Work() []core.DiskWork
	Files(ctx context.Context, sessionID string) (core.DiskFiles, error)
	Move(ctx context.Context, m core.DiskMove) error
	Free(ctx context.Context, disk string) error
	Remove(ctx context.Context, sessionID string, discard bool) error
}

// Deps are the collaborators of the server. Store, Projects, Sessions,
// Accounts, Nodes, Inbox, Bus and Static are required; Static serves the web
// UI for every path that is not the API.
//
// Everything else is optional. A route whose collaborator is missing answers
// 501 with a message that names what is missing.
type Deps struct {
	Store    core.Store
	Projects core.Projects
	Sessions core.Sessions
	Accounts core.Accounts
	Nodes    core.Nodes
	Inbox    core.Inbox
	Bus      core.Bus
	Static   http.Handler

	// Deployments backs /deploy/*, /deployments and /backups.
	Deployments core.Deployments
	// Machines backs /machines: installing whole fleet machines.
	Machines core.Machines
	// Clusters backs /clusters.
	Clusters core.Clusters
	// Server backs GET /server: the machine galactusd runs on. Nil: 501.
	Server core.ServerMonitor
	// Previews backs /previews. When the value also has the methods of
	// *preview.Service that are not part of core.Previews (OpenURL,
	// RevokeLogin, Withdraw, HostAllowed), /previews/{id}/open and
	// /internal/tls-check work, and a logout or less access ends the user's
	// preview logins. Pass the
	// *preview.Service itself, not a wrapper.
	Previews core.Previews

	// Sessions may additionally implement (all on *session.Manager):
	//
	//	CancelQueued(ctx context.Context, sessionID, messageID string) error
	//	PrioritizeQueued(ctx context.Context, sessionID, messageID string, p core.Priority) error
	//	SendNow(ctx context.Context, sessionID, text string) error
	//	AddFile(ctx context.Context, sessionID, name string, r io.Reader) (path string, err error)
	//	Delete(ctx context.Context, sessionID string) error
	//
	// These are found by type assertion on the Sessions value.

	// CheckoutStatus backs GET /sessions/{id}/checkout and SyncCheckout backs
	// POST /sessions/{id}/sync. checkoutID is Session.Checkout(). The result
	// is sent as JSON as it is (nil becomes {}), so cmd/galactusd passes
	// closures over the methods of *project.Service, whose result types this
	// package cannot name.
	CheckoutStatus func(ctx context.Context, projectID, checkoutID string) (any, error)
	SyncCheckout   func(ctx context.Context, projectID, checkoutID string) (any, error)
	// The project settings of revision 4 are methods of *project.Service
	// beyond core.Projects, passed as method values. UpdateProject backs
	// PATCH /projects/{id}; Audiences the list in GET /meta;
	// AudienceInstructions GET /projects/{id}/audience and Audience
	// GET /audiences/{id} (profile and the markdown agents get for it).
	// A nil one answers 501, and /meta lists no audiences.
	UpdateProject func(ctx context.Context, id string, in core.UpdateProject) (core.Project, error)
	// DeleteProject backs POST /projects/{id}/delete. Nil: 501.
	DeleteProject    func(ctx context.Context, id string) (core.ProjectDeletion, error)
	SetRepository    func(ctx context.Context, id, repo string) (core.Project, error) // PUT /projects/{id}/repository
	CreateRepository func(ctx context.Context, id, repo string) (core.Project, error) // the same with "create"
	// A project as a file for another Galactus (internal/app/moveproject.go).
	// infra: with the names of clusters and secrets. Nil: 501.
	ExportLook    func(ctx context.Context, id string, infra bool) (core.ProjectExport, error)
	ExportProject func(ctx context.Context, id string, infra bool) (name string, write func(io.Writer) error, done func(), err error)
	ImportProject func(ctx context.Context, src io.Reader, in core.ImportProject) (core.ProjectImported, error)
	// The states of the default branch, what going back to one would do, and
	// doing it (*project.Service). Nil: 501.
	CodeStates           func(ctx context.Context, projectID, before string, limit int) ([]core.CodeState, error)
	LookBack             func(ctx context.Context, projectID, commit string) (core.GoingBack, error)
	GoBack               func(ctx context.Context, projectID, commit, tip string) (core.Delivery, error)
	Audiences            func(ctx context.Context) ([]core.AudienceProfile, error)
	AudienceInstructions func(ctx context.Context, projectID string) (core.AudienceProfile, string, error)
	Audience             func(ctx context.Context, id string) (core.AudienceProfile, string, error)
	// OpenPR, when set, opens pull requests instead of Projects.OpenPR and
	// is told which session acts (*project.Service.OpenPRAs): after a
	// handoff that is not the session the working tree is named after, and
	// the pull request is recorded for the acting one.
	OpenPR func(ctx context.Context, projectID, checkoutID, actingSessionID, title, body string) (core.PullRequest, error)
	// Deliver backs POST /sessions/{id}/ship and, when set, /pr
	// (*project.Service.Deliver): it puts the session's work onto the default
	// branch or opens its pull request, as the project is set up. Nil: both
	// routes open pull requests as before. Deliveries backs GET /deliveries
	// (nil: 501).
	Deliver    func(ctx context.Context, projectID, checkoutID, actingSessionID, title, body string) (core.Delivery, error)
	Deliveries func(ctx context.Context, projectID string, limit int) ([]core.Delivered, error)
	// Integrations backs /settings/integrations (revision 5): the GitHub
	// token and the commit identity the owner sets in the console. Nil: the
	// routes answer 501 and /meta reports the configuration file's token.
	Integrations *Integrations
	// Rules backs /settings/rules. Nil: 501.
	Rules *Rules
	// Checks backs /settings/checks. Nil: 501.
	Checks *Checks
	// Backups backs /settings/backups (*backup.Service). Nil: the routes
	// answer 501.
	Backups core.BackupSettings
	// Attachments keeps what is attached to ideas and to the first message
	// of a session. Nil: attaching answers 501.
	Attachments *attach.Store
	// Onward backs /projects/{id}/onward. Nil: not available.
	Onward Onward
	// AutoIdeas backs /ideas/auto: starting ideas without the user. Nil:
	// the routes answer 501.
	AutoIdeas core.AutoIdeas
	// DiskRoom backs /disk/usage and what people do about a full disk
	// (*diskroom.Service). Nil: the routes answer 501.
	DiskRoom DiskRoom
	// Disk backs /disk (*disk.Guard). Nil: the routes answer 501.
	Disk interface {
		Status(ctx context.Context) (core.DiskStatus, error)
		Configure(ctx context.Context, set core.DiskSettings) error
	}
	// Trouble backs GET /trouble (*trouble.Watch). Nil: the route answers 501.
	Trouble interface{ Open() []core.Trouble }
	// ProjectIcon backs GET /projects/{id}/icon and the "icon" field of
	// every project the API sends (*project.Service.Icon). It answers
	// core.ErrNotFound for a project without an icon and must be cheap to
	// call again: the project list asks for every project. Nil: the route
	// answers 501 and "icon" is always empty.
	ProjectIcon func(ctx context.Context, projectID string) (ProjectIcon, error)
	// Artifacts backs GET /sessions/{id}/artifacts; the result (a slice) is
	// sent as JSON as it is. OpenArtifact backs the download; the caller
	// closes the reader. Both wrap *agentapi.Server.
	Artifacts    func(sessionID string) (any, error)
	OpenArtifact func(sessionID, name string) (io.ReadSeekCloser, error)

	// Access holds the users and what is shared with whom. Pass the same
	// value the session manager, the node service and the agent API use, so
	// that all of them enforce one truth. Nil: one over Store.
	Access *access.Service
	// Guard keeps the reports about attacks and unblocks. Nil: one over Store.
	Guard *guard.Service
	// Approvals is the lock in front of what projects deliver. Nil: one over
	// Store.
	Approvals *approval.Service

	// Version is reported by GET /meta. Empty: the VCS revision the binary
	// was built from, or "dev".
	Version string

	// Log defaults to slog.Default(). The first-run setup token is written
	// to it.
	Log *slog.Logger
}

// previewGate is the part of *preview.Service beyond core.Previews.
type previewGate interface {
	OpenURL(ctx context.Context, previewID, login string) (string, error)
	RevokeLogin(login string)
	Withdraw(may func(userID string, p core.Preview) bool)
	HostAllowed(host string) bool
}

type Server struct {
	cfg  config.Config
	deps Deps
	log  *slog.Logger

	// origin is the serialised origin of cfg.PublicURL ("https://host[:port]").
	// Every same-origin decision compares against it, never against the
	// request's Host header, which a client controls.
	origin    string
	originURL *url.URL
	secure    bool

	uiCSP   string
	version string

	// previewDomain is the host name of cfg.PreviewDomain, lower case.
	previewDomain string
	deploySetup   *deploysetup.Setup
	gate          previewGate

	auth *auth
	tls  tlsBudget
	push *pusher
	msi  msiRelease
	// integ is the state of /settings/integrations (integrations.go).
	integ integState
	// access answers who may do what (access.go).
	access *access.Service
	guard  *guard.Service
	// approvals is the lock in front of deliveries (approvals.go).
	approvals *approval.Service
	// roles makes comparing a user's role before and after a change one step.
	roles sync.Mutex
	// reads are the GET requests being answered (withdraw.go).
	reads openReads
	// sessionProjects remembers the project of each session, see
	// sessionProject.
	sessionProjects sync.Map
	// routeList names every API route, for the test that none is open by
	// accident.
	routeList []string

	authMux *http.ServeMux
	apiMux  *http.ServeMux

	now       func() time.Time
	answering keyLocks   // once.go
	ideaEdits sync.Mutex // editidea.go
	seenEdits sync.Mutex // seen.go
	heartbeat time.Duration
	// deltaFlush is how long streaming pieces are collected per client
	// before they are sent as one event.
	deltaFlush time.Duration

	ctx    context.Context
	cancel context.CancelFunc
	// stopping: galactusd shuts down, see Stopping.
	stopping atomic.Bool
	wg       sync.WaitGroup
}

// New validates the configuration, loads (or creates) the auth and push
// state from the store and starts the push notifier. Call Close to stop it.
func New(cfg config.Config, deps Deps) (*Server, error) {
	return newServer(cfg, deps, time.Now)
}

// newServer is New with the clock injected, for tests of session expiry.
func newServer(cfg config.Config, deps Deps, now func() time.Time) (*Server, error) {
	switch {
	case deps.Store == nil, deps.Projects == nil, deps.Sessions == nil, deps.Accounts == nil,
		deps.Nodes == nil, deps.Inbox == nil, deps.Bus == nil:
		return nil, errors.New("api: Store, Projects, Sessions, Accounts, Nodes, Inbox and Bus are required")
	}
	if deps.Static == nil {
		return nil, errors.New("api: Static handler is required")
	}
	u, origin, err := parseOrigin(cfg.PublicURL)
	if err != nil {
		return nil, fmt.Errorf("api: public_url %q: %w", cfg.PublicURL, err)
	}
	log := deps.Log
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		cfg:        cfg,
		deps:       deps,
		log:        log,
		origin:     origin,
		originURL:  u,
		secure:     u.Scheme == "https",
		version:    buildVersion(deps.Version),
		now:        now,
		heartbeat:  20 * time.Second,
		deltaFlush: 50 * time.Millisecond,
		ctx:        ctx,
		cancel:     cancel,
	}
	s.previewDomain = hostOnly(cfg.PreviewDomain)
	s.deploySetup = &deploysetup.Setup{Deployments: deps.Deployments, Sessions: deps.Sessions}
	s.gate, _ = deps.Previews.(previewGate)
	if deps.Previews != nil && s.gate == nil {
		log.Warn("api: Previews does not provide OpenURL, RevokeLogin, Withdraw and HostAllowed; previews can be listed but not opened")
	}
	s.uiCSP = s.buildUICSP()
	if !s.secure && !isLoopbackHost(u.Hostname()) {
		log.Warn("api: public_url is not https; browsers refuse passkeys and the session cookie is sent in clear text", "public_url", cfg.PublicURL)
	}

	if s.access = deps.Access; s.access == nil {
		s.access = access.New(deps.Store)
		s.access.OnlyAdminsDrive = cfg.Sandbox.Disabled
	}
	if s.guard = deps.Guard; s.guard == nil {
		s.guard = guard.New(deps.Store, s.access, deps.Bus, log)
	}
	if s.approvals = deps.Approvals; s.approvals == nil {
		s.approvals = approval.New(deps.Store, s.access, deps.Bus, log)
	}
	if s.auth, err = newAuth(s); err != nil {
		cancel()
		return nil, err
	}
	if s.push, err = newPusher(s); err != nil {
		cancel()
		return nil, err
	}
	// Storing a token costs a request to GitHub: a few in a row while
	// somebody gets a token right, then one every half minute.
	s.integ.limit = newIntegLimiter(s.now)
	s.routes()
	s.access.OnShares(s.withdraw)

	s.auth.start()
	s.push.start()
	return s, nil
}

func buildVersion(v string) string {
	if v != "" {
		return v
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, kv := range info.Settings {
			if kv.Key == "vcs.revision" && kv.Value != "" {
				return kv.Value
			}
		}
	}
	return "dev"
}

// hostOnly is a host[:port] reduced to its lower-case host name.
func hostOnly(hostport string) string {
	h := strings.ToLower(strings.TrimSpace(hostport))
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return strings.TrimSuffix(h, ".")
}

// Stopping says that galactusd is about to shut down: terminals that end from
// now on do so for that reason, and their pages connect again.
func (s *Server) Stopping() { s.stopping.Store(true) }

// Close stops the push notifier and the session janitor and ends every live
// stream. The handler must not be used afterwards.
func (s *Server) Close() error {
	s.cancel()
	s.wg.Wait()
	return nil
}

// Handler is the handler for the UI and the API. Requests for preview hosts
// belong to internal/preview; cmd/galactusd routes by Host header before
// this handler (preview.Service.Route).
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Should the Host routing in front of this handler ever be missing,
		// a preview host must still never be answered with the UI or the
		// API: the page there is untrusted and would then be same-origin
		// with a copy of the UI.
		if s.isPreviewHost(r.Host) {
			s.uiHeaders(w.Header())
			httpError(w, http.StatusMisdirectedRequest, "this host name serves previews, not the Galactus UI")
			return
		}
		// The split is made on the path exactly as received. Anything that is
		// not literally under /api/ or /internal/ goes to the static handler,
		// which serves no data, so path tricks cannot skip the login check.
		p := r.URL.Path
		switch {
		case p == "/api" || strings.HasPrefix(p, "/api/"):
			s.serveAPI(w, r)
		case p == "/internal" || strings.HasPrefix(p, internalPrefix):
			s.serveInternal(w, r)
		default:
			s.serveStatic(w, r)
		}
	})
}

func (s *Server) isPreviewHost(host string) bool {
	if s.previewDomain == "" {
		return false
	}
	h := hostOnly(host)
	return h == s.previewDomain || strings.HasSuffix(h, "."+s.previewDomain)
}

func (s *Server) serveStatic(w http.ResponseWriter, r *http.Request) {
	s.uiHeaders(w.Header())
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		httpError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s.deps.Static.ServeHTTP(w, r)
}

type sessionKey struct{}

// loginSession is the login session of an authenticated API request.
func loginSession(r *http.Request) *session {
	sess, _ := r.Context().Value(sessionKey{}).(*session)
	return sess
}

var (
	uploadPathRe   = regexp.MustCompile(`^` + apiPrefix + `/(sessions/[^/]+/files|attachments|attachments/uploads/[^/]+)$`)
	downloadPathRe = regexp.MustCompile(`^` + apiPrefix + `/sessions/[^/]+/artifacts/[^/]+$`)
	openPathRe     = regexp.MustCompile(`^` + apiPrefix + `/previews/([a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)/open$`)
)

func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	s.uiHeaders(h)
	h.Set("Cache-Control", "no-store")

	// The one API address a browser tab navigates to. It has its own rules
	// (previews.go) in place of the fetch-only rules below.
	if m := openPathRe.FindStringSubmatch(r.URL.Path); m != nil {
		s.openPreview(w, r, m[1])
		return
	}

	if msg := s.checkAPIRequest(r); msg != "" {
		httpError(w, http.StatusForbidden, msg)
		return
	}
	limit := int64(maxJSONBody)
	if (r.Method == http.MethodPost || r.Method == http.MethodPut) && uploadPathRe.MatchString(r.URL.Path) {
		limit = maxUploadBody
	} else if r.Method == http.MethodPost && r.URL.Path == importPath {
		limit = maxImportBody
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)

	if strings.HasPrefix(r.URL.Path, authPrefix) {
		serveMux(s.authMux, w, r)
		return
	}

	// Authentication comes before routing so that an anonymous client cannot
	// tell an existing route from a missing one.
	sess, err := s.auth.authenticate(w, r)
	if err != nil {
		s.log.Error("api: session lookup failed", "err", err)
		httpError(w, http.StatusInternalServerError, "session lookup failed")
		return
	}
	if sess == nil {
		httpError(w, http.StatusUnauthorized, "login required")
		return
	}
	ctx, done := s.auth.attach(r.Context(), sess)
	defer done()
	ctx = context.WithValue(ctx, sessionKey{}, sess)
	ctx = context.WithValue(ctx, userKey{}, sess.user)
	// What the request starts or creates is the user's: the session
	// manager and the node service read it from here.
	ctx = core.WithActor(ctx, sess.user.ID)
	if key := r.Header.Get("Idempotency-Key"); key != "" {
		if len(key) > core.MaxRequestKey {
			httpError(w, http.StatusBadRequest, "the Idempotency-Key is too long")
			return
		}
		ctx = core.WithRequestKey(ctx, key)
	}
	serveMux(s.apiMux, w, r.WithContext(ctx))
}

// serveMux runs the mux but answers unknown routes and wrong methods in the
// API's JSON error format instead of net/http's plain text.
func serveMux(mux *http.ServeMux, w http.ResponseWriter, r *http.Request) {
	if h, pattern := mux.Handler(r); pattern == "" {
		rec := &statusRecorder{header: http.Header{}}
		h.ServeHTTP(rec, r)
		if allow := rec.header.Get("Allow"); allow != "" {
			w.Header().Set("Allow", allow)
		}
		if rec.status == 0 {
			rec.status = http.StatusNotFound
		}
		httpError(w, rec.status, strings.ToLower(http.StatusText(rec.status)))
		return
	}
	mux.ServeHTTP(w, r)
}

type statusRecorder struct {
	header http.Header
	status int
}

func (r *statusRecorder) Header() http.Header { return r.header }
func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
}
func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return len(b), nil
}

// ------------------------------------------------------------ request checks

func isUnsafeMethod(m string) bool {
	return m != http.MethodGet && m != http.MethodHead && m != http.MethodOptions
}

func isWebSocketUpgrade(r *http.Request) bool {
	return headerHasToken(r.Header, "Connection", "upgrade") && headerHasToken(r.Header, "Upgrade", "websocket")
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

// checkAPIRequest decides whether a browser request may reach the API at
// all. It returns a reason when the request is refused.
//
// The session cookie is SameSite=Strict, which already keeps it off
// cross-site requests. The checks here are the second line. They matter most
// for pages that are the same site without being the UI: when the preview
// domain shares a registrable domain with the UI, a previewed page's
// requests to the API carry the cookie, and it is these rules (fetch
// metadata, Origin) that refuse them.
func (s *Server) checkAPIRequest(r *http.Request) string {
	unsafe := isUnsafeMethod(r.Method)
	ws := isWebSocketUpgrade(r)

	// Fetch metadata is sent by every current browser and cannot be set by
	// page script. Absent means an old browser or a non-browser client; those
	// fall through to the Origin rule below.
	site := r.Header.Get("Sec-Fetch-Site")
	switch site {
	case "", "same-origin":
	case "none":
		// Typed into the address bar. Never legitimate for a state change.
		if unsafe || ws {
			return "cross-site request refused"
		}
	default:
		return "cross-site request refused"
	}
	// The UI talks to the API with fetch, EventSource and WebSocket only.
	// Refusing every other destination means API responses can never be
	// loaded as an image, a frame, a script or a top-level document. A
	// WebSocket handshake can only come from the WebSocket API, so it is not
	// held to what a particular browser calls its destination.
	if dest := r.Header.Get("Sec-Fetch-Dest"); !ws && dest != "" && dest != "empty" {
		// One exception: an artifact may be saved by following a link in the
		// UI itself. The response is an attachment and never rendered.
		download := dest == "document" && site == "same-origin" &&
			r.Method == http.MethodGet && downloadPathRe.MatchString(r.URL.Path)
		if !download {
			return "the API only answers fetch and WebSocket requests"
		}
	}
	if unsafe && r.Header.Get("Sec-Fetch-Mode") == "navigate" {
		return "form submissions to the API are refused"
	}

	if unsafe || ws {
		// Browsers attach Origin to every non-GET request and to every
		// WebSocket handshake, so requiring it costs the UI nothing and
		// leaves no "header missing" hole.
		if !s.sameOrigin(r.Header.Get("Origin")) {
			return "origin not allowed"
		}
	}
	return ""
}

func (s *Server) sameOrigin(header string) bool {
	if header == "" || header == "null" {
		return false
	}
	_, o, err := parseOrigin(header)
	return err == nil && o == s.origin
}

// parseOrigin normalises a URL to its origin: lower-case host, default port
// removed. It refuses anything that carries more than an origin, so a
// public_url with a path (which cookies and the CSP could not honour) is a
// configuration error rather than a silent misbehaviour.
func parseOrigin(raw string) (*url.URL, string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, "", err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, "", errors.New("scheme must be http or https")
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, "", errors.New("must be scheme://host[:port] without path, query or credentials")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return nil, "", errors.New("host is empty")
	}
	port := u.Port()
	if (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return &url.URL{Scheme: u.Scheme, Host: host}, u.Scheme + "://" + host, nil
}

func isLoopbackHost(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ------------------------------------------------------------------ headers

// buildUICSP is the policy for the UI and the API. The UI is self-contained:
// everything is loaded from our own origin, nothing is inline (scripts and
// styles alike), nothing is framed.
func (s *Server) buildUICSP() string {
	ws := "ws://" + s.originURL.Host
	if s.secure {
		ws = "wss://" + s.originURL.Host
	}
	return strings.Join([]string{
		"default-src 'none'",
		"script-src 'self'",
		"style-src 'self'",
		"img-src 'self' data: blob:",
		"font-src 'self'",
		// 'self' covers WebSockets only in newer browsers, hence the explicit entry.
		"connect-src 'self' " + ws,
		"media-src 'self' blob:",
		"manifest-src 'self'",
		"worker-src 'self'",
		"frame-src 'none'",
		"object-src 'none'",
		"base-uri 'none'",
		"form-action 'self'",
		"frame-ancestors 'none'",
	}, "; ")
}

const hstsValue = "max-age=31536000"

func (s *Server) uiHeaders(h http.Header) {
	h.Set("Content-Security-Policy", s.uiCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	// Not "no-referrer": with that policy browsers send "Origin: null" on
	// same-origin POSTs, which the CSRF check would then have to accept.
	h.Set("Referrer-Policy", "same-origin")
	// Puts every UI and API document in its own browsing context group, so a
	// window opened by (or opening) a previewed app or any other site gets no
	// handle to the UI's window at all, not even the cross-origin one that
	// allows navigating it or posting messages to it.
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "accelerometer=(), camera=(), geolocation=(), gyroscope=(), magnetometer=(), microphone=(self), payment=(), usb=(), publickey-credentials-get=(self), publickey-credentials-create=(self)")
	if s.secure {
		h.Set("Strict-Transport-Security", hstsValue)
	}
}

// ------------------------------------------------------------- JSON helpers

type errorBody struct {
	Error string `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "encoding response failed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}

func httpError(w http.ResponseWriter, status int, msg string) {
	b, _ := json.Marshal(errorBody{Error: msg})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}

var empty = struct{}{}

// writeErr maps an error from a core interface to a status code. Messages
// are passed through: the caller is the logged-in owner and needs them (the
// contract asks for it on 503).
func (s *Server) writeErr(w http.ResponseWriter, r *http.Request, err error) {
	var tooBig *http.MaxBytesError
	status := http.StatusInternalServerError
	if s.stopping.Load() && (!isUnsafeMethod(r.Method) || r.Header.Get("Idempotency-Key") != "") {
		// Whatever went wrong, the stop may have caused it: a connection to a
		// server that it closed looks like any other failure. The request is
		// known when it is sent again, and gets the real answer then.
		err = fmt.Errorf("%w: %v", core.ErrRestarting, err)
	}
	switch {
	case errors.Is(err, core.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, core.ErrConflict):
		status = http.StatusConflict
	case errors.Is(err, core.ErrInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, core.ErrForbidden), errors.Is(err, core.ErrRefused), errors.Is(err, core.ErrApproval):
		status = http.StatusForbidden
	case errors.Is(err, core.ErrNoAccount):
		// The UI shows when an account frees up; null when nobody knows.
		var until *time.Time
		var na *core.NoAccountError
		if errors.As(err, &na) && !na.Until.IsZero() {
			t := na.Until.UTC()
			until = &t
		}
		writeJSON(w, http.StatusServiceUnavailable, struct {
			Error string     `json:"error"`
			Until *time.Time `json:"until"`
		}{err.Error(), until})
		return
	case errors.Is(err, core.ErrRestarting):
		// The UI and the CLI repeat such a request by themselves.
		w.Header().Set("Retry-After", "2")
		writeJSON(w, http.StatusServiceUnavailable, struct {
			Error      string `json:"error"`
			Restarting bool   `json:"restarting"`
		}{err.Error(), true})
		return
	case errors.Is(err, core.ErrNoSpace):
		httpError(w, http.StatusInsufficientStorage, err.Error())
		return
	case errors.Is(err, core.ErrNoCapacity):
		status = http.StatusServiceUnavailable
	case errors.As(err, &tooBig):
		status = http.StatusRequestEntityTooLarge
	case errors.Is(err, context.Canceled):
		// The client is gone; the status is for the access log only.
		status = 499
	case errors.Is(err, context.DeadlineExceeded):
		status = http.StatusGatewayTimeout
	}
	if status >= 500 && status != http.StatusServiceUnavailable {
		s.log.Error("api: request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	}
	httpError(w, status, err.Error())
}

// missing answers a route whose optional collaborator was not wired.
func missing(w http.ResponseWriter, what string) {
	httpError(w, http.StatusNotImplemented, what+" is not available on this server")
}

// readJSON decodes the request body into v. It insists on a JSON content
// type: that is what makes every state-changing request non-"simple" in the
// CORS sense, so no cross-origin form or no-cors fetch can produce one.
// With optional set, an empty body leaves v untouched.
func readJSON(w http.ResponseWriter, r *http.Request, v any, optional bool) bool {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			httpError(w, http.StatusRequestEntityTooLarge, "request body too large")
		} else {
			httpError(w, http.StatusBadRequest, "reading request body failed")
		}
		return false
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		if optional {
			return true
		}
		httpError(w, http.StatusBadRequest, "request body is empty")
		return false
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		httpError(w, http.StatusUnsupportedMediaType, "content type must be application/json")
		return false
	}
	if err := json.Unmarshal(body, v); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return false
	}
	return true
}

func list[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}

// writeAny sends a value whose type this package does not know (results of
// the adapter functions in Deps). A nil value is {} and a nil slice [], so
// the UI never has to deal with null.
func writeAny(w http.ResponseWriter, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "encoding response failed")
		return
	}
	if string(b) == "null" {
		b = []byte("{}")
		if rv := reflect.ValueOf(v); rv.IsValid() && rv.Kind() == reflect.Slice {
			b = []byte("[]")
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(b, '\n'))
}

// peerIP is the address of the peer, whatever headers say. A peer on a unix
// socket counts as loopback: net/http gives such requests the RemoteAddr
// "@" (an unnamed socket) or a path, and whoever can open the socket is on
// this machine.
func peerIP(r *http.Request) net.IP {
	if strings.HasPrefix(r.RemoteAddr, "@") || strings.HasPrefix(r.RemoteAddr, "/") {
		return net.IPv4(127, 0, 0, 1)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return net.ParseIP(host)
}

// clientIP is the address rate limits are keyed on and that is logged. With
// config.TrustProxy the reverse proxy in front of galactusd appends the
// address it saw as the last X-Forwarded-For element; earlier elements are
// client-supplied and ignored. Without it headers are not consulted at all,
// because then anybody who reaches the listener could choose their address.
func (s *Server) clientIP(r *http.Request) string {
	ip := peerIP(r)
	if s.cfg.TrustProxy {
		if vals := r.Header.Values("X-Forwarded-For"); len(vals) > 0 {
			parts := strings.Split(vals[len(vals)-1], ",")
			if fwd := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); fwd != nil {
				ip = fwd
			}
		}
	}
	if ip == nil {
		return "unknown"
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	// One customer usually owns a whole /64.
	return ip.Mask(net.CIDRMask(64, 128)).String()
}
