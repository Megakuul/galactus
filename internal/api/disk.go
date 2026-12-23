package api

import (
	"context"
	"net/http"

	"github.com/megakuul/galactus/internal/core"
)

func (s *Server) getDisk(w http.ResponseWriter, r *http.Request) {
	if s.deps.Disk == nil {
		missing(w, "watching the disk")
		return
	}
	st, err := s.deps.Disk.Status(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// putDisk changes the limits that are named and keeps the others.
func (s *Server) putDisk(w http.ResponseWriter, r *http.Request) {
	if s.deps.Disk == nil {
		missing(w, "watching the disk")
		return
	}
	st, err := s.deps.Disk.Status(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	in := st.Settings
	if !readJSON(w, r, &in, false) {
		return
	}
	if err := s.deps.Disk.Configure(r.Context(), in); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.getDisk(w, r)
}

// getDiskUsage answers at once with the last measurement; "measuring" says
// that a newer one is on its way.
func (s *Server) getDiskUsage(w http.ResponseWriter, r *http.Request) {
	if s.deps.Disk == nil {
		missing(w, "watching the disk")
		return
	}
	u, err := s.deps.Disk.Usage(r.Context(), r.URL.Query().Get("refresh") == "1")
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

// cacheCleaner is the part of *session.Manager that deletes caches.
type cacheCleaner interface {
	CleanCaches(ctx context.Context) (core.CacheCleanup, error)
}

// cleanDisk deletes the caches nobody is using and answers when it is done.
func (s *Server) cleanDisk(w http.ResponseWriter, r *http.Request) {
	c, ok := s.deps.Sessions.(cacheCleaner)
	if !ok {
		missing(w, "deleting caches")
		return
	}
	out, err := c.CleanCaches(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
