package project

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// SetRepository links a project to another GitHub repository, or a project
// that had none to its first. What happens depends on what is there:
//
//   - A repository with the project's history (renamed, moved, forked, or the
//     copy of a local project): the link changes. Sessions keep their working
//     trees and push to the new repository from now on. Commits that are only
//     here are pushed as a fast-forward; if the repository has commits of its
//     own as well, the change is refused.
//   - An empty repository: the project's default branch is pushed as its first,
//     then as above.
//   - A repository with another history: refused for a project that had none,
//     because its code is nowhere else. Otherwise Galactus's copy is replaced.
//     The working trees of open sessions could not be pushed any more, so none
//     may be left. The old copy stays on disk beside the new one.
//
// The project is not changed when it fails.
func (s *Service) SetRepository(ctx context.Context, id, repo string) (core.Project, error) {
	repo = strings.TrimSpace(repo)
	if !validRepo(repo) {
		return core.Project{}, invalid("github_repo %q is not owner/name", repo)
	}
	// What is deployed follows the repository.
	if s.Gate != nil {
		if err := s.Gate.ByHand(ctx, id); err != nil {
			return core.Project{}, err
		}
	}
	if err := s.repoTaken(ctx, id, repo); err != nil {
		return core.Project{}, err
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
	defer s.disks.RemoveBelow(context.WithoutCancel(ctx), tmp)
	fresh := filepath.Join(tmp, "repo.git")
	if err := s.disks.Mkdir(fresh); err != nil {
		return core.Project{}, err
	}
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
		switch {
		case related:
			if err = s.pushMissing(ctx, fresh, repo, head); err == nil {
				err = s.moveOrigin(ctx, p, next)
			}
		case p.GitHubRepo == "":
			_, newest, _ := s.commitsBetween(ctx, fresh, "", "refs/heads/"+head)
			err = fmt.Errorf("%w: %s has a history of its own (its newest commit is %q), and this project's code exists only here, so it is not replaced. Link an empty repository, without a README or licence, or let Galactus create a new one. To work on the code in %s, create a new project from it",
				core.ErrConflict, repo, newest, repo)
		default:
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
	next = withDefaults(next)
	if err := s.store.PutProject(ctx, next); err != nil {
		return core.Project{}, err
	}
	s.publish(core.TopicProject, next)
	s.iconMoved(p.ID)
	return next, nil
}

// CreateRepository creates a private GitHub repository for a project that
// exists and links the project to it. repo is "owner/name"; empty, it is the
// default owner and the project's short name.
func (s *Service) CreateRepository(ctx context.Context, id, repo string) (core.Project, error) {
	if s.Gate != nil {
		if err := s.Gate.ByHand(ctx, id); err != nil {
			return core.Project{}, err
		}
	}
	p, err := s.activeProject(ctx, id)
	if err != nil {
		return core.Project{}, err
	}
	if repo = strings.TrimSpace(repo); repo == "" {
		owner, _, _ := s.identity()
		repo = owner + "/" + p.Slug
	}
	if !validRepo(repo) {
		return core.Project{}, invalid("github_repo %q is not owner/name", repo)
	}
	owner, name, _ := strings.Cut(repo, "/")
	gh, err := s.githubToCreate(ctx, owner)
	if err != nil {
		return core.Project{}, err
	}
	var full string
	err = throughOutage(ctx, func() (err error) {
		full, _, err = s.makeRepo(ctx, gh, owner, name, p.Name, id)
		return err
	})
	if err != nil {
		return core.Project{}, err
	}
	var next core.Project
	err = throughOutage(ctx, func() (err error) {
		next, err = s.SetRepository(ctx, id, full)
		return err
	})
	if err != nil {
		return core.Project{}, fmt.Errorf("%s was created on GitHub and is empty, but the project could not be linked to it: %w", full, err)
	}
	s.forgetMade(ctx, full)
	return next, nil
}

// pushMissing gives the default branch head of repo the commits of the
// project it lacks. fresh is a clone of repo in which refs/galactus/before is
// the project's default branch. Like a delivery it only ever fast-forwards.
func (s *Service) pushMissing(ctx context.Context, fresh, repo, head string) error {
	ours, theirs := "refs/galactus/before", "refs/heads/"+head
	here, newestHere, err := s.commitsBetween(ctx, fresh, theirs, ours)
	if err != nil || here == 0 {
		return err
	}
	there, newestThere, err := s.commitsBetween(ctx, fresh, ours, theirs)
	if err != nil {
		return err
	}
	if there > 0 {
		return fmt.Errorf("%w: the project and %s went different ways, and nothing was changed. Only here: %s, the newest %q. Only in %s on GitHub: %s, the newest %q. Bring both together in one of the two places first, or link an empty repository",
			core.ErrConflict, repo, countCommits(here), newestHere, head, countCommits(there), newestThere)
	}
	if _, err := s.gitAuth(ctx, fresh, repo, "push", "--quiet", s.remoteURL(repo), ours+":"+theirs); err != nil {
		return fmt.Errorf("%s lacks %s of this project, and pushing to its branch %s failed, so nothing was changed (is the branch protected on GitHub?): %w", repo, countCommits(here), head, err)
	}
	return nil
}

func countCommits(n int) string {
	if n == 1 {
		return "1 commit"
	}
	return fmt.Sprintf("%d commits", n)
}

// commitsBetween counts the commits of to that from lacks (all of them if
// from is empty) and returns the subject of the newest.
func (s *Service) commitsBetween(ctx context.Context, dir, from, to string) (int, string, error) {
	if from != "" {
		to = from + ".." + to
	}
	out, err := s.git(ctx, dir, "rev-list", "--count", to)
	if err != nil {
		return 0, "", err
	}
	n, err := strconv.Atoi(out)
	if err != nil || n == 0 {
		return 0, "", err
	}
	newest, err := s.git(ctx, dir, "log", "-1", "--format=%s", to)
	return n, newest, err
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
			// Contained in the new one, unless GitHub's branch was rewritten
			// just now.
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
	s.forgetShared(old)
	return nil
}
