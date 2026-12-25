package dnsapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
)

// zoneFake is both providers, with the zone example.org.
type zoneFake struct {
	mu      sync.Mutex
	next    int
	records []cloudflareRecord
	writes  int
	// empty: a name had no address for a moment.
	empty bool
}

func (z *zoneFake) add(kind, name, value string, proxied bool) {
	z.next++
	z.records = append(z.records, cloudflareRecord{ID: fmt.Sprint(z.next), Type: kind, Name: name, Content: value, Proxied: proxied, TTL: 300})
}

func (z *zoneFake) of(name string) []string {
	var out []string
	for _, r := range z.records {
		if r.Name == name {
			out = append(out, r.Content)
		}
	}
	slices.Sort(out)
	return out
}

func (z *zoneFake) wrote(name string) {
	z.writes++
	z.empty = z.empty || len(z.of(name)) == 0
}

func (z *zoneFake) serve(t *testing.T) string {
	mux := http.NewServeMux()
	h := func(pattern string, f func(r *http.Request) (int, any)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			z.mu.Lock()
			defer z.mu.Unlock()
			code, v := http.StatusUnauthorized, any(map[string]any{"errors": []any{map[string]any{"message": "bad token"}}, "error": map[string]any{"message": "bad token"}})
			if r.Header.Get("Authorization") == "Bearer good" {
				code, v = f(r)
			}
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(v)
		})
	}
	h("GET /zones", func(r *http.Request) (int, any) {
		if r.URL.Query().Get("name") != "example.org" {
			return 200, map[string]any{"result": []any{}, "zones": []any{}}
		}
		return 200, map[string]any{"result": []any{map[string]any{"id": "z1", "name": "example.org"}}, "zones": []any{map[string]any{"id": 42, "name": "example.org"}}}
	})
	// Cloudflare
	h("GET /zones/z1/dns_records", func(r *http.Request) (int, any) {
		out := []cloudflareRecord{}
		for _, x := range z.records {
			if x.Type == r.URL.Query().Get("type") && x.Name == r.URL.Query().Get("name") {
				out = append(out, x)
			}
		}
		return 200, map[string]any{"result": out}
	})
	h("POST /zones/z1/dns_records", func(r *http.Request) (int, any) {
		var x cloudflareRecord
		_ = json.NewDecoder(r.Body).Decode(&x)
		z.next++
		x.ID = fmt.Sprint(z.next)
		z.records = append(z.records, x)
		z.wrote(x.Name)
		return 200, map[string]any{}
	})
	h("DELETE /zones/z1/dns_records/{id}", func(r *http.Request) (int, any) {
		i := slices.IndexFunc(z.records, func(x cloudflareRecord) bool { return x.ID == r.PathValue("id") })
		name := z.records[i].Name
		z.records = slices.Delete(z.records, i, i+1)
		z.wrote(name)
		return 200, map[string]any{}
	})
	// Hetzner
	full := func(r *http.Request) (name, kind string) {
		if name = r.PathValue("name") + ".example.org"; r.PathValue("name") == "@" {
			name = "example.org"
		}
		return name, r.PathValue("kind")
	}
	is := func(name, kind string) func(cloudflareRecord) bool {
		return func(x cloudflareRecord) bool { return x.Name == name && x.Type == kind }
	}
	set := func(name, kind string, values []hetznerValue) {
		z.records = slices.DeleteFunc(z.records, is(name, kind))
		for _, v := range values {
			z.add(kind, name, v.Value, false)
		}
		z.wrote(name)
	}
	missing := map[string]any{"error": map[string]any{"message": "not found"}}
	h("GET /zones/42/rrsets/{name}/{kind}", func(r *http.Request) (int, any) {
		values := []hetznerValue{}
		for _, x := range z.records {
			if is(full(r))(x) {
				values = append(values, hetznerValue{x.Content})
			}
		}
		if len(values) == 0 {
			return 404, missing
		}
		return 200, map[string]any{"rrset": map[string]any{"records": values}}
	})
	h("DELETE /zones/42/rrsets/{name}/{kind}", func(r *http.Request) (int, any) {
		name, kind := full(r)
		set(name, kind, nil)
		return 200, map[string]any{}
	})
	h("POST /zones/42/rrsets/{name}/{kind}/actions/{what}", func(r *http.Request) (int, any) {
		name, kind := full(r)
		if !slices.ContainsFunc(z.records, is(name, kind)) {
			return 404, missing
		}
		var in struct {
			Records []hetznerValue `json:"records"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if r.PathValue("what") == "set_records" {
			set(name, kind, in.Records)
		}
		return 201, map[string]any{}
	})
	h("POST /zones/42/rrsets", func(r *http.Request) (int, any) {
		var in struct {
			Name, Type string
			Records    []hetznerValue
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.Name += ".example.org"; in.Name == "@.example.org" {
			in.Name = "example.org"
		}
		set(in.Name, in.Type, in.Records)
		return 201, map[string]any{}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func addrs(s ...string) []netip.Addr {
	var out []netip.Addr
	for _, a := range s {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

func TestEnsure(t *testing.T) {
	ctx := context.Background()
	ours := addrs("192.0.2.1", "192.0.2.2", "2001:db8::1", "2001:db8::2")
	for _, p := range Providers {
		t.Run(p, func(t *testing.T) {
			z := &zoneFake{}
			for _, name := range []string{"example.org", "*.apps.example.org", "shop.example.org"} {
				z.add("A", name, "192.0.2.1", name == "shop.example.org")
				z.add("A", name, "192.0.2.2", name == "shop.example.org")
			}
			z.add("AAAA", "example.org", "2001:db8::1", false)
			z.add("A", "other.example.org", "192.0.2.1", false)
			z.add("A", "other.example.org", "203.0.113.9", false)
			url := z.serve(t)
			c, err := New(p, "good", url)
			if err != nil {
				t.Fatal(err)
			}
			// The first server died.
			for _, name := range []string{"example.org", "*.apps.example.org", "shop.example.org"} {
				if err := c.Check(ctx, name); err != nil {
					t.Error(name, err)
				}
				for i, want := range []bool{true, false} {
					if changed, err := c.Ensure(ctx, name, addrs("192.0.2.2", "2001:db8::2"), ours); err != nil || changed != want {
						t.Errorf("%s, time %d: %v %v", name, i, changed, err)
					}
				}
				if got := z.of(name); !slices.Equal(got, []string{"192.0.2.2", "2001:db8::2"}) {
					t.Errorf("%s leads to %v", name, got)
				}
			}
			// It is back, and the other family is not wanted any more.
			if _, err := c.Ensure(ctx, "example.org", addrs("192.0.2.1", "192.0.2.2"), ours); err != nil || !slices.Equal(z.of("example.org"), []string{"192.0.2.1", "192.0.2.2"}) {
				t.Errorf("%v %v", z.of("example.org"), err)
			}
			if z.empty {
				t.Error("a name had no address for a moment")
			}
			for _, r := range z.records {
				if p == Cloudflare && r.Name == "shop.example.org" && (!r.Proxied || (r.Type == "AAAA" && r.TTL != 1)) {
					t.Errorf("the proxy in front is gone: %+v", r)
				}
			}
			// What is not the cluster's is left alone.
			was := z.writes
			for name, want := range map[string]error{"other.example.org": ErrForeign, "new.example.org": ErrNoRecord, "example.com": ErrNoZone} {
				if changed, err := c.Ensure(ctx, name, addrs("192.0.2.2"), ours); changed || !errors.Is(err, want) {
					t.Errorf("%s: %v %v", name, changed, err)
				}
			}
			if _, err := c.Ensure(ctx, "example.org", nil, ours); err == nil {
				t.Error("no address at all")
			}
			bad, _ := New(p, "bad", url)
			if err := bad.Check(ctx, "example.org"); err == nil || !strings.Contains(err.Error(), "refuses the token: bad token") {
				t.Errorf("a wrong token: %v", err)
			}
			if z.writes != was {
				t.Error("something was changed")
			}
		})
	}
	if _, err := New("other", "", ""); err == nil {
		t.Error("an unknown provider")
	}
}
