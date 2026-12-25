package project

// A push onto the default branch is written down before it is made. Whether it
// arrived is not known when galactusd or the connection ends in the middle:
// then the default branch is asked, by the next delivery of the same commit or
// by FinishDeliveries, and the record and the message about it are made up for.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Kept under delivering/<projectID>/<commit> in Store KV.
const deliveringPrefix = "delivering/"

func deliveringKey(projectID, commit string) string {
	return deliveringPrefix + projectID + "/" + commit
}

// begunDelivery returns what is known of a push that was begun and not
// recorded.
func (s *Service) begunDelivery(ctx context.Context, projectID, commit string) (core.Delivered, bool) {
	var rec core.Delivered
	b, err := s.store.KVGet(ctx, kvNamespace, deliveringKey(projectID, commit))
	return rec, err == nil && json.Unmarshal(b, &rec) == nil
}

func (s *Service) beginDelivery(ctx context.Context, rec core.Delivered) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return s.store.KVPut(ctx, kvNamespace, deliveringKey(rec.ProjectID, rec.Commit), b)
}

// endDelivery forgets a push that was recorded, or did not happen.
func (s *Service) endDelivery(ctx context.Context, rec core.Delivered) {
	if err := s.store.KVDelete(context.WithoutCancel(ctx), kvNamespace, deliveringKey(rec.ProjectID, rec.Commit)); err != nil && !errors.Is(err, core.ErrNotFound) {
		s.warn("project: cannot forget a delivery that has ended", "project", rec.ProjectID, "commit", rec.Commit, "err", err)
	}
}

// FinishDeliveries records the deliveries of an earlier galactusd that arrived
// and were not recorded. It asks GitHub until it has an answer for each. One
// that did not arrive is made again by whoever asked for it: the agent, whose
// turn goes on, or the page, which sends its request again.
func (s *Service) FinishDeliveries(ctx context.Context) {
	for pause := 10 * time.Second; ; pause = min(2*pause, 10*time.Minute) {
		if s.finishDeliveries(ctx) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}

// finishDeliveries returns false when some have to be asked for again.
func (s *Service) finishDeliveries(ctx context.Context) bool {
	all, err := s.store.KVList(ctx, kvNamespace)
	if err != nil {
		return false
	}
	done := true
	for k, v := range all {
		if !strings.HasPrefix(k, deliveringPrefix) {
			continue
		}
		var rec core.Delivered
		if json.Unmarshal(v, &rec) != nil {
			_ = s.store.KVDelete(ctx, kvNamespace, k)
			continue
		}
		if err := s.finishDelivery(ctx, rec); err != nil {
			s.warn("project: whether a delivery arrived is not known yet", "project", rec.ProjectID, "commit", rec.Commit, "err", err)
			done = false
		}
	}
	return done
}

func (s *Service) finishDelivery(ctx context.Context, rec core.Delivered) error {
	p, err := s.activeProject(ctx, rec.ProjectID)
	if errors.Is(err, core.ErrNotFound) || errors.Is(err, core.ErrConflict) {
		s.endDelivery(ctx, rec)
		return nil
	}
	if err != nil {
		return err
	}
	arrived := false
	unlock := s.lock(p.ID)
	defer func() {
		unlock()
		if arrived {
			s.publish(core.TopicDelivery, rec)
		}
	}()
	if _, open := s.begunDelivery(ctx, p.ID, rec.Commit); !open {
		return nil // the same commit was delivered meanwhile
	}
	if err := s.refresh(ctx, &p, 0); err != nil {
		return err
	}
	tip := "refs/heads/" + rec.Branch
	if p.GitHubRepo != "" {
		tip = "refs/remotes/origin/" + rec.Branch
	}
	repo := s.repoDir(p)
	if sha, err := s.revParse(ctx, repo, tip); err != nil {
		return err
	} else if sha == "" {
		s.endDelivery(ctx, rec)
		return nil
	}
	has, err := s.isAncestor(ctx, repo, rec.Commit, tip)
	if err != nil {
		return err
	}
	if !has {
		s.endDelivery(ctx, rec)
		return nil
	}
	s.recordDelivery(ctx, rec)
	arrived = true
	return nil
}
