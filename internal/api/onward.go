package api

import (
	"context"
	"net/http"

	"github.com/megakuul/galactus/internal/core"
)

// Onward is "Go on your own" (internal/onward).
type Onward interface {
	Status(ctx context.Context, projectID string) (core.Onward, error)
	Set(ctx context.Context, projectID string, in core.OnwardSet) error
	SetNeed(ctx context.Context, projectID, needID string, in core.NeedEdit) error
	SetDirection(ctx context.Context, projectID, text string) error
	LookAgain(ctx context.Context, projectID string) error
	Refuse(ctx context.Context, projectID, ideaID, why string) error
	Undo(ctx context.Context, projectID, ideaID, why string) (core.Session, error)
	Allow(ctx context.Context, projectID, ideaID string) error
}

type onwardView struct {
	core.Onward
	// AutoStart: ideas start by themselves on this server. Without it nothing
	// happens here either.
	AutoStart bool `json:"auto_start"`
	// Waits is what the round that is due waits for.
	Waits *core.AutoIdea `json:"waits,omitempty"`
}

func (s *Server) onward(w http.ResponseWriter) Onward {
	if s.deps.Onward == nil {
		missing(w, "going on by itself")
	}
	return s.deps.Onward
}

func (s *Server) writeOnward(w http.ResponseWriter, r *http.Request, o Onward) {
	id := r.PathValue("id")
	st, err := o.Status(r.Context(), id)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	out := onwardView{Onward: st}
	if a := s.deps.AutoIdeas; a != nil && st.Enabled {
		auto, err := a.Status(r.Context())
		if err != nil {
			s.writeErr(w, r, err)
			return
		}
		out.AutoStart = auto.Settings.Enabled
		for _, x := range auto.Rounds {
			if x.ProjectID == id {
				out.Waits = &x
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getOnward(w http.ResponseWriter, r *http.Request) {
	if o := s.onward(w); o != nil {
		s.writeOnward(w, r, o)
	}
}

// changeOnward does something and answers how it stands then.
func (s *Server) changeOnward(w http.ResponseWriter, r *http.Request, in any, do func(Onward) error) {
	o := s.onward(w)
	if o == nil || in != nil && !readJSON(w, r, in, false) {
		return
	}
	if err := s.sandboxed(currentUser(r)); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if err := do(o); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.writeOnward(w, r, o)
}

func (s *Server) putOnward(w http.ResponseWriter, r *http.Request) {
	var in core.OnwardSet
	s.changeOnward(w, r, &in, func(o Onward) error {
		if in.Wish != nil && *in.Wish != "" {
			// Agents read it.
			if err := s.screen(r.Context(), core.GuardIdea, r.PathValue("id"), "", *in.Wish); err != nil {
				return err
			}
		}
		return o.Set(r.Context(), r.PathValue("id"), in)
	})
}

// putOnwardNeed changes an entry of the list of what is needed, or adds one:
// then the path names none.
func (s *Server) putOnwardNeed(w http.ResponseWriter, r *http.Request) {
	var in core.NeedEdit
	s.changeOnward(w, r, &in, func(o Onward) error {
		if in.Text != nil && *in.Text != "" {
			if err := s.screen(r.Context(), core.GuardIdea, r.PathValue("id"), "", *in.Text); err != nil {
				return err
			}
		}
		return o.SetNeed(r.Context(), r.PathValue("id"), r.PathValue("need"), in)
	})
}

func (s *Server) putOnwardDirection(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	s.changeOnward(w, r, &in, func(o Onward) error {
		if err := s.ownWords(r); err != nil {
			return err
		}
		// Agents read it.
		if err := s.screen(r.Context(), core.GuardIdea, r.PathValue("id"), "", in.Text); err != nil {
			return err
		}
		return o.SetDirection(r.Context(), r.PathValue("id"), in.Text)
	})
}

func (s *Server) lookAgainOnward(w http.ResponseWriter, r *http.Request) {
	s.changeOnward(w, r, nil, func(o Onward) error { return o.LookAgain(r.Context(), r.PathValue("id")) })
}

type whyBody struct {
	Why string `json:"why"`
}

func (s *Server) refuseOwnIdea(w http.ResponseWriter, r *http.Request) {
	var in whyBody
	s.changeOnward(w, r, &in, func(o Onward) error {
		if err := s.screenWhy(r, in.Why); err != nil {
			return err
		}
		if in.Why != "" {
			if err := s.ownWords(r); err != nil {
				return err
			}
		}
		return o.Refuse(r.Context(), r.PathValue("id"), r.PathValue("idea"), in.Why)
	})
}

func (s *Server) undoOwnIdea(w http.ResponseWriter, r *http.Request) {
	var in whyBody
	s.changeOnward(w, r, &in, func(o Onward) error {
		if err := s.screenWhy(r, in.Why); err != nil {
			return err
		}
		if in.Why != "" {
			if err := s.ownWords(r); err != nil {
				return err
			}
		}
		x, err := o.Undo(r.Context(), r.PathValue("id"), r.PathValue("idea"), in.Why)
		if x.ID != "" {
			s.bind(r, x.ID)
		}
		return err
	})
}

// ownWords refuses what somebody wants to write into the work Galactus does of
// itself unless the owner of the project or somebody they trust writes it: it
// stays in force for later rounds, also when somebody else switches it on.
func (s *Server) ownWords(r *http.Request) error {
	return s.approvals.ByHand(r.Context(), r.PathValue("id"))
}

func (s *Server) screenWhy(r *http.Request, why string) error {
	if why == "" {
		return nil
	}
	return s.screen(r.Context(), core.GuardIdea, r.PathValue("id"), "", why)
}

func (s *Server) allowOwnIdea(w http.ResponseWriter, r *http.Request) {
	s.changeOnward(w, r, nil, func(o Onward) error {
		if err := s.ownWords(r); err != nil {
			return err
		}
		return o.Allow(r.Context(), r.PathValue("id"), r.PathValue("idea"))
	})
}
