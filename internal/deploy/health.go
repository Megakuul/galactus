package deploy

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// A URL health check is a request made by galactusd, which sits outside
// every sandbox and can reach things a session cannot. The declaration that
// asks for it is written by an agent. So the request may only go to the
// target itself:
//
//   - the URL's host must be the target's Host, or one of the target's
//     public_hostnames in the declaration (checked when a deploy is accepted);
//   - whatever the name, the connection is made only to an IP address that
//     the target's Host resolves to (checked when connecting), so a declared
//     hostname that points somewhere else reaches nothing;
//   - redirects are not followed and no proxy is used.

// checkHealthURL validates a declaration's URL health check for a target.
func checkHealthURL(decl TargetDecl, t core.DeployTarget) error {
	h := decl.HealthCheck
	if h == nil || h.URL == "" {
		return nil
	}
	u, err := url.Parse(h.URL)
	if err != nil {
		return invalidf("%s: health_check.url %q is not a URL", DeclarationFile, h.URL)
	}
	host := strings.ToLower(u.Hostname())
	if host == strings.ToLower(t.Host) {
		return nil
	}
	for _, name := range decl.PublicHostnames {
		if host == name {
			return nil
		}
	}
	return invalidf("%s: health_check.url points at %q, but a URL health check may only address the target itself: its host %q or a name listed in the target's public_hostnames (which must resolve to the target). To check anything else, use a health_check.command that runs on the target, for example \"curl -fsS %s\"",
		DeclarationFile, u.Hostname(), t.Host, h.URL)
}

func lookupIPs(ctx context.Context, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, len(addrs))
	for i, a := range addrs {
		ips[i] = a.IP
	}
	return ips, nil
}

// targetDialer connects only to addresses of the target.
func targetDialer(t core.DeployTarget) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		want, err := lookupIPs(ctx, host)
		if err != nil {
			return nil, err
		}
		own, err := lookupIPs(ctx, t.Host)
		if err != nil {
			return nil, fmt.Errorf("resolving the target's host %s: %w", t.Host, err)
		}
		for _, ip := range want {
			for _, o := range own {
				if ip.Equal(o) {
					// Dial the vetted address, not the name: a second
					// lookup could answer differently.
					var d net.Dialer
					return d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				}
			}
		}
		return nil, fmt.Errorf("%s does not resolve to an address of the target (%s): refusing to connect", host, t.Host)
	}
}

func (s *Service) httpCheck(ctx context.Context, t core.DeployTarget, decl TargetDecl, rawURL string, timeout time.Duration) error {
	// Checked again here: the declaration stored with an old deployment
	// predates this rule, and the target's host may have been edited.
	if err := checkHealthURL(TargetDecl{HealthCheck: &HealthCheck{URL: rawURL}, PublicHostnames: decl.PublicHostnames}, t); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:             nil,
			DialContext:       targetDialer(t),
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "galactus-healthcheck")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("GET %s answered %s", rawURL, resp.Status)
	}
	return nil
}
