package api

import (
	"context"
	"net/http"

	"github.com/megakuul/galactus/internal/core"
)

// cleaner is the part of *session.Manager that closes finished sessions.
type cleaner interface {
	CleanupStatus(ctx context.Context) (core.CleanupStatus, error)
	ConfigureCleanup(ctx context.Context, s core.CleanupSettings) error
}

func (s *Server) cleaner(w http.ResponseWriter) cleaner {
	c, ok := s.deps.Sessions.(cleaner)
	if !ok {
		missing(w, "closing finished sessions automatically")
		return nil
	}
	return c
}

func (s *Server) writeCleanup(w http.ResponseWriter, r *http.Request, c cleaner) {
	st, err := c.CleanupStatus(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	sees := s.sees(r)
	st.Sessions = keep(st.Sessions, func(x core.CleanupSession) bool { return sees(x.ProjectID) })
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) getCleanup(w http.ResponseWriter, r *http.Request) {
	if c := s.cleaner(w); c != nil {
		s.writeCleanup(w, r, c)
	}
}

// putCleanup changes the settings that are named and keeps the others.
func (s *Server) putCleanup(w http.ResponseWriter, r *http.Request) {
	c := s.cleaner(w)
	if c == nil {
		return
	}
	st, err := c.CleanupStatus(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	in := st.Settings
	if !readJSON(w, r, &in, false) {
		return
	}
	if err := c.ConfigureCleanup(r.Context(), in); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.writeCleanup(w, r, c)
}
