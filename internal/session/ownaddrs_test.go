package session

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
)

func ownManager(public, node string) *Manager {
	return &Manager{cfg: config.Config{PublicURL: public, NodeURL: node}, log: slog.New(slog.DiscardHandler)}
}

func TestOwnAddresses(t *testing.T) {
	v4, v6, next := netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("2606:2800::1"), netip.MustParseAddr("93.184.216.35")
	m := ownManager("https://Galactus.example.org", "https://203.0.113.9:8421")
	var calls atomic.Int32
	var fail atomic.Bool
	answer := []netip.Addr{v4, v6}
	deny := m.ownDeny(func(_ context.Context, host string) ([]netip.Addr, error) {
		calls.Add(1)
		if host != "galactus.example.org" {
			t.Errorf("looked up %q", host)
		}
		if fail.Load() {
			return nil, errors.New("no answer")
		}
		return answer, nil
	})
	has := func(a netip.Addr) bool {
		return slices.Contains(deny(context.Background()), netip.PrefixFrom(a, a.BitLen()))
	}
	for _, a := range []netip.Addr{v4, v6, netip.MustParseAddr("203.0.113.9")} {
		if !has(a) {
			t.Errorf("%s is open", a)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("%d lookups for several connections", n)
	}
	// Once they are old they are looked up again; until then, and if that
	// fails, the old ones stay closed.
	again := func() {
		m.own.mu.Lock()
		m.own.next = time.Time{}
		m.own.mu.Unlock()
		deny(context.Background())
		m.own.mu.Lock()
		busy := m.own.busy
		m.own.mu.Unlock()
		<-busy
	}
	fail.Store(true)
	again()
	if !has(v4) {
		t.Error("a failed lookup opened the address")
	}
	fail.Store(false)
	answer = []netip.Addr{next}
	again()
	if !has(next) || has(v4) {
		t.Error("the new address did not take the place of the old one")
	}
}

// A resolver that never answers holds up neither the start of a session nor,
// for long, its connections.
func TestOwnAddressesSlowResolver(t *testing.T) {
	m := ownManager("https://galactus.example.org", "")
	stuck := make(chan struct{})
	defer close(stuck)
	begin := time.Now()
	deny := m.ownDeny(func(context.Context, string) ([]netip.Addr, error) {
		<-stuck
		return nil, errors.New("late")
	})
	if d := time.Since(begin); d > time.Second {
		t.Errorf("the start waited %s", d)
	}
	deny(context.Background())
	if d := time.Since(begin); d > ownAddrsWait+3*time.Second {
		t.Errorf("a connection waited %s", d)
	}
}

func TestOwnHostsLocal(t *testing.T) {
	d := config.Default()
	if names, addrs := ownHosts(d.PublicURL, d.NodeURL, "", "::bad"); len(names)+len(addrs) != 0 {
		t.Errorf("%v %v", names, addrs)
	}
}
