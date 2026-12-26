package api

import (
	"context"
	"net/http"

	"github.com/megakuul/galactus/internal/core"
)

// follower is the part of *session.Manager that follows up on sessions at rest.
type follower interface {
	FollowUpStatus(ctx context.Context) (core.FollowUpStatus, error)
	ConfigureFollowUps(ctx context.Context, s core.FollowUpSettings) error
}

// stuckTeller is the part of *session.Manager that knows whether a session
// that stopped goes on by itself.
type stuckTeller interface {
	Stuck(ctx context.Context, s core.Session) (string, error)
}

// stuck says why a session that failed or is at a limit needs the user, and
// whether it does.
func (s *Server) stuck(ctx context.Context, sess core.Session) (string, bool) {
	t, ok := s.deps.Sessions.(stuckTeller)
	if !ok {
		return "", true
	}
	why, err := t.Stuck(ctx, sess)
	if err != nil {
		s.log.Warn("api: whether a session needs its user cannot be told", "session", sess.ID, "err", err)
		return "", true
	}
	return why, why != ""
}

func (s *Server) follower(w http.ResponseWriter) follower {
	f, ok := s.deps.Sessions.(follower)
	if !ok {
		missing(w, "following up on sessions")
		return nil
	}
	return f
}

func (s *Server) writeFollowUps(w http.ResponseWriter, r *http.Request, f follower) {
	st, err := f.FollowUpStatus(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	sees := s.sees(r)
	st.Sessions = keep(st.Sessions, func(x core.FollowUp) bool { return sees(x.ProjectID) })
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) getFollowUps(w http.ResponseWriter, r *http.Request) {
	if f := s.follower(w); f != nil {
		s.writeFollowUps(w, r, f)
	}
}

// putFollowUps changes the settings that are named and keeps the others.
func (s *Server) putFollowUps(w http.ResponseWriter, r *http.Request) {
	f := s.follower(w)
	if f == nil {
		return
	}
	st, err := f.FollowUpStatus(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	in := st.Settings
	if !readJSON(w, r, &in, false) {
		return
	}
	if err := f.ConfigureFollowUps(r.Context(), in); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.writeFollowUps(w, r, f)
}
