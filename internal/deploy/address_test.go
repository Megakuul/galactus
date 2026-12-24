package deploy

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

const publicDecl = `{"version": 1, "cluster": {"services": {
  "web": {"public": true, "health_path": "/healthz"}, "worker": {}
}}}`

func newAddressWorld(t *testing.T) *clusterWorld {
	w := newClusterWorld(t, 0, "a", "b")
	w.svc.Close()
	w.cfg.PublicURL, w.cfg.PreviewDomain = "https://galactus.example", "preview.example"
	w.start()
	w.commit(map[string]string{DeclarationFile: publicDecl}, "public")
	return w
}

func TestAddress(t *testing.T) {
	ctx := context.Background()
	w := newAddressWorld(t)

	// Nobody chose a name: it comes from the project's.
	d := w.up("proj1")
	if d.State != core.DeployLive || d.URL != "https://demo.preview.example" {
		t.Fatalf("%s at %q: %s", d.State, d.URL, d.Error)
	}
	web, host := w.at("web")
	if worker, _ := w.at("worker"); web.URL != d.URL || worker.URL != "" {
		t.Errorf("web has %q, worker %q", web.URL, worker.URL)
	}
	if log := w.log(d.ID); !strings.Contains(log, "web answers at https://demo.preview.example") {
		t.Errorf("the log does not say where it is:\n%s", log)
	}
	if a, ok := w.svc.App("demo"); !ok || a.Public || a.ProjectID != "proj1" || a.Origin != "" {
		t.Errorf("App: %+v, %t", a, ok)
	}
	c, err := w.svc.DialApp(ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(c); string(got) != host+" "+serviceAddr(web, w.view().Machines) {
		t.Errorf("dialed %q", got)
	}

	// Another project of the same name gets one of its own, and cannot take
	// what is taken.
	if d := w.up("proj2"); d.URL != "https://demo-main.preview.example" {
		t.Errorf("the second is at %q", d.URL)
	}
	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj2", Cluster: "main", Address: "demo"}); !errors.Is(err, core.ErrConflict) {
		t.Errorf("a name that is taken: %v", err)
	}
	for _, bad := range []string{"a.b", "-a", "Shop", strings.Repeat("a", 64)} {
		if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: "main", Address: bad}); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("address %q: %v", bad, err)
		}
	}

	// A chosen name replaces the one before, and stays, also over a restart.
	if d := w.deploy(core.DeployRequest{Address: "shop"}); d.URL != "https://shop.preview.example" {
		t.Errorf("renamed to %q", d.URL)
	}
	if _, ok := w.svc.App("demo"); ok {
		t.Error("the old name still works")
	}
	w.svc.Close()
	w.start()
	if d := w.up("proj1"); d.URL != "https://shop.preview.example" {
		t.Errorf("after a restart at %q", d.URL)
	}
	// The name of a project that is gone is free.
	delete(w.projects.projects, "proj1")
	if d := w.deploy(core.DeployRequest{ProjectID: "proj2", Address: "shop"}); d.URL != "https://shop.preview.example" {
		t.Errorf("not taken over: %q", d.URL)
	}
	if a, _ := w.svc.App("shop"); a.ProjectID != "proj2" {
		t.Errorf("shop leads to %s", a.ProjectID)
	}
}

func TestAddressBeforeDeclaration(t *testing.T) {
	ctx := context.Background()
	w := newAddressWorld(t)
	for name, decl := range map[string]string{"empty": `{"version": 1}`, "old": `{"version":1,"targets":{}}`} {
		w.commit(map[string]string{DeclarationFile: decl}, name)
		_, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: "main", Address: "shop"})
		var u *core.UndeclaredError
		if !errors.As(err, &u) || !errors.Is(err, core.ErrInvalid) || u.Cluster.Name != "main" || u.URL != "https://shop.preview.example" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := w.svc.DialApp(ctx, "shop"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("nothing runs yet: %v", err)
	}
	// What the session deploys later gets the name the user chose.
	w.commit(map[string]string{DeclarationFile: publicDecl}, "declared")
	if d := w.up("proj1"); d.URL != "https://shop.preview.example" {
		t.Errorf("at %q", d.URL)
	}
	// Nothing in it answers requests.
	w.commit(map[string]string{DeclarationFile: `{"version":1,"cluster":{"services":{"worker":{}}}}`}, "worker")
	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: "main", Address: "shop"}); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), `"public": true`) {
		t.Errorf("no public service: %v", err)
	}
	if d := w.up("proj1"); d.State != core.DeployLive || d.URL != "" {
		t.Errorf("a worker alone: %s at %q", d.State, d.URL)
	}
}

func TestAddressNeedsPreviewDomain(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.commit(map[string]string{DeclarationFile: publicDecl}, "public")
	if d := w.up("proj1"); d.State != core.DeployLive || d.URL != "" || !strings.Contains(w.log(d.ID), "no preview domain") {
		t.Errorf("%s at %q", d.State, d.URL)
	}
	if _, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Cluster: "main", Address: "shop"}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("an address without a domain: %v", err)
	}
}

func TestPublicDeclaration(t *testing.T) {
	_, err := ParseDeclaration([]byte(`{"version":1,"cluster":{"services":{"a":{"public":true},"b":{"public":true},"c":{"public":"yes"}}}}`))
	if err == nil || !strings.Contains(err.Error(), "a is public already") || !strings.Contains(err.Error(), "c.public: must be true or false") {
		t.Error(err)
	}
	svc := func(public bool, domains ...string) clusterService {
		return clusterService{ProjectID: "p", Spec: core.ClusterServiceSpec{Public: public, Domains: domains}}
	}
	for name, c := range map[string]struct {
		svcs []clusterService
		want int
	}{
		"public wins":     {[]clusterService{svc(false, "x"), svc(true)}, 1},
		"the only domain": {[]clusterService{svc(false), svc(false, "x")}, 1},
		"two domains":     {[]clusterService{svc(false, "x"), svc(false, "y"), svc(false, "z")}, -1},
		"none":            {[]clusterService{svc(false)}, -1},
	} {
		if got := entry(c.svcs, "p"); got != c.want {
			t.Errorf("%s: %d", name, got)
		}
	}
}

func TestPublishService(t *testing.T) {
	ctx := context.Background()
	w := newAddressWorld(t)
	d := w.up("proj1")
	if !strings.Contains(w.log(d.ID), "behind the login") {
		t.Errorf("log:\n%s", w.log(d.ID))
	}
	// open is what the gate and the console are told; they have to agree.
	open := func(name string) bool {
		t.Helper()
		a, ok := w.svc.App(name)
		public := a.Public
		shown := false
		for _, v := range w.view().Services {
			shown = shown || v.Published
		}
		if !ok || shown != public {
			t.Errorf("%s: exists %t, open %t, shown as open %t", name, ok, public, shown)
		}
		return public
	}
	set := func(service string, public bool) {
		t.Helper()
		v, _ := w.at(service)
		if err := w.svc.PublishService(ctx, v.ID, public); err != nil {
			t.Fatal(err)
		}
	}
	if open("demo") {
		t.Error("open without being asked to")
	}
	worker, _ := w.at("worker")
	if err := w.svc.PublishService(ctx, worker.ID, true); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("a service without an address: %v", err)
	}
	if err := w.svc.PublishService(ctx, "nope", true); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("no such service: %v", err)
	}
	set("web", true)
	if !open("demo") {
		t.Fatal("not open")
	}

	// It stays so over deployments, another name and a restart.
	if d := w.deploy(core.DeployRequest{Address: "shop"}); d.State != core.DeployLive || !strings.Contains(w.log(d.ID), "open to everyone") {
		t.Errorf("%s:\n%s", d.State, w.log(d.ID))
	}
	w.svc.Close()
	w.start()
	if !open("shop") {
		t.Error("closed by a new name or a restart")
	}
	set("web", false)
	if open("shop") {
		t.Error("not closed")
	}

	// A commit that leads the address to another service does not open that.
	set("web", true)
	w.commit(map[string]string{DeclarationFile: `{"version":1,"cluster":{"services":{"web":{},"admin":{"public":true}}}}`}, "admin")
	d = w.up("proj1")
	if admin, _ := w.at("admin"); d.State != core.DeployLive || admin.URL != "https://shop.preview.example" {
		t.Fatalf("%s: %+v", d.State, admin)
	}
	if open("shop") || !strings.Contains(w.log(d.ID), "needs a login again") {
		t.Errorf("another service was opened:\n%s", w.log(d.ID))
	}
	// Nor does one that is removed come back open.
	set("admin", true)
	admin, _ := w.at("admin")
	if err := w.svc.RemoveService(ctx, admin.ID); err != nil {
		t.Fatal(err)
	}
	if w.up("proj1"); open("shop") {
		t.Error("open again after it was removed")
	}

	// Another project that gets the name starts closed.
	set("admin", true)
	delete(w.projects.projects, "proj1")
	w.deploy(core.DeployRequest{ProjectID: "proj2", Address: "shop"})
	if a, _ := w.svc.App("shop"); a.ProjectID != "proj2" || a.Public {
		t.Errorf("shop: %+v", a)
	}
}

func TestTunnel(t *testing.T) {
	ctx := context.Background()
	w := newSSHWorld(t)
	m := w.pinned(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()
	echo := func() error {
		c, err := w.rem.dial(ctx, m, ln.Addr().String())
		if err != nil {
			return err
		}
		defer c.Close()
		if _, err := io.WriteString(c, "hello"); err != nil {
			return err
		}
		b := make([]byte, 5)
		_, err = io.ReadFull(c, b)
		if err == nil && string(b) != "hello" {
			t.Errorf("got %q", b)
		}
		return err
	}
	_, before := w.srv.counts()
	for range 5 {
		if err := echo(); err != nil {
			t.Fatal(err)
		}
	}
	if _, after := w.srv.counts(); after != before+1 {
		t.Errorf("%d logins for five connections", after-before)
	}
	// A connection that was cut is replaced.
	w.rem.tun.mu.Lock()
	w.rem.tun.clients[m.ID].Close()
	w.rem.tun.mu.Unlock()
	if err := echo(); err != nil {
		t.Errorf("after a cut: %v", err)
	}
	// The service is down; the machine is not.
	ln.Close()
	if _, err := w.rem.dial(ctx, m, ln.Addr().String()); err == nil || errors.Is(err, errConn) {
		t.Errorf("nothing listens: %v", err)
	}
	w.rem.tun.drop(m.ID, nil)
	w.srv.rotateHostKey()
	if err := echo(); !errors.Is(err, ErrHostKeyChanged) {
		t.Errorf("another host key: %v", err)
	}
	w.rem.close()
	if err := echo(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("after close: %v", err)
	}
}
