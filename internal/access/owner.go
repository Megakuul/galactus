package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// The owner of a project decides what reaches its default branch
// (internal/approval), so nobody may become the owner, or log in as them,
// without them: not by sharing, not by removing or disabling them, not with a
// link for a new passkey. For an owner who cannot log in any more there is the
// server itself (galactusd -passkey-link and -project-owner).

// Keeper returns the owner of a project, also one who is disabled, blocked or
// gone: nobody moves up because somebody else was locked out. A project
// without an owner gets the operator, for good. "" when there are no users.
func (s *Service) Keeper(ctx context.Context, projectID string) (string, error) {
	sh, err := s.Share(ctx, Project, projectID)
	if err != nil || sh.Owner != "" {
		return sh.Owner, err
	}
	op := s.Operator(ctx)
	if op == "" {
		return "", nil
	}
	s.change.Lock()
	defer s.change.Unlock()
	if sh, err = s.Share(ctx, Project, projectID); err != nil || sh.Owner != "" {
		return sh.Owner, err
	}
	sh.Owner = op
	delete(sh.Grants, op)
	return op, s.putShare(ctx, shareKey(Project, projectID), sh)
}

// Others reports whether anybody but the owner can work in a project.
func (s *Service) Others(ctx context.Context, projectID, owner string) (bool, error) {
	all, err := s.Users(ctx)
	if err != nil {
		return true, err
	}
	return slices.ContainsFunc(all, func(u User) bool {
		return u.ID != owner && s.Level(ctx, u, Project, projectID) >= Use
	}), nil
}

// Trusted returns whose work goes through in a project without its owner's
// approval. Nobody is, until the owner says so.
func (s *Service) Trusted(ctx context.Context, projectID string) ([]string, error) {
	if err := s.load(ctx); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.trusted[projectID]), nil
}

// SetTrusted replaces whom the owner trusts. by must be the owner.
func (s *Service) SetTrusted(ctx context.Context, projectID, by string, userIDs []string) error {
	owner, err := s.Keeper(ctx, projectID)
	if err != nil {
		return err
	}
	s.change.Lock()
	defer s.change.Unlock()
	if sh, err := s.Share(ctx, Project, projectID); err != nil {
		return err
	} else if by == "" || by != owner || sh.Owner != owner {
		return fmt.Errorf("%w: only the owner of the project says whom they trust", core.ErrForbidden)
	}
	var next []string
	for _, id := range userIDs {
		if id == owner || slices.Contains(next, id) {
			continue
		}
		if _, err := s.User(ctx, id); err != nil {
			return fmt.Errorf("%w: unknown user %q", core.ErrInvalid, id)
		}
		next = append(next, id)
	}
	if err := s.putTrusted(ctx, projectID, next); err != nil {
		return err
	}
	s.sharesChanged()
	return nil
}

func (s *Service) putTrusted(ctx context.Context, projectID string, ids []string) error {
	if len(ids) == 0 {
		if err := s.kv.KVDelete(ctx, nsTrusted, projectID); err != nil && !errors.Is(err, core.ErrNotFound) {
			return err
		}
	} else {
		b, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		if err := s.kv.KVPut(ctx, nsTrusted, projectID, b); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(ids) == 0 {
		delete(s.trusted, projectID)
	} else {
		s.trusted[projectID] = ids
	}
	return nil
}

// distrust takes a user out of every project that trusts them.
func (s *Service) distrust(ctx context.Context, userID string) error {
	s.mu.RLock()
	next := map[string][]string{}
	for p, ids := range s.trusted {
		if slices.Contains(ids, userID) {
			next[p] = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == userID })
		}
	}
	s.mu.RUnlock()
	for p, ids := range next {
		if err := s.putTrusted(ctx, p, ids); err != nil {
			return err
		}
	}
	return nil
}

// owns lists the projects of a user.
func (s *Service) owns(userID string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []string
	for key, sh := range s.shares {
		if id, ok := strings.CutPrefix(key, string(Project)+"/"); ok && sh.Owner == userID {
			out = append(out, id)
		}
	}
	return out
}

// decidesSomewhere reports whether work goes out on a user's word alone in any
// project.
func (s *Service) decidesSomewhere(userID string) bool {
	if len(s.owns(userID)) > 0 {
		return true
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, ids := range s.trusted {
		if slices.Contains(ids, userID) {
			return true
		}
	}
	return false
}

// MayRemove reports why a user cannot be removed, nil if they can. Asked before
// anything about them is changed.
func (s *Service) MayRemove(ctx context.Context, userID string) error {
	u, err := s.User(ctx, userID)
	if err != nil {
		return err
	}
	if n := len(s.owns(userID)); n > 0 {
		return ownsProjects(u.Name, n)
	}
	return nil
}

func ownsProjects(name string, n int) error {
	return fmt.Errorf("%w: %s owns %d project(s), and nobody becomes the owner of a project without its owner. They hand them over under Sharing first, or `galactusd -project-owner PROJECT=NAME` does it on the server itself. To keep them out meanwhile, disable them", core.ErrConflict, name, n)
}
