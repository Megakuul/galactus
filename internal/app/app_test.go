package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/store"
)

// syncBuffer is a log sink that tests read while the app writes.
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

// freePort reserves nothing: it asks the kernel for a free port and gives it
// back. The API compares every request against public_url, so tests that
// talk to it need to know the port before New.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func testConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := config.Default()
	// Not t.TempDir(): unix socket paths under the data dir must stay short.
	dir, err := os.MkdirTemp("", "gapp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	web, node := freePort(t), freePort(t)
	cfg.DataDir = dir
	cfg.Listen = fmt.Sprintf("127.0.0.1:%d", web)
	cfg.NodeListen = fmt.Sprintf("127.0.0.1:%d", node)
	// A name, not 127.0.0.1: passkeys are bound to a domain.
	cfg.PublicURL = fmt.Sprintf("http://localhost:%d", web)
	cfg.NodeURL = fmt.Sprintf("https://127.0.0.1:%d", node)
	cfg.Sandbox.Disabled = true
	return cfg
}

// startApp builds an App, runs it and closes it at the end of the test.
func startApp(t *testing.T, cfg config.Config, tune func(*App)) (*App, *syncBuffer) {
	t.Helper()
	logs := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	a, err := New(cfg, log)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if tune != nil {
		tune(a)
	}
	runErr := make(chan error, 1)
	go func() { runErr <- a.Run(context.Background()) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
		defer cancel()
		if err := a.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
		select {
		case err := <-runErr:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Run did not return after Close")
		}
	})
	waitFor(t, "the web listener to answer", func() bool {
		resp, err := http.Get("http://" + a.WebAddr() + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	return a, logs
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func get(t *testing.T, url string) (int, http.Header, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(body)
}

func TestAppServes(t *testing.T) {
	a, logs := startApp(t, testConfig(t), nil)
	base := "http://" + a.WebAddr()

	for name, svc := range map[string]any{
		"Store": a.Store, "Bus": a.Bus, "Projects": a.Projects, "Accounts": a.Accounts,
		"Inbox": a.Inbox, "Nodes": a.Nodes, "Sessions": a.Sessions, "Deployments": a.Deployments,
		"Previews": a.Previews, "AgentAPI": a.AgentAPI, "API": a.API, "Discord": a.Discord,
	} {
		if svc == nil {
			t.Errorf("field %s is nil", name)
		}
	}

	code, hdr, body := get(t, base+"/healthz")
	if code != 200 || body != "ok\n" {
		t.Errorf("/healthz = %d %q, want 200 ok", code, body)
	}
	if hdr.Get("Set-Cookie") != "" || hdr.Get("Cache-Control") != "no-store" {
		t.Errorf("/healthz headers: %v", hdr)
	}
	if resp, err := http.Post(base+"/healthz", "text/plain", nil); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("POST /healthz = %d, want 405", resp.StatusCode)
		}
	}
	// Only the exact path is taken away from the API handler.
	if code, _, _ := get(t, base+"/healthz/x"); code == 200 {
		if _, _, b := get(t, base+"/healthz/x"); b == "ok\n" {
			t.Error("/healthz/x is answered by the health check")
		}
	}

	if code, _, body := get(t, base+"/"); code != 200 || !strings.Contains(strings.ToLower(body), "<html") {
		t.Errorf("GET / = %d, want the UI", code)
	}
	if code, _, _ := get(t, base+"/api/v1/projects"); code != http.StatusUnauthorized {
		t.Errorf("GET /api/v1/projects without login = %d, want 401", code)
	}
	code, _, body = get(t, base+"/api/v1/auth/state")
	var state struct {
		SetupNeeded bool `json:"setup_needed"`
		LoggedIn    bool `json:"logged_in"`
	}
	if err := json.Unmarshal([]byte(body), &state); code != 200 || err != nil || !state.SetupNeeded || state.LoggedIn {
		t.Errorf("GET /api/v1/auth/state = %d %s", code, body)
	}
	if !strings.Contains(logs.String(), "setup_token=") {
		t.Error("no setup token in the log")
	}

	// The node listener speaks TLS, and everything but enrolment needs a
	// client certificate.
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := client.Get("https://" + a.NodeAddr() + "/node/v1/connect")
	if err != nil {
		t.Fatalf("node listener: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("node connect without certificate = %d, want 401", resp.StatusCode)
	}
}

// Every optional hook of the API is filled from a concrete service, so no
// route may answer 501 ("not wired") in the real binary. Without a login the
// routes answer 401 before they look at their collaborators, so this checks
// the wiring itself.
func TestNothingLeftUnwired(t *testing.T) {
	a, logs := startApp(t, testConfig(t), nil)
	if a.Previews == nil || a.Deployments == nil {
		t.Fatal("optional services are missing")
	}
	// api warns when Previews lacks the gate methods.
	if strings.Contains(logs.String(), "previews can be listed but not opened") {
		t.Error("api did not get the *preview.Service itself")
	}
	// The session manager's extras the API finds by type assertion.
	var s any = a.Sessions
	if _, ok := s.(interface {
		CancelQueued(ctx context.Context, sessionID, messageID string) error
	}); !ok {
		t.Error("Sessions lacks CancelQueued")
	}
	if _, ok := s.(interface {
		SendNow(ctx context.Context, sessionID, text string) error
	}); !ok {
		t.Error("Sessions lacks SendNow")
	}
	if _, ok := s.(interface {
		AddFile(ctx context.Context, sessionID, name string, r io.Reader) (string, error)
	}); !ok {
		t.Error("Sessions lacks AddFile")
	}
	var sock any = a.AgentAPI
	if _, ok := sock.(interface{ Active(string) bool }); !ok {
		t.Error("AgentAPI lacks Active, which the session manager uses to tell a working agent from a stalled one")
	}
	if _, ok := sock.(core.AgentSocket); !ok {
		t.Error("AgentAPI is not a core.AgentSocket")
	}
}

func TestPreviewHostsNeverReachTheAPI(t *testing.T) {
	cfg := testConfig(t)
	cfg.PreviewDomain = "preview.test"
	a, _ := startApp(t, cfg, nil)

	do := func(host, path string) (int, string) {
		req, _ := http.NewRequest("GET", "http://"+a.WebAddr()+path, nil)
		req.Host = host
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	// A previewed app may have its own /healthz; ours must not answer there.
	if code, body := do("abcdefghijklmnop.preview.test", "/healthz"); code == 200 && body == "ok\n" {
		t.Error("/healthz on a preview host is answered by galactusd's health check")
	}
	if code, body := do("abcdefghijklmnop.preview.test", "/api/v1/auth/state"); code == 200 && strings.Contains(body, "setup_needed") {
		t.Error("the API answered under a preview host name")
	}
	if code, _ := do(a.WebAddr(), "/healthz"); code != 200 {
		t.Errorf("/healthz on the UI host = %d", code)
	}
}

// The TLS-check endpoint only answers a bare loopback request. Whatever is
// mounted in front of the API must pass it through unchanged.
func TestTLSCheckPassesThrough(t *testing.T) {
	cfg := testConfig(t)
	cfg.PreviewDomain = "preview.test"
	a, _ := startApp(t, cfg, nil)
	url := "http://" + a.WebAddr() + "/internal/tls-check?domain=nosuchpreview.preview.test"
	if code, _, body := get(t, url); code != http.StatusNotFound {
		t.Errorf("tls-check for an unknown name = %d %q, want 404", code, body)
	}
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("tls-check through a proxy = %d, want 404", resp.StatusCode)
	}
}

func TestEventRetention(t *testing.T) {
	cfg := testConfig(t)
	a, logs := startApp(t, cfg, func(a *App) {
		a.MaintenanceDelay = 300 * time.Millisecond
		a.EventPruneInterval = 300 * time.Millisecond
	})
	ctx := context.Background()
	sess := core.Session{ID: core.NewID(), ProjectID: "p", State: core.SessionClosed, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := a.Store.PutSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-15 * 24 * time.Hour)
	recent := time.Now().Add(-13 * 24 * time.Hour)
	for _, e := range []core.Event{
		{Kind: core.EventRaw, Time: old},
		{Kind: core.EventAssistant, Time: old},
		{Kind: core.EventRaw, Time: recent},
		{Kind: core.EventUser, Time: time.Now()},
	} {
		e.SessionID, e.Data = sess.ID, json.RawMessage(`{}`)
		if _, err := a.Store.AppendEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "the old raw event to be pruned", func() bool {
		evs, err := a.Store.ListEvents(ctx, sess.ID, 0, 0)
		return err == nil && len(evs) == 3
	})
	evs, _ := a.Store.ListEvents(ctx, sess.ID, 0, 0)
	var kinds []string
	for _, e := range evs {
		kinds = append(kinds, string(e.Kind))
	}
	if got := strings.Join(kinds, ","); got != "assistant,raw,user" {
		t.Errorf("events left: %s, want assistant,raw,user (only raw events older than 14 days go)", got)
	}
	waitFor(t, "the run to be logged", func() bool {
		return strings.Contains(logs.String(), `maintenance: done`) && strings.Contains(logs.String(), `task="event retention"`)
	})
}

func TestCloseStopsEverything(t *testing.T) {
	cfg := testConfig(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a, err := New(cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	a.MaintenanceDelay = time.Hour
	runErr := make(chan error, 1)
	go func() { runErr <- a.Run(context.Background()) }()
	web, node := a.WebAddr(), a.NodeAddr()
	waitFor(t, "the listener", func() bool {
		resp, err := http.Get("http://" + web + "/healthz")
		if err == nil {
			resp.Body.Close()
		}
		return err == nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
	defer cancel()
	start := time.Now()
	if err := a.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Close of an idle app took %v", d)
	}
	select {
	case err := <-runErr:
		if err != nil {
			t.Errorf("Run returned %v after Close, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after Close")
	}
	if err := a.Close(ctx); err != nil {
		t.Errorf("second Close: %v", err)
	}
	for _, addr := range []string{web, node} {
		if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			c.Close()
			t.Errorf("%s still accepts connections after Close", addr)
		}
	}
	// The store is closed last; its use now fails instead of hanging.
	if _, err := a.Store.ListProjects(context.Background()); err == nil {
		t.Error("the store still answers after Close")
	}
	if err := a.Run(context.Background()); err == nil {
		t.Error("Run after Close succeeded")
	}

	// Everything was released: the same data directory and ports start again.
	b, err := New(cfg, log)
	if err != nil {
		t.Fatalf("second New on the same data directory: %v", err)
	}
	if err := b.Close(ctx); err != nil {
		t.Errorf("Close without Run: %v", err)
	}
}

func TestRunEndsWithContext(t *testing.T) {
	a, err := New(testConfig(t), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() { runErr <- a.Run(ctx) }()
	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Errorf("Run = %v, want nil when its context ends", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return when its context ended")
	}
	cctx, done := context.WithTimeout(context.Background(), ShutdownTimeout)
	defer done()
	if err := a.Close(cctx); err != nil {
		t.Errorf("Close: %v", err)
	}
}

func TestNewFailureReleasesEverything(t *testing.T) {
	cfg := testConfig(t)
	// Occupy the node port so that New fails at its very last step.
	ln, err := net.Listen("tcp", cfg.NodeListen)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := New(cfg, log); err == nil || !strings.Contains(err.Error(), "node_listen") {
		t.Fatalf("New with the node port taken: %v, want an error naming node_listen", err)
	}
	ln.Close()
	a, err := New(cfg, log)
	if err != nil {
		t.Fatalf("New after the failed attempt: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
	defer cancel()
	if err := a.Close(ctx); err != nil {
		t.Errorf("Close: %v", err)
	}
}

func TestNewRejectsInvalidConfig(t *testing.T) {
	cfg := testConfig(t)
	cfg.PublicURL = "galactus.example.org"
	_, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil || !strings.Contains(err.Error(), "public_url") {
		t.Fatalf("New = %v, want an error about public_url", err)
	}
	if _, statErr := os.Stat(cfg.DBPath()); statErr == nil {
		t.Error("an invalid configuration still created the database")
	}
}

func TestDataDirIsMadePrivate(t *testing.T) {
	cfg := testConfig(t)
	if err := os.Chmod(cfg.DataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	a, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
	defer cancel()
	defer a.Close(ctx)
	fi, err := os.Stat(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("data dir mode = %04o, want 0700", fi.Mode().Perm())
	}
}

// A real galactus-node enrols against the real node listener. The helper
// only sends its token after it has seen, in the TLS handshake, the CA whose
// fingerprint is in the token, so this fails if the listener does not
// present its CA.
func TestRealHelperEnrols(t *testing.T) {
	if testing.Short() {
		t.Skip("builds cmd/galactus-node")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool to build cmd/galactus-node with")
	}
	bin := filepath.Join(t.TempDir(), "galactus-node")
	if out, err := exec.Command(goBin, "build", "-o", bin, "github.com/megakuul/galactus/cmd/galactus-node").CombinedOutput(); err != nil {
		t.Fatalf("building cmd/galactus-node: %v\n%s", err, out)
	}

	a, _ := startApp(t, testConfig(t), nil)
	ctx := context.Background()
	token, err := a.Nodes.NewEnrolToken(ctx, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	enrol := func(tok string) (string, error) {
		cmd := exec.Command(bin, "enrol", "--url", "https://"+a.NodeAddr(), "--token", tok, "--name", "smoke", "--state-dir", stateDir)
		cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := enrol(token)
	if err != nil {
		t.Fatalf("galactus-node enrol failed: %v\n%s", err, out)
	}
	list, err := a.Nodes.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name != "smoke" {
		t.Fatalf("nodes after enrolment: %+v", list)
	}
	// The token is single-use.
	stateDir = t.TempDir()
	if out, err := enrol(token); err == nil {
		t.Errorf("the enrolment token worked twice:\n%s", out)
	}
}

// Deleting a session through the API's hook also removes what only the
// wiring knows belongs to it.
func TestDeleteSessionRemovesArtifacts(t *testing.T) {
	cfg := testConfig(t)
	a, _ := startApp(t, cfg, nil)
	ctx := context.Background()
	sess := core.Session{ID: core.NewID(), ProjectID: "p", State: core.SessionClosed, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := a.Store.PutSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	// "One directory per session" under agentapi.Deps.ArtifactsDir.
	dir := filepath.Join(cfg.DataDir, "artifacts", sess.ID)
	if err := os.MkdirAll(filepath.Join(dir, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "files", "build.zip"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	s := sessionsForAPI{Manager: a.Sessions, store: a.Store, artifacts: a.AgentAPI}
	if err := s.Delete(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.GetSession(ctx, sess.ID); err == nil {
		t.Error("the session row is still there")
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("the session's artifacts are still on disk")
	}
	if err := s.Delete(ctx, sess.ID); err == nil {
		t.Error("deleting a session that does not exist gave no error")
	}
}

func TestUnixSocketListener(t *testing.T) {
	cfg := testConfig(t)
	sock := filepath.Join(cfg.DataDir, "web.sock")
	cfg.Listen = "unix:" + sock
	cfg.PreviewDomain = "preview.test"
	// A socket file left by a daemon that was killed.
	stale, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close()

	// A node from an earlier run, for the preview below.
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutNode(context.Background(), core.Node{ID: "n1", Name: "n1", EnrolledAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	st.Close()

	logs := &syncBuffer{}
	a, err := New(cfg, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if a.WebAddr() != cfg.Listen {
		t.Errorf("WebAddr() = %q, want %q", a.WebAddr(), cfg.Listen)
	}
	fi, err := os.Stat(sock)
	if err != nil || fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o660 {
		t.Errorf("socket: %v, mode %v, want a socket with 0660", err, fi.Mode())
	}
	// A second daemon on the same socket must not take it away.
	other := cfg
	other.DataDir = t.TempDir()
	other.NodeListen = fmt.Sprintf("127.0.0.1:%d", freePort(t))
	if _, err := New(other, slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Errorf("second New on a live socket: %v, want an in-use error", err)
	}

	runErr := make(chan error, 1)
	go func() { runErr <- a.Run(context.Background()) }()
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	do := func(host, path string, hdr ...string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", "http://"+host+path, nil)
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := do("localhost", "/healthz"); code != 200 || body != "ok\n" {
		t.Errorf("/healthz over the socket = %d %q", code, body)
	}
	if code, _ := do("localhost", "/api/v1/projects"); code != http.StatusUnauthorized {
		t.Errorf("API over the socket without login = %d, want 401", code)
	}

	// The reverse proxy asks about certificates over the same socket. The
	// API tells "this is not a preview" (404) from "you may not ask" (also
	// 404), so the distinction is made with an existing preview.
	p, err := a.Previews.Create(context.Background(), core.Preview{NodeID: "n1", Port: 3000})
	if err != nil {
		t.Fatal(err)
	}
	q := "/internal/tls-check?domain=" + p.ID + ".preview.test"
	if code, body := do("localhost", q); code != 200 {
		t.Errorf("tls-check for an existing preview over the socket = %d %q, want 200", code, body)
	}
	if code, _ := do("localhost", q, "X-Forwarded-For", "203.0.113.9"); code != http.StatusNotFound {
		t.Errorf("tls-check that was forwarded by the proxy = %d, want 404", code)
	}
	if code, _ := do("galactus.example.org", q); code != http.StatusNotFound {
		t.Errorf("tls-check under a public host name = %d, want 404", code)
	}

	ctx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
	defer cancel()
	if err := a.Close(ctx); err != nil {
		t.Errorf("Close: %v", err)
	}
	<-runErr
	if _, err := os.Lstat(sock); err == nil {
		t.Error("the socket file is still there after Close")
	}
}

func TestUnixSocketRefusesOtherFiles(t *testing.T) {
	cfg := testConfig(t)
	path := filepath.Join(cfg.DataDir, "precious")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Listen = "unix:" + path
	if _, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("New = %v, want a refusal", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "x" {
		t.Error("the file was touched")
	}
}
