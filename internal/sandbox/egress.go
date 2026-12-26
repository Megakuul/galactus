package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The network of a session (requirement R6.2).
//
// A session with Spec.Egress set has a network namespace of its own with
// nothing in it but loopback: its own loopback, not the host's, so nothing
// that listens on the control plane is reachable. The one way out is a unix
// socket bound into the sandbox, on which galactusd serves an HTTP proxy
// (Proxy below). A small forwarder inside the sandbox listens on 127.0.0.1
// and carries TCP connections to that socket, and the usual proxy variables
// point every program at it.
//
// The proxy refuses every destination that is not a public address, in
// every mode, and with an allowlist (Proxy.Allow) every host name that is
// not on it. It never looks inside TLS: HTTPS goes through CONNECT, and the
// decision is made on the host name in the CONNECT request and the address
// it resolves to. A program that ignores the proxy variables (git over SSH,
// anything with raw sockets) has no network at all; it fails, it does not
// bypass the proxy.

// EgressAddr is where the forwarder listens inside the sandbox.
const EgressAddr = "127.0.0.1:3128"

// DefaultEgressHosts is what every session may reach besides its model
// provider (which the agent adapter adds): GitHub, the package registries of
// the common toolchains, and the nix caches. "*.host" matches subdomains.
var DefaultEgressHosts = []string{
	"github.com", "*.github.com", "*.githubusercontent.com", "*.githubassets.com",
	"cache.nixos.org", "channels.nixos.org", "releases.nixos.org", "*.cachix.org",
	"registry.npmjs.org", "*.npmjs.org", "registry.yarnpkg.com",
	"proxy.golang.org", "sum.golang.org", "storage.googleapis.com",
	"crates.io", "*.crates.io", "static.rust-lang.org",
	"pypi.org", "files.pythonhosted.org",
}

// Egress asks for a filtered network. ProxySocket is the host path of the
// unix socket the session's Proxy listens on.
type Egress struct {
	ProxySocket string
}

// Allowlist returns a matcher for host patterns: a host name, or "*.name"
// for every subdomain of name. Matching ignores case and a trailing dot.
func Allowlist(patterns []string) func(host string) bool {
	exact := map[string]bool{}
	var suffixes []string
	for _, p := range patterns {
		p = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(p), "."))
		switch {
		case p == "":
		case strings.HasPrefix(p, "*."):
			suffixes = append(suffixes, p[1:])
		default:
			exact[p] = true
		}
	}
	return func(host string) bool {
		host = strings.ToLower(strings.TrimSuffix(host, "."))
		if exact[host] {
			return true
		}
		for _, s := range suffixes {
			if strings.HasSuffix(host, s) && len(host) > len(s) {
				return true
			}
		}
		return false
	}
}

// Proxy is the HTTP proxy of one session. It serves CONNECT (everything over
// TLS) and plain HTTP requests in proxy form, and decides twice: by host
// name (Allow) and by the address the name resolves to. It resolves the name
// itself and connects to the address it checked, so a name that answers
// with a public address first and a private one later gets nowhere.
type Proxy struct {
	// Allow decides by host name (no port). Nil allows every name.
	Allow func(host string) bool
	// Deny are addresses that are refused besides the non-public ranges:
	// the control plane's own.
	Deny []netip.Prefix
	// DenyMore is asked at every connection for more of them, which may
	// change while the session runs; optional.
	DenyMore func(ctx context.Context) []netip.Prefix
	// OnDeny is told about every refused host; optional.
	OnDeny func(host string)
	// Resolve looks a host name up; nil uses the host's resolver. DialAddr
	// connects to a checked address; nil uses the host's network. Tests
	// replace them.
	Resolve  func(ctx context.Context, host string) ([]netip.Addr, error)
	DialAddr func(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error)

	once  sync.Once
	plain *httputil.ReverseProxy
}

// nonPublic are the ranges no session may connect to, whatever the mode:
// loopback, link-local (cloud metadata lives at 169.254.169.254), private
// and unique-local networks, carrier-grade NAT, and addresses that are not
// unicast destinations at all. Addresses are unmapped before the check.
var nonPublic = func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
		"192.0.0.0/24", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/3",
		"::/96", "fc00::/7", "fe80::/10", "ff00::/8",
		// Prefixes that carry an IPv4 address inside: NAT64 and 6to4 could
		// name a private IPv4 destination in IPv6 clothing.
		"64:ff9b::/96", "64:ff9b:1::/48", "2002::/16",
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

// PublicAddr reports whether a session may connect to addr: a public
// unicast address that is not in deny.
func PublicAddr(addr netip.Addr, deny []netip.Prefix) bool {
	addr = addr.Unmap().WithZone("")
	if !addr.IsValid() {
		return false
	}
	for _, list := range [][]netip.Prefix{nonPublic, deny} {
		for _, p := range list {
			if p.Contains(addr) {
				return false
			}
		}
	}
	return true
}

// LocalAddrs returns the addresses of this machine's interfaces, for
// Proxy.Deny: a session must not reach the control plane's own listeners
// through its public address either.
func LocalAddrs() []netip.Prefix {
	var out []netip.Prefix
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(ipn.IP); ok {
				ip = ip.Unmap()
				out = append(out, netip.PrefixFrom(ip, ip.BitLen()))
			}
		}
	}
	return out
}

// errRefused marks a destination the proxy will not connect to.
type errRefused struct{ reason string }

func (e errRefused) Error() string { return e.reason }

const mailPort = 25

// dial resolves hostport and connects to the first address that passes the
// check. A literal address is checked as it is.
func (p *Proxy) dial(ctx context.Context, network, hostport string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(hostport)
	if err != nil {
		return nil, err
	}
	port, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || port == 0 {
		return nil, errRefused{"bad port " + portStr}
	}
	if port == mailPort {
		return nil, errRefused{"port 25 is closed to sessions, because mail servers talk to each other there and spam would be sent in this server's name. Send mail through a provider's API or its submission port (587 or 465)"}
	}
	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip}
	} else {
		resolve := p.Resolve
		if resolve == nil {
			resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
				return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			}
		}
		if addrs, err = resolve(ctx, host); err != nil {
			return nil, err
		}
	}
	deny := p.Deny
	if p.DenyMore != nil {
		deny = slices.Concat(deny, p.DenyMore(ctx))
	}
	var lastErr error = errRefused{host + " has no address"}
	refused := 0
	for _, addr := range addrs {
		addr = addr.Unmap()
		if !PublicAddr(addr, deny) {
			refused++
			if PublicAddr(addr, nil) {
				lastErr = errRefused{fmt.Sprintf("%s is at %s, an address of this Galactus server, which is closed to sessions (a proxy in front of it, such as Cloudflare's, may share that address with other sites)", host, addr)}
				continue
			}
			lastErr = errRefused{fmt.Sprintf("%s is at %s, which is not a public address (loopback, private and link-local networks and the control plane itself are closed to sessions)", host, addr)}
			continue
		}
		ap := netip.AddrPortFrom(addr, uint16(port))
		var c net.Conn
		if p.DialAddr != nil {
			c, err = p.DialAddr(ctx, network, ap)
		} else {
			d := net.Dialer{Timeout: 30 * time.Second}
			c, err = d.DialContext(ctx, network, ap.String())
		}
		if err == nil {
			return c, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// Serve handles connections on l until l is closed.
func (p *Proxy) Serve(l net.Listener) error {
	srv := &http.Server{Handler: p, ReadHeaderTimeout: 30 * time.Second}
	err := srv.Serve(l)
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := r.URL.Hostname()
	if r.Method == http.MethodConnect {
		host = hostOnly(r.Host)
	} else if !r.URL.IsAbs() {
		http.Error(w, "this is a forward proxy; it serves no pages", http.StatusBadRequest)
		return
	}
	if host == "" || (p.Allow != nil && !p.Allow(host)) {
		p.refuse(w, host, fmt.Sprintf("blocked by the Galactus network allowlist: %q is not an allowed host. Heavy or unusual network work belongs on a node (galactus run); the owner can extend the allowlist.", host))
		return
	}
	if r.Method == http.MethodConnect {
		p.connect(w, r)
		return
	}
	p.once.Do(func() {
		p.plain = &httputil.ReverseProxy{
			// The request already names its destination in absolute form.
			Director:      func(*http.Request) {},
			Transport:     &http.Transport{DialContext: p.dial, Proxy: nil, ResponseHeaderTimeout: 0},
			FlushInterval: -1, // streaming responses (server-sent events) must not be buffered
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				var refused errRefused
				if errors.As(err, &refused) {
					p.refuse(w, r.URL.Hostname(), "blocked by the Galactus session network: "+refused.reason)
					return
				}
				http.Error(w, "cannot reach "+r.URL.Host+": "+err.Error(), http.StatusBadGateway)
			},
		}
	})
	p.plain.ServeHTTP(w, r)
}

// refuse answers 403. The text ends up in the failing program's error
// message, which the agent reads.
func (p *Proxy) refuse(w http.ResponseWriter, host, text string) {
	if p.OnDeny != nil && host != "" {
		p.OnDeny(host)
	}
	http.Error(w, text, http.StatusForbidden)
}

func (p *Proxy) connect(w http.ResponseWriter, r *http.Request) {
	addr := r.Host
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, "443")
	}
	up, err := p.dial(r.Context(), "tcp", addr)
	if err != nil {
		var refused errRefused
		if errors.As(err, &refused) {
			p.refuse(w, hostOnly(addr), "blocked by the Galactus session network: "+refused.reason)
			return
		}
		http.Error(w, "cannot reach "+addr+": "+err.Error(), http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		up.Close()
		http.Error(w, "proxy: connection cannot be taken over", http.StatusInternalServerError)
		return
	}
	down, buf, err := hj.Hijack()
	if err != nil {
		up.Close()
		return
	}
	_, _ = down.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
	go func() {
		// Bytes the client sent right behind the CONNECT request.
		if n := buf.Reader.Buffered(); n > 0 {
			_, _ = io.CopyN(up, buf.Reader, int64(n))
		}
		_, _ = io.Copy(up, down)
		closeWrite(up)
	}()
	_, _ = io.Copy(down, up)
	closeWrite(down)
	// Both directions are done when the client's copy returns too; closing
	// here ends it if the upstream went away first.
	time.AfterFunc(5*time.Second, func() { down.Close(); up.Close() })
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return hostport
}
