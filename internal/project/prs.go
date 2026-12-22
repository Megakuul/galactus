package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// kvNamespace is this package's space in Store KV. Pull requests are kept
// under pr/<projectID>/<number>, one record per pull request: updating a
// pull request refreshes its record but keeps the time it was first opened.
const kvNamespace = "project"

func prKey(projectID string, number int) string {
	return fmt.Sprintf("pr/%s/%010d", projectID, number)
}

// recordPR stores the pull request and returns the record as stored. A
// store failure is logged, not returned: the pull request exists on GitHub
// either way, and the caller must still learn about it.
func (s *Service) recordPR(ctx context.Context, rec core.PullRequestOpened) core.PullRequestOpened {
	key := prKey(rec.ProjectID, rec.PR.Number)
	if b, err := s.store.KVGet(ctx, kvNamespace, key); err == nil {
		var old core.PullRequestOpened
		if json.Unmarshal(b, &old) == nil && !old.OpenedAt.IsZero() {
			rec.OpenedAt = old.OpenedAt
		}
	} else if !errors.Is(err, core.ErrNotFound) {
		s.warn("project: cannot read pull request record", "key", key, "err", err)
	}
	b, err := json.Marshal(rec)
	if err == nil {
		err = s.store.KVPut(ctx, kvNamespace, key, b)
	}
	if err != nil {
		s.warn("project: cannot record pull request", "project", rec.ProjectID, "pr", rec.PR.Number, "err", err)
	}
	return rec
}

// PullRequests returns the recorded pull requests, newest first. projectID
// "" = all projects; limit <= 0 = 100.
func (s *Service) PullRequests(ctx context.Context, projectID string, limit int) ([]core.PullRequestOpened, error) {
	if limit <= 0 {
		limit = 100
	}
	all, err := s.store.KVList(ctx, kvNamespace)
	if err != nil {
		return nil, err
	}
	prefix := "pr/"
	if projectID != "" {
		prefix += projectID + "/"
	}
	out := []core.PullRequestOpened{}
	for k, v := range all {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		var rec core.PullRequestOpened
		if err := json.Unmarshal(v, &rec); err != nil {
			s.warn("project: skipping unreadable pull request record", "key", k, "err", err)
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].OpenedAt.Equal(out[j].OpenedAt) {
			return out[i].OpenedAt.After(out[j].OpenedAt)
		}
		if out[i].ProjectID != out[j].ProjectID {
			return out[i].ProjectID < out[j].ProjectID
		}
		return out[i].PR.Number > out[j].PR.Number
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
