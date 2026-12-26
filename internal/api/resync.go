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

// memoryWriter is the part that has a session write the project memory files
// a project lacks.
type memoryWriter interface {
	WriteMemory(ctx context.Context, projectID string) (s core.Session, started bool, err error)
}

func (s *Server) resyncProject(w http.ResponseWriter, r *http.Request) {
	m, _ := s.deps.Sessions.(resyncer)
	if m == nil {
		s.startOwn(w, r, "checking all requirements", nil)
		return
	}
	s.startOwn(w, r, "", m.Resync)
}

func (s *Server) writeProjectMemory(w http.ResponseWriter, r *http.Request) {
	m, _ := s.deps.Sessions.(memoryWriter)
	if m == nil {
		s.startOwn(w, r, "writing the project memory", nil)
		return
	}
	s.startOwn(w, r, "", m.WriteMemory)
}

// startOwn answers a click that starts a session with a task of Galactus's
// own, one per project at a time. A nil start is not available: lacking says
// what.
func (s *Server) startOwn(w http.ResponseWriter, r *http.Request, lacking string, start func(context.Context, string) (core.Session, bool, error)) {
	if err := s.sandboxed(currentUser(r)); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if start == nil {
		missing(w, lacking)
		return
	}
	sess, started, err := start(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if started {
		s.bind(r, sess.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": sess, "started": started})
}
