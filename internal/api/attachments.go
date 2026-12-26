package api

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/core"
)

// Files are uploaded one by one, before the text they belong to, and named
// in the request that sends it: by the ID POST /attachments gave, which only
// the user who uploaded it can use, or as "idea:<idea>/<name>" for a file an
// idea has already.

const ideaFilePrefix = "idea:"

func (s *Server) addAttachment(w http.ResponseWriter, r *http.Request) {
	if s.deps.Attachments == nil {
		missing(w, "attaching files")
		return
	}
	var id string
	var kept core.Attachment
	_, _, ok := s.readUpload(w, r, func(name string, src io.Reader) (err error) {
		id, kept, err = s.deps.Attachments.Stage(currentUser(r).ID, name, src)
		return err
	})
	if ok {
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "name": kept.Name, "size": kept.Size})
	}
}

func (s *Server) discardAttachment(w http.ResponseWriter, r *http.Request) {
	if s.deps.Attachments == nil {
		missing(w, "attaching files")
		return
	}
	if err := s.deps.Attachments.Discard(currentUser(r).ID, r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// takeFiles resolves the files a request names. ok is false when it answered.
func (s *Server) takeFiles(w http.ResponseWriter, r *http.Request, refs []string) (files []core.InFile, ok bool) {
	if len(refs) == 0 {
		return nil, true
	}
	if s.deps.Attachments == nil {
		missing(w, "attaching files")
		return nil, false
	}
	if !s.fewFiles(w, len(refs)) {
		return nil, false
	}
	for _, ref := range refs {
		f, err := s.takeFile(r, ref)
		if err != nil {
			s.writeErr(w, r, err)
			return nil, false
		}
		files = append(files, f)
	}
	return files, true
}

// fewFiles is false when it answered that n files are too many.
func (s *Server) fewFiles(w http.ResponseWriter, n int) bool {
	if n > attach.MaxFiles {
		httpError(w, http.StatusBadRequest, fmt.Sprintf("at most %d files can be attached at once", attach.MaxFiles))
	}
	return n <= attach.MaxFiles
}

func (s *Server) takeFile(r *http.Request, ref string) (core.InFile, error) {
	u := currentUser(r)
	rest, ofIdea := strings.CutPrefix(ref, ideaFilePrefix)
	if !ofIdea {
		return s.deps.Attachments.Staged(u.ID, ref)
	}
	id, name, _ := strings.Cut(rest, "/")
	idea, err := s.deps.Inbox.GetIdea(r.Context(), id)
	if err != nil || s.projectLevel(r.Context(), u, idea.ProjectID) < access.Read {
		return core.InFile{}, errHidden
	}
	return s.deps.Attachments.IdeaFile(idea.ID, name)
}

func (s *Server) ideaFile(w http.ResponseWriter, r *http.Request) {
	if s.deps.Attachments == nil {
		missing(w, "attached files")
		return
	}
	f, err := s.deps.Attachments.IdeaFile(r.PathValue("id"), r.PathValue("name"))
	s.sendFile(w, r, f, err)
}

func (s *Server) questionImage(w http.ResponseWriter, r *http.Request) {
	if s.deps.Attachments == nil {
		missing(w, "attached files")
		return
	}
	f, err := s.deps.Attachments.QuestionImage(r.PathValue("id"), r.PathValue("name"))
	s.sendFile(w, r, f, err)
}

// sendFile sends an attached file back. Users upload what they like, so like
// an artifact it is never of a type a browser would interpret; the console
// makes a picture of it itself.
func (s *Server) sendFile(w http.ResponseWriter, r *http.Request, f core.InFile, err error) {
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	src, err := f.Open()
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	defer src.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", "attachment")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("X-Content-Type-Options", "nosniff")
	if rs, ok := src.(io.ReadSeeker); ok {
		http.ServeContent(w, r, "", time.Time{}, rs)
		return
	}
	_, _ = io.Copy(w, src)
}
