package project

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// SetRepository links a project to another GitHub repository, or a project
// that had none to its first. What happens depends on what is there:
//
//   - A repository with the project's history (renamed, moved, forked, or the
//     copy of a local project): only the link changes. Sessions keep their
//     working trees and push to the new repository from now on.
//   - An empty repository: the project's default branch is pushed as its first,
//     then as above.
//   - A repository with another history: Galactus's copy is replaced. The
//     working trees of open sessions could not be pushed any more, so none may
//     be left. The old copy stays on disk beside the new one.
//
// Nothing is changed when it fails.
func (s *Service) SetRepository(ctx context.Context, id, repo string) (core.Project, error) {
	repo = strings.TrimSpace(repo)
	if !validRepo(repo) {
		return core.Project{}, invalid("github_repo %q is not owner/name", repo)
	}
	unlock := s.lock(id)
	defer unlock()
	p, err := s.activeProject(ctx, id)
	if err != nil {
		return core.Project{}, err
	}
	if strings.EqualFold(p.GitHubRepo, repo) {
		return core.Project{}, invalid("the project is linked to %s already", p.GitHubRepo)
	}

	next := p
	next.GitHubRepo = repo
	tmp, err := os.MkdirTemp(s.projectDir(p), ".relink-")
	if err != nil {
		return core.Project{}, err
	}
	defer os.RemoveAll(tmp)
	fresh := filepath.Join(tmp, "repo.git")
	if _, err := s.gitAuth(ctx, tmp, repo, "clone", "--bare", "--quiet", s.remoteURL(repo), fresh); err != nil {
		return core.Project{}, cloneError(repo, err)
	}
	oldFormat, err := s.objectFormat(ctx, p)
	if err != nil {
		return core.Project{}, err
	}
	newFormat, err := s.repoFormat(ctx, fresh)
	if err != nil {
		return core.Project{}, err
	}
	refs, err := s.git(ctx, fresh, "for-each-ref", "--count=1", "refs/heads")
	if err != nil {
		return core.Project{}, err
	}
	head, err := s.git(ctx, fresh, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return core.Project{}, err
	}
	switch tip, err := s.revParse(ctx, fresh, "refs/heads/"+head); {
	case err != nil:
		return core.Project{}, err
	case refs == "":
		if oldFormat != newFormat {
			return core.Project{}, invalid("%s is empty and uses %s objects, but this project has %s; a repository cannot be converted: create the GitHub repository with %s", repo, newFormat, oldFormat, oldFormat)
		}
		ref := "refs/heads/" + p.DefaultBranch
		// An empty lease: the branch must still not exist.
		if _, err := s.gitAuth(ctx, s.repoDir(p), repo, "push", "--quiet", "--force-with-lease="+ref+":", s.remoteURL(repo), ref+":"+ref); err != nil {
			return core.Project{}, fmt.Errorf("first push to %s: %w", repo, err)
		}
		err = s.moveOrigin(ctx, p, next)
		if err != nil {
			return core.Project{}, err
		}
	case tip == "" || isSessionBranch(head):
		return core.Project{}, invalid("%s has no commits on its default branch %q; push a first commit there", repo, head)
	default:
		next.DefaultBranch = head
		related := false
		if oldFormat == newFormat {
			if _, err := s.git(ctx, fresh, "fetch", "--quiet", "--no-tags", s.repoDir(p), "refs/heads/"+p.DefaultBranch+":refs/galactus/before"); err != nil {
				return core.Project{}, err
			}
			base, err := s.git(ctx, fresh, "merge-base", "refs/heads/"+head, "refs/galactus/before")
			related = err == nil && base != ""
		}
		if related {
			err = s.moveOrigin(ctx, p, next)
		} else {
			err = s.replaceRepo(ctx, p, next, fresh)
		}
		if err != nil {
			return core.Project{}, err
		}
	}

	s.mu.Lock()
	delete(s.fetched, s.repoDir(p))
	s.mu.Unlock()
	s.forgetFormat(p)
	s.icons.stale(p.ID)
	next = withDefaults(next)
	if err := s.store.PutProject(ctx, next); err != nil {
		return core.Project{}, err
	}
	s.publish(core.TopicProject, next)
	return next, nil
}

// moveOrigin points repo.git at another repository with the same history and
// takes its default branch over.
func (s *Service) moveOrigin(ctx context.Context, old, next core.Project) error {
	repo := s.repoDir(old)
	before, err := s.revParse(ctx, repo, "refs/heads/"+old.DefaultBranch)
	if err != nil {
		return err
	}
	if err := s.configureOrigin(ctx, repo, next.GitHubRepo); err != nil {
		return err
	}
	steps := func() error {
		if _, err := s.gitAuth(ctx, repo, next.GitHubRepo, "fetch", "--quiet", "--prune", "--no-tags", "origin"); err != nil {
			return err
		}
		sha, err := s.revParse(ctx, repo, "refs/remotes/origin/"+next.DefaultBranch)
		if err != nil {
			return err
		}
		if before != "" && before != sha {
			// The new repository may lack commits only this copy has.
			if _, err := s.git(ctx, repo, "update-ref", "refs/galactus/before-"+s.now().UTC().Format("20060102T150405"), before); err != nil {
				return err
			}
		}
		if _, err := s.git(ctx, repo, "update-ref", "refs/heads/"+next.DefaultBranch, sha); err != nil {
			return err
		}
		_, err = s.git(ctx, repo, "symbolic-ref", "HEAD", "refs/heads/"+next.DefaultBranch)
		return err
	}
	if err := steps(); err != nil {
		if old.GitHubRepo != "" {
			s.configureOrigin(context.WithoutCancel(ctx), repo, old.GitHubRepo)
		} else {
			s.git(context.WithoutCancel(ctx), repo, "remote", "remove", "origin")
		}
		return err
	}
	return nil
}

// replaceRepo puts a clone of the new repository in the place of repo.git.
func (s *Service) replaceRepo(ctx context.Context, old, next core.Project, fresh string) error {
	open := 0
	entries, err := os.ReadDir(filepath.Join(s.projectDir(old), "sessions"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, e := range entries {
		if (e.IsDir() || e.Type()&os.ModeSymlink != 0) && !strings.HasPrefix(e.Name(), ".") {
			open++
		}
	}
	if open > 0 {
		return fmt.Errorf("%w: %s has another history than this project, and %d session(s) still have a working tree of the old one. Close them first; what they committed is then kept", core.ErrConflict, next.GitHubRepo, open)
	}
	// What the comparison fetched is of no use in the new repository.
	if _, err := s.git(ctx, fresh, "update-ref", "-d", "refs/galactus/before"); err != nil {
		return err
	}
	if err := s.configureOrigin(ctx, fresh, next.GitHubRepo); err != nil {
		return err
	}
	if _, err := s.gitAuth(ctx, fresh, next.GitHubRepo, "fetch", "--quiet", "--prune", "origin"); err != nil {
		return err
	}
	repo := s.repoDir(old)
	aside := repo + ".before-" + s.now().UTC().Format("20060102T150405")
	if err := os.Rename(repo, aside); err != nil {
		return err
	}
	if err := os.Rename(fresh, repo); err != nil {
		os.Rename(aside, repo)
		return err
	}
	return nil
}
