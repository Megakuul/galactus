package preview

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

type fakeApps struct {
	mu       sync.Mutex
	projects map[string]string
	addr     map[string]string // by project
}

func (f *fakeApps) App(name string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.projects[name]
	return p, ok
}

func (f *fakeApps) DialApp(ctx context.Context, name string) (net.Conn, error) {
	f.mu.Lock()
	addr := f.addr[f.projects[name]]
	f.mu.Unlock()
	if addr == "" {
		return nil, core.ErrNotFound
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}

func TestDeployedApp(t *testing.T) {
	e := newEnv(t)
	apps := &fakeApps{projects: map[string]string{"my-shop": "p1"}, addr: map[string]string{}}
	for _, p := range []string{"p1", "p2"} {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "own", Value: "1", Domain: "preview.example"})
			io.WriteString(w, p+" "+r.Host+" "+r.Header.Get("X-Forwarded-Proto")+" "+r.Header.Get("Cookie"))
		}))
		defer ts.Close()
		apps.addr[p] = strings.TrimPrefix(ts.URL, "http://")
	}
	e.svc.UseApps(apps)
	const host = "my-shop.preview.example"

	if !e.svc.HostAllowed(host) || e.svc.HostAllowed("other.preview.example") {
		t.Error("certificates: only names that exist")
	}
	// It is behind the login like every preview.
	res := e.do("GET", host, "/", navigate())
	status(t, res, http.StatusFound)
	if loc := res.Header.Get("Location"); loc != uiOrigin+"/api/v1/previews/my-shop/open" {
		t.Errorf("sent to %q", loc)
	}
	p, err := e.svc.Get(context.Background(), "my-shop")
	if err != nil || p.ProjectID != "p1" {
		t.Fatalf("%+v, %v", p, err)
	}
	c := e.open(p, "login")
	res = e.do("GET", host, "/", cookie(c))
	if body := status(t, res, http.StatusOK); body != "p1 "+host+" https " {
		t.Errorf("the app saw %q", body)
	}
	if sc := res.Header.Get("Set-Cookie"); strings.Contains(strings.ToLower(sc), "domain") {
		t.Errorf("a cookie for all previews: %q", sc)
	}

	// The registry of previews does not know it.
	if all, _ := e.svc.List(context.Background(), ""); len(all) != 0 {
		t.Errorf("listed: %+v", all)
	}
	if err := e.svc.Delete(context.Background(), "my-shop"); err == nil {
		t.Error("deleted as a preview")
	}

	// The name passes to another project: neither the login nor an open
	// connection leads there.
	apps.mu.Lock()
	apps.projects["my-shop"] = "p2"
	apps.mu.Unlock()
	status(t, e.do("GET", host, "/", cookie(c)), http.StatusUnauthorized)
	p, _ = e.svc.Get(context.Background(), "my-shop")
	if body := status(t, e.do("GET", host, "/", cookie(e.open(p, "login"))), http.StatusOK); !strings.HasPrefix(body, "p2 ") {
		t.Errorf("the app saw %q", body)
	}
}
