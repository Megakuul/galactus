package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The tests in this file run the real binary as a subprocess. TestMain builds
// it once; without a go tool on the PATH they are skipped.
var (
	binary   string
	buildErr error
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "galactusd-smoke")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if goBin, err := exec.LookPath("go"); err != nil {
		buildErr = errSkip
	} else {
		binary = filepath.Join(dir, "galactusd")
		cmd := exec.Command(goBin, "build", "-ldflags", "-X main.version=smoke-1.2.3", "-o", binary, ".")
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("go build: %v\n%s", err, out)
		}
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

var errSkip = errors.New("no go tool on the PATH to build the binary with")

func needBinary(t *testing.T) {
	t.Helper()
	if errors.Is(buildErr, errSkip) {
		t.Skip(buildErr)
	}
	if buildErr != nil {
		t.Fatal(buildErr)
	}
}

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

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

type daemon struct {
	web, node string
	dataDir   string
	config    string
}

// writeConfig returns a configuration on fresh ports with a fresh data
// directory. extra is merged over it.
func writeConfig(t *testing.T, extra map[string]any) daemon {
	t.Helper()
	// Short path: session sockets live under the data dir.
	dir, err := os.MkdirTemp("", "gsmoke")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	d := daemon{
		web:     fmt.Sprintf("127.0.0.1:%d", freePort(t)),
		node:    fmt.Sprintf("127.0.0.1:%d", freePort(t)),
		dataDir: filepath.Join(dir, "data"),
		config:  filepath.Join(dir, "config.json"),
	}
	cfg := map[string]any{
		"data_dir":    d.dataDir,
		"listen":      d.web,
		"node_listen": d.node,
		"public_url":  "http://localhost" + d.web[strings.LastIndex(d.web, ":"):],
		"node_url":    "https://" + d.node,
		"sandbox":     map[string]any{"disabled": true},
	}
	for k, v := range extra {
		cfg[k] = v
	}
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(d.config, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return d
}

func waitFor(t *testing.T, what string, timeout time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func get(t *testing.T, client *http.Client, url string) (int, string) {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// groupAlive reports whether any process of the process group still exists.
func groupAlive(pgid int) bool {
	return syscall.Kill(-pgid, 0) == nil
}

func TestSmoke(t *testing.T) {
	needBinary(t)
	d := writeConfig(t, nil)

	// systemd's side of Type=notify: a datagram socket named in the
	// environment.
	notifyPath := filepath.Join(filepath.Dir(d.config), "notify.sock")
	notify, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: notifyPath, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer notify.Close()
	readNotify := func() string {
		buf := make([]byte, 256)
		notify.SetReadDeadline(time.Now().Add(20 * time.Second))
		n, err := notify.Read(buf)
		if err != nil {
			t.Fatalf("no notification: %v", err)
		}
		return string(buf[:n])
	}

	logs := &syncBuffer{}
	cmd := exec.Command(binary, "-config", d.config)
	cmd.Stdout, cmd.Stderr = logs, logs
	cmd.Env = append(os.Environ(), "NOTIFY_SOCKET="+notifyPath, "GALACTUS_CONFIG=")
	// Its own process group, so that what it leaves behind can be found.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pgid := cmd.Process.Pid
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	stopped := false
	defer func() {
		if !stopped {
			syscall.Kill(-pgid, syscall.SIGKILL)
			<-exited
		}
		if t.Failed() {
			t.Logf("galactusd output:\n%s", logs.String())
		}
	}()

	if got := readNotify(); got != "READY=1" {
		t.Fatalf("first notification %q, want READY=1", got)
	}
	// READY means ready: no polling before the first request.
	base := "http://" + d.web
	if code, body := get(t, http.DefaultClient, base+"/healthz"); code != 200 || body != "ok\n" {
		t.Errorf("/healthz = %d %q, want 200 ok", code, body)
	}

	if code, body := get(t, http.DefaultClient, base+"/"); code != 200 || !strings.Contains(strings.ToLower(body), "<html") {
		t.Errorf("GET / = %d, want the UI page", code)
	}
	if code, _ := get(t, http.DefaultClient, base+"/some/ui/route"); code != 200 {
		t.Errorf("GET of a client-side route = %d, want the UI page", code)
	}

	token := regexp.MustCompile(`setup_token=(\S+)`).FindStringSubmatch(logs.String())
	if token == nil || len(strings.Trim(token[1], `"`)) < 16 {
		t.Errorf("no usable setup token in the log")
	}

	for _, path := range []string{"/api/v1/projects", "/api/v1/sessions", "/api/v1/nodes", "/api/v1/deploy/targets", "/api/v1/previews", "/api/v1/events"} {
		if code, _ := get(t, http.DefaultClient, base+path); code != http.StatusUnauthorized {
			t.Errorf("GET %s without login = %d, want 401", path, code)
		}
	}
	resp, err := http.Post(base+"/api/v1/projects", "application/json", strings.NewReader(`{"name":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		t.Errorf("POST /api/v1/projects without login = %d, want 401 or 403", resp.StatusCode)
	}
	code, body := get(t, http.DefaultClient, base+"/api/v1/auth/state")
	if code != 200 || !strings.Contains(body, `"setup_needed":true`) {
		t.Errorf("GET /api/v1/auth/state = %d %s", code, body)
	}
	if !strings.Contains(logs.String(), "version=smoke-1.2.3") {
		t.Error("the start line does not carry the build version")
	}

	// Node listener: TLS only, presenting its CA, and nothing but enrolment
	// without a client certificate.
	if resp, err := http.Get("http://" + d.node + "/node/v1/connect"); err == nil {
		resp.Body.Close()
		if resp.StatusCode < 400 {
			t.Errorf("the node listener answered plain HTTP with %d", resp.StatusCode)
		}
	}
	var chain int
	var sawCA bool
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			chain = len(cs.PeerCertificates)
			for _, c := range cs.PeerCertificates {
				sawCA = sawCA || c.IsCA
			}
			return nil
		},
	}}}
	for _, path := range []string{"/node/v1/connect", "/node/v1/workspaces/x/manifest"} {
		if code, _ := get(t, insecure, "https://"+d.node+path); code != http.StatusUnauthorized {
			t.Errorf("node listener GET %s without a client certificate = %d, want 401", path, code)
		}
	}
	if !sawCA {
		t.Errorf("the node listener sent %d certificate(s) and no CA: helpers check the CA fingerprint of their token against the handshake", chain)
	}
	// A certificate from somebody else's CA does not even finish the handshake.
	if cert, err := selfSigned(); err != nil {
		t.Fatal(err)
	} else {
		foreign := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true,
			// Not Certificates: the client would hold back a certificate
			// that does not chain to the CA the server asks for.
			GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &cert, nil },
		}}}
		if resp, err := foreign.Get("https://" + d.node + "/node/v1/connect"); err == nil {
			resp.Body.Close()
			t.Errorf("a client certificate of a foreign CA was accepted (status %d)", resp.StatusCode)
		}
	}

	if fi, err := os.Stat(d.dataDir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("data dir: %v, mode %v, want 0700", err, fi.Mode().Perm())
	}

	// SIGTERM: clean exit, well inside the bound, nothing left behind.
	start := time.Now()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if got := readNotify(); got != "STOPPING=1" {
		t.Errorf("notification on shutdown %q, want STOPPING=1", got)
	}
	select {
	case err := <-exited:
		stopped = true
		if err != nil {
			t.Errorf("exit after SIGTERM: %v, want status 0", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("galactusd did not exit within 30 s of SIGTERM")
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("an idle galactusd took %v to stop", took)
	}
	if !strings.Contains(logs.String(), "galactusd stopped") {
		t.Error("no final log line")
	}
	if groupAlive(pgid) {
		t.Error("processes of galactusd's process group are still alive after it exited")
		syscall.Kill(-pgid, syscall.SIGKILL)
	}
	for _, addr := range []string{d.web, d.node} {
		if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			c.Close()
			t.Errorf("%s still accepts connections", addr)
		}
	}

	// It starts again on what it left.
	out, err := exec.Command(binary, "-check-config", "-config", d.config).CombinedOutput()
	if err != nil {
		t.Errorf("-check-config after a run: %v\n%s", err, out)
	}
}

func TestVersionFlag(t *testing.T) {
	needBinary(t)
	out, err := exec.Command(binary, "-version").Output()
	if err != nil || strings.TrimSpace(string(out)) != "smoke-1.2.3" {
		t.Errorf("-version = %q, %v", out, err)
	}
}

func TestLogJSON(t *testing.T) {
	needBinary(t)
	d := writeConfig(t, nil)
	logs := &syncBuffer{}
	cmd := exec.Command(binary, "-log-json", "-config", d.config)
	cmd.Stderr = logs
	cmd.Env = append(os.Environ(), "NOTIFY_SOCKET=")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	waitFor(t, "the start line", 20*time.Second, func() bool { return strings.Contains(logs.String(), "galactusd started") })
	cmd.Process.Signal(syscall.SIGINT)
	select {
	case err := <-exited:
		if err != nil {
			t.Errorf("exit after SIGINT: %v", err)
		}
	case <-time.After(30 * time.Second):
		cmd.Process.Kill()
		t.Fatal("no exit after SIGINT")
	}
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil || rec["msg"] == nil || rec["level"] == nil {
			t.Errorf("not a JSON log record: %s", line)
		}
	}
}

func TestCheckConfigFlag(t *testing.T) {
	needBinary(t)

	d := writeConfig(t, nil)
	out, err := exec.Command(binary, "-check-config", "-config", d.config).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "\nok: ") {
		t.Errorf("valid config: %v\n%s", err, out)
	}
	if _, err := os.Stat(d.dataDir); err == nil {
		t.Error("-check-config created the data directory")
	}

	bad := writeConfig(t, map[string]any{
		"public_url":        "https://galactus.example.org/ui",
		"preview_domain":    "preview.galactus.example.org",
		"node_url":          "https://",
		"github_token_file": "/nonexistent/token",
		"backup":            map[string]any{"repository": "s3:https://h/b", "password_file": "/nonexistent/pw"},
		"backup_production": map[string]any{"repository": "s3:https://h/b", "password_file": "/nonexistent/pw"},
		"agents":            map[string]string{"claude": "galactus-test-no-such-binary"},
	})
	cmd := exec.Command(binary, "-check-config", "-config", bad.config)
	out, err = cmd.CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 1 {
		t.Errorf("invalid config: exit %v, want status 1\n%s", err, out)
	}
	for _, want := range []string{
		"error: public_url", "error: preview_domain", "error: node_url", "error: github_token_file",
		"error: backup.repository and backup_production.repository are the same",
		"warning: agents.claude", "\ninvalid: ",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	// The daemon itself refuses the same configuration and says why.
	out, err = exec.Command(binary, "-config", bad.config).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "preview_domain") {
		t.Errorf("start with an invalid config: %v\n%s", err, out)
	}

	out, err = exec.Command(binary, "-check-config", "-config", filepath.Join(t.TempDir(), "missing.json")).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "missing.json") {
		t.Errorf("missing config file: %v\n%s", err, out)
	}
	out, err = exec.Command(binary, "-no-such-flag").CombinedOutput()
	if !errors.As(err, &ee) || ee.ExitCode() != 2 {
		t.Errorf("unknown flag: %v, want status 2\n%s", err, out)
	}
}

// A listener that cannot be bound is a failed start with a message, not a
// daemon without a port.
func TestPortInUse(t *testing.T) {
	needBinary(t)
	d := writeConfig(t, nil)
	ln, err := net.Listen("tcp", d.web)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	out, err := exec.Command(binary, "-config", d.config).CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 1 || !strings.Contains(string(out), d.web) {
		t.Errorf("start on a taken port: %v\n%s", err, out)
	}
}

// selfSigned is a client certificate that no galactusd CA has issued.
func selfSigned() (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "intruder"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}
