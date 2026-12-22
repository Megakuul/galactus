//go:build linux

package sandbox

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/megakuul/galactus/internal/config"
)

func TestAllowlist(t *testing.T) {
	allow := Allowlist([]string{"github.com", "*.GitHub.com", " cache.nixos.org. ", ""})
	for host, want := range map[string]bool{
		"github.com": true, "GITHUB.com.": true, "api.github.com": true, "a.b.github.com": true,
		"cache.nixos.org": true, "evilgithub.com": false, "github.com.evil.org": false, "nixos.org": false, "": false,
	} {
		if got := allow(host); got != want {
			t.Errorf("allow(%q) = %v, want %v", host, got, want)
		}
	}
}

// fakePublic is the address every name "resolves" to in these tests: a
// public one, which the test's dialer leads to the local upstream server.
var fakePublic = netip.MustParseAddr("93.184.216.34")

// startProxy serves a Proxy on a unix socket the way a session does. Every
// name resolves to a public address that leads to the test's upstream
// server. No allowed names means the open mode: any public destination.
func startProxy(t *testing.T, dir, upstream string, allowed ...string) (socket string, denied func() []string) {
	t.Helper()
	socket = filepath.Join(dir, "proxy.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var hosts []string
	p := &Proxy{
		OnDeny: func(h string) {
			mu.Lock()
			hosts = append(hosts, h)
			mu.Unlock()
		},
		Resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
			if strings.HasPrefix(host, "rebind") {
				// A name under the agent's control that points inward.
				return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("169.254.169.254")}, nil
			}
			return []netip.Addr{fakePublic}, nil
		},
		DialAddr: func(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error) {
			if addr.Addr() != fakePublic {
				return nil, fmt.Errorf("test: the proxy dialled %s, which it should have refused", addr)
			}
			var d net.Dialer
			return d.DialContext(ctx, network, upstream)
		},
	}
	if len(allowed) > 0 {
		p.Allow = Allowlist(allowed)
	}
	go p.Serve(l)
	t.Cleanup(func() { l.Close() })
	return socket, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), hosts...)
	}
}

// TestSandboxEgress: with egress filtering the sandbox has no network of its
// own, allowed hosts are reachable through the proxy (plain HTTP and
// CONNECT), others are refused and reported, and the rest of the data
// directory stays invisible with the extra mounts.
func TestSandboxEgress(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not installed")
	}
	// The forwarder is this test binary; a real galactusd lives in the store.
	r := newRunner(t, config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}})
	l := newLayout(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "upstream saw host=%s path=%s\n", r.Host, r.URL.Path)
	}))
	defer upstream.Close()
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "tls upstream saw host=%s\n", r.Host)
	}))
	defer tls.Close()

	egressDir := filepath.Join(l.root, "data", "sessions", "s1", "egress")
	os.MkdirAll(egressDir, 0o700)
	os.WriteFile(filepath.Join(l.root, "data", "sessions", "s1", "sibling-secret"), []byte("x"), 0o600)
	plainSock, plainDenied := startProxy(t, egressDir, strings.TrimPrefix(upstream.URL, "http://"), "allowed.test", "*.wild.test")

	script := `
echo "proxy=$HTTPS_PROXY"
curl -sS --max-time 10 http://allowed.test/one && echo plain-ok
curl -sS --max-time 10 http://sub.wild.test/two && echo wildcard-ok
curl -sS --max-time 10 -o /dev/null -w "denied-status=%{http_code}\n" http://denied.test/three
curl -sS --max-time 10 http://denied.test/three
echo
curl -sS --max-time 5 --noproxy '*' http://` + strings.TrimPrefix(upstream.URL, "http://") + `/direct >/dev/null 2>&1 || echo direct-blocked
curl -sS --max-time 5 --noproxy '*' http://1.1.1.1/ >/dev/null 2>&1 || echo internet-blocked
[ -e "$1" ] && echo LEAK-other-project
[ -e "$2" ] && echo LEAK-other-account
[ -e "$3" ] && echo LEAK-data-dir-file
[ -e "$4" ] && echo LEAK-session-sibling
ls /sys/class/net 2>/dev/null; cat /proc/net/dev | grep -c ':' | sed 's/^/interfaces=/'
echo done
`
	spec := l.spec(script, l.otherProject, l.otherAccount, l.dataSecret, filepath.Join(l.root, "data", "sessions", "s1", "sibling-secret"))
	spec.Egress = &Egress{ProxySocket: plainSock}
	out, stderr, exit := run(t, r, spec)
	t.Logf("stdout:\n%s\nstderr:\n%s", out, stderr)
	if exit.Code != 0 {
		t.Fatalf("exit: %v", exit)
	}
	for _, want := range []string{
		"proxy=http://" + EgressAddr,
		"upstream saw host=allowed.test path=/one", "plain-ok",
		"upstream saw host=sub.wild.test path=/two", "wildcard-ok",
		"denied-status=403", "blocked by the Galactus network allowlist", "direct-blocked", "internet-blocked",
		"interfaces=1", // loopback only
		"done",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(out, "LEAK") {
		t.Errorf("sandbox leaks host paths:\n%s", out)
	}
	if got := plainDenied(); len(got) != 2 || got[0] != "denied.test" {
		t.Errorf("denied hosts reported: %v", got)
	}

	// HTTPS goes through CONNECT; the proxy decides on the name and does not
	// look inside.
	tlsDir := filepath.Join(l.root, "data", "sessions", "s1", "egress-tls")
	os.MkdirAll(tlsDir, 0o700)
	tlsSock, tlsDenied := startProxy(t, tlsDir, strings.TrimPrefix(tls.URL, "https://"), "secure.test")
	spec = l.spec(`
curl -sSk --max-time 10 https://secure.test/ && echo connect-ok
curl -sSk --max-time 10 https://other.test/ 2>&1 | head -3
echo done`)
	spec.Egress = &Egress{ProxySocket: tlsSock}
	out, stderr, exit = run(t, r, spec)
	t.Logf("stdout:\n%s\nstderr:\n%s", out, stderr)
	if !strings.Contains(out, "tls upstream saw host=secure.test") || !strings.Contains(out, "connect-ok") {
		t.Errorf("CONNECT to an allowed host failed (exit %v)", exit)
	}
	if got := tlsDenied(); len(got) != 1 || got[0] != "other.test" {
		t.Errorf("denied hosts reported: %v", got)
	}
}

// TestSandboxEgressKeepsSignals: the forwarder must not change which process
// Interrupt reaches.
func TestSandboxEgressKeepsSignals(t *testing.T) {
	r := newRunner(t, config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}})
	l := newLayout(t)
	sock, _ := startProxy(t, l.home, "127.0.0.1:1", "nothing.test")
	spec := l.spec(`trap 'echo got-int; exit 0' INT; echo ready; while :; do sleep 0.05; done`)
	spec.Egress = &Egress{ProxySocket: sock}
	spec.Env = []string{"PATH=" + r.Path()}
	p, err := r.Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Kill()
	buf := make([]byte, 64)
	if n, _ := p.Stdout().Read(buf); !strings.Contains(string(buf[:n]), "ready") {
		t.Fatalf("got %q", buf[:n])
	}
	if err := p.Interrupt(); err != nil {
		t.Fatal(err)
	}
	n, _ := p.Stdout().Read(buf)
	if exit, _ := p.Wait(); !strings.Contains(string(buf[:n]), "got-int") || exit.Code != 0 {
		t.Errorf("after interrupt: %q, %v", buf[:n], exit)
	}
}

// TestSandboxNixDaemon runs the real nix inside the sandbox against the
// host's daemon: the store is read-only in there, so a build only works
// through the socket.
func TestSandboxNixDaemon(t *testing.T) {
	nix, err := exec.LookPath("nix")
	if err != nil {
		t.Skip("nix not installed")
	}
	if off := newRunner(t, config.Sandbox{}); off.NixDaemon() {
		t.Fatal("the nix daemon must be opt-in")
	}
	t.Setenv("GALACTUS_SANDBOX_NIX", "on")
	r := newRunner(t, config.Sandbox{})
	if !r.NixDaemon() {
		t.Skip("no nix daemon socket on this host")
	}
	l := newLayout(t)
	script := `
echo "remote=$NIX_REMOTE"
nix --extra-experimental-features nix-command store info 2>&1 | head -3
out=$(nix --extra-experimental-features nix-command build --offline --no-link --print-out-paths --impure --expr \
  'derivation { name = "galactus-sandbox-test-'"$1"'"; system = builtins.currentSystem; builder = "/bin/sh"; args = [ "-c" "echo built-in-daemon > $out" ]; }' 2>"$HOME/nix-build.log") || { echo "build failed:"; cat "$HOME/nix-build.log"; exit 1; }
echo "out=$out"
cat "$out"
`
	spec := l.spec(script, fmt.Sprint(os.Getpid()))
	spec.Env = []string{"PATH=" + filepath.Dir(nix) + ":" + os.Getenv("PATH")}
	out, stderr, exit := run(t, r, spec)
	t.Logf("stdout:\n%s\nstderr:\n%s", out, stderr)
	if exit.Code != 0 || !strings.Contains(out, "remote=daemon") || !strings.Contains(out, "built-in-daemon") {
		t.Errorf("nix build through the daemon socket did not work (exit %v)", exit)
	}

	// The default: no socket inside, so nothing a session builds escapes
	// its limits.
	for _, v := range []string{"", "off"} {
		t.Setenv("GALACTUS_SANDBOX_NIX", v)
		off := newRunner(t, config.Sandbox{})
		out, _, _ = run(t, off, l.spec(`[ -e /nix/var/nix/daemon-socket/socket ] && echo socket-visible; echo "remote=${NIX_REMOTE:-unset}"`))
		if off.NixDaemon() || strings.Contains(out, "socket-visible") || !strings.Contains(out, "remote=unset") {
			t.Errorf("GALACTUS_SANDBOX_NIX=%q must hide the daemon: %s", v, out)
		}
	}
	t.Setenv("GALACTUS_SANDBOX_NIX", "maybe")
	if _, err := New(config.Sandbox{}, testLogger(t)); err == nil {
		t.Error("a bad GALACTUS_SANDBOX_NIX must be refused")
	}
}

func TestSandboxPathOverride(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\n"), 0o755)
	t.Setenv("GALACTUS_SANDBOX_PATH", dir+":/nonexistent:relative")
	r := newRunner(t, config.Sandbox{ExtraROPaths: []string{dir}})
	if got := r.Path(); got != dir {
		t.Errorf("Path() = %q, want %q", got, dir)
	}
	missing := strings.Join(r.MissingTools(), " ")
	if strings.Contains(" "+missing+" ", " git ") || !strings.Contains(missing, "rg") || !strings.Contains(missing, "sh") {
		t.Errorf("missing tools: %s", missing)
	}
	// Without the override it is galactusd's own PATH.
	t.Setenv("GALACTUS_SANDBOX_PATH", "")
	r = newRunner(t, config.Sandbox{})
	if got := r.Path(); got != r.VisiblePath(os.Getenv("PATH")) {
		t.Errorf("default Path() = %q", got)
	}
}

func TestPublicAddr(t *testing.T) {
	deny := []netip.Prefix{netip.MustParsePrefix("203.0.113.7/32")}
	for addr, want := range map[string]bool{
		"93.184.216.34": true, "2606:2800:220:1:248:1893:25c8:1946": true, "8.8.8.8": true,
		"127.0.0.1": false, "127.8.9.10": false, "::1": false, "0.0.0.0": false, "::": false,
		"10.1.2.3": false, "172.16.0.1": false, "172.31.255.255": false, "192.168.1.1": false, "172.32.0.1": true,
		"169.254.169.254": false, "fe80::1": false, "fe80::1%eth0": false, "100.64.0.1": false, "100.127.255.255": false, "100.128.0.1": true,
		"fc00::1": false, "fd12:3456::1": false, "224.0.0.1": false, "255.255.255.255": false, "ff02::1": false,
		"::ffff:127.0.0.1": false, "::ffff:10.0.0.1": false, "::ffff:93.184.216.34": true, "::127.0.0.1": false,
		"64:ff9b::7f00:1": false, "2002:7f00:1::1": false,
		"203.0.113.7": false, // the control plane's own address
	} {
		if got := PublicAddr(netip.MustParseAddr(addr), deny); got != want {
			t.Errorf("PublicAddr(%s) = %v, want %v", addr, got, want)
		}
	}
	if len(LocalAddrs()) == 0 {
		t.Error("no local addresses found")
	}
}

// TestProxyRefusesInwardDestinations: whatever the mode, the proxy connects
// to public addresses only, by literal or by name, and to the address it
// checked.
func TestProxyRefusesInwardDestinations(t *testing.T) {
	inner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "INNER SERVICE REACHED")
	}))
	defer inner.Close()
	innerAddr := strings.TrimPrefix(inner.URL, "http://")
	_, port, _ := net.SplitHostPort(innerAddr)
	for _, mode := range []string{"open", "allowlist"} {
		var allowed []string
		if mode == "allowlist" {
			// Even an allowed name does not help if it points inward.
			allowed = []string{"public.test", "rebind.public.test", "127.0.0.1", "localhost", "169.254.169.254", "[::1]", "::1"}
		}
		sock, denied := startProxy(t, t.TempDir(), innerAddr, allowed...)
		client := &http.Client{Transport: &http.Transport{
			Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: "proxy"}),
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		}}
		get := func(u string) (int, string) {
			resp, err := client.Get(u)
			if err != nil {
				return 0, err.Error()
			}
			defer resp.Body.Close()
			b := make([]byte, 512)
			n, _ := resp.Body.Read(b)
			return resp.StatusCode, string(b[:n])
		}
		if code, body := get("http://public.test:" + port + "/"); code != 200 || body != "INNER SERVICE REACHED" {
			t.Fatalf("%s: a public destination must work (the test maps it to the local server): %d %s", mode, code, body)
		}
		for _, u := range []string{
			inner.URL + "/", "http://localhost:" + port + "/", "http://[::1]:" + port + "/", "http://169.254.169.254/latest/meta-data/",
			"http://rebind.public.test:" + port + "/", "http://0.0.0.0:" + port + "/", "http://[::ffff:127.0.0.1]:" + port + "/",
			"https://127.0.0.1:" + port + "/", "https://rebind.public.test:" + port + "/",
		} {
			if strings.Contains(u, "localhost") {
				continue // resolves through the test's resolver to a public address; the literal forms are what matters
			}
			code, body := get(u)
			if strings.Contains(body, "INNER SERVICE REACHED") || code == 200 {
				t.Errorf("%s: %s reached an inward destination: %d %s", mode, u, code, body)
			}
			if strings.HasPrefix(u, "http://") && (code != http.StatusForbidden || !strings.Contains(body, "not a public address") && !strings.Contains(body, "not an allowed host")) {
				t.Errorf("%s: %s: want a 403 that says why, got %d %q", mode, u, code, body)
			}
		}
		if len(denied()) < 6 {
			t.Errorf("%s: refused destinations must be reported: %v", mode, denied())
		}
	}
}

// TestSandboxNetworkIsolation is finding H1 of the security review as a
// test: with the host's network a sandboxed process reaches a service on the
// control plane's loopback; with a network of its own it does not, neither
// directly nor through the proxy, while public destinations still work.
func TestSandboxNetworkIsolation(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not installed")
	}
	r := newRunner(t, config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}})
	l := newLayout(t)
	admin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "ADMIN ENDPOINT REACHED")
	}))
	defer admin.Close()
	script := `curl -sS --max-time 5 --noproxy '*' ` + admin.URL + `/config/ 2>&1; echo
curl -sS --max-time 5 --noproxy '' ` + admin.URL + `/config/ 2>&1; echo
curl -sS --max-time 5 --noproxy '' http://169.254.169.254/latest/ 2>&1; echo
curl -sS --max-time 5 http://example.test/ 2>&1; echo
git ls-remote git@github.com:example/repo.git 2>&1 | head -3
echo done`

	shared, _, _ := run(t, r, l.spec(script))
	if !strings.Contains(shared, "ADMIN ENDPOINT REACHED") {
		t.Fatalf("expected the shared network to reach the host's loopback (finding H1):\n%s", shared)
	}

	sock, _ := startProxy(t, l.home, strings.TrimPrefix(admin.URL, "http://"))
	spec := l.spec(script)
	spec.Egress = &Egress{ProxySocket: sock}
	private, stderr, _ := run(t, r, spec)
	t.Logf("private network:\n%s\n%s", private, stderr)
	if strings.Count(private, "ADMIN ENDPOINT REACHED") != 1 {
		// Exactly once: the request to the public name example.test, which
		// this test's dialer leads to the same server.
		t.Errorf("a sandbox with its own network reached the host's loopback, or lost its way out:\n%s", private)
	}
	if strings.Count(private, "not a public address") != 2 {
		t.Errorf("loopback and metadata addresses must be refused by the proxy with a reason:\n%s", private)
	}
	if _, err := exec.LookPath("git"); err == nil && !strings.Contains(private, "ssh does not work inside a session") {
		t.Errorf("an ssh git remote must fail with a clear message:\n%s", private)
	}
}
