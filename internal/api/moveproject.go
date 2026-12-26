package api

import (
	"errors"
	"mime"
	"net/http"
	"strings"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

// exportLook says what the file of a project would have, and what not.
func (s *Server) exportLook(w http.ResponseWriter, r *http.Request) {
	if s.deps.ExportLook == nil {
		missing(w, "exporting a project")
		return
	}
	look, err := s.deps.ExportLook(r.Context(), r.PathValue("id"), currentUser(r).Can(access.ManageInstance))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, look)
}

// exportProject sends the project as a file.
func (s *Server) exportProject(w http.ResponseWriter, r *http.Request) {
	if s.deps.ExportProject == nil {
		missing(w, "exporting a project")
		return
	}
	id := r.PathValue("id")
	name, write, done, err := s.deps.ExportProject(r.Context(), id, currentUser(r).Can(access.ManageInstance))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	defer done()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("X-Content-Type-Options", "nosniff")
	s.log.Info("api: project exported", "project", id, "by", currentUser(r).ID)
	if err := write(w); err != nil {
		s.log.Warn("api: an export broke off", "project", id, "err", err)
		// Otherwise the browser would take half a file for a whole one.
		panic(http.ErrAbortHandler)
	}
}

// importProject makes a new project from such a file, which is the body.
func (s *Server) importProject(w http.ResponseWriter, r *http.Request) {
	if s.deps.ImportProject == nil {
		missing(w, "importing a project")
		return
	}
	// Not a type a form could send, see readJSON.
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/octet-stream" {
		httpError(w, http.StatusUnsupportedMediaType, "the body must be the file, as application/octet-stream")
		return
	}
	q := r.URL.Query()
	in := core.ImportProject{Name: q.Get("name"), Link: truthy(q.Get("link")), Start: truthy(q.Get("start"))}
	if in.Link && !currentUser(r).Everything() {
		s.writeErr(w, r, errExistingRepo)
		return
	}
	if a := q.Get("accounts"); a != "" {
		in.Accounts = strings.Split(a, ",")
	}
	for _, id := range in.Accounts {
		if !s.allow(w, r, access.Account, id, access.Use) {
			return
		}
	}
	ctx := r.Context()
	if len(in.Accounts) > 0 {
		ctx = core.WithAccountFilter(ctx, core.Project{Isolated: true, Accounts: in.Accounts}.AllowsAccount)
	}
	out, err := s.deps.ImportProject(ctx, r.Body, in)
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		httpError(w, http.StatusRequestEntityTooLarge, "the file is too large")
		return
	}
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.log.Info("api: project imported", "project", out.Project.ID, "by", currentUser(r).ID)
	s.own(r, access.Project, out.Project.ID)
	writeJSON(w, http.StatusOK, struct {
		core.ProjectImported
		Project projectView `json:"project"`
	}{out, s.withIcon(r.Context(), out.Project)})
}
