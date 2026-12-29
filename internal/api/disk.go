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
	if s.deps.DiskRoom == nil {
		missing(w, "measuring the disk")
		return
	}
	u, err := s.deps.DiskRoom.Usage(r.Context(), r.URL.Query().Get("refresh") == "1")
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

// diskWork answers with what is being done after do has begun something.
func (s *Server) diskWork(w http.ResponseWriter, r *http.Request, do func() error) {
	if s.deps.DiskRoom == nil {
		missing(w, "making room on the disk")
		return
	}
	if err := do(); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.deps.DiskRoom.Work())
}

func (s *Server) getDiskWork(w http.ResponseWriter, r *http.Request) {
	s.diskWork(w, r, func() error { return nil })
}

func (s *Server) moveOnDisk(w http.ResponseWriter, r *http.Request) {
	var in core.DiskMove
	if readJSON(w, r, &in, false) {
		s.diskWork(w, r, func() error { return s.deps.DiskRoom.Move(r.Context(), in) })
	}
}

func (s *Server) freeDisk(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Disk string `json:"disk"`
	}
	if readJSON(w, r, &in, false) {
		s.diskWork(w, r, func() error { return s.deps.DiskRoom.Free(r.Context(), in.Disk) })
	}
}

// getSessionFiles says what removeSessionFiles would give and take.
func (s *Server) getSessionFiles(w http.ResponseWriter, r *http.Request) {
	if s.deps.DiskRoom == nil {
		missing(w, "making room on the disk")
		return
	}
	f, err := s.deps.DiskRoom.Files(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, f)
}

func (s *Server) removeSessionFiles(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Discard bool `json:"discard"`
	}
	if readJSON(w, r, &in, false) {
		s.diskWork(w, r, func() error { return s.deps.DiskRoom.Remove(r.Context(), r.PathValue("id"), in.Discard) })
	}
}

// roomMaker is the part of *session.Manager that makes room in one session.
type roomMaker interface {
	SessionRoom(ctx context.Context, sessionID string) (core.SessionRoom, error)
	StorageDo(ctx context.Context, sessionID string, what core.StorageAction) (freed int64, err error)
}

// getSessionRoom says what each of makeSessionRoom's actions would free.
func (s *Server) getSessionRoom(w http.ResponseWriter, r *http.Request) {
	m, ok := s.deps.Sessions.(roomMaker)
	if !ok {
		missing(w, "making room in a session")
		return
	}
	out, err := m.SessionRoom(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) makeSessionRoom(w http.ResponseWriter, r *http.Request) {
	m, ok := s.deps.Sessions.(roomMaker)
	if !ok {
		missing(w, "making room in a session")
		return
	}
	var in struct {
		Action core.StorageAction `json:"action"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	n, err := m.StorageDo(r.Context(), r.PathValue("id"), in.Action)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if s.deps.DiskRoom != nil {
		_, _ = s.deps.DiskRoom.Usage(r.Context(), true) // measured again for the list
	}
	writeJSON(w, http.StatusOK, core.CacheCleanup{FreedBytes: n})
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
