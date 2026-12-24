package preview

import (
	"context"
	"errors"
	"slices"

	"github.com/megakuul/galactus/internal/core"
)

// DropProject removes the previews of a project that is being deleted, and
// the names kept for those of its sessions.
func (s *Service) DropProject(ctx context.Context, projectID string, sessionIDs []string) error {
	if projectID == "" {
		return core.ErrInvalid
	}
	s.mu.RLock()
	var ids []string
	for id, p := range s.previews {
		if p.ProjectID == projectID || p.SessionID != "" && slices.Contains(sessionIDs, p.SessionID) {
			ids = append(ids, id)
		}
	}
	s.mu.RUnlock()
	var errs []error
	for _, id := range ids {
		if err := s.Delete(ctx, id); err != nil && !errors.Is(err, core.ErrNotFound) {
			errs = append(errs, err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, r := range s.reserved {
		if !slices.Contains(sessionIDs, r.SessionID) {
			continue
		}
		if err := s.store.KVDelete(ctx, nsReserved, key); err != nil && !errors.Is(err, core.ErrNotFound) {
			errs = append(errs, err)
			continue
		}
		delete(s.reserved, key)
	}
	return errors.Join(errs...)
}
