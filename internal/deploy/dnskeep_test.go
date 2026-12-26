package deploy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/dnsapi"
)

// fakeZone is Cloudflare with one zone, example.org, in which only A records are.
type fakeZone struct {
	mu   sync.Mutex
	a    map[string][]string
	seen int // requests
}

func (z *fakeZone) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.seen++
	type record struct {
		ID      string `json:"id"`
		Type    string `json:"type"`
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	type obj = map[string]any
	reply := func(v any) { _ = json.NewEncoder(w).Encode(obj{"result": v}) }
	q := r.URL.Query()
	id, one := strings.CutPrefix(r.URL.Path, "/zones/z1/dns_records/")
	switch {
	case r.Header.Get("Authorization") != "Bearer good":
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(obj{"errors": []obj{{"message": "bad token"}}})
	case r.URL.Path == "/zones":
		if q.Get("name") == "example.org" {
			reply([]obj{{"id": "z1", "name": "example.org"}})
			return
		}
		reply([]obj{})
	case r.Method == http.MethodDelete && one:
		name, v, _ := strings.Cut(id, "|")
		z.a[name] = slices.DeleteFunc(z.a[name], func(a string) bool { return a == v })
		reply(obj{})
	case r.Method == http.MethodPost:
		var in record
		_ = json.NewDecoder(r.Body).Decode(&in)
		z.a[in.Name] = append(z.a[in.Name], in.Content)
		reply(obj{})
	default:
		out := []record{}
		if q.Get("type") == "A" {
			for _, v := range z.a[q.Get("name")] {
				out = append(out, record{ID: q.Get("name") + "|" + v, Type: "A", Name: q.Get("name"), Content: v})
			}
		}
		reply(out)
	}
}

func (z *fakeZone) set(name string, to ...string) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.a[name] = to
}

func (z *fakeZone) of(name string) string {
	z.mu.Lock()
	defer z.mu.Unlock()
	return fmt.Sprint(slices.Sorted(slices.Values(z.a[name])))
}

func TestDNSIsKept(t *testing.T) {
	const one, two, name = "192.0.2.1", "192.0.2.2", "*.apps.example.org"
	ctx := context.Background()
	w := newClusterWorld(t, 0)
	w.svc.cfg.PublicURL = "https://galactus.example"
	for m, host := range map[string]string{"a": one, "b": two} {
		if _, err := w.svc.JoinCluster(ctx, core.ClusterJoin{ClusterID: w.id, Name: m, MachineLogin: core.MachineLogin{Host: host, KeyID: w.key.ID}}); err != nil {
			t.Fatal(err)
		}
	}
	z := &fakeZone{a: map[string][]string{name: {one}, "www.example.org": {one}}}
	srv := httptest.NewServer(z)
	defer srv.Close()
	w.svc.openDNS = func(p, token string) (*dnsapi.Client, error) { return dnsapi.New(p, token, srv.URL) }
	c, err := w.svc.SetClusterDomain(ctx, w.id, "apps.example.org")
	if err != nil {
		t.Fatal(err)
	}
	keep := func(down ...string) {
		t.Helper()
		w.set(func(c *fakeCluster) {
			c.down[one], c.down[two] = slices.Contains(down, one), slices.Contains(down, two)
		})
		eventually(t, "the servers to be seen as they are", func() bool {
			w.svc.lookAt(w.id)
			for _, m := range w.view().Machines {
				if m.Gone != slices.Contains(down, m.Host) {
					return false
				}
			}
			return true
		})
		w.svc.keepDNS(c)
	}

	keep()
	if z.seen != 0 || w.view().DNS != nil {
		t.Fatal("it asked a provider nobody named")
	}
	if err := w.svc.SetClusterDNS(ctx, w.id, dnsapi.Cloudflare, "wrong"); err == nil || !strings.Contains(err.Error(), "refuses the token") {
		t.Fatalf("a wrong token: %v", err)
	}
	if err := w.svc.SetClusterDNS(ctx, w.id, dnsapi.Cloudflare, " good\n"); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(w.svc.dnsPath(w.id)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the token's file: %v %v", st, err)
	}
	keep()
	if got := z.of(name); got != "["+one+" "+two+"]" {
		t.Fatalf("both answer: %s", got)
	}
	if d := w.view().DNS; d == nil || !d.Working || d.Provider != dnsapi.Cloudflare {
		t.Fatalf("state: %+v", d)
	}
	keep(one)
	if got := z.of(name); got != "["+two+"]" {
		t.Fatalf("without the dead one: %s", got)
	}
	// All of them: more likely this server is cut off.
	keep(one, two)
	if got := z.of(name); got != "["+two+"]" {
		t.Fatalf("none answers: %s", got)
	}
	keep()
	if got := z.of(name); got != "["+one+" "+two+"]" {
		t.Fatalf("it is back: %s", got)
	}
	// The user led it elsewhere.
	z.set(name, "203.0.113.9")
	keep(two)
	if got := z.of(name); got != "[203.0.113.9]" {
		t.Fatalf("a foreign address was changed: %s", got)
	}
	if d := w.view().DNS; d.Working || len(d.Trouble) != 1 || !d.Trouble[0].Yours || d.Trouble[0].Domain != name {
		t.Fatalf("state: %+v", d)
	}
	if got := z.of("www.example.org"); got != "["+one+"]" {
		t.Fatalf("a name that is none of the cluster's: %s", got)
	}
	// It is still known after a restart, and gone when taken back.
	w.svc.Close()
	w.start()
	if d := w.view().DNS; d == nil || d.Provider != dnsapi.Cloudflare {
		t.Fatalf("after a restart: %+v", d)
	}
	if err := w.svc.SetClusterDNS(ctx, w.id, "", ""); err != nil || w.view().DNS != nil {
		t.Fatalf("taken back: %v", err)
	}
	if _, err := os.Stat(w.svc.dnsPath(w.id)); !os.IsNotExist(err) {
		t.Fatalf("the token is still there: %v", err)
	}
}
