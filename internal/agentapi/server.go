// Package agentapi serves each agent session its private API on a unix
// socket. The `galactus` CLI inside the session sandbox is the client; the
// protocol is in the wire subpackage.
//
// Scoping is by socket: one listener per session, and every handler acts for
// that session, its project and its working tree only. Nothing in a request
// can name another session or project.
package agentapi

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/model3d"
	"github.com/megakuul/galactus/internal/storage"
)

// maxSocketPath is the usable sun_path length on the strictest supported
// platform (macOS: 104 bytes including the terminating NUL).
const maxSocketPath = 103

// Deps is what the agent API is built from. Nodes, Inbox, Projects, Bus and
// SocketDir are required. A nil Deployments or Previews, or an empty
// ArtifactsDir, switches the corresponding commands off: they then tell the
// agent that the feature is not available instead of failing obscurely.
// AccountLister is what this package needs of core.Accounts.
type AccountLister interface {
	List(ctx context.Context) ([]core.Account, error)
	ReportUsage(ctx context.Context, id string, u core.Usage) error
}

type Deps struct {
	Nodes       core.Nodes
	Inbox       core.Inbox
	Projects    core.Projects
	Bus         core.Bus
	Deployments core.Deployments
	// Previews backs `galactus screen`, the only links a session can make.
	Previews core.Previews
	// Access, when set, shows each session only the nodes and model
	// accounts that the user it works for may use.
	Access core.Access
	// ServerLoad, when set, is what was measured of the server the sessions
	// share, for `galactus doctor`; nil if nothing was.
	ServerLoad func(ctx context.Context) *core.ServerLoad
	// Accounts backs `galactus models` and says which account made or refused
	// pictures. Only the catalogue of models and the names of the accounts
	// the session may use leave this package. Nil: neither is known.
	Accounts AccountLister
	// SocketDir holds one socket per session. Keep it short: unix socket
	// paths are limited to about 100 bytes.
	SocketDir string
	// ArtifactsDir holds the files agents hand over with `galactus artifact`,
	// one directory per session.
	ArtifactsDir string
	// Disks places them (nil: all in ArtifactsDir).
	Disks *storage.Disks

	// Attachments keeps the pictures of questions. Nil: questions are text.
	Attachments *attach.Store

	// ArtifactMaxFile and ArtifactMaxSession cap one artifact and all
	// artifacts of a session, in bytes. Zero: 256 MiB and 1 GiB. An upload
	// over either is refused.
	ArtifactMaxFile    int64
	ArtifactMaxSession int64
	// ArtifactMaxTotal caps all artifacts of all sessions. An upload that
	// would exceed it evicts the oldest artifacts (of any session) first.
	// Zero: 10 GiB.
	ArtifactMaxTotal int64

	// Session looks a session up, to follow a handoff back: a successor may
	// read the questions and jobs of the sessions it continues. Nil: it sees
	// only its own.
	Session func(ctx context.Context, id string) (core.Session, error)

	// Sync backs `galactus sync`: it makes the project's fresh default
	// branch available in a checkout (sessionID is Session.Checkout()). The
	// wiring in cmd/galactusd fills it with an adapter over
	// (*project.Service).SyncCheckout, whose result type this package cannot
	// name:
	//
	//	Sync: func(ctx context.Context, p, s string) (core.SyncResult, error) {
	//		r, err := projects.SyncCheckout(ctx, p, s)
	//		return core.SyncResult(r), err
	//	},
	//
	// Nil: a Projects that implements Syncer is used; otherwise sync tells
	// the agent that it is not available.
	Sync func(ctx context.Context, projectID, sessionID string) (core.SyncResult, error)
	// CheckoutStatus adds the git view of the checkout (ahead, behind,
	// uncommitted, unpushed) to `galactus status`. The wiring fills it the
	// same way from (*project.Service).CheckoutStatus. Nil: a Projects that
	// implements CheckoutStatuser is used; otherwise status goes without.
	CheckoutStatus func(ctx context.Context, projectID, sessionID string) (core.CheckoutStatus, error)

	// Models3D has a paid service turn pictures into 3D models. Nil:
	// `galactus make3d` and `edit3d` are not available.
	Models3D *model3d.Service

	// SignCommit signs a git commit with the key of the user the session
	// works for right now. Nil: no commit is signed.
	SignCommit func(sessionID string, commit []byte) (signature string, err error)
	// Tests remembers what tests ran. Nil: nothing is remembered.
	Tests core.TestLog
	// Report takes what an agent says about a user who asked it for an
	// attack. Nil: `galactus report` is not available.
	Report func(ctx context.Context, sessionID, quote, reason string) error
}

type Server struct {
	deps Deps
	// delegates is set by SetDelegates; guarded by mu.
	delegates Delegates
	// rounds is set by SetRounds; guarded by mu.
	rounds core.OwnRounds

	// How long placement may take before the client is told why the job
	// waits, how often that explanation is recomputed, and after how long it
	// is repeated unchanged. Fields so tests can shorten them.
	queuedAfter  time.Duration
	queueRefresh time.Duration
	queueRepeat  time.Duration
	// downPatience is how long a job without a --queue-timeout waits for
	// machines that are down while others are up.
	downPatience time.Duration

	// shipLook is how often waiting checks of a delivery look for machines,
	// shipPatience how long `galactus ship` waits when none is on.
	shipLook, shipPatience time.Duration

	// jobReruns is how often a job is run again from the start after its
	// machine was lost for good (see runJob).
	jobReruns int

	// Per-session bounds on what an agent can pile up; fields so tests can
	// lower them.
	maxStreams, maxOpenQuestions, maxArtifacts int

	artifactMu sync.Mutex
	closeOnce  sync.Once

	// stopping: galactusd shuts down, see Stopping.
	stopping atomic.Bool

	stopBus func()
	done    chan struct{}

	mu       sync.Mutex
	sessions map[string]*session
}

var _ core.AgentSocket = (*Server)(nil)

// New returns a server with no sockets open. It follows session state changes
// on the bus so that `galactus status` reports the present; Close ends that.
func New(deps Deps) *Server {
	s := &Server{
		deps:             deps,
		queuedAfter:      time.Second,
		queueRefresh:     20 * time.Second,
		queueRepeat:      2 * time.Minute,
		downPatience:     10 * time.Minute,
		shipLook:         5 * time.Second,
		shipPatience:     time.Minute,
		jobReruns:        2,
		maxStreams:       32,
		maxOpenQuestions: 20,
		maxArtifacts:     200,
		sessions:         map[string]*session{},
		done:             make(chan struct{}),
	}
	if s.deps.ArtifactMaxFile <= 0 {
		s.deps.ArtifactMaxFile = 256 << 20
	}
	if s.deps.ArtifactMaxSession <= 0 {
		s.deps.ArtifactMaxSession = 1 << 30
	}
	if s.deps.ArtifactMaxTotal <= 0 {
		s.deps.ArtifactMaxTotal = 10 << 30
	}
	if s.deps.Sync == nil {
		if sy, ok := deps.Projects.(Syncer); ok {
			s.deps.Sync = sy.SyncCheckout
		}
	}
	if s.deps.CheckoutStatus == nil {
		if cs, ok := deps.Projects.(CheckoutStatuser); ok {
			s.deps.CheckoutStatus = cs.CheckoutStatus
		}
	}
	if deps.Bus != nil {
		ch, cancel := deps.Bus.Subscribe(core.TopicSessionState)
		s.stopBus = cancel
		go s.followSessions(ch)
	}
	return s
}

// Stopping says that galactusd is about to shut down. From now on the end of an
// agent, of its command or of its session no longer cancels the jobs they
// started on machines: those go on over the restart, and the agent finds them
// when it continues.
func (s *Server) Stopping() { s.stopping.Store(true) }

// cancelLeft cancels what still runs for a session that was closed: jobs from
// before a restart of galactusd, which no stream of its socket belongs to.
func (s *Server) cancelLeft(sessionID string) {
	if s.deps.Nodes == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	jobs, err := s.deps.Nodes.Jobs(ctx, sessionID)
	if err != nil {
		slog.Warn("agentapi: cannot look for jobs a closed session left behind", "session", sessionID, "err", err)
		return
	}
	for _, j := range jobs {
		if isFinal(j.State) || j.Detach || j.SessionID != sessionID {
			continue
		}
		if err := s.deps.Nodes.CancelJob(ctx, j.ID); err != nil {
			slog.Warn("agentapi: cancel the job of a closed session", "job", j.ID, "err", err)
		}
	}
}

// Close stops following the bus. Sockets are closed by their own closeFn.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		close(s.done)
		if s.stopBus != nil {
			s.stopBus()
		}
	})
	return nil
}

func (s *Server) followSessions(ch <-chan core.Message) {
	for {
		var m core.Message
		select {
		case <-s.done:
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			m = msg
		}
		var cur core.Session
		switch v := m.Payload.(type) {
		case core.Session:
			cur = v
		case *core.Session:
			if v == nil {
				continue
			}
			cur = *v
		default:
			continue
		}
		s.mu.Lock()
		ss := s.sessions[cur.ID]
		s.mu.Unlock()
		if ss != nil {
			ss.setLive(cur)
		}
		if cur.State == core.SessionClosed && !s.stopping.Load() {
			go s.cancelLeft(cur.ID)
		}
	}
}

// Active reports whether the agent of the session is waiting on galactus
// right now: a `galactus run` (or matrix, fetch) stream is attached, a
// followed job or deployment log is open, a deployment or backup request is in
// flight, or a blocking `galactus ask` / `answer --wait` is pending. The
// session manager uses it to tell a working agent from a stalled one.
func (s *Server) Active(sessionID string) bool {
	s.mu.Lock()
	ss := s.sessions[sessionID]
	s.mu.Unlock()
	return ss != nil && ss.busy.Load() > 0
}

// Asking reports whether the agent of a session stands still until a question
// is answered. After `galactus ask --no-wait` it works on, and this is false.
func (s *Server) Asking(sessionID string) bool {
	s.mu.Lock()
	ss := s.sessions[sessionID]
	s.mu.Unlock()
	return ss != nil && ss.asking.Load() > 0
}

// Open creates the session's socket and serves on it until closeFn is called.
// closeFn removes the socket and cancels the session's jobs that were not
// started with --detach.
func (s *Server) Open(ctx context.Context, sess core.Session, dir string) (string, func() error, error) {
	if sess.ID == "" || sess.ProjectID == "" {
		return "", nil, errors.New("agentapi: session needs an ID and a project ID")
	}
	if dir == "" || !filepath.IsAbs(dir) {
		return "", nil, fmt.Errorf("agentapi: working tree %q must be an absolute path", dir)
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	path, err := socketPath(s.deps.SocketDir, sess.ID)
	if err != nil {
		return "", nil, err
	}
	// The directory, not only the socket, is private: the socket's mode is
	// set after bind, and nobody else may connect in between.
	if err := os.MkdirAll(s.deps.SocketDir, 0o700); err != nil {
		return "", nil, fmt.Errorf("agentapi: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[sess.ID]; ok {
		return "", nil, fmt.Errorf("agentapi: socket for session %s is already open: %w", sess.ID, core.ErrConflict)
	}
	// A leftover from a crashed control plane would make bind fail.
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSocket != 0 {
		_ = os.Remove(path)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return "", nil, fmt.Errorf("agentapi: listen: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return "", nil, fmt.Errorf("agentapi: %w", err)
	}

	// The socket file is removed by close, not by the listener: a late
	// listener close would otherwise unlink the socket of a reopened session.
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ss := newSession(s, sess, dir, path)
	ss.lineage = s.lineage(ctx, sess)
	ss.ln = ln
	s.sessions[sess.ID] = ss
	go func() {
		if err := ss.http.Serve(&limitListener{Listener: ln, max: maxSessionConns}); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("agentapi: serve", "session", sess.ID, "err", err)
		}
	}()
	return path, sync.OnceValue(ss.close), nil
}

// lineage returns the IDs of the sessions sess continues through handoffs,
// and its own. The chain is fixed when a session is created.
func (s *Server) lineage(ctx context.Context, sess core.Session) map[string]bool {
	ids := map[string]bool{sess.ID: true}
	for s.deps.Session != nil && sess.HandoffFrom != "" && !ids[sess.HandoffFrom] {
		prev, err := s.deps.Session(ctx, sess.HandoffFrom)
		if err != nil || prev.ProjectID != sess.ProjectID {
			break // deleted since
		}
		ids[prev.ID] = true
		sess = prev
	}
	return ids
}

func socketPath(dir, sessionID string) (string, error) {
	p := filepath.Join(dir, sessionID+".sock")
	if len(p) <= maxSocketPath {
		return p, nil
	}
	h := sha256.Sum256([]byte(sessionID))
	p = filepath.Join(dir, hex.EncodeToString(h[:6])+".sock")
	if len(p) <= maxSocketPath {
		return p, nil
	}
	return "", fmt.Errorf("agentapi: socket directory %q is too long for a unix socket path (max %d bytes)", dir, maxSocketPath)
}

func (s *Server) forget(ss *session) {
	s.mu.Lock()
	if s.sessions[ss.s.ID] == ss {
		delete(s.sessions, ss.s.ID)
	}
	s.mu.Unlock()
}

// ---------------------------------------------------------------- session

type session struct {
	srv *Server
	// s is the session as it was opened. Its ID, project and checkout never
	// change; everything else is read through current().
	s    core.Session
	dir  string
	path string
	ln   net.Listener
	http *http.Server

	// ctx ends when the session closes; requests and non-detached jobs
	// derive from it.
	ctx    context.Context
	cancel context.CancelCauseFunc

	// lineage: this session and those it continues after handoffs.
	lineage map[string]bool

	// busy counts requests during which the agent waits on galactus.
	busy atomic.Int32
	// asking counts those of them that wait for an answer of the user.
	asking atomic.Int32
	// streams counts open run streams, bounded by maxStreams.
	streams atomic.Int32
	// delegating counts the delegates this session waits for (delegate.go).
	delegating atomic.Int32

	mu    sync.Mutex
	check *checkRun // the one under way, or the last (brief.go)
	// shipping are the checks before a delivery, likewise (shipchecks.go).
	shipping *shipRun
	live     core.Session
	closed   bool
	hinted   map[string]bool // machines betterMachine has pointed out
	jobs     map[string]*jobEntry
	order    []string // job IDs, oldest first, for eviction
	conns    map[net.Conn]struct{}
}

func newSession(srv *Server, s core.Session, dir, path string) *session {
	ctx, cancel := context.WithCancelCause(context.Background())
	ss := &session{
		srv: srv, s: s, live: s, dir: dir, path: path,
		ctx: ctx, cancel: cancel,
		jobs:  map[string]*jobEntry{},
		conns: map[net.Conn]struct{}{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+wire.PathNodes, ss.handleNodes)
	mux.HandleFunc("POST "+wire.PathRun, ss.handleRun)
	mux.HandleFunc("GET "+wire.PathJobs, ss.handleJobs)
	mux.HandleFunc("POST "+wire.PathJobCancel, ss.handleCancel)
	mux.HandleFunc("GET "+wire.PathJobLogs, ss.handleLogs)
	mux.HandleFunc("GET "+wire.PathQuestions, ss.handleQuestions)
	mux.HandleFunc("POST "+wire.PathQuestions, ss.handleAsk)
	mux.HandleFunc("GET "+wire.PathQuestion, ss.handleQuestion)
	mux.HandleFunc("POST "+wire.PathQuestionImages, ss.handleQuestionImage)
	mux.HandleFunc("GET "+wire.PathScreenshot, ss.handleScreenshot)
	mux.HandleFunc("POST "+wire.PathScreens, ss.handleScreenCreate)
	mux.HandleFunc("DELETE "+wire.PathScreen, ss.handleScreenDelete)
	mux.HandleFunc("POST "+wire.PathPR, ss.handleShip)
	mux.HandleFunc("POST "+wire.PathShip, ss.handleShip)
	mux.HandleFunc("GET "+wire.PathStatus, ss.handleStatus)
	mux.HandleFunc("POST "+wire.PathSync, ss.handleSync)
	mux.HandleFunc("POST "+wire.PathSignCommit, ss.handleSignCommit)
	mux.HandleFunc("POST "+wire.PathReport, ss.handleReport)
	mux.HandleFunc("GET "+wire.PathDoctor, ss.handleDoctor)
	mux.HandleFunc("GET "+wire.PathModels, ss.handleModels)
	mux.HandleFunc("GET "+wire.PathArtifacts, ss.handleArtifacts)
	mux.HandleFunc("POST "+wire.PathArtifacts, ss.handleArtifactPut)
	mux.HandleFunc("DELETE "+wire.PathArtifact, ss.handleArtifactDelete)
	mux.HandleFunc("GET "+wire.PathClusters, ss.handleClusters)
	mux.HandleFunc("GET "+wire.PathDeployments, ss.handleDeployments)
	mux.HandleFunc("POST "+wire.PathDeployments, ss.handleDeploy)
	mux.HandleFunc("GET "+wire.PathDeployment, ss.handleDeployment)
	mux.HandleFunc("GET "+wire.PathDeploymentLogs, ss.handleDeploymentLogs)
	mux.HandleFunc("POST "+wire.PathRollback, ss.handleRollback)
	mux.HandleFunc("POST "+wire.PathDelegate, ss.handleDelegate)
	mux.HandleFunc("POST "+wire.PathPictures, ss.handlePictures)
	mux.HandleFunc("POST "+wire.PathModels3D, ss.handleModel3DStart)
	mux.HandleFunc("GET "+wire.PathModel3D, ss.handleModel3D)
	mux.HandleFunc("GET "+wire.PathModel3DFile, ss.handleModel3DFile)
	mux.HandleFunc("GET "+wire.PathModel3DTools, ss.handleModel3DTools)
	mux.HandleFunc("POST "+wire.PathModel3DEdits, ss.handleModel3DEdit)
	mux.HandleFunc("GET "+wire.PathModel3DMoves, ss.handleModel3DMoves)
	mux.HandleFunc("GET "+wire.PathBrief, ss.handleSituation)
	mux.HandleFunc("POST "+wire.PathBrief, ss.handleBrief)
	mux.HandleFunc("POST "+wire.PathRound, ss.handleRound)
	mux.HandleFunc("POST "+wire.PathCheck, ss.handleCheck)
	mux.HandleFunc("GET "+wire.PathTests, ss.handleTests)
	mux.HandleFunc("POST "+wire.PathTests, ss.handleTestNote)
	mux.HandleFunc("GET "+wire.PathBackups, ss.handleBackups)
	mux.HandleFunc("POST "+wire.PathBackups, ss.handleBackup)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, wire.CodeNotFound, "no such endpoint: "+r.Method+" "+r.URL.Path+" (is the galactus CLI newer than the control plane?)")
	})
	ss.http = &http.Server{
		Handler:     mux,
		BaseContext: func(net.Listener) context.Context { return ctx },
		// See connlimit.go. Streams are hijacked and not subject to these.
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
	}
	return ss
}

// current returns the session as last published on the bus.
func (ss *session) current() core.Session {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.live
}

func (ss *session) setLive(cur core.Session) {
	if cur.ID != ss.s.ID || cur.ProjectID != ss.s.ProjectID {
		return
	}
	ss.mu.Lock()
	ss.live = cur
	ss.mu.Unlock()
}

// enter marks the agent as waiting on galactus until the returned function
// is called.
func (ss *session) enter() func() {
	ss.busy.Add(1)
	return sync.OnceFunc(func() { ss.busy.Add(-1) })
}

func (ss *session) close() error {
	ss.mu.Lock()
	if ss.closed {
		ss.mu.Unlock()
		return nil
	}
	ss.closed = true
	var cancel []*jobEntry
	for _, j := range ss.jobs {
		if !j.detached {
			cancel = append(cancel, j)
		}
	}
	conns := ss.conns
	ss.conns = map[net.Conn]struct{}{}
	ss.mu.Unlock()

	if ss.srv.stopping.Load() {
		ss.cancel(core.ErrRestarting) // see Stopping
	} else {
		ss.cancel(nil)
		for _, j := range cancel {
			j.cancel()
		}
	}
	err := ss.http.Close()
	// Serve may not have taken ownership of the listener yet.
	_ = ss.ln.Close()
	// Hijacked stream connections are not closed by http.Server.Close.
	for c := range conns {
		c.Close()
	}
	if rmErr := os.Remove(ss.path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) && err == nil {
		err = rmErr
	}
	ss.srv.forget(ss)
	return err
}

func (ss *session) trackConn(c net.Conn) bool {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.closed {
		return false
	}
	ss.conns[c] = struct{}{}
	return true
}

func (ss *session) untrackConn(c net.Conn) {
	ss.mu.Lock()
	delete(ss.conns, c)
	ss.mu.Unlock()
}

// ---------------------------------------------------------------- streams

// streamConn is the hijacked connection of one `galactus run`.
type streamConn struct {
	conn net.Conn
	br   *bufio.Reader

	mu   sync.Mutex
	dead bool
}

// upgrade switches the request to the frame protocol. The caller must call
// done when finished. ok is false when the response was already written.
func (ss *session) upgrade(w http.ResponseWriter, r *http.Request) (sc *streamConn, done func(), ok bool) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), wire.RunUpgrade) {
		writeErr(w, http.StatusUpgradeRequired, wire.CodeBadRequest, "this endpoint needs Upgrade: "+wire.RunUpgrade)
		return nil, nil, false
	}
	if n := ss.streams.Add(1); n > int32(ss.srv.maxStreams) {
		ss.streams.Add(-1)
		writeErr(w, http.StatusTooManyRequests, wire.CodeConflict, fmt.Sprintf("this session already has %d run, matrix or fetch streams open, the most it may have; wait for some to end, or start long-running servers with --detach", ss.srv.maxStreams))
		return nil, nil, false
	}
	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		ss.streams.Add(-1)
		writeErr(w, http.StatusInternalServerError, wire.CodeInternal, "cannot stream: "+err.Error())
		return nil, nil, false
	}
	if !ss.trackConn(conn) {
		ss.streams.Add(-1)
		conn.Close()
		return nil, nil, false
	}
	leave := ss.enter()
	done = sync.OnceFunc(func() {
		ss.streams.Add(-1)
		leave()
		ss.untrackConn(conn)
		conn.Close()
	})
	if _, err := brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + wire.RunUpgrade + "\r\n\r\n"); err != nil {
		done()
		return nil, nil, false
	}
	if err := brw.Flush(); err != nil {
		done()
		return nil, nil, false
	}
	return &streamConn{conn: conn, br: brw.Reader}, done, true
}

// send writes a frame unless the client is gone. A job's output is stored by
// the scheduler regardless, so a failed write is not an error for the job.
func (c *streamConn) send(typ byte, p []byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead {
		return false
	}
	for {
		n := min(len(p), wire.MaxFrame)
		if err := wire.WriteFrame(c.conn, typ, p[:n]); err != nil {
			c.dead = true
			c.conn.Close()
			return false
		}
		p = p[n:]
		if len(p) == 0 {
			return true
		}
	}
}

func (c *streamConn) sendJSON(typ byte, v any) bool {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only wire types are sent
	}
	return c.send(typ, b)
}

// frameWriter turns writes into frames of one type.
type frameWriter struct {
	c   *streamConn
	typ byte
}

func (f frameWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if !f.c.send(f.typ, p) {
		return 0, errors.New("the client disconnected")
	}
	return len(p), nil
}

// ---------------------------------------------------------------- helpers

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("agentapi: write response", "err", err)
	}
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(wire.Error{Code: code, Message: msg})
}

// coreErr maps errors from the core services to an HTTP status and code.
func coreErr(err error) (int, wire.Error) {
	switch {
	// First: whatever else such an error wraps, the agent must not retry.
	case errors.Is(err, core.ErrHostKeyChanged):
		return http.StatusBadGateway, wire.Error{Code: wire.CodeHostKeyChanged, Message: err.Error() + ". " + hostKeyAdvice}
	case errors.Is(err, core.ErrNotFound):
		return http.StatusNotFound, wire.Error{Code: wire.CodeNotFound, Message: err.Error()}
	case errors.Is(err, core.ErrConflict):
		return http.StatusConflict, wire.Error{Code: wire.CodeConflict, Message: err.Error()}
	case errors.Is(err, core.ErrForbidden):
		return http.StatusForbidden, wire.Error{Code: wire.CodeForbidden, Message: err.Error()}
	case errors.Is(err, core.ErrInvalid):
		return http.StatusBadRequest, wire.Error{Code: wire.CodeBadRequest, Message: err.Error()}
	case errors.Is(err, context.Canceled):
		return http.StatusServiceUnavailable, wire.Error{Code: wire.CodeInternal, Message: "the session is closing"}
	default:
		return http.StatusInternalServerError, wire.Error{Code: wire.CodeInternal, Message: err.Error()}
	}
}

func writeCoreErr(w http.ResponseWriter, err error) {
	status, we := coreErr(err)
	writeErr(w, status, we.Code, we.Message)
}

func writeUnavailable(w http.ResponseWriter, msg string) {
	writeErr(w, http.StatusNotImplemented, wire.CodeUnavailable, msg)
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, "invalid request body: "+err.Error())
		return false
	}
	return true
}
