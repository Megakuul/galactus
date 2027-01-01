package access

import (
	"context"

	"github.com/megakuul/galactus/internal/core"
)

// Whom something concerns: who is told when an agent asks, a session stops or
// an account loses its login. Everybody else can look it up, and is left alone.

// MayAnswer reports whether a user may answer the questions of a project.
// Those without a project are the administrators' and maintainers'.
func (s *Service) MayAnswer(ctx context.Context, userID, projectID string) bool {
	u, err := s.User(ctx, userID)
	switch {
	case err != nil || !u.Active():
		return false
	case s.OnlyAdminsDrive && !u.Admin():
		return false
	case projectID == "":
		return u.Everything()
	}
	return s.Level(ctx, u, Project, projectID) >= Use
}

// Concerns returns the user a session of a project needs when it needs
// somebody: who asked for what it is doing, else who started it, else who owns
// the project. What nobody in particular started came from Discord, where the
// bot obeys the operator. Whoever may not answer is passed over, and it is
// Everyone when nobody is left.
func (s *Service) Concerns(ctx context.Context, sessionID, projectID string) string {
	var who []string
	if sessionID != "" {
		if w := s.SessionWriters(ctx, sessionID); len(w) > 0 {
			who = append(who, w[0])
		}
		if actor := s.SessionActor(ctx, sessionID); actor != "" {
			who = append(who, actor)
		} else {
			who = append(who, s.Operator(ctx))
		}
	}
	if sh, err := s.Share(ctx, Project, projectID); err == nil {
		who = append(who, sh.Owner)
	}
	for _, id := range who {
		if id != "" && s.MayAnswer(ctx, id, projectID) {
			return id
		}
	}
	return Everyone
}

// ConcernsDeployment returns whom a deployment concerns: who started it by
// hand, else whoever the session concerns whose work it is, among deliveries
// when an update started it.
func (s *Service) ConcernsDeployment(ctx context.Context, d core.Deployment, deliveries []core.Delivered) string {
	if id := core.ShippedBy(d, deliveries); id != "" {
		return s.Concerns(ctx, id, d.ProjectID)
	}
	if d.StartedBy != "" && s.MayAnswer(ctx, d.StartedBy, d.ProjectID) {
		return d.StartedBy
	}
	return Everyone
}

// OwnerOf returns who owns a thing, Everyone when that is nobody who can log
// in now.
func (s *Service) OwnerOf(ctx context.Context, kind, id string) string {
	if sh, err := s.Share(ctx, Kind(kind), id); err == nil && sh.Owner != "" {
		if u, err := s.User(ctx, sh.Owner); err == nil && u.Active() {
			return sh.Owner
		}
	}
	return Everyone
}

// Decides returns who has the say in a project: its owner, or, when none is
// recorded or the one who is cannot log in, the operator. So there is always
// exactly one whom nobody holds up there. "" when there are no users.
func (s *Service) Decides(ctx context.Context, projectID string) string {
	if id := s.OwnerOf(ctx, core.KindProject, projectID); id != Everyone {
		return id
	}
	return s.Operator(ctx)
}

// Operator is the administrator who has been here longest: whoever set the
// installation up, and with it the Discord bot. "" when there are no users.
func (s *Service) Operator(ctx context.Context) string {
	all, err := s.Users(ctx)
	if err != nil {
		return ""
	}
	var first User
	for _, u := range all {
		if u.Admin() && (first.ID == "" || u.Created.Before(first.Created)) {
			first = u
		}
	}
	return first.ID
}

// Addressee describes a user for the Discord bot: their name, and whether the
// bot's one person is meant, which also holds for what concerns everyone.
func (s *Service) Addressee(ctx context.Context, userID string) (name string, operator bool) {
	if userID == "" || userID == core.Everyone {
		return "", true
	}
	u, err := s.User(ctx, userID)
	if err != nil {
		return "", true
	}
	op := s.Operator(ctx)
	return u.Name, op == "" || op == userID
}
