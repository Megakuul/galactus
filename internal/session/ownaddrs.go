package session

import (
	"context"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

// The addresses galactusd is reached at from outside (public_url, node_url).
// Behind NAT or a load balancer they are on no interface of this machine, and
// a session could reach the control plane through them although every other
// way is closed (sandbox.LocalAddrs).

const (
	// ownAddrsAge is how old they may be: a home connection gets a new
	// address every day or so.
	ownAddrsAge     = 10 * time.Minute
	ownAddrsRetry   = time.Minute // after a failure
	ownAddrsTimeout = 10 * time.Second
	// ownAddrsWait is how long the first connection waits for them.
	ownAddrsWait = 2 * time.Second
)

type resolver func(ctx context.Context, host string) ([]netip.Addr, error)

type ownAddrs struct {
	mu    sync.Mutex
	known map[string][]netip.Prefix // by host name; kept while a lookup fails
	next  time.Time                 // of the next lookup
	busy  chan struct{}             // closed when the running lookup ends
	first bool                      // one has ended
}

// ownDeny returns what a session's proxy asks for these addresses. They are
// looked up in the background, now and whenever they are old, so that a
// resolver that does not answer keeps no session from starting.
func (m *Manager) ownDeny(resolve resolver) func(context.Context) []netip.Prefix {
	if resolve == nil {
		resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	names, fixed := ownHosts(m.cfg.PublicURL, m.cfg.NodeURL)
	if len(names) == 0 {
		return func(context.Context) []netip.Prefix { return fixed }
	}
	m.lookUpOwn(resolve, names)
	return func(ctx context.Context) []netip.Prefix {
		busy, first := m.lookUpOwn(resolve, names)
		if !first {
			wait := time.NewTimer(ownAddrsWait)
			defer wait.Stop()
			select {
			case <-busy:
			case <-wait.C:
			case <-ctx.Done():
			}
		}
		out := fixed[:len(fixed):len(fixed)]
		m.own.mu.Lock()
		defer m.own.mu.Unlock()
		for _, p := range m.own.known {
			out = append(out, p...)
		}
		return out
	}
}

// lookUpOwn starts a lookup if one is due. It returns the channel of the
// latest one and whether an earlier one has ended.
func (m *Manager) lookUpOwn(resolve resolver, names []string) (<-chan struct{}, bool) {
	o := &m.own
	o.mu.Lock()
	defer o.mu.Unlock()
	if time.Now().Before(o.next) {
		return o.busy, o.first
	}
	// Nobody starts another while this one runs.
	o.next = time.Now().Add(ownAddrsAge)
	done := make(chan struct{})
	o.busy = done
	go func() {
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), ownAddrsTimeout)
		defer cancel()
		for _, name := range names {
			addrs, err := resolve(ctx, name)
			if err != nil {
				m.log.Warn("session: cannot look up the address of galactusd's own URL, which is closed to sessions", "host", name, "err", err)
			}
			o.mu.Lock()
			if err != nil {
				o.next = time.Now().Add(ownAddrsRetry)
			} else {
				if o.known == nil {
					o.known = map[string][]netip.Prefix{}
				}
				o.known[name] = prefixes(addrs)
			}
			o.mu.Unlock()
		}
		o.mu.Lock()
		o.first = true
		o.mu.Unlock()
	}()
	return done, o.first
}

func prefixes(addrs []netip.Addr) []netip.Prefix {
	var out []netip.Prefix
	for _, a := range addrs {
		a = a.Unmap().WithZone("")
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out
}

// ownHosts splits the hosts of URLs into names to look up and addresses.
func ownHosts(urls ...string) (names []string, addrs []netip.Prefix) {
	seen := map[string]bool{"": true, "localhost": true} // loopback is closed anyway
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
		if seen[host] {
			continue
		}
		seen[host] = true
		if a, err := netip.ParseAddr(host); err == nil {
			addrs = append(addrs, prefixes([]netip.Addr{a})...)
		} else {
			names = append(names, host)
		}
	}
	return names, addrs
}
