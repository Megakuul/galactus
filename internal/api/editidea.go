package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// An idea can be changed and removed until a session is started for it.

// ideaEditor is what *inbox.Inbox has beyond core.Inbox.
type ideaEditor interface {
	EditIdea(ctx context.Context, ideaID, userID, text string, files []core.Attachment) (core.Idea, error)
	RemoveIdea(ctx context.Context, ideaID string) error
	EditingIdea(ctx context.Context, ideaID string, editing bool) error
}

// ideaOrderer likewise: ideas that wait for others.
type ideaOrderer interface {
	OrderIdea(ctx context.Context, ideaID string, after []string) (core.Idea, error)
	Ahead(ctx context.Context) (map[string][]core.IdeaAhead, error)
}

func (s *Server) editIdea(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.deps.Inbox.(ideaEditor)
	if !ok {
		missing(w, "editing ideas")
		return
	}
	var in struct {
		Text string `json:"text"`
		// All files the idea has from now on; absent leaves them alone.
		Files *[]string `json:"files"`
		// The ideas that have to be done first; absent leaves them alone.
		After *[]string `json:"after"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.Text) == "" {
		httpError(w, http.StatusBadRequest, "text is required")
		return
	}
	// Two edits at once would delete files of each other.
	s.ideaEdits.Lock()
	defer s.ideaEdits.Unlock()
	id := r.PathValue("id")
	idea, err := s.deps.Inbox.GetIdea(r.Context(), id)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	// As for a new idea.
	if err := s.screen(r.Context(), core.GuardIdea, idea.ProjectID, "", in.Text); errors.Is(err, core.ErrRefused) {
		s.writeErr(w, r, err)
		return
	}
	files := idea.Files
	var added, dropped []core.Attachment
	if in.Files != nil {
		var refs []string // of files it does not have yet
		files = nil
		for _, ref := range *in.Files {
			i := slices.IndexFunc(idea.Files, func(f core.Attachment) bool { return ref == ideaFilePrefix+id+"/"+f.Name })
			if i < 0 {
				refs = append(refs, ref)
			} else if !slices.Contains(files, idea.Files[i]) {
				files = append(files, idea.Files[i])
			}
		}
		if !s.fewFiles(w, len(files)+len(refs)) {
			return
		}
		dropped = slices.DeleteFunc(slices.Clone(idea.Files), func(f core.Attachment) bool { return slices.Contains(files, f) })
		fresh, ok := s.takeFiles(w, r, refs)
		if !ok {
			return
		}
		if err := s.screenFiles(r.Context(), idea.ProjectID, fresh); err != nil {
			s.writeErr(w, r, err)
			return
		}
		if len(fresh) > 0 {
			if added, err = s.deps.Attachments.AddToIdea(id, fresh); err != nil {
				s.writeErr(w, r, err)
				return
			}
			files = append(files, added...)
		}
	}
	if in.After != nil {
		// First: it is what may be refused, and then nothing has changed.
		if o, ok := s.deps.Inbox.(ideaOrderer); ok {
			_, err = o.OrderIdea(r.Context(), id, *in.After)
		} else {
			err = fmt.Errorf("%w: ideas cannot wait for others here", core.ErrInvalid)
		}
	}
	if err == nil {
		idea, err = ed.EditIdea(r.Context(), id, currentUser(r).ID, in.Text, files)
	}
	if err != nil {
		dropped = added
	}
	if len(dropped) > 0 && s.deps.Attachments != nil {
		if derr := s.deps.Attachments.DropIdeaFiles(id, dropped); derr != nil {
			s.log.Warn("api: files of an idea could not be deleted", "idea", id, "err", derr)
		}
	}
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, idea)
}

func (s *Server) removeIdea(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.deps.Inbox.(ideaEditor)
	if !ok {
		missing(w, "removing ideas")
		return
	}
	s.ideaEdits.Lock()
	defer s.ideaEdits.Unlock()
	id := r.PathValue("id")
	if err := ed.RemoveIdea(r.Context(), id); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if s.deps.Attachments != nil {
		if err := s.deps.Attachments.DropIdea(id); err != nil {
			s.log.Warn("api: the files of a removed idea could not be deleted", "idea", id, "err", err)
		}
	}
	writeJSON(w, http.StatusOK, empty)
}

// editingIdea is called while an editor is open, so that the idea does not
// start by itself with the text that is being replaced.
func (s *Server) editingIdea(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.deps.Inbox.(ideaEditor)
	if !ok {
		missing(w, "editing ideas")
		return
	}
	var in struct {
		Editing *bool `json:"editing"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.Editing == nil {
		httpError(w, http.StatusBadRequest, "editing is required")
		return
	}
	if err := ed.EditingIdea(r.Context(), r.PathValue("id"), *in.Editing); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}
