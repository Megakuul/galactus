package agentapi

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/core"
)

// Pictures of a question. The CLI uploads the bytes before it asks, so the
// server opens no path the sandbox names (as for artifacts).

const picturesOff = "questions with pictures are not available on this control plane; hand the pictures over with \"galactus artifact\" and ask in text"

func (ss *session) uploader() string { return attach.SessionUploader(ss.s.ID) }

func (ss *session) handleQuestionImage(w http.ResponseWriter, r *http.Request) {
	if ss.srv.deps.Attachments == nil {
		writeUnavailable(w, picturesOff)
		return
	}
	defer ss.enter()()
	name := r.URL.Query().Get("name")
	tooLarge := func() {
		writeErr(w, http.StatusRequestEntityTooLarge, wire.CodeBadRequest, fmt.Sprintf("%s is larger than the %s allowed for a picture of a question; scale it down", name, wire.FormatBytes(wire.MaxQuestionImage)))
	}
	if r.ContentLength > wire.MaxQuestionImage {
		tooLarge()
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, wire.MaxQuestionImage+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, "the upload was cut off: "+err.Error())
		return
	}
	if len(data) > wire.MaxQuestionImage {
		tooLarge()
		return
	}
	// The console and Discord go by the extension, so it has to be true.
	ext := wire.PictureExt(data)
	if ext == "" {
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, name+" is not a PNG, JPEG, WebP or GIF picture")
		return
	}
	name = strings.TrimSuffix(filepath.Base(name), filepath.Ext(name)) + ext
	id, f, err := ss.srv.deps.Attachments.Stage(ss.uploader(), name, bytes.NewReader(data))
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, wire.QuestionImage{ID: id, Name: f.Name, Size: f.Size})
}

// keepQuestionImages moves uploaded pictures to a new question and returns
// its ID.
func (ss *session) keepQuestionImages(req wire.AskRequest) (string, []core.Attachment, error) {
	store := ss.srv.deps.Attachments
	switch {
	case store == nil:
		return "", nil, fmt.Errorf("%w: %s", core.ErrInvalid, picturesOff)
	case len(req.Images) > wire.MaxQuestionImages:
		return "", nil, fmt.Errorf("%w: a question can show at most %d pictures", core.ErrInvalid, wire.MaxQuestionImages)
	case len(req.Options) > 0 && len(req.Options) != len(req.Images):
		return "", nil, fmt.Errorf("%w: %d options and %d pictures: give one picture for each option, in the same order", core.ErrInvalid, len(req.Options), len(req.Images))
	}
	var files []core.InFile
	for _, id := range req.Images {
		f, err := store.Staged(ss.uploader(), id)
		if err != nil {
			return "", nil, err
		}
		files = append(files, f)
	}
	qid := core.NewID()
	kept, err := store.KeepForQuestion(qid, files)
	if err != nil {
		return "", nil, err
	}
	for _, id := range req.Images {
		_ = store.Discard(ss.uploader(), id) // else the sweep takes it
	}
	return qid, kept, nil
}
