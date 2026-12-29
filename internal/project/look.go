package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/storage"
)

// LookCopy returns a clone of the default branch for someone who only reads
// (the project chat), and the commit it shows. It is brought up to date at
// every call by replacing it as a whole, never by running git in it, and it
// keeps its path, because the agent CLIs file their conversations under the
// working directory. key separates readers: the caller makes sure that
// nobody uses the copy of its key during the call.
//
// The copy has no session branch and is no checkout: nothing is ever
// collected from it or pushed.
func (s *Service) LookCopy(ctx context.Context, projectID, key string) (dir, commit string, err error) {
	p, err := s.activeProject(ctx, projectID)
	if err != nil {
		return "", "", err
	}
	if key == "" || key != filepath.Base(key) || strings.HasPrefix(key, ".") {
		return "", "", invalid("copy key %q", key)
	}
	unlock := s.lock(p.ID)
	defer unlock()
	if err := s.refreshBounded(ctx, &p); err != nil {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		s.warn("project: GitHub unreachable, the project chat reads the last fetched state", "project", p.Slug, "err", err)
	}
	repo := s.repoDir(p)
	tip, err := s.revParse(ctx, repo, "refs/heads/"+p.DefaultBranch)
	if err != nil {
		return "", "", err
	}
	if tip == "" {
		return "", "", fmt.Errorf("%w: default branch %s has no commits", core.ErrConflict, p.DefaultBranch)
	}
	parent := filepath.Join(s.projectDir(p), "look")
	dir = filepath.Join(parent, key)
	// Next to the copy, out of its reader's reach.
	stamp := dir + ".commit"
	if b, err := os.ReadFile(stamp); err == nil && string(b) == tip {
		if storage.Check(dir) == nil {
			return dir, tip, nil
		}
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", "", err
	}
	tmp, err := s.disks.MkdirTemp(parent, ".tmp-")
	if err != nil {
		return "", "", err
	}
	defer s.disks.Remove(context.WithoutCancel(ctx), tmp)
	if _, err := s.git(ctx, parent, "clone", "--quiet", "--no-hardlinks", "--single-branch", "--branch", p.DefaultBranch, repo, tmp); err != nil {
		return "", "", err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return "", "", err
	}
	if err := os.Remove(stamp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	if _, err := s.disks.Remove(ctx, dir); err != nil {
		return "", "", err
	}
	if err := os.Rename(tmp, dir); err != nil {
		return "", "", err
	}
	return dir, tip, os.WriteFile(stamp, []byte(tip), 0o600)
}
