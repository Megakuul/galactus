package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// projectChatter (Sessions): the chat every user has about a project. The
// user is the actor of the context.
type projectChatter interface {
	Chat(ctx context.Context, projectID string) (core.Chat, error)
	AskChat(ctx context.Context, projectID, id, question string, files []core.InFile, emit func(core.AsideEvent)) error
	FollowChat(ctx context.Context, projectID string, emit func(core.AsideEvent)) error
	OpenChatFile(ctx context.Context, projectID, name string) (core.InFile, error)
	StopChat(ctx context.Context, projectID string) error
	ClearChat(ctx context.Context, projectID string) error
}

// maxQuestion bounds one question in bytes; it is kept with the chat.
const maxQuestion = 32 << 10

func (s *Server) chatter(w http.ResponseWriter) (projectChatter, bool) {
	c, ok := s.deps.Sessions.(projectChatter)
	if !ok {
		missing(w, "the project chat")
	}
	return c, ok
}

func (s *Server) projectChat(w http.ResponseWriter, r *http.Request) {
	c, ok := s.chatter(w)
	if !ok {
		return
	}
	v, err := c.Chat(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// askProjectChat streams the answer like a side question's. Unlike there,
// the client ending the request does not stop the answer.
func (s *Server) askProjectChat(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID    string   `json:"id"`
		Text  string   `json:"text"`
		Files []string `json:"files"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.Text) == "" {
		httpError(w, http.StatusBadRequest, "text is required")
		return
	}
	if len(in.Text) > maxQuestion {
		httpError(w, http.StatusBadRequest, "the question is too long")
		return
	}
	if err := s.sandboxed(currentUser(r)); err != nil {
		s.writeErr(w, r, err)
		return
	}
	c, ok := s.chatter(w)
	if !ok {
		return
	}
	files, ok := s.takeFiles(w, r, in.Files)
	if !ok {
		return
	}
	s.streamAnswer(w, r, func(emit func(core.AsideEvent)) error {
		return c.AskChat(r.Context(), r.PathValue("id"), in.ID, in.Text, files, emit)
	})
}

func (s *Server) projectChatFile(w http.ResponseWriter, r *http.Request) {
	c, ok := s.chatter(w)
	if !ok {
		return
	}
	f, err := c.OpenChatFile(r.Context(), r.PathValue("id"), r.PathValue("name"))
	s.sendFile(w, r, f, err)
}

func (s *Server) followProjectChat(w http.ResponseWriter, r *http.Request) {
	c, ok := s.chatter(w)
	if !ok {
		return
	}
	s.streamAnswer(w, r, func(emit func(core.AsideEvent)) error {
		return c.FollowChat(r.Context(), r.PathValue("id"), emit)
	})
}

func (s *Server) stopProjectChat(w http.ResponseWriter, r *http.Request) {
	c, ok := s.chatter(w)
	if !ok {
		return
	}
	if err := c.StopChat(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) clearProjectChat(w http.ResponseWriter, r *http.Request) {
	c, ok := s.chatter(w)
	if !ok {
		return
	}
	if err := c.ClearChat(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}
