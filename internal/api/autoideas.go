package api

import (
	"net/http"

	"github.com/megakuul/galactus/internal/core"
)

func (s *Server) autoIdeas(w http.ResponseWriter) core.AutoIdeas {
	if s.deps.AutoIdeas == nil {
		missing(w, "starting ideas automatically")
	}
	return s.deps.AutoIdeas
}

func (s *Server) writeAutoIdeas(w http.ResponseWriter, r *http.Request, a core.AutoIdeas) {
	st, err := a.Status(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	sees := s.sees(r)
	st.Ideas = keep(st.Ideas, func(i core.AutoIdea) bool { return sees(i.ProjectID) })
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) getAutoIdeas(w http.ResponseWriter, r *http.Request) {
	if a := s.autoIdeas(w); a != nil {
		s.writeAutoIdeas(w, r, a)
	}
}

// putAutoIdeas changes the settings that are named and keeps the others.
func (s *Server) putAutoIdeas(w http.ResponseWriter, r *http.Request) {
	a := s.autoIdeas(w)
	if a == nil {
		return
	}
	st, err := a.Status(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	in := st.Settings
	if !readJSON(w, r, &in, false) {
		return
	}
	if err := a.Configure(r.Context(), in); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.writeAutoIdeas(w, r, a)
}

func (s *Server) holdIdea(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Hold *bool `json:"hold"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.Hold == nil {
		httpError(w, http.StatusBadRequest, "hold is required")
		return
	}
	id := r.PathValue("id")
	if err := s.deps.Inbox.HoldIdea(r.Context(), id, *in.Hold); err != nil {
		s.writeErr(w, r, err)
		return
	}
	idea, err := s.deps.Inbox.GetIdea(r.Context(), id)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, idea)
}
