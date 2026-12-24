package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/megakuul/galactus/internal/core"
)

// Dir is the directory with the repository and the working trees of a
// project.
func (s *Service) Dir(p core.Project) string { return s.projectDir(p) }

// DropProject deletes the directory of an archived project with everything
// in it. The repository on GitHub is not touched.
func (s *Service) DropProject(ctx context.Context, projectID string) error {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return err
	}
	if !p.Archived {
		return fmt.Errorf("%w: project %s is not archived", core.ErrConflict, p.Slug)
	}
	dir := s.projectDir(p)
	if p.Slug == "" || filepath.Dir(dir) != filepath.Clean(s.cfg.ProjectsDir()) {
		return invalid("project directory %q", dir)
	}
	unlock := s.lock(p.ID)
	defer unlock()
	s.icons.drop(p.ID)
	// Working trees may lie on other disks, behind links.
	trees := filepath.Join(dir, "sessions")
	entries, err := os.ReadDir(trees)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var errs []error
	for _, e := range entries {
		if _, err := s.disks.Remove(ctx, filepath.Join(trees, e.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	_, err = s.disks.Remove(ctx, dir)
	return err
}
