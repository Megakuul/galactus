package project

import (
	"context"
	"fmt"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// githubMaxFile is the largest file GitHub takes. It refuses the whole push
// for one more byte, also when a later commit deletes the file again.
const githubMaxFile = 100 << 20

// checkLargeFiles refuses to push tip to GitHub with a file GitHub would
// refuse, and says which it is. repo is repo.git with refs/remotes/origin/*
// current.
func (s *Service) checkLargeFiles(ctx context.Context, p core.Project, repo, tip string) error {
	return s.checkFilesOver(ctx, p, repo, tip, githubMaxFile)
}

func (s *Service) checkFilesOver(ctx context.Context, p core.Project, repo, tip string, most int64) error {
	if p.GitHubRepo == "" {
		return nil
	}
	out, err := s.git(ctx, repo, "rev-list", "--objects", "--no-object-names", fmt.Sprintf("--filter=blob:limit=%d", most+1), "--filter-print-omitted", tip, "--not", "--remotes=origin")
	if err != nil {
		return err
	}
	var found []string
	for line := range strings.Lines(out) {
		blob, ok := strings.CutPrefix(strings.TrimSpace(line), "~")
		if !ok || len(found) == 5 {
			continue
		}
		where, err := s.git(ctx, repo, "log", "--format=%h", "--name-only", "--diff-filter=AMR", "--no-renames", "--diff-merges=first-parent", "--find-object="+blob, tip, "--not", "--remotes=origin")
		if err != nil {
			return err
		}
		size, err := s.git(ctx, repo, "cat-file", "-s", blob)
		if err != nil {
			return err
		}
		commit, names, _ := strings.Cut(strings.TrimSpace(where), "\n")
		name, _, _ := strings.Cut(strings.TrimSpace(names), "\n")
		found = append(found, fmt.Sprintf("%s in commit %s has %s bytes", name, commit, strings.TrimSpace(size)))
	}
	if len(found) == 0 {
		return nil
	}
	return invalid("nothing was pushed: GitHub refuses files over 100 MiB, and %s. Take it out of the commit that added it "+
		"(`git rm --cached <path>` and `git commit --amend`, or `git rebase -i` for an earlier one; deleting it in a new commit is not enough), "+
		"then run `galactus ship` again. Of a 3D model only the light version belongs into the repository: `galactus shrink3d --help`", strings.Join(found, "; "))
}
