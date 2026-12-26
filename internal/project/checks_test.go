package project

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func applying(list []core.ProjectCheck) string {
	var out []string
	for _, c := range list {
		if c.Applies {
			out = append(out, c.Name+"="+c.Run)
		}
	}
	return strings.Join(out, "; ")
}

// The checks for all projects come from the console and the global
// configuration, and a project's commit says what is different for it.
func TestPlanDelivery(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.GlobalConfigRepo = "me/defaults" })
	ctx := context.Background()
	e.remote("me/defaults", "main", map[string]string{
		"galactus.json": `{"include": [], "checks": {"go-test": {"if": "go.mod", "run": "go test ./..."}, "build": {"if": "flake.nix", "run": "nix build"}}}`,
	})
	e.svc.ConsoleChecks = func() []core.DeliveryCheck {
		return []core.DeliveryCheck{{Name: "go-test", Run: "old"}, {Name: "web", Run: "npm test", If: "web/package.json"}}
	}
	e.remote("acme/app", "main", map[string]string{"go.mod": "module app\n", "web/package.json": "{}"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	dir, _, err := e.svc.Checkout(ctx, p.ID, "sess0001")
	if err != nil {
		t.Fatal(err)
	}
	if plan, err := e.svc.PlanDelivery(ctx, p.ID, "sess0001"); err != nil || !plan.Nothing {
		t.Fatalf("nothing to deliver: %+v, %v", plan, err)
	}
	head := commitIn(t, dir, "Work", map[string]string{"a.txt": "a\n"})
	plan, err := e.svc.PlanDelivery(ctx, p.ID, "sess0001")
	if err != nil || plan.Nothing || plan.Commit != head || plan.Uncommitted != 0 || len(plan.Changed) != 0 || applying(plan.Checks) != "go-test=go test ./...; web=npm test" {
		t.Fatalf("%+v, %v", plan, err)
	}
	commitIn(t, dir, "Own checks", map[string]string{"galactus.json": `{"version": 1, "checks": {"go-test": {"run": "just test"}, "web": false}}`})
	plan, err = e.svc.PlanDelivery(ctx, p.ID, "sess0001")
	if err != nil || applying(plan.Checks) != "go-test=just test" || strings.Join(plan.Changed, "; ") != `go-test runs "just test" instead of "go test ./..."; web is switched off` {
		t.Fatalf("%+v, %v", plan, err)
	}
	if list, err := e.svc.Checks(ctx, p.ID); err != nil || applying(list) != "go-test=go test ./...; web=npm test" {
		t.Errorf("the default branch: %+v, %v", list, err)
	}
	old := gitT(t, dir, "rev-parse", "HEAD~1")
	if plan, err = e.svc.PlanDeploy(ctx, p.ID, "sess0001", ""); err != nil || plan.Elsewhere || plan.Nothing || applying(plan.Checks) != "go-test=just test" {
		t.Fatalf("deploying the tip: %+v, %v", plan, err)
	}
	if plan, err = e.svc.PlanDeploy(ctx, p.ID, "sess0001", old); err != nil || !plan.Elsewhere || plan.Nothing || plan.Commit != old || applying(plan.Checks) != "go-test=go test ./...; web=npm test" {
		t.Fatalf("deploying another commit: %+v, %v", plan, err)
	}
	if plan, err = e.svc.PlanDeploy(ctx, p.ID, "sess0001", "main"); err != nil || !plan.Nothing {
		t.Fatalf("deploying what was delivered: %+v, %v", plan, err)
	}
	commitIn(t, dir, "Broken", map[string]string{"galactus.json": `{"checks": {"x": {}}}`})
	if _, err = e.svc.PlanDelivery(ctx, p.ID, "sess0001"); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "galactus.json") {
		t.Fatal(err)
	}
	commitIn(t, dir, "Repaired", map[string]string{"galactus.json": `{}`})
	// Found before anything runs, not after it.
	e.commitTo("acme/app", "main", map[string]string{"c.txt": "c\n"})
	if _, err = e.svc.PlanDelivery(ctx, p.ID, "sess0001"); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("a default branch that moved: %v", err)
	}
}

// Work is not delivered unchecked because the checks cannot be read.
func TestChecksUnreadable(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.GlobalConfigRepo = "me/defaults" })
	e.remote("me/defaults", "main", map[string]string{"galactus.json": `{"checks": {"a": {"run": ""}}}`})
	if _, err := e.svc.SharedChecks(context.Background()); err == nil || !strings.Contains(err.Error(), "me/defaults") {
		t.Fatal(err)
	}
}
