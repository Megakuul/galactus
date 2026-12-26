package main

import (
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

func demoChecks() []core.DeliveryCheck {
	return []core.DeliveryCheck{{Name: "build", Run: "nix build", If: "flake.nix"}, {Name: "go-test", Run: "go test ./...", If: "go.mod"}, {Name: "web", Run: "npm ci && npm test", If: "package.json"}}
}

func (s *server) checkRoutes(api func(string, func(*http.Request) (any, error))) {
	rules := map[string]any{"text": "British spelling in all texts.\nSmall commits, one thing each.\nNo new dependency without asking me.", "repository": "", "repository_fixed": false, "max_bytes": 32 << 10}
	api("GET /settings/rules", func(*http.Request) (any, error) { return maps.Clone(rules), nil })
	api("PUT /settings/rules", func(r *http.Request) (any, error) {
		var in struct{ Text, Repository *string }
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.Repository != nil {
			if *in.Repository != "" && !strings.Contains(*in.Repository, "/") {
				return nil, fmt.Errorf("%w: %q is not a repository; write owner/name", core.ErrInvalid, *in.Repository)
			}
			rules["repository"] = *in.Repository
		}
		if in.Text != nil {
			rules["text"] = *in.Text
		}
		return maps.Clone(rules), nil
	})
	view := func() any {
		return map[string]any{"checks": append([]core.DeliveryCheck{}, s.checks...), "in_force": append([]core.DeliveryCheck{}, s.checks...)}
	}
	api("GET /settings/checks", func(*http.Request) (any, error) { return view(), nil })
	api("PUT /settings/checks", func(r *http.Request) (any, error) {
		var in struct {
			Checks []core.DeliveryCheck `json:"checks"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		list, err := core.ValidChecks(in.Checks)
		if err != nil {
			return nil, err
		}
		s.checks = list
		return view(), nil
	})
	api("GET /projects/{id}/checks", func(r *http.Request) (any, error) {
		if s.projects[r.PathValue("id")] == nil {
			return nil, notFound("project")
		}
		list, err := core.MergeChecks(s.checks, []byte(`{"build": false, "go-test": {"run": "just test"}, "lint": {"run": "golangci-lint run"}}`),
			func(f string) (bool, error) { return f != "package.json", nil })
		return map[string]any{"checks": list}, err
	})
}
