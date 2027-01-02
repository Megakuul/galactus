package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// The lock in front of deliveries (internal/approval) as its people see it: what
// waits for the owner of a project, and whom that owner trusts.

// maxDecided is how many decided requests the list has besides the open ones.
const maxDecided = 50

func (s *Server) listApprovals(w http.ResponseWriter, r *http.Request) {
	all, err := s.approvals.List(r.Context(), "")
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	sees, n := s.sees(r), 0
	out := keep(all, func(a core.Approval) bool {
		if !sees(a.ProjectID) || a.Decision == core.ApprovalReplaced {
			return false
		}
		if !a.Open() {
			n++
		}
		return a.Open() || n <= maxDecided
	})
	for i := range out {
		out[i] = s.approvals.WithFor(r.Context(), out[i])
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request)        { s.decide(w, r, true) }
func (s *Server) refuseApproval(w http.ResponseWriter, r *http.Request) { s.decide(w, r, false) }

func (s *Server) decide(w http.ResponseWriter, r *http.Request, approve bool) {
	if _, ok := s.approval(w, r); !ok {
		return
	}
	a, err := s.approvals.Decide(r.Context(), r.PathValue("id"), currentUser(r).ID, approve)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// approval finds the request of r, if its user may see the project.
func (s *Server) approval(w http.ResponseWriter, r *http.Request) (core.Approval, bool) {
	a, err := s.approvals.Get(r.Context(), r.PathValue("id"))
	if err == nil && !s.sees(r)(a.ProjectID) {
		err = fmt.Errorf("request %q: %w", r.PathValue("id"), core.ErrNotFound)
	}
	if err != nil {
		s.writeErr(w, r, err)
		return a, false
	}
	return a, true
}

func (s *Server) approvalImage(w http.ResponseWriter, r *http.Request) {
	if s.deps.Attachments == nil {
		missing(w, "attached files")
		return
	}
	a, ok := s.approval(w, r)
	if !ok {
		return
	}
	f, err := s.deps.Attachments.QuestionImage(a.ID, r.PathValue("name"))
	s.sendFile(w, r, f, err)
}

// ownerOnly refuses everybody but the owner of a project, administrators
// included. what completes "only ... can".
func (s *Server) ownerOnly(r *http.Request, projectID, what string) error {
	owner, err := s.access.Keeper(r.Context(), projectID)
	if err != nil || owner == currentUser(r).ID {
		return err
	}
	name := "its owner"
	if u, err := s.access.User(r.Context(), owner); err == nil {
		name = u.Name + ", who owns the project,"
	}
	return fmt.Errorf("%w: only %s can %s. If they cannot log in any more, whoever runs the server helps them there (user guide, section 16)", core.ErrForbidden, name, what)
}

type trustView struct {
	Owner string `json:"owner"`
	// Trusted are the users whose work goes through without asking.
	Trusted []string `json:"trusted"`
	// Others: somebody else than the owner can work in the project, so the lock
	// is on.
	Others bool `json:"others"`
}

func (s *Server) writeTrusted(w http.ResponseWriter, r *http.Request, projectID string) {
	var v trustView
	var err error
	if v.Owner, err = s.access.Keeper(r.Context(), projectID); err == nil {
		v.Trusted, err = s.access.Trusted(r.Context(), projectID)
	}
	if err == nil {
		v.Others, err = s.access.Others(r.Context(), projectID, v.Owner)
	}
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if v.Trusted == nil {
		v.Trusted = []string{}
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) getTrusted(w http.ResponseWriter, r *http.Request) {
	s.writeTrusted(w, r, r.PathValue("id"))
}

func (s *Server) putTrusted(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.ownerOnly(r, id, "say whose work goes through without asking"); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if !s.requireFresh(w, r) {
		return
	}
	var in struct {
		Trusted []string `json:"trusted"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if err := s.access.SetTrusted(r.Context(), id, currentUser(r).ID, in.Trusted); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.log.Info("api: whose work goes through changed", "project", id, "trusted", strings.Join(in.Trusted, ","), "by", currentUser(r).ID)
	s.writeTrusted(w, r, id)
}

// forApproval asks the owner of a project. What was decided is no news to them.
func (p *pusher) forApproval(a core.Approval) *pushPayload {
	if !a.Open() {
		return nil
	}
	project := a.ProjectID
	if x, err := p.s.deps.Projects.Get(p.s.ctx, a.ProjectID); err == nil {
		project = x.Name
	}
	who, words := "", ""
	for _, x := range a.Asked {
		if who == "" {
			who = x.Name
		}
		if words == "" && x.Text != "" {
			who, words = x.Name, strings.Join(strings.Fields(x.Text), " ")
		}
	}
	if who == "" {
		who = "Somebody"
	}
	body := fmt.Sprintf("%d file(s) changed", len(a.Files)+a.MoreFiles)
	if words != "" {
		body = "“" + truncate(words, 160) + "” · " + body
	}
	what := "Work " + who + " asked for in " + project + " waits for your approval"
	if a.Action != core.LeaveDelivery {
		what = "A " + a.Action + " to " + a.Target + " that " + who + " asked for in " + project + " waits for your approval"
	}
	return &pushPayload{Title: what, Body: truncate(body, maxPushBody), URL: "/#needs", Tag: "approval-" + a.ID, Kind: "approval"}
}
