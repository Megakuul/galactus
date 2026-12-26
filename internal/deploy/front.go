package deploy

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// What the proxies of a cluster do for its own domain: every machine answers
// for every address under it. And which certificates they have for that and for
// domains of the user's own.

// frontSite is a project's address and where its service runs.
type frontSite struct {
	host   string
	cert   hostCert
	public bool
	addr   string
}

type front struct {
	domain string // "": the cluster has none
	// control is the origin of the control plane, which the proxies ask who
	// may pass, and for the answers to the certificate authority.
	control string
	open    []frontSite
	// own are the certificates for the domains that services declare. A
	// machine orders one itself for those that are not here (proxyConfig).
	own map[string]hostCert
}

// frontFor collects the addresses that lead to svcs, all of one cluster and
// placed on ms, and have a certificate.
func (s *Service) frontFor(ms []clusterMachine, svcs []clusterService) front {
	if len(ms) == 0 {
		return front{}
	}
	u, err := url.Parse(s.cfg.PublicURL)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil || u.Host == "" {
		return front{}
	}
	f := front{domain: s.domains[ms[0].ClusterID], control: u.Scheme + "://" + u.Host, own: map[string]hostCert{}}
	for _, v := range svcs {
		for _, d := range v.Spec.Domains {
			if c := s.certs[d]; c.valid(s.now()) {
				f.own[d] = c
			}
		}
	}
	if f.domain == "" {
		return f
	}
	for _, name := range sortedKeys(s.addresses) {
		a := s.addresses[name]
		if a.ClusterID != ms[0].ClusterID {
			continue
		}
		host := name + "." + f.domain
		i := entry(svcs, a.ProjectID)
		if c := s.certs[host]; i >= 0 && c.valid(s.now()) {
			// While a deployment changes what the address leads to, svcs may
			// still have a service that it is not open for.
			public := a.Public != "" && a.Public == svcs[i].Name
			f.open = append(f.open, frontSite{host: host, cert: c, public: public, addr: serviceAddr(svcs[i], ms)})
		}
	}
	return f
}

// files are the certificates the proxies need, by file name.
func (f front) files() map[string]string {
	out := map[string]string{}
	for _, v := range f.open {
		out[v.cert.file] = string(v.cert.pem)
	}
	for _, c := range f.own {
		out[c.file] = string(c.pem)
	}
	return out
}

// plain is what the machines answer for host without TLS. The certificate
// authority may come to any of them, so each passes its questions on to the
// control plane, which asked for the certificate. An order of the machine's
// own is not disturbed: Caddy answers for that before it looks here. first are
// the directives before that.
func (f front) plain(host, first string) string {
	if f.control != "" {
		first += fmt.Sprintf(`	handle %s* {
		rewrite * %s/acme/{http.request.uri.path.2}
		reverse_proxy %s {
			header_up Host {upstream_hostport}
		}
	}
`, challengePath, core.ClusterGatePath, f.control)
	}
	return fmt.Sprintf(`
http://%s {
%s	handle {
		redir https://{host}{uri} 308
	}
}
`, host, first)
}

// sites is the part of the Caddyfile for the cluster's domain.
func (f front) sites() string {
	if f.domain == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString(f.plain("*."+f.domain, ""))
	for _, v := range f.open {
		// Only headers go to the control plane, never a body, and its answer
		// goes to the browser unless it lets the request pass. Nobody has a
		// login to lose where everyone may enter.
		gate := "respond /__galactus/* 404"
		if !v.public {
			gate = `forward_auth ` + f.control + ` {
		uri ` + core.ClusterGatePath + `
		header_up Host {upstream_hostport}
		header_up ` + core.ClusterGateHost + ` {host}
		header_up ` + core.ClusterGateMethod + ` {method}
		header_up ` + core.ClusterGateURI + ` {uri}
		header_up ` + core.ClusterGateUpgrade + ` {header.Upgrade}
		header_up -Connection
		header_up -Upgrade
	}`
		}
		cert := clusterProxyCerts + "/" + v.cert.file
		// As in internal/preview, the app sees no cookie of Galactus and sets
		// none, nor one for the addresses next to its own. A WebSocket is
		// only checked when it opens, so it ends now and then.
		fmt.Fprintf(&b, `
%s {
	tls %s %s
	encode zstd gzip
	%s
	reverse_proxy %s {
		header_up Cookie `+"`"+`(?i)(^|;\s*)(__host-|__secure-)?galactus_[^;]*`+"`"+` ""
		header_up Cookie `+"`"+`^;\s*`+"`"+` ""
		header_down Set-Cookie `+"`"+`(?i)^\s*(__host-|__secure-)?galactus_.*`+"`"+` ""
		header_down Set-Cookie `+"`"+`(?i);\s*domain\s*=[^;]*`+"`"+` ""
		stream_timeout 1h
		lb_try_duration 20s
		lb_try_interval 250ms
	}
}
`, v.host, cert, cert, gate, v.addr)
	}
	return b.String()
}

// underDomain returns the first of names that is below domain, where the
// addresses of projects are. At any depth: a wildcard record leads all of them
// to the cluster.
func underDomain(names []string, domain string) string {
	i := slices.IndexFunc(names, func(n string) bool {
		return strings.HasSuffix(n, "."+domain)
	})
	if i < 0 {
		return ""
	}
	return names[i]
}
