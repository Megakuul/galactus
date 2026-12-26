package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestOwnDomains(t *testing.T) {
	ctx := context.Background()
	w := newAddressWorld(t)
	has := func(when string, own ...string) {
		t.Helper()
		web, _ := w.at("web")
		if !slices.Equal(web.Spec.Domains, own) || !slices.Equal(web.OwnDomains, own) || web.URL != "https://demo.preview.example" {
			t.Errorf("%s: domains %q, own %q, at %q; want %q", when, web.Spec.Domains, web.OwnDomains, web.URL, own)
		}
		if worker, _ := w.at("worker"); len(worker.Spec.Domains)+len(worker.OwnDomains) != 0 {
			t.Errorf("%s: the worker has %q", when, worker.Spec.Domains)
		}
	}

	w.up("proj1")
	has("without any")
	d := w.deploy(core.DeployRequest{Domains: []string{"shop.example.org", "www.example.org", "shop.example.org"}})
	if d.State != core.DeployLive || !strings.Contains(w.log(d.ID), "web also answers at shop.example.org, www.example.org, for everyone") {
		t.Fatalf("%s: %s\n%s", d.State, d.Error, w.log(d.ID))
	}
	has("given", "shop.example.org", "www.example.org")

	// Whoever deploys next keeps them, also after a restart.
	w.svc.Close()
	w.start()
	w.commit(map[string]string{DeclarationFile: publicDecl, "x": "1"}, "next")
	w.up("proj1")
	has("deployed again", "shop.example.org", "www.example.org")

	for _, bad := range []string{"shop", "Shop.example.org", "10.0.0.1", "*.example.org", "a.preview.example", "preview.example", "galactus.example"} {
		if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: "main", Domains: []string{bad}}); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("domain %q: %v", bad, err)
		}
	}
	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj2", Cluster: "main", Domains: []string{"shop.example.org"}}); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "another project") {
		t.Errorf("a domain of another project: %v", err)
	}
	c, err := w.svc.SetClusterDomain(ctx, w.view().ID, "apps.example.org")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: "main", Domains: []string{"x.apps.example.org"}}); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "as the project's address when you deploy") {
		t.Errorf("a name under the cluster's domain: %v", err)
	}
	if _, err := w.svc.SetClusterDomain(ctx, c.ID, ""); err != nil {
		t.Fatal(err)
	}
	has("after refusals", "shop.example.org", "www.example.org")

	// They are not part of a version: going back to one from before changes nothing.
	w.deploy(core.DeployRequest{Domains: []string{"new.example.org"}})
	has("replaced", "new.example.org")
	back, err := w.svc.Rollback(ctx, "proj1", w.view().ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if d := w.wait(back.ID); d.State != core.DeployRolledBack {
		t.Fatalf("rollback: %s: %s", d.State, d.Error)
	}
	has("rolled back", "new.example.org")

	w.deploy(core.DeployRequest{Domains: []string{}})
	has("taken away")
	w.svc.Close()
	w.start()
	has("taken away, restarted")
}

func TestOwnDomainsBeforeDeclaration(t *testing.T) {
	ctx := context.Background()
	w := newAddressWorld(t)
	w.commit(map[string]string{DeclarationFile: `{"version": 1}`}, "empty")
	var u *core.UndeclaredError
	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: "main", Domains: []string{"shop"}}); err == nil || errors.As(err, &u) {
		t.Errorf("a bad domain is the user's to correct, not an agent's: %v", err)
	}
	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: "main", Domains: []string{"shop.example.org"}}); !errors.As(err, &u) {
		t.Fatal(err)
	}
	// What the session deploys later has the domain the user gave.
	w.commit(map[string]string{DeclarationFile: publicDecl}, "declared")
	w.up("proj1")
	if web, _ := w.at("web"); !slices.Equal(web.Spec.Domains, []string{"shop.example.org"}) {
		t.Errorf("domains %q", web.Spec.Domains)
	}
	// Nothing in it answers requests.
	w.commit(map[string]string{DeclarationFile: `{"version":1,"cluster":{"services":{"worker":{}}}}`}, "worker")
	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: "main", Domains: []string{"shop.example.org"}}); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), `"public": true`) {
		t.Errorf("no public service: %v", err)
	}
}

func TestWithDomains(t *testing.T) {
	specs := map[string]core.ClusterServiceSpec{"web": {Domains: []string{"a.example.org"}}, "api": {Public: true, Domains: []string{"api.example.org"}}}
	out, ok := withDomains(specs, []string{"a.example.org", "b.example.org"})
	if !ok || !slices.Equal(out["api"].Domains, []string{"api.example.org", "b.example.org"}) || !slices.Equal(out["web"].Domains, []string{"a.example.org"}) {
		t.Errorf("%t: %v", ok, out)
	}
	if len(specs["api"].Domains) != 1 {
		t.Error("the declaration was changed")
	}
}
