package api

import (
	"context"
	"net/http"

	"github.com/megakuul/galactus/internal/core"
)

// resyncer is the part of *session.Manager that has a session check
// everything ever asked for in a project.
type resyncer interface {
	Resync(ctx context.Context, projectID string) (s core.Session, started bool, err error)
}

func (s *Server) resyncProject(w http.ResponseWriter, r *http.Request) {
	if err := s.sandboxed(currentUser(r)); err != nil {
		s.writeErr(w, r, err)
		return
	}
	m, ok := s.deps.Sessions.(resyncer)
	if !ok {
		missing(w, "checking all requirements")
		return
	}
	sess, started, err := m.Resync(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if started {
		s.bind(r, sess.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": sess, "started": started})
}
