package api

import (
	"context"
	"net/http"

	"github.com/megakuul/galactus/internal/core"
)

// Checks backs /settings/checks and GET /projects/{id}/checks: what has to pass
// before work is delivered.
type Checks struct {
	// Console are the checks for all projects written in the console.
	Console    func() []core.DeliveryCheck
	SetConsole func([]core.DeliveryCheck) error
	// Shared adds those of the global configuration repository, Repo ("" for
	// none), which go before.
	Shared func(ctx context.Context) ([]core.DeliveryCheck, error)
	Repo   func() string
	// Outdated says that the repository cannot be read now and an earlier copy
	// is in use, "" otherwise.
	Outdated func() string
	// Project are the checks of a project as its default branch has them.
	Project func(ctx context.Context, projectID string) ([]core.ProjectCheck, error)
}

type checksView struct {
	Checks     []core.DeliveryCheck `json:"checks"`
	Repository string               `json:"repository,omitempty"`
	// InForce is what applies with the repository's.
	InForce []core.DeliveryCheck `json:"in_force"`
	// Problem is why nothing can be delivered until it is repaired.
	Problem string `json:"problem,omitempty"`
	// Outdated: the repository's checks are those of an earlier copy.
	Outdated string `json:"outdated,omitempty"`
}

func (s *Server) getChecks(w http.ResponseWriter, r *http.Request) {
	c := s.deps.Checks
	if c == nil {
		missing(w, "checks before a delivery")
		return
	}
	v := checksView{Checks: c.Console()}
	if c.Repo != nil {
		v.Repository = c.Repo()
	}
	all, err := c.Shared(r.Context())
	if err != nil {
		v.Problem = err.Error()
	}
	if c.Outdated != nil {
		v.Outdated = c.Outdated()
	}
	v.InForce = append([]core.DeliveryCheck{}, all...)
	if v.Checks == nil {
		v.Checks = []core.DeliveryCheck{}
	}
	writeJSON(w, http.StatusOK, v)
}

// putChecks replaces the checks written in the console.
func (s *Server) putChecks(w http.ResponseWriter, r *http.Request) {
	if s.deps.Checks == nil {
		missing(w, "checks before a delivery")
		return
	}
	if err := s.forAll(r); err != nil {
		s.writeErr(w, r, err)
		return
	}
	var in struct {
		Checks []core.DeliveryCheck `json:"checks"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	list, err := core.ValidChecks(in.Checks)
	if err == nil {
		err = s.deps.Checks.SetConsole(list)
	}
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.getChecks(w, r)
}

func (s *Server) projectChecks(w http.ResponseWriter, r *http.Request) {
	if s.deps.Checks == nil {
		missing(w, "checks before a delivery")
		return
	}
	list, err := s.deps.Checks.Project(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"checks": append([]core.ProjectCheck{}, list...)})
}
