package deploy

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// What the user can do about a domain in the console: look at it from outside,
// step by step, and have its certificate ordered now.

const (
	// reissueAge is how old a certificate that works has to be before another
	// is ordered by hand: the authority gives out five a week for a name.
	reissueAge = 36 * time.Hour
	// refusalsPerHour is after how many failed orders within an hour the user
	// has to wait too: the authority allows five, and then answers nothing.
	refusalsPerHour = 4
	// handTry is how long the result of an order by hand stays visible when
	// the old certificate still works.
	handTry = 15 * time.Minute
	// probeTime bounds one connection of a check. Without a certificate from
	// here, a machine orders one for a domain of the user's own during the
	// first one, which takes longer.
	probeTime    = 10 * time.Second
	probeOwnTime = 40 * time.Second
)

// certificateLocked is how the certificate for host is: the caller holds mu.
func (s *Service) certificateLocked(host string) *core.AddressCertificate {
	c, try := s.certs[host], s.certTries[host]
	out := &core.AddressCertificate{Domain: host, Error: try.err}
	valid := c.valid(s.now())
	if valid {
		out.Issuer, out.StartsAt, out.EndsAt = c.issuer, c.starts, c.ends
	}
	if try.next.After(s.now()) && c.due(s.now()) {
		out.NextTryAt = try.next
	}
	switch {
	case s.certBusy[host]:
		out.State = core.CertificateOrdering
	case valid:
		out.State = core.CertificateValid
	case try.early:
		out.State = core.CertificateWaiting
	case try.err != "":
		out.State = core.CertificateFailed
	default:
		out.State = core.CertificateOrdering
	}
	return out
}

// claimCert keeps two orders for one name apart.
func (s *Service) claimCert(host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.certBusy[host] {
		return false
	}
	s.certBusy[host] = true
	return true
}

func (s *Service) releaseCert(host string) {
	s.mu.Lock()
	delete(s.certBusy, host)
	s.mu.Unlock()
}

// certHost is the address under the cluster's domain that leads to a service.
func (s *Service) certHost(ctx context.Context, serviceID string) (clusterService, string, error) {
	v, _, err := s.clusterServiceByID(ctx, serviceID)
	if err != nil {
		return v, "", err
	}
	svcs, err := s.clusterServices(ctx, v.ClusterID)
	if err != nil {
		return v, "", err
	}
	a, has := s.addressOf(v.ProjectID, v.ClusterID)
	d := s.domainOf(v.ClusterID)
	if i := entry(svcs, v.ProjectID); !has || d == "" || i < 0 || svcs[i].ID != serviceID {
		return v, "", nil
	}
	return v, a.Name + "." + d, nil
}

// ReissueCertificate orders the certificate for a domain of the service now,
// "" for its address, whether or not there is one and whatever pause the last
// failure began. It returns when the order has started.
func (s *Service) ReissueCertificate(ctx context.Context, serviceID, domain string) error {
	v, host, err := s.certHost(ctx, serviceID)
	if err != nil {
		return err
	}
	switch {
	case domain == "" && host == "":
		return invalidf("no address under a domain of the cluster leads to %s, so Galactus orders no certificate for it", v.Name)
	case domain == "" || domain == host:
	case slices.Contains(v.Spec.Domains, domain) && s.keepsCert(domain):
		host = domain
	default:
		return invalidf("%q is no domain of %s that Galactus orders a certificate for", domain, v.Name)
	}
	now := s.now()
	s.mu.Lock()
	c, try := s.certs[host], s.certTries[host]
	s.mu.Unlock()
	if again := c.starts.Add(reissueAge); c.valid(now) && now.Before(again) {
		return fmt.Errorf("%w: the certificate for %s is new, and the certificate authority gives out only a few per week for a name. Another one can be ordered in %s", core.ErrConflict, host, roughly(again.Sub(now)))
	}
	if recent := try.refusedSince(now.Add(-time.Hour)); len(recent) >= refusalsPerHour {
		return fmt.Errorf("%w: the certificate authority refused %s %d times within an hour and would soon not answer any more. Try again in %s", core.ErrConflict, host, len(recent), roughly(recent[0].Add(time.Hour).Sub(now)))
	}
	if !s.claimCert(host) {
		return fmt.Errorf("%w: the certificate for %s is being ordered already", core.ErrConflict, host)
	}
	_, done := s.audit(core.AuditEntry{ClusterID: v.ClusterID, ProjectID: v.ProjectID, Action: "reissue certificate", Detail: host})
	s.publishClusters()
	s.background(func() {
		got, _ := s.renewCert(host)
		s.mu.Lock()
		if try, ok := s.certTries[host]; ok && !got && !s.certs[host].due(s.now()) {
			// Nothing depends on it, but the user should see how it went.
			try.next = s.now().Add(handTry)
			s.certTries[host] = try
		}
		why := s.certTries[host].err
		s.mu.Unlock()
		s.releaseCert(host)
		if got {
			done("issued")
			s.syncCluster(v.ClusterID)
		} else {
			done("failed: " + cmp.Or(why, "interrupted"))
		}
		s.publishClusters()
	})
	return nil
}

// roughly is a duration as somebody would say it.
func roughly(d time.Duration) string {
	if d > 90*time.Minute {
		return fmt.Sprintf("%d hours", int(d.Round(time.Hour).Hours()))
	}
	return fmt.Sprintf("%d minutes", max(int(d.Round(time.Minute).Minutes()), 1))
}

// CheckDomain looks at a domain of a service as a visitor would. An address
// whose certificate only waited for the domain gets it ordered right after.
func (s *Service) CheckDomain(ctx context.Context, serviceID, domain string) (core.DomainCheck, error) {
	v, host, err := s.certHost(ctx, serviceID)
	if err != nil {
		return core.DomainCheck{}, err
	}
	address := host != "" && domain == host
	if !address && !slices.Contains(v.Spec.Domains, domain) {
		return core.DomainCheck{}, invalidf("%q is no domain of %s", domain, v.Name)
	}
	ms, err := s.clusterMachines(ctx, v.ClusterID)
	if err != nil {
		return core.DomainCheck{}, err
	}
	out := core.DomainCheck{Domain: domain, Record: domain, Records: []core.DNSRecord{}, Addresses: []string{}, CheckedAt: s.now()}
	if address {
		out.Record = "*." + s.domainOf(v.ClusterID)
	}
	step := func(name string, state core.CheckState, detail, hint string) {
		out.Steps = append(out.Steps, core.CheckStep{Name: name, State: state, Detail: detail, Hint: hint})
	}
	skip := func(names ...string) {
		for _, n := range names {
			step(n, core.CheckSkipped, "Not checked: the step before has to work first.", "")
		}
	}

	// 1. Where the name leads.
	ours := map[netip.Addr]string{}
	for _, m := range ms {
		found, _ := s.addrsOf(ctx, m.Host)
		for _, a := range found {
			out.Records = append(out.Records, dnsRecord(m.ID, a))
			ours[a] = m.Name
		}
	}
	found, err := s.addrsOf(ctx, domain)
	var names, others []string
	for _, a := range found {
		out.Addresses = append(out.Addresses, a.String())
		if n := ours[a]; n != "" {
			names = append(names, n)
		} else {
			others = append(others, a.String())
		}
	}
	names = slices.Compact(names)
	create := "Create the record below where you manage the domain. If you just did, name servers may remember for a while that it was missing."
	switch {
	case err != nil:
		step(core.CheckDNS, core.CheckFailed, "The name could not be looked up: "+lookupProblem(err)+".", "This is usually over after a moment. Check again.")
		skip(core.CheckReach, core.CheckCertificate)
		return out, ctx.Err()
	case len(found) == 0:
		step(core.CheckDNS, core.CheckFailed, "There is no DNS record for "+domain+".", create)
		skip(core.CheckReach, core.CheckCertificate)
		return out, ctx.Err()
	}
	out.Proxied = len(names) == 0
	dns := len(out.Steps)
	switch {
	case out.Proxied:
		// Whether that is a proxy or a mistake shows in the next step.
		step(core.CheckDNS, core.CheckOK, "Leads to "+strings.Join(others, ", ")+", which is no server of this cluster.", "")
	case len(others) > 0:
		step(core.CheckDNS, core.CheckWarning, "Leads to "+strings.Join(names, ", ")+", but also to "+strings.Join(others, ", ")+", which is no server of this cluster.", "Remove the records that are not listed below.")
	default:
		step(core.CheckDNS, core.CheckOK, "Leads to "+strings.Join(names, ", ")+".", "")
	}

	// 2. Whether requests arrive.
	var reachErr error
	some := false
	if address {
		reachErr = s.probeAddress(ctx, domain)
	} else if some, reachErr = s.probeOwn(ctx, v.ClusterID, domain, found, func(a netip.Addr) bool { return ours[a] != "" }); ctx.Err() != nil {
		return out, ctx.Err()
	}
	switch {
	case reachErr != nil && some:
		step(core.CheckReach, core.CheckWarning, sentence(reachErr.Error()), "Remove the records that lead there, or the certificate may fail now and then.")
	case reachErr != nil && out.Proxied:
		out.Steps[dns].State, out.Steps[dns].Hint = core.CheckWarning, "Fine for a proxy or load balancer that passes requests on to these servers. Otherwise use the records below."
		step(core.CheckReach, core.CheckFailed, sentence(reachErr.Error()), "The proxy has to pass on plain HTTP, port 80, to the servers.")
	case reachErr != nil:
		step(core.CheckReach, core.CheckFailed, sentence(reachErr.Error()), "Port 80 of the servers has to be open, also in the firewall of your provider.")
	case out.Proxied:
		out.Steps[dns].Detail = "Leads to a proxy or load balancer (" + strings.Join(others, ", ") + ")."
		step(core.CheckReach, core.CheckOK, "The proxy passes requests on to this cluster.", "")
	default:
		step(core.CheckReach, core.CheckOK, "Requests arrive at this cluster.", "")
	}

	// 3. What visitors get.
	var known hostCert
	var state core.CertificateState
	ordered := func() {
		s.wakeCerts()
		step(core.CheckCertificate, core.CheckWaiting, "The certificate is being ordered now.", "It usually takes less than a minute.")
	}
	kept := address || s.keepsCert(domain)
	if kept {
		s.mu.Lock()
		known = s.certs[domain]
		state = s.certificateLocked(domain).State
		s.mu.Unlock()
	}
	if address && reachErr == nil && state == core.CertificateWaiting {
		ordered()
		return out, ctx.Err()
	}
	limit := probeTime
	if !address && !known.valid(s.now()) {
		limit = probeOwnTime
	}
	pctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	leaf, err := s.servedCert(pctx, domain)
	if leaf != nil {
		out.Certificate = &core.ServedCertificate{Issuer: issuerOf(leaf), StartsAt: leaf.NotBefore, EndsAt: leaf.NotAfter}
	}
	switch {
	case err == nil:
		step(core.CheckCertificate, core.CheckOK, "Visitors get a valid certificate from "+out.Certificate.Issuer+".", "")
	case reachErr == nil && state == core.CertificateOrdering:
		ordered()
	case !address && reachErr == nil && state == core.CertificateWaiting:
		// Port 80 answers, but what keeps the order from being made shows only
		// when the authority's question is asked.
		if why := s.probeAddress(ctx, domain); why != nil {
			step(core.CheckCertificate, core.CheckFailed, sentence(certProblem(err)), "Galactus orders the certificate as soon as this is solved: "+sentence(why.Error()))
		} else {
			ordered()
		}
	case kept && known.valid(s.now()):
		step(core.CheckCertificate, core.CheckFailed, sentence(certProblem(err)), "Galactus has a valid certificate and gives it to the servers, so this may be a server that does not answer or a proxy in front with a certificate of its own.")
	case kept:
		step(core.CheckCertificate, core.CheckFailed, sentence(certProblem(err)), "Order the certificate again when the steps above work.")
	default:
		step(core.CheckCertificate, core.CheckFailed, sentence(certProblem(err)), "The server asks for the certificate itself when somebody opens the domain, as this check just did. Check again in a minute; until then the DNS has to lead to one server only.")
	}
	return out, ctx.Err()
}

// probeOwn does for a domain of the user's own, found at these addresses, what
// the certificate authority does (reach.go).
func (s *Service) probeOwn(ctx context.Context, clusterID, domain string, found []netip.Addr, ours func(netip.Addr) bool) (some bool, err error) {
	all, err := s.reachAll(ctx, clusterID, []core.ClusterDomain{{Domain: domain}}, [][]netip.Addr{found}, ours)
	if err != nil {
		return false, err
	}
	var bad, unknown []string
	for i, r := range all[0] {
		switch said := found[i].String() + ": " + r.why; {
		case r.here:
			some = true
		case r.unknown:
			unknown = append(unknown, said)
		default:
			bad = append(bad, said)
		}
	}
	if len(bad) == 0 && !some {
		bad = unknown
	}
	if len(bad) > 0 {
		return some, errors.New("the check of the certificate authority does not arrive at this cluster at " + strings.Join(bad, ", at "))
	}
	return some, nil
}

// unreachable says why nobody answers at host, port 80.
func unreachable(host string, err error) string {
	cause := lastCause(err)
	var d *net.DNSError
	var n net.Error
	switch {
	case errors.As(err, &d) && d.IsNotFound:
		return host + " has no DNS record"
	case errors.As(err, &d):
		return host + " could not be looked up: " + lookupProblem(err)
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &n) && n.Timeout():
		return host + " does not answer on port 80 in time"
	}
	return fmt.Sprintf("%s does not answer on port 80 (%v)", host, cause)
}

// dialCert returns the certificate that visitors of host get at addr, also
// if there is something wrong with it, which the error says.
func dialCert(ctx context.Context, addr, host string, roots *x509.CertPool) (*x509.Certificate, error) {
	// Verified below, so that a bad certificate can be shown.
	d := tls.Dialer{Config: &tls.Config{ServerName: host, InsecureSkipVerify: true}}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	chain := c.(*tls.Conn).ConnectionState().PeerCertificates
	if len(chain) == 0 {
		return nil, errors.New("no certificate was sent")
	}
	between := x509.NewCertPool()
	for _, x := range chain[1:] {
		between.AddCert(x)
	}
	_, err = chain[0].Verify(x509.VerifyOptions{DNSName: host, Intermediates: between, Roots: roots})
	return chain[0], err
}

func issuerOf(c *x509.Certificate) string {
	if len(c.Issuer.Organization) > 0 {
		return c.Issuer.Organization[0]
	}
	return cmp.Or(c.Issuer.CommonName, "an unnamed issuer")
}

func certProblem(err error) string {
	var invalid x509.CertificateInvalidError
	var name x509.HostnameError
	var unknown x509.UnknownAuthorityError
	var alert tls.AlertError
	var op *net.OpError
	var n net.Error
	switch {
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return "the certificate that visitors get has expired or is not valid yet"
	case errors.As(err, &name):
		return "the certificate that visitors get is for another name"
	case errors.As(err, &unknown):
		return "browsers do not trust the issuer of the certificate that visitors get"
	case errors.As(err, &alert), errors.As(err, &op) && op.Op == "remote error":
		return "the server has no certificate for this name yet"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &n) && n.Timeout():
		return "port 443 does not answer in time"
	}
	return fmt.Sprintf("no secure connection on port 443 (%v)", lastCause(err))
}

// sentence makes one of an error's text.
func sentence(v string) string {
	if v == "" {
		return ""
	}
	// A host name at the start stays as it is.
	if first, _, _ := strings.Cut(v, " "); !strings.Contains(first, ".") {
		v = strings.ToUpper(v[:1]) + v[1:]
	}
	return strings.TrimSuffix(v, ".") + "."
}
