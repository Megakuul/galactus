package main

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Work of others that waits for the owner of a project, and whom they trust.

func (s *server) approvalRoutes(api apiFunc) {
	api("GET /approvals", func(r *http.Request) (any, error) {
		u := s.userL(r)
		return slices.DeleteFunc(sorted(s.approvals, func(a, b *core.Approval) bool { return a.At.After(b.At) }), func(a *core.Approval) bool { return s.projectLevel(u, a.ProjectID) < levelRead }), nil
	})
	decide := func(decision string) func(r *http.Request) (any, error) {
		return func(r *http.Request) (any, error) {
			a, u := s.approvals[r.PathValue("id")], s.userL(r)
			switch {
			case a == nil || s.projectLevel(u, a.ProjectID) < levelRead:
				return nil, fmt.Errorf("request %q: %w", r.PathValue("id"), core.ErrNotFound)
			case s.ownerOf(a.ProjectID) != u.ID:
				return nil, fmt.Errorf("%w: only the owner of the project can approve or refuse this", core.ErrForbidden)
			case !a.Open():
				return nil, conflict("this was decided already")
			}
			a.Decision, a.DecidedAt, a.DecidedBy = decision, time.Now().UTC(), u.ID
			s.publish(core.TopicApproval, *a)
			return a, nil
		}
	}
	api("POST /approvals/{id}/approve", decide(core.ApprovalApproved))
	api("POST /approvals/{id}/refuse", decide(core.ApprovalRefused))
	trusted := func(r *http.Request) any {
		id := r.PathValue("id")
		owner := s.ownerOf(id)
		others := false
		for _, u := range s.users {
			others = others || u.ID != owner && s.projectLevel(u, id) >= levelUse
		}
		return obj{"owner": owner, "trusted": append([]string{}, s.trusted[id]...), "others": others}
	}
	api("GET /projects/{id}/trusted", func(r *http.Request) (any, error) { return trusted(r), nil })
	api("PUT /projects/{id}/trusted", func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		if s.ownerOf(id) != s.userL(r).ID {
			return nil, errRefused
		}
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		var in struct {
			Trusted []string `json:"trusted"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		for _, u := range in.Trusted {
			if s.users[u] == nil {
				return nil, invalid("unknown user %q", u)
			}
		}
		s.trusted[id] = in.Trusted
		return trusted(r), nil
	})
}

func (s *server) ownerOf(projectID string) string {
	if sh := s.shares[kindProject+"/"+projectID]; sh != nil {
		return sh.Owner
	}
	return ""
}

// seedApprovals adds work with pictures that waits for the demo's user and some
// that waits for somebody else: locked.
func (s *server) seedApprovals(ago func(time.Duration) time.Time) {
	const day = 24 * time.Hour
	first := &core.Approval{ID: "approval-frogs", At: ago(8 * time.Minute), ProjectID: "orbit-notes", SessionID: "fresh", CheckoutID: "fresh", Title: "Dark mode for the editor",
		Action: core.LeaveDelivery, Commit: "4be81c02d7a94f3f5d1c6e0b8a7f2c9d3e5b6a71", Base: "91cd20aa", For: userAdmin,
		Asked: []core.Asked{
			{UserID: userMira, Name: "Mira", How: core.AskedStart, At: ago(3 * time.Hour)},
			{UserID: userMira, Name: "Mira", How: core.AskedMessage, At: ago(3 * time.Hour), Text: "The editor is too bright at night. Give it a dark mode that follows the system, and make the start page match.\n\nThis is not a prank, it is a rebrand."},
			{UserID: userLena, Name: "Lena", How: core.AskedAnswer, At: ago(40 * time.Minute), Text: "Which green should the links have?\n→ The lighter one"},
		},
		Commits: []core.LeftCommit{
			{Commit: "4be81c02d7a9", Subject: "feat(editor): follow the system's dark mode", Author: "Mira"},
			{Commit: "77a0c1f2be10", Subject: "feat(start): dark start page", Author: "Mira"},
		},
		Files: []core.ChangedFile{
			{Path: "web/src/editor.css", Added: 84, Deleted: 12}, {Path: "web/src/start.css", Added: 41, Deleted: 30},
			{Path: "web/src/theme.ts", Added: 37}, {Path: "web/static/logo-dark.png", Binary: true},
		}}
	q := core.Question{ID: first.ID}
	s.demoPictures(&q)
	first.Images = q.Images[:2]
	for _, a := range []*core.Approval{first,
		{ID: "approval-theirs", At: ago(50 * time.Minute), ProjectID: "pathtracer", SessionID: "pt-bvh", CheckoutID: "pt-bvh", Title: "Faster BVH build",
			Action: core.LeaveDelivery, Commit: "c0ffee12d7a94f3f5d1c6e0b8a7f2c9d3e5b6a71", For: userMira,
			Asked:   []core.Asked{{UserID: userAdmin, Name: "Admin", How: core.AskedMessage, At: ago(2 * time.Hour), Text: "Build the tree on all cores."}},
			Commits: []core.LeftCommit{{Commit: "c0ffee12", Subject: "perf(bvh): build in parallel", Author: "Admin"}},
			Files:   []core.ChangedFile{{Path: "src/bvh.rs", Added: 120, Deleted: 44}}},
		{ID: "approval-old", At: ago(2 * day), ProjectID: "orbit-notes", SessionID: "closed", CheckoutID: "closed", Title: "Initial scaffold",
			Action: core.LeaveDelivery, Commit: "00112233d7a94f3f5d1c6e0b8a7f2c9d3e5b6a71", For: userAdmin, Decision: core.ApprovalApproved, DecidedAt: ago(2 * day), DecidedBy: userAdmin,
			Asked:   []core.Asked{{UserID: userMira, Name: "Mira", How: core.AskedStart}},
			Commits: []core.LeftCommit{}, Files: []core.ChangedFile{}},
	} {
		s.approvals[a.ID] = a
	}
}
