package api

import "net/http"

// serverStatus answers GET /server: how the machine galactusd runs on is
// doing. It names disks and the system's version, so it is not for everybody.
func (s *Server) serverStatus(w http.ResponseWriter, r *http.Request) {
	if s.deps.Server == nil {
		missing(w, "watching the server")
		return
	}
	st, err := s.deps.Server.Status(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}
