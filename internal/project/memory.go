package project

import (
	"context"

	"github.com/megakuul/galactus/internal/core"
)

var memoryFiles = []string{"docs/IDEA.md", "docs/REQUIREMENTS.md", "docs/STATUS.md", "docs/DECISIONS.md"}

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
