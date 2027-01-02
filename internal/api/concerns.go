package api

import (
	"context"
	"net/http"

	"github.com/megakuul/galactus/internal/core"
)

// concerns returns the user a message of the bus is for, core.Everyone when it
// is for all who may see it. A question says it itself; a session concerns who
// asked for its work, a failed deployment who started or shipped it, and a lost login the
// owner of the account, who alone has the password.
func (s *Server) concerns(ctx context.Context, payload any) string {
	switch v := deref(payload).(type) {
	case core.Question:
		if v.For != "" {
			return v.For
		}
	case core.Session:
		return s.access.Concerns(ctx, v.ID, v.ProjectID)
	case core.Deployment:
		return s.access.ConcernsDeployment(ctx, v, s.deliveries(ctx, v))
	case core.Approval:
		if owner, err := s.access.Keeper(ctx, v.ProjectID); err == nil && owner != "" {
			return owner
		}
	case core.GuardReport:
		switch {
		case v.Category != core.GuardPurpose:
		case v.Closed.IsZero():
			return s.access.Decides(ctx, v.ProjectID)
		default:
			return v.UserID
		}
	case core.Account:
		return s.access.OwnerOf(ctx, core.KindAccount, v.ID)
	}
	return core.Everyone
}

// deliveries are those a deployment that an update started may come from.
func (s *Server) deliveries(ctx context.Context, d core.Deployment) []core.Delivered {
	if !d.Automatic || s.deps.Deliveries == nil {
		return nil
	}
	all, err := s.deps.Deliveries(ctx, d.ProjectID, 200)
	if err != nil {
		s.log.Warn("api: whose work was deployed", "deployment", d.ID, "err", err)
	}
	return all
}

// withFor fills in Session.For on the way to a browser.
func (s *Server) withFor(ctx context.Context, sess core.Session) core.Session {
	sess.For = s.access.Concerns(ctx, sess.ID, sess.ProjectID)
	return sess
}

func (s *Server) eachWithFor(ctx context.Context, all []core.Session) []core.Session {
	for i, x := range all {
		all[i] = s.withFor(ctx, x)
	}
	return all
}

// questionPasser is what *inbox.Inbox has beyond core.Inbox.
type questionPasser interface {
	Pass(ctx context.Context, questionID, to, note string) (core.Question, error)
}

func (s *Server) passQuestion(w http.ResponseWriter, r *http.Request) {
	p, ok := s.deps.Inbox.(questionPasser)
	if !ok {
		missing(w, "passing questions on")
		return
	}
	var in struct {
		To   string `json:"to"`
		Note string `json:"note"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	q, err := p.Pass(r.Context(), r.PathValue("id"), in.To, in.Note)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.log.Info("api: question passed on", "question", q.ID, "by", currentUser(r).ID, "to", q.For)
	writeJSON(w, http.StatusOK, q)
}

// questionPeople lists who could answer a question, to choose from.
func (s *Server) questionPeople(w http.ResponseWriter, r *http.Request) {
	q, err := s.deps.Inbox.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	users, err := s.access.Users(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	out := []userInfo{}
	for _, u := range users {
		if s.access.MayAnswer(r.Context(), u.ID, q.ProjectID) {
			out = append(out, describeUser(u, false))
		}
	}
	writeJSON(w, http.StatusOK, out)
}
