package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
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

// uploadPatience is how long an upload may bring nothing before its request
// ends. The browser goes on with another one.
const uploadPatience = 45 * time.Second

// fileChecker is what refuses a file before it is sent: a session or a chat
// that has no room for it.
type fileChecker interface {
	CheckFile(ctx context.Context, sessionID, name string, size int64) error
	CheckChatFile(ctx context.Context, projectID, name string, size int64) error
}

// beginUpload takes a file's name and size, or refuses it for good. What it is
// for may be named, so that a full session or chat says so now.
func (s *Server) beginUpload(w http.ResponseWriter, r *http.Request) {
	if s.deps.Attachments == nil {
		missing(w, "attaching files")
		return
	}
	var in struct {
		Name    string `json:"name"`
		Size    *int64 `json:"size"`
		Session string `json:"session"`
		Chat    string `json:"chat"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if !validFileName(in.Name) || in.Size == nil {
		httpError(w, http.StatusBadRequest, "name (a plain file name) and size are required")
		return
	}
	u := currentUser(r)
	err := attach.CheckSize(in.Name, *in.Size)
	if fc, ok := s.deps.Sessions.(fileChecker); ok && err == nil {
		switch {
		case in.Session != "":
			if s.sessionLevel(r.Context(), u, in.Session) < access.Use {
				err = errHidden
				break
			}
			err = fc.CheckFile(r.Context(), in.Session, in.Name, *in.Size)
		case in.Chat != "":
			if s.projectLevel(r.Context(), u, in.Chat) < access.Use {
				err = errHidden
				break
			}
			err = fc.CheckChatFile(r.Context(), in.Chat, in.Name, *in.Size)
		}
	}
	var up attach.Upload
	if err == nil {
		up, err = s.deps.Attachments.Begin(u.ID, in.Name, *in.Size)
	}
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, up)
}

func (s *Server) uploadState(w http.ResponseWriter, r *http.Request) {
	if s.deps.Attachments == nil {
		missing(w, "attaching files")
		return
	}
	up, err := s.deps.Attachments.Uploading(currentUser(r).ID, r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, up)
}

// patientReader lets each read take uploadPatience.
type patientReader struct {
	io.Reader
	rc *http.ResponseController
}

func (p patientReader) Read(b []byte) (int, error) {
	_ = p.rc.SetReadDeadline(time.Now().Add(uploadPatience))
	return p.Reader.Read(b)
}

// continueUpload takes the piece of a file that begins at ?offset=.
func (s *Server) continueUpload(w http.ResponseWriter, r *http.Request) {
	if s.deps.Attachments == nil {
		missing(w, "attaching files")
		return
	}
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || offset < 0 {
		httpError(w, http.StatusBadRequest, "offset is required")
		return
	}
	rc := http.NewResponseController(w)
	defer rc.SetReadDeadline(time.Time{})
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	body := &countingReader{r: stoppable{ctx, patientReader{r.Body, rc}}}
	up, err := s.deps.Attachments.Append(currentUser(r).ID, r.PathValue("id"), offset, body, func() {
		cancel()
		_ = rc.SetReadDeadline(time.Now())
	})
	var at *attach.OffsetError
	var tooBig *http.MaxBytesError
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, up)
	case errors.As(err, &at):
		writeJSON(w, http.StatusConflict, struct {
			Error string `json:"error"`
			attach.Upload
		}{err.Error(), at.Upload})
	case errors.As(err, &tooBig):
		httpError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("one request takes at most %s of a file", attach.MB(maxUploadBody)))
	case body.err != nil && !s.stopping.Load():
		// The connection broke. What arrived is kept.
		httpError(w, http.StatusRequestTimeout, "the connection was interrupted")
	default:
		s.writeErr(w, r, err)
	}
}

// stoppable ends a reader with its context: a deadline alone would be moved by
// the next read.
type stoppable struct {
	ctx context.Context
	io.Reader
}

func (s stoppable) Read(b []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	return s.Reader.Read(b)
}

// addUploadedFile hands a complete upload to a session.
func (s *Server) addUploadedFile(w http.ResponseWriter, r *http.Request) {
	fa, ok := s.deps.Sessions.(fileAdder)
	if !ok || s.deps.Attachments == nil {
		missing(w, "adding files to a session")
		return
	}
	user, id := currentUser(r).ID, r.PathValue("upload")
	f, err := s.deps.Attachments.Staged(user, id)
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
	path, err := fa.AddFile(r.Context(), r.PathValue("id"), f.Name, src)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if err := s.deps.Attachments.Discard(user, id); err != nil {
		s.log.Warn("api: an upload that was handed over is still there", "err", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": path, "name": f.Name})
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
