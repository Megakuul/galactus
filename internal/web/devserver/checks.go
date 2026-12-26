package devserver

import (
	"net/http"

	"github.com/megakuul/galactus/internal/core"
)

func demoChecks() []core.DeliveryCheck {
	return []core.DeliveryCheck{{Name: "build", Run: "nix build", If: "flake.nix"}, {Name: "go-test", Run: "go test ./...", If: "go.mod"}, {Name: "web", Run: "npm ci && npm test", If: "package.json"}}
}

func (s *server) checkRoutes(api func(string, func(*http.Request) (any, error))) {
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
