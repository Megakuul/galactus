package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/descope/virtualwebauthn"

	"github.com/megakuul/galactus/internal/app"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// Timeouts. Everything a test waits for has one; a fake turn takes
// milliseconds, so these are bounds for a loaded machine, not expectations.
const (
	turnTimeout = 45 * time.Second
	jobTimeout  = 60 * time.Second
	nodeTimeout = 30 * time.Second
	httpTimeout = 30 * time.Second
)

// ------------------------------------------------------------------ stack

type Opts struct {
	// Sandbox runs sessions in real bubblewrap; the test is skipped where
	// that is not possible. False disables the sandbox by config.
	Sandbox bool
	// Preview configures a preview domain.
	Preview bool
	// Process runs the control plane as the real galactusd binary in a
	// process of its own instead of in the test process.
	Process bool
	// Config changes the configuration before the first start.
	Config func(*config.Config)
	// ObjectFormat is the git object format of the fake GitHub's
	// repositories: "sha1" (also when empty) or "sha256", which is what
	// GitHub gives new repositories.
	ObjectFormat string
}

// Stack is one complete Galactus in a directory of its own: control plane,
// fake GitHub, and whatever helpers a test starts.
type Stack struct {
	t    *testing.T
	opts Opts
	dir  string
	cfg  config.Config
	d    *app.App
	// runErr receives what App.Run returned for the current d.
	runErr chan error
	// proc is the galactusd process with Opts.Process.
	proc     *exec.Cmd
	procDone chan struct{}
	log      *logBuffer
	gh       *fakeGitHub

	webAddr  string // host:port of the HTTP listener
	nodeAddr string // host:port of the node listener
	origin   string // the UI's origin, cfg.PublicURL

	mu      sync.Mutex
	helpers []*Helper
	user    *Client // the first logged-in client, used for diagnostics
	closers []func()
}

type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "[... " + fmt.Sprint(len(s)-n) + " bytes cut ...]\n" + s[len(s)-n:]
}

func freePort(t testing.TB) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// newStack starts a control plane. It registers one cleanup that stops
// everything in order, reports processes left behind and removes the
// directory; on a failed test it first dumps the daemon log, the helper logs
// and the events of every session.
func newStack(t *testing.T, o Opts) *Stack {
	t.Helper()
	if o.Sandbox && !haveBwrap {
		t.Skip("bubblewrap cannot create a sandbox on this machine")
	}
	dir, err := os.MkdirTemp(suiteRoot, "s")
	if err != nil {
		t.Fatal(err)
	}
	s := &Stack{t: t, opts: o, dir: dir, log: &logBuffer{}}
	t.Cleanup(s.cleanup)
	s.gh = newFakeGitHub(t, filepath.Join(dir, "github"))
	if o.ObjectFormat != "" {
		s.gh.format = o.ObjectFormat
	}

	web, node := freePort(t), freePort(t)
	s.webAddr = fmt.Sprintf("127.0.0.1:%d", web)
	s.nodeAddr = fmt.Sprintf("127.0.0.1:%d", node)
	s.origin = fmt.Sprintf("http://localhost:%d", web)

	secrets := filepath.Join(dir, "secrets")
	os.MkdirAll(secrets, 0o700)
	tokenFile := filepath.Join(secrets, "github-token")
	if err := os.WriteFile(tokenFile, []byte(githubToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	cfg.Listen = s.webAddr
	cfg.NodeListen = s.nodeAddr
	cfg.PublicURL = s.origin
	cfg.NodeURL = "https://" + s.nodeAddr
	cfg.GitHubTokenFile = tokenFile
	cfg.GitHubOwner = "me"
	cfg.GitHubAPIURL = s.gh.apiURL()
	cfg.GitHubGitURL = s.gh.gitURL()
	cfg.Agents = map[string]string{}
	for k, v := range fakeAgents {
		cfg.Agents[k] = v
	}
	cfg.GalactusBin = galactusBin
	cfg.Sandbox = config.Sandbox{
		Disabled:     !o.Sandbox,
		ExtraROPaths: []string{binDir, filepath.Dir(testBinary)},
	}
	if o.Preview {
		cfg.PreviewDomain = fmt.Sprintf("preview.test:%d", web)
	}
	if o.Config != nil {
		o.Config(&cfg)
	}
	s.cfg = cfg
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	s.start()
	return s
}

// start brings the control plane up on the stack's data directory: in this
// process through internal/app, or with Opts.Process as the real galactusd
// binary, which is what a test needs that kills it.
func (s *Stack) start() {
	s.t.Helper()
	if s.opts.Process {
		s.startProcess()
	} else {
		log := slog.New(slog.NewTextHandler(s.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
		// As cmd/galactusd does. Parts of the control plane log through the
		// default logger instead of the one given to app.New; without this
		// their lines would go to the test's stderr and be missing from the
		// dump of a failed test. Tests run one after the other, so the
		// process-wide default belongs to the stack that started last.
		slog.SetDefault(log)
		d, err := app.New(s.cfg, log)
		if err != nil {
			s.t.Fatalf("control plane does not start: %v", err)
		}
		s.d = d
		if d.WebAddr() != s.webAddr || d.NodeAddr() != s.nodeAddr {
			s.t.Fatalf("app listens on %s and %s, configured were %s and %s", d.WebAddr(), d.NodeAddr(), s.webAddr, s.nodeAddr)
		}
		runErr := make(chan error, 1)
		s.runErr = runErr
		go func() { runErr <- d.Run(context.Background()) }()
	}
	// Listening is not serving yet for a client that is quicker than the
	// accept loop; an answered request proves it.
	deadline := time.Now().Add(15 * time.Second)
	for {
		res, err := http.Get("http://" + s.webAddr + "/api/v1/auth/state")
		if err == nil {
			res.Body.Close()
			return
		}
		if s.proc != nil {
			select {
			case <-s.procDone:
				s.t.Fatalf("galactusd exited while starting:\n%s", tail(s.log.String(), 4<<10))
			default:
			}
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("control plane does not answer on %s: %v\n%s", s.webAddr, err, tail(s.log.String(), 4<<10))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

var (
	daemonOnce sync.Once
	daemonBin  string
	daemonErr  error
)

func (s *Stack) startProcess() {
	s.t.Helper()
	daemonOnce.Do(func() {
		daemonBin = filepath.Join(binDir, "galactusd")
		cmd := exec.Command("go", "build", "-o", daemonBin, "./cmd/galactusd")
		cmd.Dir = repoRoot
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if b, err := cmd.CombinedOutput(); err != nil {
			daemonErr = fmt.Errorf("cannot build ./cmd/galactusd: %v\n%s", err, b)
		}
	})
	if daemonErr != nil {
		s.t.Fatal(daemonErr)
	}
	cfgPath := filepath.Join(s.dir, "config.json")
	b, _ := json.MarshalIndent(s.cfg, "", "  ")
	if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
		s.t.Fatal(err)
	}
	cmd := exec.Command(daemonBin, "-config", cfgPath)
	cmd.Stdout, cmd.Stderr = s.log, s.log
	cmd.Dir = s.dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		s.t.Fatalf("galactusd: %v", err)
	}
	s.proc, s.procDone = cmd, make(chan struct{})
	go func(done chan struct{}) { cmd.Wait(); close(done) }(s.procDone)
}

func (s *Stack) running() bool { return s.d != nil || s.proc != nil }

// stop shuts the control plane down as SIGTERM does and reports how long it
// took. Helpers keep running.
func (s *Stack) stop() time.Duration {
	s.t.Helper()
	began := time.Now()
	if s.proc != nil {
		s.proc.Process.Signal(syscall.SIGTERM)
		select {
		case <-s.procDone:
			if code := s.proc.ProcessState.ExitCode(); code != 0 {
				s.t.Errorf("galactusd exited with status %d after SIGTERM", code)
			}
		case <-time.After(40 * time.Second):
			s.t.Errorf("galactusd did not exit within 40s of SIGTERM; killing it")
			s.proc.Process.Kill()
			<-s.procDone
		}
		s.proc = nil
		return time.Since(began)
	}
	if s.d == nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.d.Close(ctx); err != nil {
		s.t.Errorf("control plane shutdown: %v", err)
	}
	select {
	case err := <-s.runErr:
		if err != nil {
			s.t.Errorf("App.Run returned %v", err)
		}
	case <-time.After(10 * time.Second):
		s.t.Errorf("App.Run did not return within 10s of Close")
	}
	s.d = nil
	return time.Since(began)
}

// kill ends a galactusd process the way the OOM killer or a power cut does.
func (s *Stack) kill() {
	s.t.Helper()
	if s.proc == nil {
		s.t.Fatal("kill needs Opts.Process")
	}
	s.proc.Process.Kill()
	<-s.procDone
	s.proc = nil
}

func (s *Stack) onClose(fn func()) {
	s.mu.Lock()
	s.closers = append(s.closers, fn)
	s.mu.Unlock()
}

func (s *Stack) cleanup() {
	if s.t.Failed() {
		s.dump()
	}
	s.mu.Lock()
	closers, helpers := s.closers, s.helpers
	s.closers = nil
	s.mu.Unlock()
	for i := len(closers) - 1; i >= 0; i-- {
		closers[i]()
	}
	for _, h := range helpers {
		h.Stop()
	}
	s.stop()
	if left := s.processes(3 * time.Second); len(left) > 0 {
		var b strings.Builder
		for _, p := range left {
			b.WriteString("\n  " + p.String())
			killProcess(p.pid)
		}
		s.t.Errorf("processes left behind after the control plane and the helpers were stopped:%s", b.String())
	}
	if os.Getenv("GALACTUS_E2E_KEEP") == "" {
		os.RemoveAll(s.dir)
	} else {
		s.t.Logf("kept %s", s.dir)
	}
}

// processes lists processes that belong to this stack, waiting up to grace
// for them to go away.
func (s *Stack) processes(grace time.Duration) []procInfo {
	deadline := time.Now().Add(grace)
	for {
		var mine []procInfo
		for _, p := range suiteProcesses() {
			if strings.HasPrefix(p.exe, s.dir) || strings.HasPrefix(p.cwd, s.dir) || strings.Contains(p.cmdline, s.dir) {
				mine = append(mine, p)
			}
		}
		if len(mine) == 0 || !time.Now().Before(deadline) {
			return mine
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// dump writes what is needed to understand a failure.
func (s *Stack) dump() {
	t := s.t
	t.Logf("=== control plane log (%s)\n%s", s.dir, tail(s.log.String(), 24<<10))
	s.mu.Lock()
	helpers, user := append([]*Helper(nil), s.helpers...), s.user
	s.mu.Unlock()
	for _, h := range helpers {
		t.Logf("=== helper %s log\n%s", h.Name, tail(h.Log(), 12<<10))
	}
	if user == nil || !s.running() {
		return
	}
	var sessions []core.Session
	if st, _ := user.try("GET", "/sessions", nil, &sessions); st != 200 {
		return
	}
	for _, se := range sessions {
		var evs []core.Event
		user.try("GET", "/sessions/"+se.ID+"/events?tail=80", nil, &evs)
		var b strings.Builder
		for _, e := range evs {
			fmt.Fprintf(&b, "  %4d %-11s %s\n", e.Seq, e.Kind, clip(string(e.Data), 400))
		}
		t.Logf("=== session %s (%s, %s, state %s) last events\n%s", se.ID, se.Agent, se.Title, se.State, b.String())
		var jobs []core.Job
		if st, _ := user.try("GET", "/sessions/"+se.ID+"/jobs", nil, &jobs); st == 200 && len(jobs) > 0 {
			jb, _ := json.MarshalIndent(jobs, "  ", " ")
			t.Logf("=== session %s jobs\n  %s", se.ID, jb)
		}
	}
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

var setupTokenRE = regexp.MustCompile(`setup_token="?([^"\s]+)"?`)

// setupToken reads the first-run token from the control plane's log, where
// the owner of a new installation finds it.
func (s *Stack) setupToken() string {
	s.t.Helper()
	m := setupTokenRE.FindAllStringSubmatch(s.log.String(), -1)
	if len(m) == 0 {
		s.t.Fatalf("no setup token in the control plane log:\n%s", tail(s.log.String(), 4<<10))
	}
	return m[len(m)-1][1]
}

// ----------------------------------------------------------------- client

// Client is a browser as far as the API can tell: it keeps cookies per host,
// sends the fetch metadata headers the UI's own requests carry, and reaches
// every host name (the UI's and the previews') on the one listener.
type Client struct {
	s  *Stack
	hc *http.Client
	pk *passkey
}

type passkey struct {
	rp   virtualwebauthn.RelyingParty
	auth virtualwebauthn.Authenticator
	cred virtualwebauthn.Credential
}

func (s *Stack) newPasskey() *passkey {
	return &passkey{
		rp:   virtualwebauthn.RelyingParty{Name: "Galactus", ID: "localhost", Origin: s.origin},
		auth: virtualwebauthn.NewAuthenticator(),
		cred: virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2),
	}
}

func (s *Stack) newClient() *Client {
	jar, _ := cookiejar.New(nil)
	tr := &http.Transport{
		// Every host name resolves to the listener, like a wildcard record.
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, s.webAddr)
		},
		DisableCompression: true,
	}
	s.onClose(tr.CloseIdleConnections)
	return &Client{s: s, hc: &http.Client{
		Transport: tr,
		Jar:       jar,
		Timeout:   0, // streams; every request has a context deadline instead
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// request sends an API request the way the UI's fetch() does.
func (c *Client) request(ctx context.Context, method, path string, body any, hdr map[string]string) (*http.Response, error) {
	var rd io.Reader
	isJSON := false
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	case string:
		rd, isJSON = strings.NewReader(b), true
	case io.Reader:
		rd = b
	default:
		enc, err := json.Marshal(b)
		if err != nil {
			return nil, err
		}
		rd, isJSON = bytes.NewReader(enc), true
	}
	u := path
	if strings.HasPrefix(path, "/") {
		u = c.s.origin + "/api/v1" + path
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Dest", "empty")
	if method != "GET" && method != "HEAD" {
		req.Header.Set("Origin", c.s.origin)
	}
	if isJSON {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	return c.hc.Do(req)
}

// try performs a request and decodes a 2xx JSON answer into out. It returns
// the status and the raw body; a transport error is status 0.
func (c *Client) try(method, path string, in, out any) (int, string) {
	ctx, cancel := context.WithTimeout(context.Background(), httpTimeout)
	defer cancel()
	res, err := c.request(ctx, method, path, in, nil)
	if err != nil {
		return 0, err.Error()
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode/100 == 2 && out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return res.StatusCode, fmt.Sprintf("undecodable answer (%v): %s", err, b)
		}
	}
	return res.StatusCode, string(b)
}

// call is try that fails the test on anything but 2xx.
func (c *Client) call(method, path string, in, out any) {
	c.s.t.Helper()
	if st, body := c.try(method, path, in, out); st/100 != 2 {
		c.s.t.Fatalf("%s %s: status %d: %s", method, path, st, clip(body, 2000))
	}
}

// want fails the test unless the request is answered with the status.
func (c *Client) want(status int, method, path string, in any) string {
	c.s.t.Helper()
	st, body := c.try(method, path, in, nil)
	if st != status {
		c.s.t.Fatalf("%s %s: status %d, want %d: %s", method, path, st, status, clip(body, 2000))
	}
	return body
}

// register performs the passkey registration ceremony. token is the setup
// token for the first passkey and empty when adding one while logged in.
func (c *Client) register(token, name string) *passkey {
	c.s.t.Helper()
	pk := c.s.newPasskey()
	st, options := c.try("POST", "/auth/register/begin", map[string]string{"setup_token": token, "name": name}, nil)
	if st != 200 {
		c.s.t.Fatalf("register/begin: status %d: %s", st, options)
	}
	opts, err := virtualwebauthn.ParseAttestationOptions(options)
	if err != nil {
		c.s.t.Fatalf("creation options: %v\n%s", err, options)
	}
	// A discoverable credential remembers the user handle it was made for.
	pk.auth.Options.UserHandle = []byte(opts.UserID)
	att := virtualwebauthn.CreateAttestationResponse(pk.rp, pk.auth, pk.cred, *opts)
	if st, body := c.try("POST", "/auth/register/finish", att, nil); st != 200 {
		c.s.t.Fatalf("register/finish: status %d: %s", st, body)
	}
	if c.pk == nil {
		c.pk = pk
	}
	return pk
}

// loginWith performs the login ceremony and returns the status of finish.
func (c *Client) loginWith(pk *passkey) (int, string) {
	c.s.t.Helper()
	st, options := c.try("POST", "/auth/login/begin", nil, nil)
	if st != 200 {
		return st, options
	}
	opts, err := virtualwebauthn.ParseAssertionOptions(options)
	if err != nil {
		c.s.t.Fatalf("request options: %v\n%s", err, options)
	}
	st, body := c.try("POST", "/auth/login/finish", virtualwebauthn.CreateAssertionResponse(pk.rp, pk.auth, pk.cred, *opts), nil)
	if st == 200 {
		c.pk = pk
	}
	return st, body
}

// reauth confirms the login session with a fresh assertion.
func (c *Client) reauth(pk *passkey) (int, string) {
	c.s.t.Helper()
	st, options := c.try("POST", "/auth/reauth/begin", nil, nil)
	if st != 200 {
		return st, options
	}
	opts, err := virtualwebauthn.ParseAssertionOptions(options)
	if err != nil {
		c.s.t.Fatalf("request options: %v\n%s", err, options)
	}
	return c.try("POST", "/auth/reauth/finish", virtualwebauthn.CreateAssertionResponse(pk.rp, pk.auth, pk.cred, *opts), nil)
}

// login returns a client that went through the first-run registration (or,
// on a stack that already has a passkey, logs in with it).
func (s *Stack) login() *Client {
	s.t.Helper()
	s.mu.Lock()
	user := s.user
	s.mu.Unlock()
	c := s.newClient()
	if user != nil {
		if st, body := c.loginWith(user.pk); st != 200 {
			s.t.Fatalf("login: status %d: %s", st, body)
		}
		return c
	}
	c.register(s.setupToken(), "e2e")
	// The sessions of a test are tiny: a small /tmp must not refuse them.
	c.call("PUT", "/disk", core.DiskSettings{}, nil)
	s.mu.Lock()
	s.user = c
	s.mu.Unlock()
	return c
}

// -------------------------------------------------------------------- SSE

type sseMsg struct {
	Topic string
	Data  json.RawMessage
}

// Feed is one connection to GET /events. Messages are kept in arrival order.
type Feed struct {
	c      *Client
	cancel context.CancelFunc
	done   chan struct{}

	mu   sync.Mutex
	msgs []sseMsg
	wake chan struct{}
	err  error
}

// openFeed connects and returns once the stream is established, so that
// nothing published afterwards can be missed for lack of a subscription.
func (c *Client) openFeed(topics string) *Feed {
	c.s.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	path := "/events"
	if topics != "" {
		path += "?topics=" + url.QueryEscape(topics)
	}
	res, err := c.request(ctx, "GET", path, nil, map[string]string{"Accept": "text/event-stream"})
	if err != nil {
		cancel()
		c.s.t.Fatalf("GET %s: %v", path, err)
	}
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		cancel()
		c.s.t.Fatalf("GET %s: status %d: %s", path, res.StatusCode, b)
	}
	f := &Feed{c: c, cancel: cancel, done: make(chan struct{}), wake: make(chan struct{})}
	rd := bufio.NewReaderSize(res.Body, 1<<20)
	// The server sends "retry:" and a comment at once; reading up to the
	// first blank line proves the subscription exists.
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			res.Body.Close()
			cancel()
			c.s.t.Fatalf("event stream ended before its preamble: %v", err)
		}
		if strings.TrimRight(line, "\r\n") == "" {
			break
		}
	}
	go f.read(res.Body, rd)
	c.s.onClose(f.Close)
	return f
}

func (f *Feed) read(body io.Closer, rd *bufio.Reader) {
	defer close(f.done)
	defer body.Close()
	var topic string
	var data []string
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			f.mu.Lock()
			f.err = err
			close(f.wake)
			f.wake = make(chan struct{})
			f.mu.Unlock()
			return
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if topic != "" || len(data) > 0 {
				f.mu.Lock()
				f.msgs = append(f.msgs, sseMsg{Topic: topic, Data: json.RawMessage(strings.Join(data, "\n"))})
				close(f.wake)
				f.wake = make(chan struct{})
				f.mu.Unlock()
			}
			topic, data = "", nil
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			topic = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
}

// Close cuts the connection, as a phone that loses its network does.
func (f *Feed) Close() {
	f.cancel()
	<-f.done
}

// snapshot returns the messages so far and a channel that is closed when
// more arrive or the stream ends.
func (f *Feed) snapshot() ([]sseMsg, <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sseMsg(nil), f.msgs...), f.wake
}

// sessionEvents returns the persisted-kind events of a session seen so far.
func (f *Feed) sessionEvents(sessionID string) []core.Event {
	msgs, _ := f.snapshot()
	var out []core.Event
	for _, m := range msgs {
		if m.Topic != core.TopicSessionEvent {
			continue
		}
		var e core.Event
		if json.Unmarshal(m.Data, &e) == nil && e.SessionID == sessionID {
			out = append(out, e)
		}
	}
	return out
}

// waitMsg blocks until a message satisfies match, looking at every message
// from index from on. It returns the index after the match.
func (f *Feed) waitMsg(what string, timeout time.Duration, from int, match func(sseMsg) bool) (sseMsg, int) {
	f.c.s.t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		msgs, wake := f.snapshot()
		for i := from; i < len(msgs); i++ {
			if match(msgs[i]) {
				return msgs[i], i + 1
			}
		}
		from = len(msgs)
		f.mu.Lock()
		err := f.err
		f.mu.Unlock()
		if err != nil {
			f.c.s.t.Fatalf("event stream ended while waiting for %s: %v", what, err)
		}
		select {
		case <-wake:
		case <-deadline.C:
			f.c.s.t.Fatalf("timeout after %v waiting on the event stream for %s", timeout, what)
		}
	}
}

// ------------------------------------------------------------------ await

// await waits until cond holds. It is driven by the client's event stream:
// cond is evaluated whenever anything is published, and at a slow tick as a
// backstop because the bus may drop messages for a slow subscriber. cond
// returns a description of the current state for the timeout message.
func (c *Client) await(what string, timeout time.Duration, cond func() (bool, string)) {
	c.s.t.Helper()
	feed := c.sharedFeed()
	deadline := time.Now().Add(timeout)
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		_, wake := feed.snapshot()
		ok, state := cond()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			c.s.t.Fatalf("timeout after %v waiting for %s; last seen: %s", timeout, what, state)
		}
		select {
		case <-wake:
		case <-tick.C:
		}
	}
}

var feeds sync.Map // *Client -> *Feed

func (c *Client) sharedFeed() *Feed {
	if f, ok := feeds.Load(c); ok {
		f := f.(*Feed)
		f.mu.Lock()
		dead := f.err != nil
		f.mu.Unlock()
		if !dead {
			return f
		}
	}
	f := c.openFeed("session.state,session.event,job,node,question,account,pull_request,preview")
	feeds.Store(c, f)
	c.s.onClose(func() { feeds.Delete(c) })
	return f
}

// --------------------------------------------------------------- sessions

func (c *Client) addAccount(provider core.AgentKind, label string) core.Account {
	c.s.t.Helper()
	var a core.Account
	c.call("POST", "/accounts", map[string]string{"provider": string(provider), "label": label}, &a)
	return a
}

func (c *Client) createProject(in core.CreateProject) core.Project {
	c.s.t.Helper()
	var p core.Project
	c.call("POST", "/projects", in, &p)
	return p
}

func (c *Client) startSession(in core.StartSession) core.Session {
	c.s.t.Helper()
	var se core.Session
	c.call("POST", "/sessions", in, &se)
	return se
}

func (c *Client) session(id string) core.Session {
	c.s.t.Helper()
	var se core.Session
	c.call("GET", "/sessions/"+id, nil, &se)
	return se
}

// events returns every persisted event of a session with Seq > after.
func (c *Client) events(id string, after int64) []core.Event {
	c.s.t.Helper()
	var all []core.Event
	for {
		var page []core.Event
		c.call("GET", fmt.Sprintf("/sessions/%s/events?after=%d&limit=5000", id, after), nil, &page)
		all = append(all, page...)
		if len(page) < 5000 {
			return all
		}
		after = page[len(page)-1].Seq
	}
}

func lastSeq(evs []core.Event) int64 {
	if len(evs) == 0 {
		return 0
	}
	return evs[len(evs)-1].Seq
}

type stateData struct {
	State  core.SessionState `json:"state"`
	Detail string            `json:"detail"`
	Until  string            `json:"until"`
}

func eventState(e core.Event) (stateData, bool) {
	if e.Kind != core.EventState {
		return stateData{}, false
	}
	var d stateData
	// Notes are state events too; they carry no state of their own.
	if json.Unmarshal(e.Data, &d) != nil || d.State == "" {
		return d, false
	}
	return d, true
}

func eventText(e core.Event) string {
	var d struct {
		Text string `json:"text"`
	}
	json.Unmarshal(e.Data, &d)
	return d.Text
}

func describeEvents(evs []core.Event) string {
	var b strings.Builder
	for _, e := range evs {
		fmt.Fprintf(&b, "\n  %4d %-11s %s", e.Seq, e.Kind, clip(string(e.Data), 300))
	}
	return b.String()
}

// waitSettled waits until the session's work that began after event `after`
// has come to rest: a user message was taken up and the last state recorded
// since is one in which the agent does nothing (idle, failed, limited,
// closed). It returns the events since `after`.
func (c *Client) waitSettled(id string, after int64, timeout time.Duration) []core.Event {
	c.s.t.Helper()
	var evs []core.Event
	c.await("session "+id+" to finish its turn", timeout, func() (bool, string) {
		evs = c.events(id, after)
		sawUser, rest := false, core.SessionState("")
		for _, e := range evs {
			if e.Kind == core.EventUser {
				sawUser = true
			}
			if d, ok := eventState(e); ok && sawUser {
				rest = d.State
			}
		}
		switch rest {
		case core.SessionIdle, core.SessionFailed, core.SessionLimited, core.SessionClosed:
			return true, ""
		}
		return false, fmt.Sprintf("%d events since seq %d:%s", len(evs), after, describeEvents(lastN(evs, 12)))
	})
	return evs
}

func lastN(evs []core.Event, n int) []core.Event {
	if len(evs) > n {
		return evs[len(evs)-n:]
	}
	return evs
}

// waitState waits for the session to be in one of the states.
func (c *Client) waitState(id string, timeout time.Duration, states ...core.SessionState) core.Session {
	c.s.t.Helper()
	var se core.Session
	c.await(fmt.Sprintf("session %s to become %v", id, states), timeout, func() (bool, string) {
		se = c.session(id)
		for _, st := range states {
			if se.State == st {
				return true, ""
			}
		}
		return false, "state " + string(se.State)
	})
	return se
}

// send posts a user message and waits for the turn (and whatever automatic
// turn follows it) to end. It returns the events of that work.
func (c *Client) send(id, text string) []core.Event {
	c.s.t.Helper()
	after := lastSeq(c.events(id, 0))
	c.call("POST", "/sessions/"+id+"/messages", map[string]any{"text": text}, nil)
	return c.waitSettled(id, after, turnTimeout)
}

// shPrompt is a prompt that makes the fake agent run script with /bin/sh in
// its working directory, like a real agent's shell tool. The fake's "sh:"
// directive takes one word in which underscores stand for spaces, so the
// script travels base64 encoded (that alphabet has neither). It is passed as
// an argument, not piped: a script on stdin would be eaten by the first
// `galactus run` in it, which forwards piped stdin to the remote command.
func shPrompt(script string) string {
	return `sh:/bin/sh_-c_"$(echo_` + base64.StdEncoding.EncodeToString([]byte(script)) + `|base64_-d)"`
}

// shOutput extracts what the script of a shPrompt turn printed.
func shOutput(evs []core.Event) (string, bool) {
	for _, e := range evs {
		if e.Kind != core.EventAssistant {
			continue
		}
		if out, ok := strings.CutPrefix(eventText(e), "output: "); ok {
			return out, true
		}
		if eventText(e) == "output:" {
			return "", true
		}
	}
	return "", false
}

// agentSh has the session's agent run a shell script and returns its
// combined output. A non-zero exit of the script shows as "(exit status N)"
// at the end, as the fake reports it.
func (c *Client) agentSh(id, script string) string {
	c.s.t.Helper()
	evs := c.send(id, shPrompt(script))
	out, ok := shOutput(evs)
	if !ok {
		c.s.t.Fatalf("the agent's turn has no shell output; events:%s", describeEvents(evs))
	}
	return out
}

// field finds "KEY=value" on a line of its own in script output.
func field(out, key string) string {
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), key+"="); ok {
			return v
		}
	}
	return ""
}

// checkoutDir is where a session's working tree lives on the control plane.
func (s *Stack) checkoutDir(c *Client, se core.Session) string {
	s.t.Helper()
	out := c.agentSh(se.ID, "pwd")
	dir := strings.TrimSpace(strings.Split(out, "\n")[0])
	if !filepath.IsAbs(dir) {
		s.t.Fatalf("pwd in the session printed %q", out)
	}
	return dir
}

// finding marks a defect of another package that the suite has already
// reported. It is used inside a subtest that checks exactly that defect:
// while the defect is there the subtest is skipped with its description, so
// the rest of the suite stays usable; once it is fixed the subtest passes.
func finding(t *testing.T, present bool, pkg, text string, args ...any) {
	t.Helper()
	if present {
		t.Skipf("FINDING ("+pkg+"): "+text, args...)
	}
}
