package deploy

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Whether a domain leads to a cluster is found out the way the certificate
// authority does it (HTTP-01): ask it over HTTP for a file below
// challengePath, and see who answers. Where its addresses belong to says
// little: a proxy such as Cloudflare's has others and passes the check on.

const (
	// checkPrefix starts the names of the files that every machine has for
	// the domains of services. "galactus-" alone is checkHost's.
	checkPrefix = "galactus-dns-"
	// reachTime bounds one check of an address, reachMost how many addresses
	// of a domain are checked.
	reachTime = 10 * time.Second
	reachMost = 8
	// maxHops is how many redirects Let's Encrypt follows.
	maxHops = 10
)

// checkMark is what the machines of a cluster answer.
func checkMark(clusterID string) string {
	sum := sha256.Sum256([]byte("galactus dns check " + clusterID))
	return "galactus-" + hex.EncodeToString(sum[:12])
}

func randomToken(prefix string) (string, error) {
	var b [16]byte
	_, err := rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:]), err
}

// errNotPublic: the certificate authority cannot reach the address either.
var errNotPublic = errors.New("the address is not reachable from the internet")

var (
	errRedirects = errors.New("it redirects too often")
	// errSentToHTTPS: typically by a proxy, which cannot get an answer from a
	// server that has no certificate yet.
	errSentToHTTPS = errors.New("it redirects the check to HTTPS, where nothing answers before there is a certificate")
)

func publicAddr(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() && !sharedNet.Contains(a)
}

// httpAsk gets a file of host as the certificate authority does: from port 80,
// following redirects to port 80 and 443 without looking at certificates.
// With at, host is taken to have that address. may, if set, says which
// addresses may be connected to, also after a redirect.
func httpAsk(ctx context.Context, host, path string, at netip.Addr, may func(netip.Addr) bool) (status int, body string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+path, nil)
	if err != nil {
		return 0, "", err
	}
	d := net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		if a, err := netip.ParseAddrPort(address); may != nil && (err != nil || !may(a.Addr().Unmap())) {
			return errNotPublic
		}
		return nil
	}}
	t := &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // as the authority; nothing secret is sent
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			h, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			if port != "80" && port != "443" && address != host {
				return nil, errors.New("it redirects to port " + port)
			}
			if at.IsValid() && strings.EqualFold(h, host) {
				address = net.JoinHostPort(at.String(), port)
			}
			return d.DialContext(ctx, network, address)
		},
	}
	res, err := (&http.Client{Transport: t, CheckRedirect: func(_ *http.Request, via []*http.Request) error {
		if len(via) > maxHops {
			return errRedirects
		}
		return nil
	}}).Do(req)
	var u *url.Error
	if errors.As(err, &u) && strings.HasPrefix(u.URL, "https:") && !errors.Is(err, errRedirects) && !errors.Is(err, errNotPublic) {
		err = errSentToHTTPS
	}
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	if res.Request.URL.Scheme == "https" && res.StatusCode >= 500 {
		return res.StatusCode, "", errSentToHTTPS
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 1024))
	return res.StatusCode, strings.TrimSpace(string(b)), err
}

// reach is what became of the check at one address of a domain.
type reach struct {
	here    bool   // the cluster answered
	unknown bool   // this server could not ask
	why     string // if not here
}

// reachOf checks whether host, taken to be at a, leads to the machines that
// answer path with want.
func (s *Service) reachOf(ctx context.Context, host, path, want string, a netip.Addr, may func(netip.Addr) bool) reach {
	if !may(a) {
		return reach{why: errNotPublic.Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, reachTime)
	defer cancel()
	status, body, err := s.ask(ctx, host, path, a, may)
	switch {
	case err == nil && status == http.StatusOK && body == want:
		return reach{here: true}
	case err != nil && a.Is6() && (errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.EADDRNOTAVAIL)):
		return reach{unknown: true, why: "the Galactus server has no IPv6 to check it with"}
	case errors.Is(err, errRedirects), errors.Is(err, errSentToHTTPS), errors.Is(err, errNotPublic):
		return reach{why: lastCause(err).Error()}
	case errors.Is(err, context.DeadlineExceeded):
		return reach{why: "no answer on port 80"}
	case err != nil:
		return reach{why: "no answer on port 80: " + lastCause(err).Error()}
	case status >= 500:
		return reach{why: fmt.Sprintf("what answers there cannot reach a server (status %d)", status)}
	}
	return reach{why: fmt.Sprintf("something else answers there (status %d)", status)}
}
