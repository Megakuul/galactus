package nodes

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

const wait = 5 * time.Second

// ------------------------------------------------------------ fake store

// memStore implements the part of core.Store this package uses. Calling
// anything else panics on the nil embedded interface, which is the point.
type memStore struct {
	core.Store
	mu       sync.Mutex
	nodes    map[string]core.Node
	jobs     map[string]core.Job
	kv       map[string]map[string][]byte
	putNodes int
	// dataDir is the data directory of the galactusd this store belongs to,
	// so a "restart" on the same store finds the same job logs.
	dataDir string
	// putJobHook, if set, runs before every PutJob, outside the lock: tests
	// use it to make the store slow or to act at a precise moment.
	putJobHook func(core.Job)
}

func (m *memStore) setPutJobHook(f func(core.Job)) {
	m.mu.Lock()
	m.putJobHook = f
	m.mu.Unlock()
}

func newMemStore() *memStore {
	return &memStore{nodes: map[string]core.Node{}, jobs: map[string]core.Job{}, kv: map[string]map[string][]byte{}}
}

func (m *memStore) PutNode(_ context.Context, n core.Node) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nodes[n.ID] = n
	m.putNodes++
	return nil
}

func (m *memStore) GetNode(_ context.Context, id string) (core.Node, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.nodes[id]
	if !ok {
		return n, core.ErrNotFound
	}
	return n, nil
}

func (m *memStore) ListNodes(context.Context) ([]core.Node, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []core.Node
	for _, n := range m.nodes {
		out = append(out, n)
	}
	return out, nil
}

func (m *memStore) DeleteNode(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.nodes, id)
	return nil
}

func (m *memStore) PutJob(_ context.Context, j core.Job) error {
	m.mu.Lock()
	hook := m.putJobHook
	m.mu.Unlock()
	if hook != nil {
		hook(j)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jobs[j.ID] = j
	return nil
}

func (m *memStore) GetJob(_ context.Context, id string) (core.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return j, core.ErrNotFound
	}
	return j, nil
}

func (m *memStore) ListJobs(_ context.Context, sessionID string, limit int) ([]core.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []core.Job
	for _, j := range m.jobs {
		if sessionID == "" || j.SessionID == sessionID {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].ID < out[b].ID })
	return out, nil
}

func (m *memStore) job(id string) core.Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.jobs[id]
}

func (m *memStore) KVGet(_ context.Context, ns, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.kv[ns][key]
	if !ok {
		return nil, core.ErrNotFound
	}
	return v, nil
}

func (m *memStore) KVPut(_ context.Context, ns, key string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.kv[ns] == nil {
		m.kv[ns] = map[string][]byte{}
	}
	m.kv[ns][key] = append([]byte(nil), value...)
	return nil
}

func (m *memStore) KVDelete(_ context.Context, ns, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.kv[ns], key)
	return nil
}

func (m *memStore) KVList(_ context.Context, ns string) (map[string][]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string][]byte{}
	for k, v := range m.kv[ns] {
		out[k] = v
	}
	return out, nil
}

func (m *memStore) Close() error { return nil }

// -------------------------------------------------------------- fake bus

type recBus struct {
	mu   sync.Mutex
	msgs []core.Message
}

func (b *recBus) Publish(topic string, payload any) {
	b.mu.Lock()
	b.msgs = append(b.msgs, core.Message{Topic: topic, Payload: payload})
	b.mu.Unlock()
}

func (b *recBus) Subscribe(...string) (<-chan core.Message, func()) {
	ch := make(chan core.Message)
	close(ch)
	return ch, func() {}
}

func (b *recBus) nodes(id string) []core.Node {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []core.Node
	for _, m := range b.msgs {
		if n, ok := m.Payload.(core.Node); ok && m.Topic == core.TopicNode && n.ID == id {
			out = append(out, n)
		}
	}
	return out
}

func (b *recBus) jobStates(id string) []core.JobState {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []core.JobState
	for _, m := range b.msgs {
		if j, ok := m.Payload.(core.Job); ok && m.Topic == core.TopicJob && j.ID == id {
			out = append(out, j.State)
		}
	}
	return out
}

// ------------------------------------------------------------- test rig

type rig struct {
	t     *testing.T
	svc   *Service
	store *memStore
	bus   *recBus
	addr  string
}

// newRig starts a Service behind a real TLS listener, the way galactusd
// serves cfg.NodeListen. tune runs before the listener accepts anything.
func newRig(t *testing.T, tune func(*Service)) *rig {
	t.Helper()
	return newRigOn(t, newMemStore(), tune)
}

func newRigOn(t *testing.T, store *memStore, tune func(*Service)) *rig {
	t.Helper()
	bus := &recBus{}
	r := newRigBus(t, store, bus, tune)
	r.bus = bus
	return r
}

// newRigBus is newRigOn with a bus of the caller's choice; rig.bus stays nil.
func newRigBus(t testing.TB, store *memStore, bus core.Bus, tune func(*Service)) *rig {
	t.Helper()
	cfg := config.Default()
	cfg.NodeURL = "https://localhost:8421"
	if store.dataDir == "" {
		store.dataDir = t.TempDir()
	}
	cfg.DataDir = store.dataDir
	svc, err := New(cfg, store, bus)
	if err != nil {
		t.Fatal(err)
	}
	svc.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	svc.cancelGrace = 300 * time.Millisecond
	svc.stallWait = 50 * time.Millisecond
	svc.pruneEvery = 0
	svc.ReattachSettle = 150 * time.Millisecond
	if tune != nil {
		tune(svc)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", svc.TLSConfig())
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: svc.Handler(), ErrorLog: log.New(io.Discard, "", 0)}
	go srv.Serve(ln)
	t.Cleanup(func() {
		svc.Close()
		srv.Close()
	})
	tt, _ := t.(*testing.T)
	return &rig{t: tt, svc: svc, store: store, addr: ln.Addr().String()}
}

func (r *rig) token() string {
	r.t.Helper()
	tok, err := r.svc.NewEnrolToken(context.Background(), time.Hour)
	if err != nil {
		r.t.Fatal(err)
	}
	return tok
}

// client returns an HTTP client that pins the service's CA and presents cert
// if given. The listener's certificate is for "localhost".
func (r *rig) client(cert *tls.Certificate) *http.Client {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(r.svc.CACertPEM())
	cfg := &tls.Config{RootCAs: pool, ServerName: "localhost"}
	if cert != nil {
		cfg.Certificates = []tls.Certificate{*cert}
	}
	return &http.Client{Timeout: wait, Transport: &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}}
}

func (r *rig) url(path string) string { return "https://" + r.addr + path }

func newCSR(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "ignored"}}, key)
	if err != nil {
		t.Fatal(err)
	}
	return key, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
}

func (r *rig) postEnrol(body any) (*http.Response, []byte) {
	r.t.Helper()
	var buf []byte
	switch b := body.(type) {
	case string:
		buf = []byte(b)
	default:
		buf, _ = json.Marshal(b)
	}
	resp, err := r.client(nil).Post(r.url(proto.PathEnrol), "application/json", bytes.NewReader(buf))
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp, out
}

// --------------------------------------------------------------- fake node

// fakeNode speaks the real protocol: HTTPS enrolment, then the WebSocket
// with its client certificate.
type fakeNode struct {
	t    *testing.T
	r    *rig
	id   string
	name string
	cert tls.Certificate

	ws       *websocket.Conn
	welcome  proto.Welcome
	msgs     chan proto.Envelope // closed when the connection ends
	closeErr error
	// auto, if set, sees every message first on the read goroutine and
	// reports whether it consumed it.
	auto func(proto.Envelope) bool
	wmu  sync.Mutex
	// helloJobs is what the next hello lists as still running.
	helloJobs []string
}

func testCaps() proto.Capabilities {
	return proto.Capabilities{
		Hostname: "host", OS: "linux", Arch: "amd64",
		CPU:         proto.CPU{Model: "test", Cores: 4, Threads: 8, Flags: []string{"avx2", "sse4_2"}},
		MemoryBytes: 16 << 30,
		Isolation:   "container",
	}
}

func (r *rig) enrol(name string) *fakeNode {
	r.t.Helper()
	key, csr := newCSR(r.t)
	resp, body := r.postEnrol(proto.EnrolRequest{Token: r.token(), Name: name, CSR: csr})
	if resp.StatusCode != http.StatusOK {
		r.t.Fatalf("enrol %s: %d %s", name, resp.StatusCode, body)
	}
	var er proto.EnrolResponse
	if err := json.Unmarshal(body, &er); err != nil {
		r.t.Fatal(err)
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(key)
	cert, err := tls.X509KeyPair([]byte(er.Cert), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
	if err != nil {
		r.t.Fatal(err)
	}
	return &fakeNode{t: r.t, r: r, id: er.NodeID, name: name, cert: cert}
}

func (n *fakeNode) dial() (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	hc := n.r.client(&n.cert)
	hc.Timeout = 0
	ws, _, err := websocket.Dial(ctx, "wss://"+n.r.addr+proto.PathConnect, &websocket.DialOptions{HTTPClient: hc})
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(maxMessageBytes)
	return ws, nil
}

// connect dials, says hello and waits for the welcome.
func (n *fakeNode) connect(caps proto.Capabilities) {
	n.t.Helper()
	if err := n.tryConnect(caps, proto.Version); err != nil {
		n.t.Fatalf("connect %s: %v", n.name, err)
	}
}

func (n *fakeNode) tryConnect(caps proto.Capabilities, version int) error {
	ws, err := n.dial()
	if err != nil {
		return err
	}
	n.ws = ws
	n.send(proto.MsgHello, "", proto.Hello{Protocol: version, HelperVer: "test-1.2", Jobs: n.helloJobs, Capabilities: caps})
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	_, data, err := ws.Read(ctx)
	if err != nil {
		return err
	}
	var env proto.Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return err
	}
	if env.Type != proto.MsgWelcome {
		n.t.Fatalf("first message is %q, want welcome", env.Type)
	}
	if err := json.Unmarshal(env.Payload, &n.welcome); err != nil {
		return err
	}
	msgs := make(chan proto.Envelope, 8192)
	n.msgs = msgs
	auto := n.auto
	go func() {
		defer close(msgs)
		for {
			_, data, err := ws.Read(context.Background())
			if err != nil {
				n.wmu.Lock()
				n.closeErr = err
				n.wmu.Unlock()
				return
			}
			var env proto.Envelope
			if json.Unmarshal(data, &env) != nil {
				continue
			}
			if auto != nil && auto(env) {
				continue
			}
			msgs <- env
		}
	}()
	n.t.Cleanup(func() { ws.CloseNow() })
	// The welcome is written before the service finishes registering; wait
	// until the node is visibly online so tests do not race that.
	eventually(n.t, func() bool {
		got, err := n.r.svc.Get(context.Background(), n.id)
		return err == nil && got.Online && got.Capabilities.OS == caps.OS
	})
	return nil
}

func (n *fakeNode) send(t proto.MsgType, id string, payload any) {
	data, err := encodeEnvelope(t, id, payload)
	if err != nil {
		n.t.Error(err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	n.wmu.Lock()
	defer n.wmu.Unlock()
	// Errors are not fatal here: some tests send into a closing connection.
	_ = n.ws.Write(ctx, websocket.MessageText, data)
}

// expect returns the next message, which must have type t.
func (n *fakeNode) expect(t proto.MsgType) proto.Envelope {
	n.t.Helper()
	select {
	case env, ok := <-n.msgs:
		if !ok {
			n.t.Fatalf("connection closed while waiting for %q", t)
		}
		if env.Type != t {
			n.t.Fatalf("got message %q (%s), want %q", env.Type, env.Payload, t)
		}
		return env
	case <-time.After(wait):
		n.t.Fatalf("timed out waiting for %q", t)
	}
	return proto.Envelope{}
}

func (n *fakeNode) expectStart() proto.JobSpec {
	n.t.Helper()
	env := n.expect(proto.MsgJobStart)
	var spec proto.JobSpec
	if err := json.Unmarshal(env.Payload, &spec); err != nil {
		n.t.Fatal(err)
	}
	if spec.JobID != env.ID {
		n.t.Fatalf("envelope ID %q differs from spec job ID %q", env.ID, spec.JobID)
	}
	return spec
}

// expectClosed waits until the control plane has ended the connection.
func (n *fakeNode) expectClosed() {
	n.t.Helper()
	deadline := time.After(wait)
	for {
		select {
		case _, ok := <-n.msgs:
			if !ok {
				return
			}
		case <-deadline:
			n.t.Fatal("connection was not closed")
		}
	}
}

func (n *fakeNode) noMessage(d time.Duration) {
	n.t.Helper()
	select {
	case env, ok := <-n.msgs:
		if ok {
			n.t.Fatalf("unexpected message %q", env.Type)
		}
	case <-time.After(d):
	}
}

// get performs an authenticated GET on the node listener.
func (n *fakeNode) get(path string) (int, []byte) {
	n.t.Helper()
	resp, err := n.r.client(&n.cert).Get(n.r.url(path))
	if err != nil {
		n.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

// ----------------------------------------------------------------- misc

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(wait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func basicReq() core.JobRequest {
	return core.JobRequest{ProjectID: "p1", SessionID: "s1", Dir: "/work/p1", Argv: []string{"make", "test"}}
}

type runResult struct {
	h   core.JobHandle
	err error
}

func (r *rig) runAsync(ctx context.Context, req core.JobRequest) <-chan runResult {
	ch := make(chan runResult, 1)
	go func() {
		h, err := r.svc.Run(ctx, req)
		ch <- runResult{h, err}
	}()
	return ch
}

func (r *rig) run(req core.JobRequest) core.JobHandle {
	r.t.Helper()
	select {
	case res := <-r.runAsync(context.Background(), req):
		if res.err != nil {
			r.t.Fatalf("Run: %v", res.err)
		}
		return res.h
	case <-time.After(wait):
		r.t.Fatal("Run did not return")
	}
	return nil
}

// drain reads the handle's output until the channel closes.
func drain(t *testing.T, h core.JobHandle) []core.JobMessage {
	t.Helper()
	var out []core.JobMessage
	deadline := time.After(wait)
	for {
		select {
		case m, ok := <-h.Output():
			if !ok {
				return out
			}
			out = append(out, m)
		case <-deadline:
			t.Fatal("output channel was not closed")
		}
	}
}

func waitExit(t *testing.T, h core.JobHandle) proto.JobExit {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	exit, err := h.Wait(ctx)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	return exit
}

func echoServer(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				io.Copy(c, c)
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// out sends one sequenced output chunk the way the helper does.
func (n *fakeNode) out(jobID string, seq uint64, data string) {
	n.send(proto.MsgJobOutput, jobID, proto.JobOutput{Stream: "stdout", Seq: seq, Data: []byte(data)})
}

// reconnect is the helper coming back on a new connection, listing jobs as
// still running. The returned node shares the identity of n.
func (n *fakeNode) reconnect(jobs ...string) *fakeNode {
	n.t.Helper()
	next := &fakeNode{t: n.t, r: n.r, id: n.id, name: n.name, cert: n.cert, auto: n.auto, helloJobs: jobs}
	next.connect(testCaps())
	return next
}

// drop cuts the connection without a close handshake and waits until the
// control plane has noticed.
func (n *fakeNode) drop() {
	n.t.Helper()
	n.ws.CloseNow()
	eventually(n.t, func() bool {
		got, err := n.r.svc.Get(context.Background(), n.id)
		return err != nil || !got.Online
	})
}

func (b *recBus) removed() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, m := range b.msgs {
		if id, ok := m.Payload.(string); ok && m.Topic == core.TopicNodeRemoved {
			out = append(out, id)
		}
	}
	return out
}

// collect reads a channel of job messages until it closes and renders them.
func collect(t *testing.T, ch <-chan core.JobMessage) []string {
	t.Helper()
	var out []string
	deadline := time.After(wait)
	for {
		select {
		case m, ok := <-ch:
			if !ok {
				return out
			}
			out = append(out, render(m))
		case <-deadline:
			t.Fatalf("channel was not closed; got so far %q", out)
		}
	}
}

func render(m core.JobMessage) string {
	switch {
	case m.State != nil && m.State.Notice:
		return "notice:" + m.State.Detail
	case m.State != nil:
		return "state:" + string(m.State.Phase)
	case m.Output != nil:
		return m.Output.Stream + ":" + string(m.Output.Data)
	case m.Exit != nil:
		if m.Exit.Reason != "" {
			return "exit:" + m.Exit.Reason
		}
		return fmt.Sprintf("exit:%d", m.Exit.ExitCode)
	}
	return "empty"
}

func jsonUnmarshal(data []byte, v any) error { return json.Unmarshal(data, v) }

func mustEnvelope(t proto.MsgType, id string, payload any) []byte {
	data, err := encodeEnvelope(t, id, payload)
	if err != nil {
		panic(err)
	}
	return data
}
