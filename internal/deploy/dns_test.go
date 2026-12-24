package deploy

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestClusterDNS(t *testing.T) {
	ctx := context.Background()
	w := newClusterWorld(t, 0)
	for name, host := range map[string]string{"a": "192.0.2.1", "b": "192.0.2.2", "c": "c.example.net"} {
		if _, err := w.svc.JoinCluster(ctx, core.ClusterJoin{ClusterID: w.id, Name: name, MachineLogin: core.MachineLogin{Host: host, KeyID: w.key.ID}}); err != nil {
			t.Fatal(err)
		}
	}
	zone := map[string][]string{
		"c.example.net":     {"2001:db8::3", "::ffff:10.0.0.3"},
		"ok.example.org":    {"192.0.2.1"},
		"name.example.org":  {"2001:db8::3"},
		"else.example.org":  {"203.0.113.9"},
		"some.example.org":  {"192.0.2.1", "2001:db8::9"},
		"down.example.org":  {"192.0.2.2"},
		"mixed.example.org": {"192.0.2.2", "192.0.2.1"},
	}
	w.svc.lookup = func(_ context.Context, name string) ([]netip.Addr, error) {
		if name == "slow.example.org" {
			return nil, &net.DNSError{Err: "i/o timeout", Name: name, IsTimeout: true}
		}
		var out []netip.Addr
		for _, a := range zone[name] {
			out = append(out, netip.MustParseAddr(a))
		}
		if out == nil {
			return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
		}
		return out, nil
	}

	// Before anything runs there, the records are known.
	dns, err := w.svc.ClusterDNS(ctx, w.id)
	if err != nil {
		t.Fatal(err)
	}
	var recs []string
	for _, r := range dns.Records {
		recs = append(recs, r.Type+" "+r.Value)
		if r.Private != (r.Value == "10.0.0.3") {
			t.Errorf("%s: private %t", r.Value, r.Private)
		}
	}
	if want := []string{"A 192.0.2.1", "A 192.0.2.2", "A 10.0.0.3", "AAAA 2001:db8::3"}; !slices.Equal(recs, want) || dns.Domains == nil || len(dns.Domains) != 0 {
		t.Errorf("records %q, domains %+v", recs, dns.Domains)
	}

	w.commit(map[string]string{DeclarationFile: `{"version": 1, "cluster": {"services": {"web": {"domains": [
		"ok.example.org", "name.example.org", "else.example.org", "some.example.org", "down.example.org",
		"mixed.example.org", "none.example.org", "slow.example.org"]}}}}`}, "domains")
	if d := w.up("proj1"); d.State != core.DeployLive {
		t.Fatalf("%s: %s", d.State, d.Error)
	}
	ms := w.view().Machines
	w.svc.mu.Lock()
	for _, m := range ms {
		if m.Host == "192.0.2.2" {
			w.svc.clusterSeen[m.ID] = machineSeen{looked: true, err: "no answer"}
		}
	}
	w.svc.mu.Unlock()
	states := func() map[string]core.ClusterDomain {
		dns, err := w.svc.ClusterDNS(ctx, w.id)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]core.ClusterDomain{}
		for _, d := range dns.Domains {
			out[d.Domain] = d
		}
		return out
	}
	got := states()
	for name, want := range map[string]core.DomainState{
		"ok.example.org": core.DomainOK, "name.example.org": core.DomainOK, "else.example.org": core.DomainElsewhere,
		"some.example.org": core.DomainPartly, "down.example.org": core.DomainDown, "mixed.example.org": core.DomainPartly,
		"none.example.org": core.DomainMissing, "slow.example.org": core.DomainUnknown,
	} {
		if got[name].State != want || got[name].ProjectID != "proj1" {
			t.Errorf("%s: %+v, want %s", name, got[name], want)
		}
	}
	if d := got["some.example.org"]; len(d.Records) != 1 || d.Records[0].Value != "192.0.2.1" || !slices.Equal(d.Others, []string{"2001:db8::9"}) {
		t.Errorf("%+v", d)
	}

	// Without the address of a server, nobody can say that a domain is wrong.
	delete(zone, "c.example.net")
	got = states()
	if got["name.example.org"].State != core.DomainUnknown || got["ok.example.org"].State != core.DomainOK {
		t.Errorf("%+v", got)
	}
	// The cluster's own domain is a wildcard, asked for by any name under it.
	zone["galactus-dns-check.apps.example.net"] = []string{"192.0.2.1"}
	w.svc.mu.Lock()
	w.svc.cfg.PublicURL = "https://galactus.example"
	w.svc.mu.Unlock()
	w.setDomain("apps.example.net")
	if d := states()["*.apps.example.net"]; d.State != core.DomainOK || d.ProjectID != "" || len(d.Records) != 1 {
		t.Errorf("the domain of the cluster: %+v", d)
	}
	if _, err := w.svc.ClusterDNS(ctx, "nope"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("no cluster: %v", err)
	}
}
