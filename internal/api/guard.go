package api

import (
	"context"
	"net/http"

	"github.com/megakuul/galactus/internal/core"
)

// The administrators' side of the guard (internal/guard): the reports about
// attacks, and letting a blocked user back in.

// screener is the ability of *session.Manager to judge what a user wrote
// before it reaches an agent by another way than a session's queue.
type screener interface {
	Screen(ctx context.Context, source, projectID, sessionID, text string) error
}

func (s *Server) screen(ctx context.Context, source, projectID, sessionID, text string) error {
	if sc, ok := s.deps.Sessions.(screener); ok {
		return sc.Screen(ctx, source, projectID, sessionID, text)
	}
	return nil
}

// screenFiles judges files that are kept for later. Unlike a text they are not
// judged again when they are used, so they must have been.
func (s *Server) screenFiles(ctx context.Context, projectID string, files []core.InFile) error {
	sc, ok := s.deps.Sessions.(interface {
		ScreenFile(ctx context.Context, projectID, sessionID string, f core.InFile) error
	})
	if !ok {
		return nil
	}
	for _, f := range files {
		if err := sc.ScreenFile(ctx, projectID, "", f); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) listGuardReports(w http.ResponseWriter, r *http.Request) {
	v, err := s.guard.Reports(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) closeGuardReport(w http.ResponseWriter, r *http.Request) {
	v, err := s.guard.Close(r.Context(), r.PathValue("id"), currentUser(r).ID)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// deliverGuardReport lets a message through that the check stopped by mistake.
func (s *Server) deliverGuardReport(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deps.Sessions.(interface {
		DeliverHeld(ctx context.Context, r core.GuardReport) error
	})
	if !ok {
		missing(w, "delivering a message that was held back")
		return
	}
	if !s.requireFresh(w, r) {
		return
	}
	by := currentUser(r).ID
	v, err := s.guard.Deliver(r.Context(), r.PathValue("id"), by, func(rep core.GuardReport) error { return d.DeliverHeld(r.Context(), rep) })
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.log.Info("api: a message the guard held back was let through", "report", v.ID, "user", v.UserID, "session", v.SessionID, "by", by)
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) unblockUser(w http.ResponseWriter, r *http.Request) {
	if !s.requireFresh(w, r) {
		return
	}
	u, err := s.guard.Unblock(r.Context(), r.PathValue("id"), currentUser(r).ID)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, describeUser(u, true))
}

// EndLogins logs a user out everywhere, open event streams and terminals
// included.
func (s *Server) EndLogins(ctx context.Context, userID string) {
	if err := s.auth.endUserSessions(ctx, userID, ""); err != nil {
		// They are refused all the same: every request looks at the user.
		s.log.Error("api: ending the logins of a blocked user", "user", userID, "err", err)
	}
}

// forGuard tells the administrators about a report (visible lets nobody else
// have it), once: a closed one is no news.
func (p *pusher) forGuard(g core.GuardReport) *pushPayload {
	if g.ID == "" || !g.Closed.IsZero() {
		return nil
	}
	who := g.UserName
	if who == "" {
		who = "Somebody"
	}
	title := "The guard has a report"
	if g.Blocked {
		title = who + " was blocked"
	}
	return &pushPayload{Title: title, Body: truncate(g.Reason, maxPushBody), URL: "/settings#guard", Tag: "guard-" + g.ID, Kind: "guard"}
}
