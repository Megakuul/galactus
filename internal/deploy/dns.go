package deploy

import (
	"cmp"
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Where the domains of a cluster should point, and where they do. Every
// machine answers for every domain (proxyConfig), so any of them will do, and
// all of them are best: a domain then goes on working without one of them.
// Whether a domain is right is decided by asking it (reach.go), not by
// comparing addresses; those only help to say what is wrong.

// lookupTime bounds one question to the DNS, lookupsAtOnce how many are open.
const (
	lookupTime    = 5 * time.Second
	lookupsAtOnce = 16
	// dnsCheckName stands for any name under the domain of a cluster.
	dnsCheckName = "galactus-dns-check."
)

// sharedNet is for the networks of providers and VPNs (RFC 6598).
var sharedNet = netip.MustParsePrefix("100.64.0.0/10")

func lookupHost(ctx context.Context, name string) ([]netip.Addr, error) {
	// The dot keeps the search domains of this server out of it.
	return net.DefaultResolver.LookupNetIP(ctx, "ip", strings.TrimSuffix(name, ".")+".")
}

// addrsOf looks a name up. No addresses and no error: it has none.
func (s *Service) addrsOf(ctx context.Context, name string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(name); err == nil {
		return []netip.Addr{a.Unmap()}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTime)
	defer cancel()
	found, err := s.lookup(ctx, name)
	if err != nil {
		var d *net.DNSError
		if errors.As(err, &d) && d.IsNotFound {
			return nil, nil
		}
		return nil, err
	}
	for i, a := range found {
		found[i] = a.Unmap()
	}
	slices.SortFunc(found, netip.Addr.Compare) // IPv4 first
	return slices.Compact(found), nil
}

func dnsRecord(machineID string, a netip.Addr) core.DNSRecord {
	r := core.DNSRecord{MachineID: machineID, Type: "AAAA", Value: a.String(),
		Private: a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || sharedNet.Contains(a)}
	if a.Is4() {
		r.Type = "A"
	}
	return r
}

func lookupProblem(err error) string {
	var d *net.DNSError
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &d) && d.IsTimeout:
		return "the name server did not answer in time"
	case d != nil:
		return d.Err
	}
	return err.Error()
}

func (s *Service) ClusterDNS(ctx context.Context, clusterID string) (core.ClusterDNS, error) {
	c, err := s.Cluster(ctx, clusterID)
	if err != nil {
		return core.ClusterDNS{}, err
	}
	out := core.ClusterDNS{Records: []core.DNSRecord{}, Domains: []core.ClusterDomain{}}
	if c.Domain != "" {
		out.Domains = append(out.Domains, core.ClusterDomain{Domain: "*." + c.Domain, Records: []core.DNSRecord{}, Others: []string{}, Problems: []core.DomainProblem{}})
	}
	for _, v := range c.Services {
		for _, d := range v.Spec.Domains {
			out.Domains = append(out.Domains, core.ClusterDomain{Domain: d, ProjectID: v.ProjectID, Records: []core.DNSRecord{}, Others: []string{}, Problems: []core.DomainProblem{}})
		}
	}
	slices.SortFunc(out.Domains, func(a, b core.ClusterDomain) int {
		return cmp.Or(strings.Compare(a.Domain, b.Domain), strings.Compare(a.ProjectID, b.ProjectID))
	})

	var wg sync.WaitGroup
	slots := make(chan struct{}, lookupsAtOnce)
	look := func(name string, addrs *[]netip.Addr, err *error) {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			*addrs, *err = s.addrsOf(ctx, name)
		})
	}
	hosts, hostErrs := make([][]netip.Addr, len(c.Machines)), make([]error, len(c.Machines))
	for i, m := range c.Machines {
		look(m.Host, &hosts[i], &hostErrs[i])
	}
	found, errs := make([][]netip.Addr, len(out.Domains)), make([]error, len(out.Domains))
	for i, d := range out.Domains {
		// Any name stands for a wildcard.
		look(strings.Replace(d.Domain, "*.", dnsCheckName, 1), &found[i], &errs[i])
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return core.ClusterDNS{}, err
	}

	machineAt := map[netip.Addr]core.ClusterMachine{}
	unresolved := "" // a machine whose addresses are not known
	for i, m := range c.Machines {
		if len(hosts[i]) == 0 {
			unresolved = m.Name
		}
		for _, a := range hosts[i] {
			out.Records = append(out.Records, dnsRecord(m.ID, a))
			machineAt[a] = m
		}
	}
	checks, err := s.reachAll(ctx, c.ID, out.Domains, found, func(a netip.Addr) bool { _, ok := machineAt[a]; return ok })
	if err != nil {
		return core.ClusterDNS{}, err
	}
	for i := range out.Domains {
		d := &out.Domains[i]
		if errs[i] != nil {
			d.State, d.Error = core.DomainUnknown, lookupProblem(errs[i])
			continue
		}
		here, up, unknown := 0, 0, ""
		for j, a := range found[i] {
			m, ours := machineAt[a]
			if ours {
				d.Records = append(d.Records, dnsRecord(m.ID, a))
				if m.Reachable {
					up++
				}
			} else {
				d.Others = append(d.Others, a.String())
			}
			switch r := checks[i][j]; {
			case r.here:
				here++
			case r.unknown:
				unknown = r.why
			default:
				d.Problems = append(d.Problems, core.DomainProblem{Address: a.String(), Why: r.why})
			}
		}
		switch {
		case len(found[i]) == 0:
			d.State = core.DomainMissing
		case here > 0 && len(d.Problems) == 0:
			d.State = core.DomainOK
		case here > 0:
			d.State = core.DomainPartly
		case len(d.Problems) == 0:
			d.State, d.Error = core.DomainUnknown, unknown
		case len(d.Others) > 0 && unresolved != "":
			// The addresses that look foreign may be that machine's.
			d.State, d.Error = core.DomainUnknown, "the address of "+unresolved+" could not be looked up"
		case len(d.Records) == 0:
			d.State = core.DomainElsewhere
		case up == 0 && len(d.Others) == 0:
			d.State = core.DomainDown
		default:
			d.State = core.DomainBlocked
		}
	}
	return out, nil
}

// reachAll checks every address in found, those of domains, at the same time.
func (s *Service) reachAll(ctx context.Context, clusterID string, domains []core.ClusterDomain, found [][]netip.Addr, ours func(netip.Addr) bool) ([][]reach, error) {
	// Whoever deploys chooses the domains, so they must not make this server
	// ask around in its own network.
	may := func(a netip.Addr) bool { return ours(a) || publicAddr(a) }
	var wg sync.WaitGroup
	slots := make(chan struct{}, lookupsAtOnce)
	out := make([][]reach, len(domains))
	for i, d := range domains {
		out[i] = make([]reach, len(found[i]))
		host, prefix, want := d.Domain, checkPrefix, checkMark(clusterID)
		if name, ok := strings.CutPrefix(host, "*."); ok {
			// The machines pass this on, as they do when a certificate for an
			// address is ordered (checkHost).
			host, prefix, want = dnsCheckName+name, "galactus-", ""
		}
		token, err := randomToken(prefix)
		if err != nil {
			return nil, err
		}
		if want == "" {
			want = token
			defer s.answer(token, token)()
		}
		for j, a := range found[i] {
			if j >= reachMost {
				out[i][j] = reach{unknown: true, why: "it has too many addresses to check"}
				continue
			}
			wg.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				out[i][j] = s.reachOf(ctx, host, challengePath+token, want, a, may)
			})
		}
	}
	wg.Wait()
	return out, ctx.Err()
}
