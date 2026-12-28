package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// ------------------------------------------------------------------- fakes

// recorder is shared by the fakes: it logs every call and can make all of
// them fail with one error.
type recorder struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (r *recorder) call(format string, args ...any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, fmt.Sprintf(format, args...))
	return r.err
}

func (r *recorder) setErr(err error) {
	r.mu.Lock()
	r.err = err
	r.mu.Unlock()
}

func (r *recorder) has(call string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		if c == call {
			return true
		}
	}
	return false
}

func (r *recorder) all() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.calls, "\n")
}

type fakeStore struct {
	core.Store // only the KV part is used by this package
	mu         sync.Mutex
	kv         map[string]map[string][]byte
	rec        *recorder // set by newEnv; nil in stores made on their own
	present    present   // see push_told_test.go
	device     *http.Client
}

func (s *fakeStore) ListSessions(context.Context, string) ([]core.Session, error) {
	return []core.Session{{ID: "s1", State: core.SessionIdle}}, nil
}

func newFakeStore() *fakeStore { return &fakeStore{kv: map[string]map[string][]byte{}} }

// Questions of a closed session s1 and of s0, which it continued; the fake
// inbox has only q1 as open.
func (s *fakeStore) ListQuestions(context.Context, string, bool) ([]core.Question, error) {
	return []core.Question{{ID: "q1", SessionID: "s1"}, {ID: "q2", SessionID: "s1"}, {ID: "q3", SessionID: "s0"}, {ID: "q4", SessionID: "other"}}, nil
}

func (s *fakeStore) GetSession(_ context.Context, id string) (core.Session, error) {
	return core.Session{ID: id}, nil
}

func (s *fakeStore) KVGet(_ context.Context, ns, key string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.kv[ns][key]
	if !ok {
		return nil, core.ErrNotFound
	}
	return bytes.Clone(v), nil
}

func (s *fakeStore) KVPut(_ context.Context, ns, key string, value []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kv[ns] == nil {
		s.kv[ns] = map[string][]byte{}
	}
	s.kv[ns][key] = bytes.Clone(value)
	return nil
}

func (s *fakeStore) KVDelete(_ context.Context, ns, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.kv[ns], key)
	return nil
}

func (s *fakeStore) KVList(_ context.Context, ns string) (map[string][]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string][]byte{}
	for k, v := range s.kv[ns] {
		out[k] = bytes.Clone(v)
	}
	return out, nil
}

func (s *fakeStore) count(ns string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.kv[ns])
}

type fakeProjects struct {
	core.Projects
	rec *recorder
}

func (f *fakeProjects) Create(_ context.Context, in core.CreateProject) (core.Project, error) {
	return core.Project{ID: "p-new", Name: in.Name}, f.rec.call("Projects.Create %s", in.Name)
}
func (f *fakeProjects) Get(_ context.Context, id string) (core.Project, error) {
	return core.Project{ID: id, Slug: "slug-" + id, Name: "Proj " + id, Accounts: []string{"theirs"}}, f.rec.call("Projects.Get %s", id)
}
func (f *fakeProjects) List(context.Context) ([]core.Project, error) {
	return []core.Project{{ID: "p1", Name: "Proj p1"}}, f.rec.call("Projects.List")
}
func (f *fakeProjects) Archive(_ context.Context, id string) error {
	return f.rec.call("Projects.Archive %s", id)
}
func (f *fakeProjects) Memory(_ context.Context, id string) (core.Memory, error) {
	return core.Memory{Idea: "the idea"}, f.rec.call("Projects.Memory %s", id)
}
func (f *fakeProjects) OpenPR(_ context.Context, projectID, sessionID, title, body string) (core.PullRequest, error) {
	return core.PullRequest{Number: 7, URL: "https://github.com/o/r/pull/7", Title: title},
		f.rec.call("Projects.OpenPR %s %s %s %s", projectID, sessionID, title, body)
}

type fakeSessions struct {
	cleanup  *core.CleanupSettings
	atLimit  *core.AtLimit
	followUp *core.FollowUpSettings
	core.Sessions
	rec *recorder

	mu   sync.Mutex
	term *fakeTerm
}

func (f *fakeSessions) Start(_ context.Context, in core.StartSession) (core.Session, error) {
	if in.Agent != "" || in.Model != "" {
		_ = f.rec.call("Sessions.Start options %s %s %s %s %q", in.Agent, in.AccountID, in.Model, in.Effort, in.Title)
	}
	return core.Session{ID: "s-new", ProjectID: in.ProjectID, Title: in.Title},
		f.rec.call("Sessions.Start %s %q%s", in.ProjectID, in.Prompt, fileList(in.Files))
}
func (f *fakeSessions) Get(_ context.Context, id string) (core.Session, error) {
	sess := core.Session{ID: id, ProjectID: "p1", State: core.SessionIdle}
	switch id {
	case "s-closed":
		sess.State = core.SessionClosed
	case "s-handoff":
		// Continues the work of s1 in s1's working tree.
		sess.CheckoutID = "s1"
	}
	return sess, f.rec.call("Sessions.Get %s", id)
}
func (f *fakeSessions) List(_ context.Context, projectID string) ([]core.Session, error) {
	return []core.Session{
		{ID: "s1", ProjectID: "p1", State: core.SessionWaiting},
		{ID: "s2", ProjectID: "p1", State: core.SessionRunning},
		{ID: "s3", ProjectID: "p1", State: core.SessionClosed},
	}, f.rec.call("Sessions.List %s", projectID)
}
func (f *fakeSessions) Send(_ context.Context, id, text string) error {
	return f.rec.call("Sessions.Send %s %s", id, text)
}
func (f *fakeSessions) Interrupt(_ context.Context, id string) error {
	return f.rec.call("Sessions.Interrupt %s", id)
}
func (f *fakeSessions) SetAutoResume(_ context.Context, id string, on bool) error {
	return f.rec.call("Sessions.SetAutoResume %s %v", id, on)
}
func (f *fakeSessions) AutoResume(_ context.Context, id string) (bool, error) {
	return true, f.rec.call("Sessions.AutoResume %s", id)
}
func (f *fakeSessions) SetKeepWindow(_ context.Context, id string, on bool) error {
	return f.rec.call("Sessions.SetKeepWindow %s %v", id, on)
}
func (f *fakeSessions) Pause(_ context.Context, id string) error {
	return f.rec.call("Sessions.Pause %s", id)
}
func (f *fakeSessions) Resume(_ context.Context, id string) error {
	return f.rec.call("Sessions.Resume %s", id)
}
func (f *fakeSessions) Close(_ context.Context, id string) error {
	return f.rec.call("Sessions.Close %s", id)
}
func (f *fakeSessions) Events(_ context.Context, id string, after int64, limit int) ([]core.Event, error) {
	return []core.Event{{SessionID: id, Seq: after + 1, Kind: core.EventUser, Data: []byte(`{"text":"hi"}`)}},
		f.rec.call("Sessions.Events %s %d %d", id, after, limit)
}
func (f *fakeSessions) Handoff(_ context.Context, id string, to core.HandoffTarget) (core.Session, error) {
	return core.Session{ID: "s-handoff", HandoffFrom: id, AccountID: to.AccountID}, f.rec.call("%s", strings.TrimRight(fmt.Sprintf("Sessions.Handoff %s %s %s %s", id, to.AccountID, to.Model, to.Effort), " "))
}
func (f *fakeSessions) newTerm() *fakeTerm {
	t := newFakeTerm()
	f.mu.Lock()
	f.term = t
	f.mu.Unlock()
	return t
}
func (f *fakeSessions) lastTerm() *fakeTerm {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.term
}
func (f *fakeSessions) Attach(_ context.Context, id string, cols, rows int) (core.Terminal, error) {
	if err := f.rec.call("Sessions.Attach %s %d %d", id, cols, rows); err != nil {
		return nil, err
	}
	return f.newTerm(), nil
}
func (f *fakeSessions) Login(_ context.Context, id string, cols, rows int) (core.Terminal, error) {
	if err := f.rec.call("Sessions.Login %s %d %d", id, cols, rows); err != nil {
		return nil, err
	}
	return f.newTerm(), nil
}

// fakeTerm is a terminal whose two directions are channels.
type fakeTerm struct {
	out     chan []byte // what the "process" prints
	in      chan []byte // what the bridge wrote to the "process"
	resized chan [2]int
	closed  chan struct{}
	once    sync.Once
	pending []byte
}

func newFakeTerm() *fakeTerm {
	return &fakeTerm{out: make(chan []byte, 16), in: make(chan []byte, 16), resized: make(chan [2]int, 16), closed: make(chan struct{})}
}

func (t *fakeTerm) Read(p []byte) (int, error) {
	if len(t.pending) == 0 {
		select {
		case b, ok := <-t.out:
			if !ok {
				return 0, io.EOF
			}
			t.pending = b
		case <-t.closed:
			return 0, io.EOF
		}
	}
	n := copy(p, t.pending)
	t.pending = t.pending[n:]
	return n, nil
}
func (t *fakeTerm) Write(p []byte) (int, error) {
	select {
	case t.in <- bytes.Clone(p):
		return len(p), nil
	case <-t.closed:
		return 0, io.ErrClosedPipe
	}
}
func (t *fakeTerm) Close() error {
	t.once.Do(func() { close(t.closed) })
	return nil
}
func (t *fakeTerm) Resize(cols, rows int) error {
	t.resized <- [2]int{cols, rows}
	return nil
}

type fakeAccounts struct {
	core.Accounts
	rec *recorder
}

func (f *fakeAccounts) List(context.Context) ([]core.Account, error) {
	return []core.Account{{ID: "a1", Provider: core.AgentClaude, Info: core.AgentInfo{
		LoggedIn: true, Plan: "Max", CheckedAt: time.Unix(1700000000, 0),
		Models: []core.Model{{ID: "claude-fable-5-2", Name: "Fable 5.2", Efforts: []string{"low", "high"}}},
	}}}, f.rec.call("Accounts.List")
}
func (f *fakeAccounts) Add(_ context.Context, provider core.AgentKind, label string) (core.Account, error) {
	return core.Account{ID: "a-new", Provider: provider, Label: label}, f.rec.call("Accounts.Add %s %s", provider, label)
}
func (f *fakeAccounts) Remove(_ context.Context, id string) error {
	return f.rec.call("Accounts.Remove %s", id)
}
func (f *fakeAccounts) SetDisabled(_ context.Context, id string, disabled bool) error {
	return f.rec.call("Accounts.SetDisabled %s %v", id, disabled)
}
func (f *fakeAccounts) SetSize(_ context.Context, id string, size float64) error {
	return f.rec.call("Accounts.SetSize %s %v", id, size)
}

func (f *fakeAccounts) SetHeadroom(_ context.Context, id string, percent int) error {
	return f.rec.call("Accounts.SetHeadroom %s %d", id, percent)
}

type fakeNodes struct {
	core.Nodes
	rec *recorder

	mu      sync.Mutex
	backend string // address Dial connects to
	// output feeds a followed job log; outputDone is closed when the
	// follower has stopped.
	output     chan []byte
	outputDone chan struct{}
	dialErr    error
}

func (f *fakeNodes) List(context.Context) ([]core.Node, error) {
	return []core.Node{
		{ID: "n1", Name: "laptop", Online: true, Load: proto.Load{RunningJobs: 2}},
		{ID: "n2", Name: "tower"},
	}, f.rec.call("Nodes.List")
}
func (f *fakeNodes) Get(_ context.Context, id string) (core.Node, error) {
	return core.Node{ID: id, Name: "laptop"}, f.rec.call("Nodes.Get %s", id)
}
func (f *fakeNodes) Remove(_ context.Context, id string) error {
	return f.rec.call("Nodes.Remove %s", id)
}
func (f *fakeNodes) SetLimits(_ context.Context, id string, l proto.Limits) error {
	return f.rec.call("Nodes.SetLimits %s %v", id, l.Cores)
}
func (f *fakeNodes) Rename(_ context.Context, id, name string) error {
	return f.rec.call("Nodes.Rename %s %s", id, name)
}
func (f *fakeNodes) NewEnrolToken(_ context.Context, ttl time.Duration) (string, error) {
	return "enrol-tok", f.rec.call("Nodes.NewEnrolToken %s", ttl)
}
func (f *fakeNodes) Jobs(_ context.Context, sessionID string) ([]core.Job, error) {
	return []core.Job{{ID: "j1", SessionID: sessionID}}, f.rec.call("Nodes.Jobs %s", sessionID)
}
func (f *fakeNodes) CancelJob(_ context.Context, id string) error {
	return f.rec.call("Nodes.CancelJob %s", id)
}
func (f *fakeNodes) Screenshot(_ context.Context, id string) ([]byte, error) {
	return []byte("\x89PNG\r\n\x1a\nfake"), f.rec.call("Nodes.Screenshot %s", id)
}
func (f *fakeNodes) Dial(ctx context.Context, nodeID, jobID string, port int) (io.ReadWriteCloser, error) {
	if err := f.rec.call("Nodes.Dial %s %q %d", nodeID, jobID, port); err != nil {
		return nil, err
	}
	f.mu.Lock()
	backend, dialErr := f.backend, f.dialErr
	f.mu.Unlock()
	if dialErr != nil {
		return nil, dialErr
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", backend)
}

type fakeInbox struct {
	core.Inbox
	rec *recorder

	mu    sync.Mutex
	moved map[string]string
	after []string // of i1
	ahead map[string][]core.IdeaAhead
}

func (f *fakeInbox) Answer(_ context.Context, id, answer string) error {
	return f.rec.call("Inbox.Answer %s %s", id, answer)
}
func (f *fakeInbox) Open(_ context.Context, projectID string) ([]core.Question, error) {
	return []core.Question{{ID: "q1", ProjectID: "p1", Text: "which?"}}, f.rec.call("Inbox.Open %s", projectID)
}
func (f *fakeInbox) AddIdea(_ context.Context, idea core.Idea) (core.Idea, error) {
	idea.ID = "i-new"
	return idea, f.rec.call("Inbox.AddIdea %s %s %s", idea.ProjectID, idea.Text, idea.Source)
}
func (f *fakeInbox) Ideas(_ context.Context, projectID string, unassigned bool) ([]core.Idea, error) {
	return []core.Idea{
		{ID: "i1", ProjectID: "p1", Text: "build a thing\nwith details", After: f.after},
		{ID: "i-taken", ProjectID: "p1", Text: "old", SessionID: "s0"},
		{ID: "i-unsorted", Text: "loose"},
	}, f.rec.call("Inbox.Ideas %s %v", projectID, unassigned)
}
func (f *fakeInbox) HoldIdea(_ context.Context, id string, hold bool) error {
	return f.rec.call("Inbox.HoldIdea %s %v", id, hold)
}
func (f *fakeInbox) EditIdea(ctx context.Context, id, user, text string, files []core.Attachment) (core.Idea, error) {
	i, err := f.GetIdea(ctx, id)
	if err == nil && i.SessionID != "" {
		return core.Idea{}, core.ErrConflict
	}
	i.Text, i.Files, i.UserID = text, files, user
	return i, errors.Join(err, f.rec.call("Inbox.EditIdea %s %q %v", id, text, files))
}
func (f *fakeInbox) OrderIdea(ctx context.Context, id string, after []string) (core.Idea, error) {
	i, err := f.GetIdea(ctx, id)
	return i, errors.Join(err, f.rec.call("Inbox.OrderIdea %s %v", id, after))
}
func (f *fakeInbox) Ahead(context.Context) (map[string][]core.IdeaAhead, error) { return f.ahead, nil }
func (f *fakeInbox) RemoveIdea(_ context.Context, id string) error {
	return f.rec.call("Inbox.RemoveIdea %s", id)
}
func (f *fakeInbox) EditingIdea(_ context.Context, id string, on bool) error {
	return f.rec.call("Inbox.EditingIdea %s %v", id, on)
}
func (f *fakeInbox) FinishIdea(_ context.Context, id string, done bool) error {
	return f.rec.call("Inbox.FinishIdea %s %v", id, done)
}
func (f *fakeInbox) ClaimIdea(ctx context.Context, id string) (core.Idea, func(), error) {
	i, err := f.GetIdea(ctx, id)
	if err == nil && i.SessionID == "s0" { // which works on it
		return core.Idea{}, nil, core.ErrConflict
	}
	return i, func() { _ = f.rec.call("release %s", id) }, err
}
func (f *fakeInbox) AssignIdea(_ context.Context, ideaID, sessionID string) error {
	return f.rec.call("Inbox.AssignIdea %s %s", ideaID, sessionID)
}

// fakeBus mirrors internal/bus, which this package may not import.
type fakeBus struct {
	mu   sync.Mutex
	subs map[*fakeSub]struct{}
}

type fakeSub struct {
	ch     chan core.Message
	topics map[string]bool
}

func newFakeBus() *fakeBus { return &fakeBus{subs: map[*fakeSub]struct{}{}} }

func (b *fakeBus) Publish(topic string, payload any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for s := range b.subs {
		if len(s.topics) > 0 && !s.topics[topic] {
			continue
		}
		select {
		case s.ch <- core.Message{Topic: topic, Payload: payload}:
		default:
		}
	}
}

func (b *fakeBus) Subscribe(topics ...string) (<-chan core.Message, func()) {
	s := &fakeSub{ch: make(chan core.Message, 256), topics: map[string]bool{}}
	for _, t := range topics {
		s.topics[t] = true
	}
	b.mu.Lock()
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	var once sync.Once
	return s.ch, func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs, s)
			b.mu.Unlock()
			close(s.ch)
		})
	}
}

func (b *fakeBus) subscribers() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

// --------------------------------------------------------------------- env

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// clock is a settable time source.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type env struct {
	t      *testing.T
	srv    *Server
	ts     *httptest.Server
	origin string
	base   string // where the test server listens (http://127.0.0.1:port)

	store    *fakeStore
	rec      *recorder
	sessions *fakeSessions
	inbox    *fakeInbox
	deploys  *fakeDeployments
	previews *fakePreviews
	nodes    *fakeNodes
	bus      *fakeBus
	logs     *syncBuffer

	cookie *http.Cookie
}

type envSetup struct {
	cfg  *config.Config
	deps *Deps
	now  func() time.Time
	// wrap puts a handler in front of the server (Host routing in the
	// end-to-end preview tests).
	wrap func(http.Handler) http.Handler
}

type envOpt func(*envSetup)

func newTextLogger(w io.Writer) *slog.Logger { return slog.New(slog.NewTextHandler(w, nil)) }

// newEnv starts a server on a loopback port. The public URL uses the name
// "localhost" (a valid WebAuthn relying party) while requests are sent to
// 127.0.0.1, which also proves that nothing trusts the Host header.
func newEnv(t *testing.T, opts ...envOpt) *env {
	t.Helper()
	e := &env{t: t, store: newFakeStore(), rec: &recorder{}, bus: newFakeBus(), logs: &syncBuffer{}}
	e.store.rec = e.rec
	e.sessions = &fakeSessions{rec: e.rec}
	e.deploys = newFakeDeployments(e.rec)
	e.previews = &fakePreviews{rec: e.rec}
	e.nodes = &fakeNodes{rec: e.rec}
	e.inbox = &fakeInbox{rec: e.rec}

	e.ts = httptest.NewUnstartedServer(nil)
	_, port, _ := net.SplitHostPort(e.ts.Listener.Addr().String())
	e.origin = "http://localhost:" + port

	cfg := config.Default()
	cfg.PublicURL = e.origin
	cfg.NodeURL = "https://nodes.example:8421"
	deps := Deps{
		Store:       e.store,
		Projects:    &fakeProjects{rec: e.rec},
		Sessions:    &fakeSessionsPlus{e.sessions},
		Accounts:    &fakeAccounts{rec: e.rec},
		Nodes:       e.nodes,
		Inbox:       e.inbox,
		Deployments: e.deploys,
		Machines:    fakeMachines{rec: e.rec},
		Clusters:    fakeClusters{rec: e.rec},
		Previews:    e.previews,
		Version:     "test-1",
		Bus:         e.bus,
		Static: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "<!doctype html>ui")
		}),
		Log: slog.New(slog.NewTextHandler(e.logs, nil)),
	}
	fakeAdapters(e.rec, &deps)
	deps.Attachments = attach.New(t.TempDir())
	setup := &envSetup{cfg: &cfg, deps: &deps, now: time.Now}
	for _, o := range opts {
		o(setup)
	}
	srv, err := newServer(cfg, deps, setup.now)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// The real limits are tested on their own; everywhere else they would
	// only make the order of test requests matter.
	srv.auth.strict = newLimiter(time.Now, 100000, time.Microsecond, 100000, time.Microsecond)
	srv.integ.limit = newLimiter(time.Now, 100000, time.Microsecond, 100000, time.Microsecond)
	e.srv = srv
	srv.msi.url = "http://127.0.0.1:1/" // not GitHub; TestEnrolTokenMSI has its own
	e.ts.Config.Handler = srv.Handler()
	if setup.wrap != nil {
		e.ts.Config.Handler = setup.wrap(srv.Handler())
	}
	e.ts.Start()
	e.base = e.ts.URL
	t.Cleanup(func() {
		e.ts.CloseClientConnections()
		e.ts.Close()
		_ = srv.Close()
	})
	return e
}

var setupTokenRe = regexp.MustCompile(`setup_token=([a-z2-7]+)`)

func (e *env) setupToken() string {
	e.t.Helper()
	m := setupTokenRe.FindStringSubmatch(e.logs.String())
	if m == nil {
		e.t.Fatalf("no setup token in log: %s", e.logs.String())
	}
	return m[1]
}

// login creates a session directly, for tests that are not about the login.
func (e *env) login() *env {
	e.t.Helper()
	return e.loginAs(e.admin())
}

// admin returns the installation's administrator, creating one when the
// test did not register.
func (e *env) admin() access.User {
	e.t.Helper()
	users, err := e.srv.access.Users(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	for _, u := range users {
		if u.Admin() {
			return u
		}
	}
	return e.user("Admin", access.RoleAdmin)
}

// user creates a user without a passkey.
func (e *env) user(name string, role access.Role) access.User {
	e.t.Helper()
	u, err := e.srv.access.CreateUser(context.Background(), name, role, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	return u
}

// loginAs creates a login session of the user and makes it the one e sends.
func (e *env) loginAs(u access.User) *env {
	e.t.Helper()
	rr := httptest.NewRecorder()
	if err := e.srv.auth.login(context.Background(), rr, u.ID); err != nil {
		e.t.Fatal(err)
	}
	e.cookie = rr.Result().Cookies()[0]
	return e
}

type reqOpt func(*http.Request)

func header(k, v string) reqOpt { return func(r *http.Request) { r.Header.Set(k, v) } }
func noHeader(k string) reqOpt  { return func(r *http.Request) { r.Header.Del(k) } }
func noCookie() reqOpt          { return func(r *http.Request) { r.Header.Del("Cookie") } }

// do sends a request the way the UI would: same-origin, JSON, with the
// session cookie when logged in. Options can then break it deliberately.
func (e *env) do(method, path, body string, opts ...reqOpt) *http.Response {
	e.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, e.base+path, rd)
	if err != nil {
		e.t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if isUnsafeMethod(method) {
		req.Header.Set("Origin", e.origin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Sec-Fetch-Mode", "cors")
		req.Header.Set("Sec-Fetch-Dest", "empty")
	}
	if e.cookie != nil {
		req.AddCookie(e.cookie)
	}
	for _, o := range opts {
		o(req)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	e.t.Cleanup(func() { res.Body.Close() })
	return res
}

func readBody(t *testing.T, res *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func wantStatus(t *testing.T, res *http.Response, want int) string {
	t.Helper()
	body := readBody(t, res)
	if res.StatusCode != want {
		t.Fatalf("%s %s: status %d, want %d; body: %s", res.Request.Method, res.Request.URL.Path, res.StatusCode, want, body)
	}
	return body
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func decodeSession(t *testing.T, raw []byte) sessionRecord {
	t.Helper()
	var rec sessionRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func encodeSession(t *testing.T, rec sessionRecord) []byte {
	t.Helper()
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (f *fakeSessions) FollowUpStatus(context.Context) (core.FollowUpStatus, error) {
	st := core.FollowUpStatus{Settings: core.DefaultFollowUpSettings, Sessions: []core.FollowUp{
		{SessionID: "s1", ProjectID: "p1", State: core.FollowUpDone}, {SessionID: "s9", ProjectID: "p-secret", State: core.FollowUpDone}}}
	if f.followUp != nil {
		st.Settings = *f.followUp
	}
	return st, nil
}
func (f *fakeSessions) ConfigureFollowUps(_ context.Context, s core.FollowUpSettings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	f.followUp = &s
	return nil
}
func (f *fakeSessions) CleanupStatus(context.Context) (core.CleanupStatus, error) {
	st := core.CleanupStatus{Settings: core.DefaultCleanupSettings, Sessions: []core.CleanupSession{
		{SessionID: "s1", ProjectID: "p1", State: core.CleanupKept, Reason: "a question"}, {SessionID: "s9", ProjectID: "p-secret", State: core.CleanupKept}}}
	if f.cleanup != nil {
		st.Settings = *f.cleanup
	}
	return st, nil
}
func (f *fakeSessions) ConfigureCleanup(_ context.Context, s core.CleanupSettings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	f.cleanup = &s
	return nil
}

func (f *fakeSessions) WriteMemory(_ context.Context, projectID string) (core.Session, bool, error) {
	return core.Session{ID: "s-memory", ProjectID: projectID}, true, f.rec.call("Sessions.WriteMemory %s", projectID)
}

func (f *fakeSessions) Resync(_ context.Context, projectID string) (core.Session, bool, error) {
	return core.Session{ID: "s-resync", ProjectID: projectID}, true, f.rec.call("Sessions.Resync %s", projectID)
}
