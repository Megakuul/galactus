package project

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

var memoryFiles = core.MemoryFiles

// Memory reads the memory files from the tip of the default branch in
// repo.git. It refreshes from GitHub at most every RefreshInterval and falls
// back to the local state when GitHub is unreachable. Missing files are empty.
func (s *Service) Memory(ctx context.Context, projectID string) (core.Memory, error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return core.Memory{}, err
	}
	unlock := s.lock(p.ID)
	defer unlock()
	_ = s.refresh(ctx, &p, s.RefreshInterval) // stale memory beats no memory

	repo := s.repoDir(p)
	ref := "refs/heads/" + p.DefaultBranch
	if sha, err := s.revParse(ctx, repo, ref); err != nil || sha == "" {
		return core.Memory{}, err
	}
	es, err := s.lsTree(ctx, repo, append([]string{ref, "--"}, memoryFiles...)...)
	if err != nil {
		return core.Memory{}, err
	}
	got := map[string]string{}
	for _, e := range es {
		if e.typ != "blob" {
			continue
		}
		b, err := s.blob(ctx, repo, e.sha)
		if err != nil {
			return core.Memory{}, err
		}
		got[e.path] = string(b)
	}
	return core.Memory{
		Idea:         got[memoryFiles[0]],
		Requirements: got[memoryFiles[1]],
		Status:       got[memoryFiles[2]],
		Decisions:    got[memoryFiles[3]],
	}, nil
}

// checkMemoryOnly refuses, for a session that is only to write the missing
// memory files (core.WithMemoryOnly), commits that touch anything else: the
// promise to the user is that nothing in the repository is overwritten.
func (s *Service) checkMemoryOnly(ctx context.Context, repo, base, tip string) error {
	if !core.MemoryOnly(ctx) {
		return nil
	}
	from, err := s.git(ctx, repo, "merge-base", base, tip)
	if err != nil {
		return err
	}
	out, err := s.git(ctx, repo, "diff", "--name-only", "--no-renames", "-z", from, tip)
	if err != nil {
		return err
	}
	var bad []string
	for _, path := range strings.Split(out, "\x00") {
		if path == "" {
			continue
		}
		if slices.Contains(memoryFiles, path) {
			es, err := s.lsTree(ctx, repo, base, "--", path)
			if err != nil {
				return err
			}
			if len(es) == 0 {
				continue
			}
			if es[0].typ == "blob" {
				b, err := s.blob(ctx, repo, es[0].sha)
				if err != nil {
					return err
				}
				if strings.TrimSpace(string(b)) == "" {
					continue
				}
			}
		}
		bad = append(bad, path)
	}
	if len(bad) == 0 {
		return nil
	}
	more := ""
	if len(bad) > 10 {
		more = fmt.Sprintf(" and %d more", len(bad)-10)
		bad = bad[:10]
	}
	return invalid("not delivered: this session only writes the project memory files that are missing, and its commits change %s%s. "+
		"Take those changes out of the commits (`git checkout origin/<default branch> -- <path>`, or `git rm` for what is new, then amend) and deliver again. "+
		"What else should change belongs into docs/STATUS.md or your answer", strings.Join(bad, ", "), more)
}
