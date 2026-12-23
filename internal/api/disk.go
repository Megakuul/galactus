package api

import (
	"net/http"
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
