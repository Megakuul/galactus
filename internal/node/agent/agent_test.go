package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/node/identity"
	"github.com/megakuul/galactus/internal/node/nodetest"
	"github.com/megakuul/galactus/internal/node/runner"
	"github.com/megakuul/galactus/internal/proto"
)

func TestMain(m *testing.M) {
	os.Setenv("GORACE", "atexit_sleep_ms=0")
	runner.MaybeHelper()
	// A TCP echo server the tests run as a job: a job that listens.
	if len(os.Args) == 3 && os.Args[1] == "__test-echo" {
		ln, err := net.Listen("tcp", "127.0.0.1:"+os.Args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("listening")
		for {
			c, err := ln.Accept()
			if err != nil {
				os.Exit(0)
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}
	os.Exit(m.Run())
}

type node struct {
	agent  *Agent
	runner *runner.Runner
	cancel context.CancelFunc
	done   chan error
	state  string
	// What the owner of the test node allows; everything is off at first.
	screenshots, localTunnels atomic.Bool
	statusJobs                atomic.Int32 // from the last OnStatus
}

// startNode enrols against the fake control plane and runs a helper the way
// cmd/galactus-node does, with the native runner.
func startNode(t *testing.T, cp *nodetest.ControlPlane, grace time.Duration) *node {
	return startNodeMode(t, cp, grace, runner.Config{Mode: "native", Limiter: "soft"})
}

func startNodeMode(t *testing.T, cp *nodetest.ControlPlane, grace time.Duration, rcfg runner.Config) *node {
	t.Helper()
	state := t.TempDir()
	id, err := identity.Enrol(context.Background(), identity.EnrolOptions{
		URL: cp.Srv.URL, Token: cp.NewToken(), Name: "test-node", StateDir: state,
	})
	if err != nil {
		t.Fatalf("enrol: %v", err)
	}
	if id.NodeID != "node-1" {
		t.Fatalf("node id %q", id.NodeID)
	}
	id, err = identity.Load(state)
	if err != nil {
		t.Fatal(err)
	}
	tlsCfg, err := id.TLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsCfg}}
	t.Cleanup(client.CloseIdleConnections)
	syncer := &Syncer{BaseURL: id.URL, Client: client, Logf: t.Logf}
	rcfg.WorkRoot, rcfg.Sync = filepath.Join(state, "work"), syncer.Sync
	rcfg.KillGrace, rcfg.SampleInterval, rcfg.Logf = 300*time.Millisecond, 100*time.Millisecond, t.Logf
	n := &node{done: make(chan error, 1), state: state}
	rcfg.Policy = func() runner.Policy { return runner.Policy{AllowLocalTunnels: n.localTunnels.Load()} }
	r, err := runner.New(rcfg)
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(Config{
		URL: id.URL, HTTPClient: client, Version: "test", Runner: r,
		Capabilities: func(context.Context) proto.Capabilities {
			return proto.Capabilities{Hostname: "test-host", OS: runtime.GOOS, Isolation: "none"}
		},
		Load:             func(context.Context) proto.Load { return proto.Load{Time: time.Now(), CPUPercent: 12.5} },
		Screenshot:       func(context.Context) ([]byte, error) { return []byte("\x89PNG\r\n\x1a\nfake"), nil },
		AllowScreenshots: n.screenshots.Load,
		LoadInterval:     100 * time.Millisecond,
		DisconnectGrace:  grace,
		SpoolDir:         filepath.Join(state, "spool"),
		MinBackoff:       20 * time.Millisecond,
		MaxBackoff:       200 * time.Millisecond,
		OnStatus:         func(s Status) { n.statusJobs.Store(int32(s.Jobs)) },
		Logf:             t.Logf,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	n.agent, n.runner, n.cancel = a, r, cancel
	go func() { n.done <- a.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer scancel()
		r.Shutdown(sctx)
	})
	return n
}

func writeSrc(t *testing.T, cp *nodetest.ControlPlane, ws, rel, content string) {
	t.Helper()
	p := filepath.Join(cp.Src, ws, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func shJob(id, ws, script string) proto.JobSpec {
	return proto.JobSpec{JobID: id, WorkspaceID: ws, Argv: []string{"sh", "-c", script}, Toolchain: proto.ToolchainNone}
}

// TestEnrolment: the helper proves who the server is before the token
// leaves the machine, pins the control plane's CA, and shows the control
// plane's refusals as they are.
func TestEnrolment(t *testing.T) {
	cp := nodetest.New(t)
	ctx := context.Background()
	state := filepath.Join(t.TempDir(), "state")
	tok := cp.NewToken()
	opts := identity.EnrolOptions{URL: cp.Srv.URL + "/node/v1/", Token: tok, Name: "n", StateDir: state}

	if _, err := identity.Load(state); err != identity.ErrNotEnrolled {
		t.Fatalf("load before enrol: %v", err)
	}
	id, err := identity.Enrol(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if id.URL != cp.Srv.URL {
		t.Errorf("stored URL %q, want %q", id.URL, cp.Srv.URL)
	}
	_, wantFP := cp.CAFingerprint()
	if id.CAFingerprint != wantFP {
		t.Errorf("fingerprint %q, want %q", id.CAFingerprint, wantFP)
	}
	if runtime.GOOS != "windows" {
		for _, f := range []string{"node.key", "node.crt", "ca.crt", "node.json"} {
			fi, err := os.Stat(filepath.Join(state, f))
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != 0o600 {
				t.Errorf("%s has mode %v, want 0600", f, fi.Mode().Perm())
			}
		}
	}

	// The documented refusals reach the caller with the control plane's
	// own text: 401 for a spent token, 409 for a taken name, 429, 400.
	refused := func(what string, o identity.EnrolOptions, status int, text string) {
		t.Helper()
		o.StateDir = filepath.Join(t.TempDir(), "s")
		_, err := identity.Enrol(ctx, o)
		var re *identity.RefusedError
		if !errors.As(err, &re) || re.Status != status || re.Error() != text {
			t.Errorf("%s: got %v (%+v), want HTTP %d %q", what, err, re, status, text)
		}
		if _, err := os.Stat(filepath.Join(o.StateDir, "node.key")); err == nil {
			t.Errorf("%s: a refused enrolment left a key behind", what)
		}
	}
	refused("spent token", opts, http.StatusUnauthorized, "this enrolment token is unknown, expired or already used")
	taken := opts
	taken.Token = cp.NewToken()
	refused("taken name", taken, http.StatusConflict, `a node named "n" is already enrolled; choose another name with --name`)
	if !cp.TokenValid(taken.Token) {
		t.Error("a name conflict spent the token")
	}
	cp.TooMany.Store(true)
	refused("rate limit", taken, http.StatusTooManyRequests, "too many enrolment attempts, try again in a minute")
	cp.TooMany.Store(false)

	// A token for another control plane: the server cannot show the CA the
	// token names, so the handshake fails and nothing is sent.
	other := nodetest.New(t)
	sent := cp.EnrolRequests()
	wrong := opts
	wrong.Token, wrong.Name, wrong.StateDir = other.NewToken(), "n2", t.TempDir()
	if _, err := identity.Enrol(ctx, wrong); err == nil || !strings.Contains(err.Error(), "did not present the CA certificate the token names") {
		t.Fatalf("enrolled with a token naming another CA: %v", err)
	}
	if cp.EnrolRequests() != sent {
		t.Fatal("the token reached a server that is not the one it names")
	}
	// A server that leaves its CA out of the handshake cannot be verified
	// from a fingerprint alone, and is refused too.
	hidden := nodetest.NewWith(t, nodetest.Options{HideCA: true})
	htok := hidden.NewToken()
	if _, err := identity.Enrol(ctx, identity.EnrolOptions{URL: hidden.Srv.URL, Token: htok, Name: "h", StateDir: t.TempDir()}); err == nil {
		t.Fatal("enrolled although the CA was not presented")
	}
	if hidden.EnrolRequests() != 0 {
		t.Fatal("token sent to an unverified server")
	}
	// ... unless the user supplies the certificate the fingerprint names.
	if _, err := identity.Enrol(ctx, identity.EnrolOptions{URL: hidden.Srv.URL, Token: htok, Name: "h", StateDir: t.TempDir(), CAPEM: hidden.CAPEM}); err != nil {
		t.Fatalf("fingerprint token with --ca-file: %v", err)
	}

	// No trust on first use: a token without a fingerprint is refused
	// before any connection is made, unless the user names the CA.
	sent = cp.EnrolRequests()
	bare := identity.EnrolOptions{URL: cp.Srv.URL, Token: "bare-secret", Name: "bare", StateDir: t.TempDir()}
	if _, err := identity.Enrol(ctx, bare); err == nil || !strings.Contains(err.Error(), "carries no CA fingerprint") {
		t.Fatalf("token without fingerprint: %v", err)
	}
	bare.CAFingerprint = "sha256:" + strings.Repeat("ab", 32)
	if _, err := identity.Enrol(ctx, bare); err == nil {
		t.Fatalf("enrolled against a control plane that does not have the given CA: %v", err)
	}
	bare.CAFingerprint = "nonsense"
	if _, err := identity.Enrol(ctx, bare); err == nil {
		t.Fatal("malformed fingerprint accepted")
	}
	withFile := identity.EnrolOptions{URL: cp.Srv.URL, Token: "bare-secret", Name: "file", StateDir: t.TempDir(), CAPEM: other.CAPEM}
	if _, err := identity.Enrol(ctx, withFile); err == nil {
		t.Fatalf("enrolled although the server's certificate does not chain to the given CA file: %v", err)
	}
	if cp.EnrolRequests() != sent {
		t.Fatal("a token was sent to a server that was not verified")
	}
	// With the CA named the server is verified and the token is sent
	// whole; the control plane then says what is wrong with it.
	bare.CAFingerprint = wantFP
	refused("bare token, CA by fingerprint", bare, http.StatusUnauthorized, "incomplete: the token must be copied whole, including the part after the dot")
	withFile.CAPEM = cp.CAPEM
	refused("bare token, CA by file", withFile, http.StatusUnauthorized, "incomplete: the token must be copied whole, including the part after the dot")
	if cp.EnrolRequests() != sent+2 {
		t.Fatalf("%d requests arrived, want 2", cp.EnrolRequests()-sent)
	}
	// A token with the fingerprint of another CA, sent because the user
	// vouched for this server with --ca-file.
	mixed := identity.EnrolOptions{URL: cp.Srv.URL, Token: "secret." + strings.Repeat("A", 43), Name: "mixed", CAPEM: cp.CAPEM}
	if _, err := identity.Enrol(ctx, mixed); err == nil {
		t.Fatal("a token naming another CA was accepted because of --ca-file")
	}
	// A fingerprint given by hand that contradicts the token's is a mistake.
	clash := identity.EnrolOptions{URL: cp.Srv.URL, Token: cp.NewToken(), Name: "clash", StateDir: t.TempDir(), CAFingerprint: "sha256:" + strings.Repeat("cd", 32)}
	if _, err := identity.Enrol(ctx, clash); err == nil {
		t.Fatal("contradicting fingerprints accepted")
	}

	for _, u := range []string{"http://plain.example", "ftp://x", "https://"} {
		if _, err := identity.NormalizeURL(u); err == nil {
			t.Errorf("accepted %q", u)
		}
	}
	// The stored certificate authenticates; no certificate does not. And
	// the stored trust is the pinned CA alone.
	loaded, _ := identity.Load(state)
	cfg, err := loaded.TLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	withCert := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}
	defer withCert.CloseIdleConnections()
	writeSrc(t, cp, "w", "f", "x")
	resp, err := withCert.Get(cp.Srv.URL + proto.PathWorkspaces + "w/manifest?job=j")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("manifest with certificate: %v %v", resp, err)
	}
	resp.Body.Close()
	if _, err := withCert.Get(other.Srv.URL + proto.PathWorkspaces + "w/manifest?job=j"); err == nil {
		t.Fatal("the node trusts a server whose certificate is from another CA")
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(cp.CAPEM)
	noCert := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	defer noCert.CloseIdleConnections()
	resp, err = noCert.Get(cp.Srv.URL + proto.PathWorkspaces + "w/manifest?job=j")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("manifest without certificate: %v %v", resp, err)
	}
	resp.Body.Close()
}

// TestProtocol drives the whole loop over a real TLS WebSocket: hello and
// welcome, load, a job with workspace sync, stdin and exit, cancel, limits,
// tunnels, screenshot.
func TestProtocol(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("jobs use sh")
	}
	cp := nodetest.New(t)
	cp.Limits = proto.Limits{Cores: 3, MemoryBytes: 2 << 30}
	writeSrc(t, cp, "ws1", "hello.txt", "first version\n")
	writeSrc(t, cp, "ws1", "sub/data.txt", "data\n")
	n := startNode(t, cp, time.Minute)
	// This node's owner allows what the rest of the test asks for;
	// TestOwnerConsent covers the default.
	n.screenshots.Store(true)
	n.localTunnels.Store(true)
	c := cp.Conn(t, 10*time.Second)

	if c.Hello.Protocol != proto.Version || c.Hello.HelperVer != "test" || c.Hello.Capabilities.Hostname != "test-host" {
		t.Fatalf("hello %+v", c.Hello)
	}
	// The limits in the welcome reach the runner.
	deadline := time.Now().Add(5 * time.Second)
	for n.runner.Limits() != cp.Limits && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n.runner.Limits() != cp.Limits {
		t.Fatalf("welcome limits not applied: %+v", n.runner.Limits())
	}
	if st := n.agent.Status(); !st.Connected || st.NodeID != "node-1" {
		t.Fatalf("status %+v", st)
	}

	e := c.Next(t, 5*time.Second, "load", func(e proto.Envelope) bool { return e.Type == proto.MsgLoad })
	var load proto.Load
	json.Unmarshal(e.Payload, &load)
	if load.CPUPercent != 12.5 || load.Time.IsZero() || load.RunningJobs != 0 {
		t.Fatalf("load %+v", load)
	}

	// A job: sync, run, stdin, output on both streams, exit code.
	c.Send(proto.MsgJobStart, "j1", shJob("j1", "ws1", `cat hello.txt sub/data.txt; echo warn >&2; read x; echo "got $x"; exit 4`))
	statusJobs := func(want int32) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); n.statusJobs.Load() != want; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("the status says %d running jobs, want %d", n.statusJobs.Load(), want)
			}
		}
	}
	statusJobs(1)
	c.Send(proto.MsgJobStdin, "j1", proto.JobInput{Data: []byte("input line\n")})
	r := c.Job(t, "j1", 30*time.Second)
	statusJobs(0)
	if r.Exit.ExitCode != 4 || r.Exit.Error != "" || r.Stdout != "first version\ndata\ngot input line\n" || r.Stderr != "warn\n" {
		t.Fatalf("job 1: %+v", r)
	}
	if len(r.Phases) != 2 || r.Phases[0] != proto.PhaseSyncing || r.Phases[1] != proto.PhaseRunning {
		t.Fatalf("phases %v", r.Phases)
	}
	if r.Exit.WallSeconds <= 0 {
		t.Errorf("no wall time: %+v", r.Exit)
	}
	hits := cp.BlobHits()
	if hits != 2 {
		t.Errorf("first sync fetched %d blobs, want 2", hits)
	}

	// The tree changes on the control plane; only the difference travels.
	writeSrc(t, cp, "ws1", "hello.txt", "second version\n")
	os.Remove(filepath.Join(cp.Src, "ws1", "sub", "data.txt"))
	c.Send(proto.MsgJobStart, "j2", shJob("j2", "ws1", `cat hello.txt; ls sub 2>/dev/null | wc -l`))
	r = c.Job(t, "j2", 30*time.Second)
	if r.Exit.ExitCode != 0 || !strings.HasPrefix(r.Stdout, "second version\n") || !strings.Contains(r.Stdout, "0") {
		t.Fatalf("job 2: %+v", r)
	}
	hits = cp.BlobHits()
	if hits != 3 {
		t.Errorf("second sync fetched %d blobs in total, want 3", hits)
	}

	// Cancel.
	c.Send(proto.MsgJobStart, "j3", shJob("j3", "ws1", `echo started; sleep 100`))
	c.Next(t, 10*time.Second, "output of j3", func(e proto.Envelope) bool { return e.Type == proto.MsgJobOutput && e.ID == "j3" })
	c.Send(proto.MsgJobCancel, "j3", nil)
	r = c.Job(t, "j3", 15*time.Second)
	if r.Exit.Reason != runner.ReasonCancelled || r.Exit.Error != "" || r.Exit.ExitCode == 0 {
		t.Fatalf("job 3: %+v", r.Exit)
	}

	// A job that cannot be accepted still gets an exit.
	c.Send(proto.MsgJobStart, "bad", proto.JobSpec{JobID: "bad", WorkspaceID: "../escape", Argv: []string{"true"}})
	r = c.Job(t, "bad", 10*time.Second)
	if r.Exit.Error == "" || r.Exit.Reason != runner.ReasonStartFailed {
		t.Fatalf("bad job: %+v", r.Exit)
	}
	// A workspace the control plane does not have fails the job cleanly.
	c.Send(proto.MsgJobStart, "nows", shJob("nows", "missing", "true"))
	r = c.Job(t, "nows", 10*time.Second)
	if !strings.Contains(r.Exit.Error, "workspace sync") || r.Exit.Reason != runner.ReasonStartFailed {
		t.Fatalf("missing workspace: %+v", r.Exit)
	}

	// Live limits.
	want := proto.Limits{Cores: 1.5, MemoryBytes: 1 << 30}
	c.Send(proto.MsgLimits, "", want)
	deadline = time.Now().Add(5 * time.Second)
	for n.runner.Limits() != want && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n.runner.Limits() != want {
		t.Fatalf("limits not applied: %+v", n.runner.Limits())
	}

	// Tunnel to a local port.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				buf := make([]byte, 1024)
				for {
					k, err := conn.Read(buf)
					if err != nil {
						return
					}
					conn.Write(bytes.ToUpper(buf[:k]))
				}
			}()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	c.Send(proto.MsgTunnelOpen, "t1", proto.TunnelOpen{Port: port})
	c.Send(proto.MsgTunnelData, "t1", proto.TunnelData{Data: []byte("hello tunnel")})
	e = c.Next(t, 10*time.Second, "tunnel opened", func(e proto.Envelope) bool { return e.ID == "t1" })
	if e.Type != proto.MsgTunnelOpened {
		t.Fatalf("first tunnel message is %s, want tunnel.opened", e.Type)
	}
	e = c.Next(t, 10*time.Second, "tunnel data", func(e proto.Envelope) bool { return e.ID == "t1" && e.Type != proto.MsgTunnelWindow })
	var td proto.TunnelData
	json.Unmarshal(e.Payload, &td)
	if e.Type != proto.MsgTunnelData || string(td.Data) != "HELLO TUNNEL" {
		t.Fatalf("tunnel reply: %s %q %s", e.Type, td.Data, e.Payload)
	}
	c.Send(proto.MsgTunnelClose, "t1", proto.TunnelClose{})
	// A port nobody listens on is reported, not left hanging.
	ln2, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := ln2.Addr().(*net.TCPAddr).Port
	ln2.Close()
	c.Send(proto.MsgTunnelOpen, "t2", proto.TunnelOpen{Port: closed})
	e = c.Next(t, 10*time.Second, "tunnel close", func(e proto.Envelope) bool { return e.ID == "t2" })
	var tc proto.TunnelClose
	json.Unmarshal(e.Payload, &tc)
	if e.Type != proto.MsgTunnelClose || tc.Error == "" {
		t.Fatalf("closed port: %s %+v", e.Type, tc)
	}

	// Screenshot, with the request ID echoed.
	c.Send(proto.MsgScreenshot, "shot-7", nil)
	e = c.Next(t, 10*time.Second, "screenshot", func(e proto.Envelope) bool { return e.Type == proto.MsgScreenshotResult })
	var shot proto.Screenshot
	json.Unmarshal(e.Payload, &shot)
	if e.ID != "shot-7" || !bytes.HasPrefix(shot.PNG, []byte("\x89PNG")) || shot.Error != "" {
		t.Fatalf("screenshot: id %q %+v", e.ID, shot)
	}

	// Unknown message types are ignored, the connection stays up.
	c.Send("future.message", "", map[string]int{"x": 1})
	c.Send(proto.MsgJobStart, "j4", shJob("j4", "ws1", `echo still here`))
	if r := c.Job(t, "j4", 20*time.Second); r.Stdout != "still here\n" {
		t.Fatalf("after unknown message: %+v", r)
	}

	// Shutdown: Run returns when its context ends.
	n.cancel()
	select {
	case <-n.done:
	case <-time.After(10 * time.Second):
		t.Fatal("agent did not stop")
	}
}

// TestReconnect: the helper reconnects by itself, jobs survive a dropped
// connection and their messages arrive on the next one, in order.
func TestReconnect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("jobs use sh")
	}
	cp := nodetest.New(t)
	writeSrc(t, cp, "ws", "f", "x")
	startNode(t, cp, time.Minute)
	c := cp.Conn(t, 10*time.Second)

	c.Send(proto.MsgJobStart, "long", shJob("long", "ws", `echo one; sleep 1.5; echo two; exit 9`))
	c.Next(t, 10*time.Second, "first output", func(e proto.Envelope) bool { return e.Type == proto.MsgJobOutput && e.ID == "long" })
	// The control plane goes away for a moment.
	cp.Refuse.Store(true)
	c.Drop()
	time.Sleep(500 * time.Millisecond)
	cp.Refuse.Store(false)

	c2 := cp.Conn(t, 15*time.Second)
	// The surviving job is named in the hello, so the control plane can
	// re-attach it.
	if c2.Hello.Protocol != proto.Version || len(c2.Hello.Jobs) != 1 || c2.Hello.Jobs[0] != "long" {
		t.Fatalf("second hello: %+v", c2.Hello)
	}
	r := c2.Job(t, "long", 20*time.Second)
	if r.Exit.ExitCode != 9 || !strings.HasSuffix(r.Stdout, "two\n") {
		t.Fatalf("job across reconnect: %+v", r)
	}
}

// TestDisconnectGrace: with the control plane gone for longer than the
// grace period, ordinary jobs are stopped and detached ones keep running.
func TestDisconnectGrace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("jobs use sh")
	}
	cp := nodetest.New(t)
	writeSrc(t, cp, "ws", "f", "x")
	n := startNode(t, cp, 400*time.Millisecond)
	c := cp.Conn(t, 10*time.Second)

	c.Send(proto.MsgJobStart, "plain", shJob("plain", "ws", `echo up; sleep 100`))
	server := shJob("server", "ws", `echo up; sleep 100`)
	server.Detach = true
	c.Send(proto.MsgJobStart, "server", server)
	seen := map[string]bool{}
	for len(seen) < 2 {
		e := c.Next(t, 10*time.Second, "both jobs", func(e proto.Envelope) bool { return e.Type == proto.MsgJobOutput })
		seen[e.ID] = true
	}
	cp.Refuse.Store(true)
	c.Drop()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if jobs := n.runner.Jobs(); len(jobs) == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	jobs := n.runner.Jobs()
	if _, ok := jobs["server"]; !ok || len(jobs) != 1 {
		t.Fatalf("jobs after the grace period: %v", jobs)
	}
	// When the control plane is back it learns what happened.
	cp.Refuse.Store(false)
	c2 := cp.Conn(t, 15*time.Second)
	r := c2.Job(t, "plain", 15*time.Second)
	if r.Exit.Reason != runner.ReasonNodeLost || r.Exit.Error != "" {
		t.Fatalf("plain job: %+v", r.Exit)
	}
	c2.Send(proto.MsgJobCancel, "server", nil)
	if r := c2.Job(t, "server", 15*time.Second); r.Exit.Reason != runner.ReasonCancelled {
		t.Fatalf("detached job: %+v", r.Exit)
	}
}

// TestOutputFloodBoundedAndOrdered: far more output than the queue holds
// arrives complete and in order.
func TestOutputFloodBoundedAndOrdered(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("jobs use sh")
	}
	cp := nodetest.New(t)
	writeSrc(t, cp, "ws", "f", "x")
	startNode(t, cp, time.Minute)
	c := cp.Conn(t, 10*time.Second)
	// About 30 MiB, against a queue of 256 messages of at most 32 KiB.
	c.Send(proto.MsgJobStart, "flood", shJob("flood", "ws", `i=0; while [ $i -lt 300 ]; do head -c 100000 /dev/zero | tr '\0' "$(printf %d $((i % 10)))"; i=$((i+1)); done`))
	r := c.Job(t, "flood", 120*time.Second)
	if r.Exit.ExitCode != 0 || len(r.Stdout) != 300*100000 {
		t.Fatalf("exit %+v, %d bytes", r.Exit, len(r.Stdout))
	}
	for i := 0; i < 300; i++ {
		want := byte('0' + i%10)
		chunk := r.Stdout[i*100000 : (i+1)*100000]
		if chunk[0] != want || chunk[99999] != want || strings.Count(chunk, string(want)) != 100000 {
			t.Fatalf("block %d is out of order or damaged", i)
		}
	}
}

// A connection that goes silent ends the attempt instead of holding the job:
// before the answer, and in the middle of it.
func TestSyncerGivesUpOnSilence(t *testing.T) {
	var asked atomic.Int32
	quiet := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := asked.Add(1)
		if n == 2 {
			io.WriteString(w, `{"workspace_id":`)
			w.(http.Flusher).Flush()
		}
		if n <= 2 {
			select {
			case <-quiet:
			case <-r.Context().Done():
			}
			return
		}
		json.NewEncoder(w).Encode(proto.Manifest{WorkspaceID: "mine"})
	}))
	defer srv.Close()
	defer close(quiet)
	s := &Syncer{BaseURL: srv.URL, Client: srv.Client(), Stall: 100 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := s.Sync(ctx, "mine", "job", t.TempDir()); err != nil || asked.Load() != 3 {
		t.Fatalf("after %d requests: %v", asked.Load(), err)
	}
}

func TestSyncerRejectsWrongWorkspace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(proto.Manifest{WorkspaceID: "other"})
	}))
	defer srv.Close()
	s := &Syncer{BaseURL: srv.URL, Client: srv.Client()}
	if _, err := s.Sync(context.Background(), "mine", "job", t.TempDir()); err == nil || !strings.Contains(err.Error(), "other") {
		t.Fatalf("err = %v", err)
	}
	_ = fmt.Sprint()
}

// TestProtocolContainer runs the loop with the container runner where a
// rootless runtime works: a synced workspace inside the container, and a
// tunnel into the job's own network namespace.
func TestProtocolContainer(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("containers are a Linux feature")
	}
	probe, err := runner.New(runner.Config{WorkRoot: t.TempDir(), Mode: "container"})
	if err != nil {
		t.Skipf("no working rootless container runtime: %v", err)
	}
	probe.Shutdown(context.Background())

	cp := nodetest.New(t)
	writeSrc(t, cp, "ws", "hello.txt", "inside\n")
	n := startNodeMode(t, cp, time.Minute, runner.Config{Mode: "container"})
	c := cp.Conn(t, 30*time.Second)
	if info := n.runner.Info(); info.Isolation != "container" {
		t.Fatalf("%+v", info)
	}

	start := time.Now()
	c.Send(proto.MsgJobStart, "c1", shJob("c1", "ws", `cat hello.txt; echo made-here > out.txt; id -u`))
	r := c.Job(t, "c1", 60*time.Second)
	t.Logf("container job round trip: %v, exit %+v", time.Since(start), r.Exit)
	if r.Exit.ExitCode != 0 || !strings.HasPrefix(r.Stdout, "inside\n") || !strings.Contains(r.Stdout, fmt.Sprint(os.Getuid())) {
		t.Fatalf("%+v", r)
	}
	// Build output stays on the node across syncs: the manifest never
	// listed it, so the next sync leaves it alone.
	c.Send(proto.MsgJobStart, "c2", shJob("c2", "ws", `cat out.txt`))
	if r := c.Job(t, "c2", 60*time.Second); r.Stdout != "made-here\n" {
		t.Fatalf("build output lost: %+v", r)
	}

	// A server inside the container, reached through a tunnel scoped to the job.
	srv := shJob("srv", "ws", `echo ready; while read line; do echo "echo:$line"; done`)
	srv.Detach = true
	_ = srv
	listen := proto.JobSpec{JobID: "srv", WorkspaceID: "ws", Toolchain: proto.ToolchainNone, Detach: true,
		Argv: []string{"sh", "-c", `command -v python3 >/dev/null || { echo no-python; exit 0; }; exec python3 -u -c '
import socket
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(("127.0.0.1", 8123)); s.listen(1)
print("listening", flush=True)
while True:
    c, _ = s.accept(); d = c.recv(100); c.sendall(d.upper()); c.close()
'`}}
	c.Send(proto.MsgJobStart, "srv", listen)
	e := c.Next(t, 60*time.Second, "server output", func(e proto.Envelope) bool { return e.Type == proto.MsgJobOutput && e.ID == "srv" })
	var o proto.JobOutput
	json.Unmarshal(e.Payload, &o)
	if strings.Contains(string(o.Data), "no-python") {
		t.Log("no python3 in the container: tunnel into the container not tested here (covered by the runner tests)")
		return
	}
	c.Send(proto.MsgTunnelOpen, "t1", proto.TunnelOpen{JobID: "srv", Port: 8123})
	c.Send(proto.MsgTunnelData, "t1", proto.TunnelData{Data: []byte("into the container")})
	e = c.Next(t, 30*time.Second, "tunnel reply", func(e proto.Envelope) bool { return e.ID == "t1" && e.Type == proto.MsgTunnelData })
	var td proto.TunnelData
	json.Unmarshal(e.Payload, &td)
	if e.Type != proto.MsgTunnelData || string(td.Data) != "INTO THE CONTAINER" {
		t.Fatalf("tunnel: %s %s", e.Type, e.Payload)
	}
	c.Send(proto.MsgJobCancel, "srv", nil)
	c.Job(t, "srv", 30*time.Second)
}
