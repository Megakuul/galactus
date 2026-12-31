package api

import (
	"context"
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
	st.Rounds = keep(st.Rounds, func(i core.AutoIdea) bool { return sees(i.ProjectID) })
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

// ideaFinisher is what *inbox.Inbox has beyond core.Inbox.
type ideaFinisher interface {
	FinishIdea(ctx context.Context, ideaID string, done bool) error
}

func (s *Server) finishIdea(w http.ResponseWriter, r *http.Request) {
	in, ok := s.deps.Inbox.(ideaFinisher)
	if !ok {
		missing(w, "marking ideas as done")
		return
	}
	var body struct {
		Done *bool `json:"done"`
	}
	if !readJSON(w, r, &body, false) {
		return
	}
	if body.Done == nil {
		httpError(w, http.StatusBadRequest, "done is required")
		return
	}
	id := r.PathValue("id")
	if err := in.FinishIdea(r.Context(), id, *body.Done); err != nil {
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
