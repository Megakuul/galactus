package deploy

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"syscall"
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
		"cdn.example.org":   {"104.16.0.1", "2606:4700::1"},
		"six.example.org":   {"2606:4700::1"},
		"shut.example.org":  {"192.0.2.1", "192.0.2.2"},
		"lan.example.org":   {"192.168.1.1"},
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

	// The machines and a proxy answer, except b. This server has no IPv6 to
	// the outside.
	w.svc.ask = func(_ context.Context, host, path string, at netip.Addr, _ func(netip.Addr) bool) (int, string, error) {
		switch at.String() {
		case "192.168.1.1":
			t.Errorf("asked %s in this network", at)
		case "192.0.2.2":
			return 0, "", syscall.ECONNREFUSED
		case "2606:4700::1":
			return 0, "", syscall.ENETUNREACH
		case "192.0.2.1", "2001:db8::3", "104.16.0.1":
			if host == "shut.example.org" {
				return 522, "", nil
			}
			if token, ok := strings.CutPrefix(path, challengePath+"galactus-"); ok && host == "galactus-dns-check.apps.example.net" {
				v, _ := w.svc.ACMEResponse("galactus-" + token)
				return 200, v, nil
			}
			return 200, checkMark(w.id), nil
		}
		return 404, "", nil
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
		"mixed.example.org", "none.example.org", "slow.example.org",
		"cdn.example.org", "six.example.org", "shut.example.org", "lan.example.org"]}}}}`}, "domains")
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
		"cdn.example.org": core.DomainOK, "six.example.org": core.DomainUnknown, "shut.example.org": core.DomainBlocked,
		"lan.example.org": core.DomainElsewhere,
	} {
		if got[name].State != want || got[name].ProjectID != "proj1" {
			t.Errorf("%s: %+v, want %s", name, got[name], want)
		}
	}
	if d := got["some.example.org"]; len(d.Records) != 1 || d.Records[0].Value != "192.0.2.1" || !slices.Equal(d.Others, []string{"2001:db8::9"}) ||
		len(d.Problems) != 1 || d.Problems[0] != (core.DomainProblem{Address: "2001:db8::9", Why: "something else answers there (status 404)"}) {
		t.Errorf("%+v", d)
	}
	if d := got["cdn.example.org"]; len(d.Records) != 0 || len(d.Others) != 2 || len(d.Problems) != 0 {
		t.Errorf("behind a proxy: %+v", d)
	}

	// The check of one domain asks the same.
	w.svc.servedCert = func(context.Context, string) (*x509.Certificate, error) { return &x509.Certificate{}, nil }
	web, _ := w.at("web")
	for name, want := range map[string]core.CheckState{
		"ok.example.org": core.CheckOK, "cdn.example.org": core.CheckOK, "some.example.org": core.CheckWarning,
		"else.example.org": core.CheckFailed, "shut.example.org": core.CheckFailed, "six.example.org": core.CheckFailed,
	} {
		c, err := w.svc.CheckDomain(ctx, web.ID, name)
		if err != nil || len(c.Steps) != 3 || c.Steps[1].State != want {
			t.Errorf("%s: %+v, %v, want %s", name, c.Steps, err, want)
		}
	}

	// A cluster can be given by its name too.
	if dns, err := w.svc.ClusterDNS(ctx, w.view().Name); err != nil || !slices.ContainsFunc(dns.Domains, func(d core.ClusterDomain) bool {
		return d.Domain == "ok.example.org" && d.State == core.DomainOK
	}) {
		t.Errorf("by name: %+v, %v", dns.Domains, err)
	}

	// Without the address of a server, nobody can say that a domain is wrong,
	// but one that answers is right.
	delete(zone, "c.example.net")
	got = states()
	if got["name.example.org"].State != core.DomainOK || got["else.example.org"].State != core.DomainUnknown || got["ok.example.org"].State != core.DomainOK {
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
