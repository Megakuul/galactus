package clusteragent

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/dnsapi"
)

const (
	// controlAway is how long the control plane has to be silent before the
	// agents look after the DNS records, machineGone how long a machine before
	// its addresses are taken out.
	controlAway = 5 * time.Minute
	machineGone = 3 * time.Minute
	dnsAgain    = 10 * time.Minute
)

// dnsDuty says which addresses the names should have, if it is on this machine
// to see to that: the first of those that answer does, and only when they are
// most of the cluster. One that is cut off would take all others out.
func (n *Node) dnsDuty() (d DNS, want, ours []netip.Addr, ok bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	at := n.clock()
	if n.cfg.DNS == nil || len(n.cfg.DNS.Names) == 0 || at-n.told < controlAway {
		return d, nil, nil, false
	}
	here, first := 0, true
	for _, m := range n.cfg.Machines {
		up := m.ID == n.cfg.Me || at-n.seen[m.ID] < machineGone
		if up {
			here++
			first = first && m.ID >= n.cfg.Me
		}
		for _, p := range m.Public {
			if a, err := netip.ParseAddr(p); err == nil {
				ours = append(ours, a.Unmap())
				if up {
					want = append(want, a.Unmap())
				}
			}
		}
	}
	return *n.cfg.DNS, want, ours, first && here > len(n.cfg.Machines)/2 && len(want) > 0
}

// DNS keeps the names of the cluster off servers that are gone while the
// control plane, which does it otherwise, is gone too.
func (n *Node) DNS(ctx context.Context, open func(provider, token string) (*dnsapi.Client, error)) {
	d, want, ours, ok := n.dnsDuty()
	if !ok {
		return
	}
	key := ""
	for _, a := range want {
		key += a.String() + " "
	}
	n.mu.Lock()
	done := n.dnsOK == key || (n.dnsIs != "" && n.clock()-n.dnsAt < time.Minute)
	if n.clock()-n.dnsAt > dnsAgain {
		done = false
	}
	n.mu.Unlock()
	if done {
		return
	}
	var bad []string
	c, err := open(d.Provider, d.Token)
	if err != nil {
		bad = append(bad, err.Error())
	} else {
		for _, name := range d.Names {
			changed, err := c.Ensure(ctx, name, want, ours)
			if changed {
				n.log.Warn("the DNS records were changed to the servers that answer", "name", name, "addresses", strings.TrimSpace(key))
			}
			if err != nil {
				bad = append(bad, name+": "+err.Error())
			}
		}
	}
	slices.Sort(bad)
	n.mu.Lock()
	defer n.mu.Unlock()
	n.dnsAt, n.dnsIs = n.clock(), strings.Join(bad, "; ")
	n.dnsOK = key
	if len(bad) > 0 {
		n.dnsOK = ""
		n.log.Error("changing the DNS records", "err", n.dnsIs)
	}
}
