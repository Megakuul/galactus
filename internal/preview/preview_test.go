package preview

import (
	"bytes"
	"context"
	"errors"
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

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// ------------------------------------------------------------------- fakes

type fakeStore struct {
	core.Store
	mu sync.Mutex
	kv map[string]map[string][]byte
}

func newFakeStore() *fakeStore { return &fakeStore{kv: map[string]map[string][]byte{}} }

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

// fakeNodes knows nodes and jobs and dials local test servers by port.
type fakeNodes struct {
	core.Nodes
	mu       sync.Mutex
	nodes    map[string]bool
	jobs     map[string]core.Job
	backends map[int]string // preview port -> address of a test server
	dials    []string
	dialErr  error
	err      error // returned by Get and GetJob
}

func (f *fakeNodes) Get(_ context.Context, idOrName string) (core.Node, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return core.Node{}, f.err
	}
	id := strings.TrimPrefix(idOrName, "name-of-")
	if !f.nodes[id] {
		return core.Node{}, fmt.Errorf("node %s: %w", idOrName, core.ErrNotFound)
	}
	return core.Node{ID: id, Name: "name-of-" + id}, nil
}
func (f *fakeNodes) GetJob(_ context.Context, id string) (core.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return core.Job{}, f.err
	}
	j, ok := f.jobs[id]
	if !ok {
		return core.Job{}, fmt.Errorf("job %s: %w", id, core.ErrNotFound)
	}
	return j, nil
}
func (f *fakeNodes) Dial(ctx context.Context, nodeID, jobID string, port int) (io.ReadWriteCloser, error) {
	f.mu.Lock()
	f.dials = append(f.dials, fmt.Sprintf("%s %q %d", nodeID, jobID, port))
	addr, dialErr := f.backends[port], f.dialErr
	f.mu.Unlock()
	if dialErr != nil {
		return nil, dialErr
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}
func (f *fakeNodes) setJob(j core.Job) {
	f.mu.Lock()
	f.jobs[j.ID] = j
	f.mu.Unlock()
}
func (f *fakeNodes) dialed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.dials...)
}

type fakeBus struct {
	mu   sync.Mutex
	subs map[chan core.Message]map[string]bool
	log  []core.Message
}

func newFakeBus() *fakeBus { return &fakeBus{subs: map[chan core.Message]map[string]bool{}} }

func (b *fakeBus) Publish(topic string, payload any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.log = append(b.log, core.Message{Topic: topic, Payload: payload})
	for ch, topics := range b.subs {
		if len(topics) > 0 && !topics[topic] {
			continue
		}
		select {
		case ch <- core.Message{Topic: topic, Payload: payload}:
		default:
		}
	}
}
func (b *fakeBus) Subscribe(topics ...string) (<-chan core.Message, func()) {
	ch := make(chan core.Message, 64)
	set := map[string]bool{}
	for _, t := range topics {
		set[t] = true
	}
	b.mu.Lock()
	b.subs[ch] = set
	b.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs, ch)
			b.mu.Unlock()
			close(ch)
		})
	}
}
func (b *fakeBus) published(topic string) []any {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []any
	for _, m := range b.log {
		if m.Topic == topic {
			out = append(out, m.Payload)
		}
	}
	return out
}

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

// --------------------------------------------------------------------- env

const uiOrigin = "https://galactus.example"

type env struct {
	t     *testing.T
	svc   *Service
	store *fakeStore
	nodes *fakeNodes
	bus   *fakeBus
	clk   *clock
	ts    *httptest.Server // the listener the preview handler sits on
}

func testConfig() config.Config {
	cfg := config.Default()
	cfg.PublicURL = uiOrigin
	cfg.PreviewDomain = "preview.example"
	return cfg
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, store: newFakeStore(), bus: newFakeBus(), clk: &clock{t: time.Now()}}
	e.nodes = &fakeNodes{nodes: map[string]bool{"n1": true, "n2": true}, jobs: map[string]core.Job{}, backends: map[int]string{}}
	e.start()
	return e
}

func (e *env) start() {
	e.t.Helper()
	svc, err := New(testConfig(), e.store, e.nodes, e.bus)
	if err != nil {
		e.t.Fatal(err)
	}
	svc.now = e.clk.now
	e.svc = svc
	main := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "main handler") })
	e.ts = httptest.NewServer(svc.Route(main))
	ts := e.ts
	e.t.Cleanup(func() {
		ts.CloseClientConnections()
		ts.Close()
		svc.Close()
	})
}

func (e *env) job(id, node string) {
	e.nodes.setJob(core.Job{ID: id, NodeID: node, ProjectID: "p1", SessionID: "s1", State: core.JobRunning})
}

func (e *env) create(node, job string, port int) core.Preview {
	e.t.Helper()
	p, err := e.svc.Create(context.Background(), core.Preview{NodeID: node, JobID: job, Port: port})
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

type seenRequest struct {
	Method, Path, Query, Host string
	Header                    http.Header
	Body                      string
}

// backend starts an app behind a preview port. It records what reaches it.
func (e *env) backend(port int, name string) chan seenRequest {
	e.t.Helper()
	seen := make(chan seenRequest, 64)
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		seen <- seenRequest{Method: "WS", Path: r.URL.Path, Host: r.Host, Header: r.Header.Clone()}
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
	mux.HandleFunc("/cookies", func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Add("Set-Cookie", "app=1; Path=/; HttpOnly")
		h.Add("Set-Cookie", "wide=1; Domain=preview.example; Path=/")
		h.Add("Set-Cookie", "ui=1; DOMAIN = galactus.example ;Secure")
		h.Add("Set-Cookie", "exact=1; Domain="+r.Header.Get("X-Forwarded-Host")+"; SameSite=None; Partitioned")
		h.Add("Set-Cookie", "__Host-galactus_preview=planted; Path=/; Secure")
		h.Add("Set-Cookie", "galactus_preview=planted")
		h.Add("Set-Cookie", " __Host-GALACTUS_session =planted; Path=/")
		io.WriteString(w, "cookies")
	})
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", r.URL.Query().Get("to"))
		w.WriteHeader(http.StatusFound)
	})
	mux.HandleFunc("/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen <- seenRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Host: r.Host, Header: r.Header.Clone(), Body: string(body)}
		w.Header().Set("Content-Security-Policy", "default-src 'self'")
		w.Header().Set("X-App", name)
		io.WriteString(w, "app "+name+" "+r.URL.Path)
	})
	ts := httptest.NewServer(mux)
	e.t.Cleanup(func() { ts.CloseClientConnections(); ts.Close() })
	e.nodes.mu.Lock()
	e.nodes.backends[port] = ts.Listener.Addr().String()
	e.nodes.mu.Unlock()
	return seen
}

func hostOf(p core.Preview) string { return strings.TrimPrefix(p.URL, "https://") }

type reqOpt func(*http.Request)

func header(k, v string) reqOpt { return func(r *http.Request) { r.Header.Set(k, v) } }
func cookie(c *http.Cookie) reqOpt {
	return func(r *http.Request) {
		if c != nil {
			r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
	}
}

// navigate marks the request as what a browser sends when the user's tab
// goes to an address.
func navigate() reqOpt {
	return func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Dest", "document")
		r.Header.Set("Sec-Fetch-Site", "none")
		r.Header.Set("Accept", "text/html")
	}
}

// do sends a request to the listener with the given Host header, as the
// reverse proxy would pass it on.
func (e *env) do(method, host, path string, opts ...reqOpt) *http.Response {
	e.t.Helper()
	var body io.Reader
	if method == "POST" {
		body = strings.NewReader("payload")
	}
	req, err := http.NewRequest(method, e.ts.URL+path, body)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Host = host
	for _, o := range opts {
		o(req)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s%s: %v", method, host, path, err)
	}
	e.t.Cleanup(func() { res.Body.Close() })
	return res
}

func status(t *testing.T, res *http.Response, want int) string {
	t.Helper()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != want {
		t.Fatalf("%s %s%s: status %d, want %d; body: %s", res.Request.Method, res.Request.Host, res.Request.URL.Path, res.StatusCode, want, b)
	}
	return string(b)
}

// tokenPath turns the address OpenURL returns into the path and query to
// request on the preview host, after checking that it points there.
func (e *env) tokenPath(p core.Preview, login string) string {
	e.t.Helper()
	raw, err := e.svc.OpenURL(context.Background(), p.ID, login)
	if err != nil {
		e.t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != hostOf(p) || u.Path != "/__galactus/auth" || len(u.Query().Get("t")) != 43 {
		e.t.Fatalf("open URL %q", raw)
	}
	return u.RequestURI()
}

// open performs the handoff and returns the preview cookie.
func (e *env) open(p core.Preview, login string) *http.Cookie {
	e.t.Helper()
	res := e.do("GET", hostOf(p), e.tokenPath(p, login), navigate())
	status(e.t, res, http.StatusSeeOther)
	if loc := res.Header.Get("Location"); loc != "/" {
		e.t.Fatalf("exchange redirects to %q", loc)
	}
	for _, c := range res.Cookies() {
		if c.Name == e.svc.cookieName {
			return c
		}
	}
	e.t.Fatalf("no preview cookie: %v", res.Header)
	return nil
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

// ---------------------------------------------------------------- registry

func TestCreate(t *testing.T) {
	e := newEnv(t)
	e.job("j1", "n1")
	ctx := context.Background()

	p, err := e.svc.Create(ctx, core.Preview{NodeID: "name-of-n1", JobID: "j1", Port: 3000, ID: "chosen", URL: "https://evil.example"})
	if err != nil {
		t.Fatal(err)
	}
	if !idRe.MatchString(p.ID) || len(p.ID) != 16 || p.ID == "chosen" {
		t.Fatalf("ID %q is not a 16 character DNS label starting with a letter", p.ID)
	}
	if p.URL != "https://"+p.ID+".preview.example" {
		t.Fatalf("URL %q", p.URL)
	}
	// The node name was resolved; project and session come from the job.
	if p.NodeID != "n1" || p.ProjectID != "p1" || p.SessionID != "s1" || !p.CreatedAt.Equal(e.clk.now()) {
		t.Fatalf("preview %+v", p)
	}
	if got := e.bus.published(core.TopicPreview); len(got) != 1 || got[0].(core.Preview).ID != p.ID {
		t.Fatalf("published %v", got)
	}

	// Idempotent per node, job and port, however the node is named.
	for _, node := range []string{"n1", "name-of-n1"} {
		again, err := e.svc.Create(ctx, core.Preview{NodeID: node, JobID: "j1", Port: 3000})
		if err != nil || again.ID != p.ID {
			t.Fatalf("second Create: %+v, %v", again, err)
		}
	}
	if len(e.bus.published(core.TopicPreview)) != 1 || e.store.count(nsPreviews) != 1 {
		t.Fatal("idempotent Create published or stored again")
	}
	// Another port, another job and the node's own localhost are other previews.
	e.job("j2", "n1")
	ids := map[string]bool{p.ID: true}
	for _, in := range []core.Preview{{NodeID: "n1", JobID: "j1", Port: 3001}, {NodeID: "n1", JobID: "j2", Port: 3000, SessionID: "other"}, {NodeID: "n1", Port: 3000}, {NodeID: "n2", Port: 3000}} {
		q, err := e.svc.Create(ctx, in)
		if err != nil || ids[q.ID] {
			t.Fatalf("Create %+v: %+v, %v", in, q, err)
		}
		ids[q.ID] = true
	}

	got, err := e.svc.Get(ctx, p.ID)
	if err != nil || got != p {
		t.Fatalf("Get: %+v, %v", got, err)
	}
	if _, err := e.svc.Get(ctx, "nope"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("Get unknown: %v", err)
	}
	all, _ := e.svc.List(ctx, "")
	mine, _ := e.svc.List(ctx, "s1")
	if len(all) != 5 || len(mine) != 2 {
		t.Fatalf("List: %d all, %d of s1", len(all), len(mine))
	}

	for name, in := range map[string]core.Preview{
		"no node":        {Port: 3000},
		"port 0":         {NodeID: "n1"},
		"port too large": {NodeID: "n1", Port: 65536},
		"job on other":   {NodeID: "n2", JobID: "j1", Port: 3000},
	} {
		if _, err := e.svc.Create(ctx, in); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	e.nodes.setJob(core.Job{ID: "done", NodeID: "n1", State: core.JobDone})
	if _, err := e.svc.Create(ctx, core.Preview{NodeID: "n1", JobID: "done", Port: 1}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("ended job: %v", err)
	}
	for name, in := range map[string]core.Preview{"unknown node": {NodeID: "nx", Port: 1}, "unknown job": {NodeID: "n1", JobID: "jx", Port: 1}} {
		if _, err := e.svc.Create(ctx, in); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", name, err)
		}
	}

	// Delete.
	if err := e.svc.Delete(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Delete(ctx, p.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("second Delete: %v", err)
	}
	if got := e.bus.published(TopicRemoved); len(got) != 1 || got[0] != p.ID {
		t.Fatalf("removed published %v", got)
	}
	if e.svc.HostAllowed(hostOf(p)) {
		t.Fatal("deleted preview still gets certificates")
	}
}

func TestConcurrentCreateIsOnePreview(t *testing.T) {
	e := newEnv(t)
	e.job("j1", "n1")
	ids := make(chan string, 20)
	for i := 0; i < 20; i++ {
		go func() {
			p, err := e.svc.Create(context.Background(), core.Preview{NodeID: "n1", JobID: "j1", Port: 3000})
			if err != nil {
				ids <- err.Error()
				return
			}
			ids <- p.ID
		}()
	}
	first := <-ids
	for i := 1; i < 20; i++ {
		if id := <-ids; id != first {
			t.Fatalf("concurrent Create returned %q and %q", first, id)
		}
	}
	if e.store.count(nsPreviews) != 1 {
		t.Fatalf("%d previews stored", e.store.count(nsPreviews))
	}
}

// A dev server restarted in the same session keeps its host name, so that a
// restart does not cost a certificate.
func TestStableIDPerSessionAndPort(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.job("j1", "n1")
	first := e.create("n1", "j1", 3000)
	otherPort := e.create("n1", "j1", 3001)

	// While the first is alive, a second job on the same port is its own preview.
	e.job("j2", "n1")
	second := e.create("n1", "j2", 3000)
	if second.ID == first.ID {
		t.Fatal("two live previews share an ID")
	}
	e.svc.Delete(ctx, first.ID)
	e.svc.Delete(ctx, second.ID)

	// The job ended; its successor in the same session takes the name, also
	// on another node and after a restart of galactusd.
	e.job("j3", "n2")
	third := e.create("n2", "j3", 3000)
	if third.ID != first.ID || third.JobID != "j3" || third.NodeID != "n2" {
		t.Fatalf("restarted dev server got %+v, want ID %s", third, first.ID)
	}
	e.svc.Delete(ctx, third.ID)
	e.svc.Close()
	e.start()
	e.job("j4", "n1")
	if p := e.create("n1", "j4", 3000); p.ID != first.ID {
		t.Fatalf("after restart: ID %s, want %s", p.ID, first.ID)
	}
	if p := e.create("n1", "j4", 3001); p.ID != otherPort.ID {
		// otherPort is still registered for j1, so this is a new preview.
		if p.ID == first.ID {
			t.Fatal("another port took the name")
		}
	}

	// Another session never gets it, nor does a preview without a session.
	e.nodes.setJob(core.Job{ID: "j5", NodeID: "n1", SessionID: "s2", State: core.JobRunning})
	e.svc.Delete(ctx, first.ID)
	if p := e.create("n1", "j5", 3000); p.ID == first.ID {
		t.Fatal("another session took the name")
	}
	if p, _ := e.svc.Create(ctx, core.Preview{NodeID: "n2", Port: 3000}); p.ID == first.ID {
		t.Fatal("a preview without a session took the name")
	}

	// The name is given up when it was not used for a long time.
	e.clk.advance(reservationTTL + time.Hour)
	e.svc.expireReservations()
	e.job("j6", "n1")
	if p := e.create("n1", "j6", 3000); p.ID == first.ID {
		t.Fatal("reservation did not expire")
	}
}

func TestDisabledAndBadConfig(t *testing.T) {
	cfg := testConfig()
	cfg.PreviewDomain = ""
	nodes := &fakeNodes{nodes: map[string]bool{"n1": true}}
	svc, err := New(cfg, newFakeStore(), nodes, newFakeBus())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	if _, err := svc.Create(context.Background(), core.Preview{NodeID: "n1", Port: 3000}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("Create without preview_domain: %v", err)
	}
	if svc.Hosts("abc.preview.example") || svc.Hosts("") || svc.HostAllowed("abcdefghijklmnop.") {
		t.Fatal("a disabled service claims hosts")
	}

	for _, d := range []string{
		"galactus.example",         // the UI itself
		"preview.galactus.example", // below the UI: shares its passkey relying party
		"example",                  // above the UI: the UI would be a preview host
		"GALACTUS.example",
		"127.0.0.1", "has space.example", "-bad.example", "a..b", "preview.example:", "http://preview.example", "preview.example/path",
	} {
		cfg := testConfig()
		cfg.PreviewDomain = d
		if svc, err := New(cfg, newFakeStore(), nodes, newFakeBus()); err == nil {
			svc.Close()
			t.Errorf("preview_domain %q accepted", d)
		}
	}
	for _, u := range []string{"", "galactus.example", "ftp://x"} {
		cfg := testConfig()
		cfg.PublicURL = u
		if svc, err := New(cfg, newFakeStore(), nodes, newFakeBus()); err == nil {
			svc.Close()
			t.Errorf("public_url %q accepted", u)
		}
	}
}

func TestPersistenceAndPruning(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.job("j1", "n1")
	e.job("j2", "n2")
	a := e.create("n1", "j1", 3000)
	b := e.create("n2", "j2", 3000)
	c := e.create("n2", "", 8080)
	e.store.KVPut(ctx, nsPreviews, "garbage", []byte("{"))

	// A restart keeps them.
	e.svc.Close()
	e.start()
	if all, _ := e.svc.List(ctx, ""); len(all) != 3 {
		t.Fatalf("%d previews after restart", len(all))
	}
	if got, err := e.svc.Get(ctx, a.ID); err != nil || got.URL != a.URL || got.Port != 3000 {
		t.Fatalf("after restart: %+v, %v", got, err)
	}

	// A job that ends takes its previews with it; others stay.
	e.bus.Publish(core.TopicJob, core.Job{ID: "j1", State: core.JobRunning})
	e.bus.Publish(core.TopicJob, &core.Job{ID: "j1", State: core.JobDone})
	eventually(t, "pruning after job end", func() bool { _, err := e.svc.Get(ctx, a.ID); return err != nil })
	if _, err := e.svc.Get(ctx, b.ID); err != nil {
		t.Fatal("preview of a running job was pruned")
	}
	// A removed node takes all of its previews.
	e.bus.Publish(core.TopicNodeRemoved, "n2")
	eventually(t, "pruning after node removal", func() bool { all, _ := e.svc.List(ctx, ""); return len(all) == 0 })
	if e.store.count(nsPreviews) != 1 { // the garbage entry is not ours to delete
		t.Fatalf("%d entries left in the store", e.store.count(nsPreviews))
	}
	if got := e.bus.published(TopicRemoved); len(got) != 3 {
		t.Fatalf("removed published %v (b=%s c=%s)", got, b.ID, c.ID)
	}

	// What the bus did not say is found by comparing with the nodes.
	e.job("j3", "n1")
	e.job("j4", "n1")
	d := e.create("n1", "j3", 3000)
	keep := e.create("n1", "j4", 3000)
	gone := e.create("n1", "", 9000)
	e.nodes.setJob(core.Job{ID: "j3", NodeID: "n1", State: core.JobCanceled})
	e.svc.reconcile()
	if _, err := e.svc.Get(ctx, d.ID); err == nil {
		t.Fatal("preview of a cancelled job survived reconcile")
	}
	// An error that is not "not found" prunes nothing.
	e.nodes.mu.Lock()
	e.nodes.err = errors.New("database is locked")
	e.nodes.mu.Unlock()
	e.svc.reconcile()
	if all, _ := e.svc.List(ctx, ""); len(all) != 2 {
		t.Fatalf("a failing lookup pruned previews: %d left", len(all))
	}
	e.nodes.mu.Lock()
	e.nodes.err = nil
	delete(e.nodes.nodes, "n1")
	e.nodes.mu.Unlock()
	e.svc.reconcile()
	if all, _ := e.svc.List(ctx, ""); len(all) != 0 {
		t.Fatalf("previews of a removed node survived reconcile: %v (%s %s)", all, keep.ID, gone.ID)
	}
}

func TestHosts(t *testing.T) {
	e := newEnv(t)
	p := e.create("n1", "", 3000)
	host := hostOf(p)
	for h, want := range map[string]bool{
		host: true, host + ":443": true, strings.ToUpper(host): true, host + ".": true,
		"preview.example":              true, // no preview, but never the UI
		"x.preview.example":            true,
		"a.b.preview.example":          true,
		"galactus.example":             false,
		"example":                      false,
		"preview.example.evil.example": false,
		"evilpreview.example":          false,
		"":                             false,
		"127.0.0.1:8420":               false,
	} {
		if got := e.svc.Hosts(h); got != want {
			t.Errorf("Hosts(%q) = %v, want %v", h, got, want)
		}
	}
	for h, want := range map[string]bool{
		host: true, host + ":443": true, strings.ToUpper(host): true,
		"preview.example":                      false,
		"abcdefghijklmnop.preview.example":     false, // well-formed, not registered
		"x." + host:                            false,
		p.ID + ".preview.example.evil.example": false,
		p.ID:                                   false,
		"":                                     false,
		"galactus.example":                     false,
	} {
		if got := e.svc.HostAllowed(h); got != want {
			t.Errorf("HostAllowed(%q) = %v, want %v", h, got, want)
		}
	}

	// Routing: preview hosts never reach the main handler, known or not.
	if body := status(t, e.do("GET", "galactus.example", "/"), 200); body != "main handler" {
		t.Fatalf("UI host: %q", body)
	}
	for _, h := range []string{"preview.example", "nope.preview.example", "abcdefghijklmnop.preview.example", "x." + host} {
		if body := status(t, e.do("GET", h, "/", navigate()), 404); strings.Contains(body, "main handler") {
			t.Fatalf("%s reached the main handler", h)
		}
	}
}

// The real screen of a machine never appears under the address of a job's
// display, nor the other way round.
func TestOwnScreenHasItsOwnAddress(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.job("j1", "n1")
	job := e.create("n1", "j1", 1)
	e.svc.Delete(ctx, job.ID)
	own, err := e.svc.Create(ctx, core.Preview{NodeID: "n1", SessionID: "s1", Port: 1})
	if err != nil || own.ID == job.ID {
		t.Fatalf("%+v %v", own, err)
	}
	e.svc.Delete(ctx, own.ID)
	e.job("j2", "n1")
	if p := e.create("n1", "j2", 1); p.ID != job.ID {
		t.Fatalf("the next program's screen got %s, want %s", p.ID, job.ID)
	}
}
