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

// lookupTime bounds one question to the DNS, lookupsAtOnce how many are open.
const (
	lookupTime    = 5 * time.Second
	lookupsAtOnce = 16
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
		out.Domains = append(out.Domains, core.ClusterDomain{Domain: "*." + c.Domain, Records: []core.DNSRecord{}, Others: []string{}})
	}
	for _, v := range c.Services {
		for _, d := range v.Spec.Domains {
			out.Domains = append(out.Domains, core.ClusterDomain{Domain: d, ProjectID: v.ProjectID, Records: []core.DNSRecord{}, Others: []string{}})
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
		look(strings.Replace(d.Domain, "*.", "galactus-dns-check.", 1), &found[i], &errs[i])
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
	for i := range out.Domains {
		d := &out.Domains[i]
		if errs[i] != nil {
			d.State, d.Error = core.DomainUnknown, lookupProblem(errs[i])
			continue
		}
		up := 0
		for _, a := range found[i] {
			m, ours := machineAt[a]
			if !ours {
				d.Others = append(d.Others, a.String())
				continue
			}
			d.Records = append(d.Records, dnsRecord(m.ID, a))
			if m.Reachable {
				up++
			}
		}
		switch {
		case len(found[i]) == 0:
			d.State = core.DomainMissing
		case up == len(found[i]):
			d.State = core.DomainOK
		case len(d.Others) > 0 && unresolved != "":
			// The addresses that look foreign may be that machine's.
			d.State, d.Error = core.DomainUnknown, "the address of "+unresolved+" could not be looked up"
		case up > 0:
			d.State = core.DomainPartly
		case len(d.Records) > 0 && len(d.Others) == 0:
			d.State = core.DomainDown
		case len(d.Records) > 0:
			d.State = core.DomainPartly
		default:
			d.State = core.DomainElsewhere
		}
	}
	return out, nil
}
