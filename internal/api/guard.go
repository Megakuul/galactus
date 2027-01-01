package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// The administrators' side of the guard (internal/guard): the reports about
// attacks, and letting a blocked user back in. And what waits for the owner of
// a project, who need not be an administrator.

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
	u := currentUser(r)
	v = keep(v, func(g core.GuardReport) bool { return s.guard.MaySee(r.Context(), u, g) })
	for i := range v {
		v[i] = s.guard.WithFor(r.Context(), v[i])
	}
	writeJSON(w, http.StatusOK, v)
}

// decided finds the report a request is about and checks that the user has the
// say about it.
func (s *Server) decided(w http.ResponseWriter, r *http.Request) (core.GuardReport, bool) {
	rep, err := s.guard.Report(r.Context(), r.PathValue("id"))
	u := currentUser(r)
	switch {
	case err == nil && s.guard.MayDecide(r.Context(), u, rep):
		return rep, true
	case err == nil && s.guard.MaySee(r.Context(), u, rep):
		err = fmt.Errorf("%w: only the owner of the project decides about this", core.ErrForbidden)
	case err == nil && !u.Admin():
		err = fmt.Errorf("report %q: %w", rep.ID, core.ErrNotFound)
	case err == nil:
		err = fmt.Errorf("%w: only the owner of the project decides about this", core.ErrForbidden)
	}
	s.writeErr(w, r, err)
	return rep, false
}

func (s *Server) closeGuardReport(w http.ResponseWriter, r *http.Request) {
	before, ok := s.decided(w, r)
	if !ok {
		return
	}
	v, err := s.guard.Close(r.Context(), before.ID, currentUser(r).ID)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if d, ok := s.deps.Sessions.(interface {
		RefusedHeld(ctx context.Context, r core.GuardReport)
	}); ok && before.Closed.IsZero() && v.Decision == core.GuardRefused {
		d.RefusedHeld(r.Context(), v)
	}
	writeJSON(w, http.StatusOK, s.guard.WithFor(r.Context(), v))
}

// deliverGuardReport lets a message through that the check stopped by mistake.
func (s *Server) deliverGuardReport(w http.ResponseWriter, r *http.Request) {
	before, ok := s.decided(w, r)
	if !ok {
		return
	}
	d, ok := s.deps.Sessions.(interface {
		DeliverHeld(ctx context.Context, r core.GuardReport) error
	})
	if !ok {
		missing(w, "delivering a message that was held back")
		return
	}
	// What the owner lets through they could as well have written themselves.
	if before.Category != core.GuardPurpose && !s.requireFresh(w, r) {
		return
	}
	by := currentUser(r).ID
	v, err := s.guard.Deliver(r.Context(), before.ID, by, func(rep core.GuardReport) error { return d.DeliverHeld(r.Context(), rep) })
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.log.Info("api: a message the guard held back was let through", "report", v.ID, "user", v.UserID, "session", v.SessionID, "by", by)
	writeJSON(w, http.StatusOK, s.guard.WithFor(r.Context(), v))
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
	if g.ID == "" {
		return nil
	}
	if g.Category == core.GuardPurpose {
		return p.forHeld(g)
	}
	if !g.Closed.IsZero() {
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

// forHeld asks the owner of a project about a request that waits for them, and
// tells its author what they decided.
func (p *pusher) forHeld(g core.GuardReport) *pushPayload {
	project := g.ProjectID
	if x, err := p.s.deps.Projects.Get(p.s.ctx, g.ProjectID); err == nil {
		project = x.Name
	}
	out := &pushPayload{URL: "/#needs", Tag: "guard-" + g.ID, Kind: "guard"}
	switch {
	case g.Closed.IsZero():
		who := g.UserName
		if who == "" {
			who = "Somebody"
		}
		out.Title = who + "'s request in " + project + " waits for you"
		out.Body = truncate(truncate(strings.Join(strings.Fields(g.Text), " "), 160)+" ("+g.Reason+")", maxPushBody)
	case g.Decision == core.GuardAllowed:
		out.Title, out.Tag = "Let through in "+project, "held-"+g.ID
		out.Body = "The owner agreed: " + truncate(strings.Join(strings.Fields(g.Text), " "), 160)
		if g.Then != nil && g.Then.Again {
			out.Body = "The owner agreed. Send it again: " + truncate(strings.Join(strings.Fields(g.Text), " "), 160)
		}
		if g.SessionID != "" {
			out.URL = "/sessions/" + g.SessionID
		}
	case g.Decision == core.GuardRefused:
		out.Title, out.Tag = "Not wanted in "+project, "held-"+g.ID
		out.Body = "The owner refused: " + truncate(strings.Join(strings.Fields(g.Text), " "), 160)
	default:
		return nil
	}
	return out
}
