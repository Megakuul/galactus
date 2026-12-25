package project

// A project that a restart kept from being finished. What its creation leaves
// behind is written down, so that the page's repeated request takes its place
// instead of making a second one beside it.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Kept under creating/<project ID> in Store KV.
const creatingPrefix = "creating/"

type creating struct {
	Slug string `json:"slug"`
	// Remote is the repository about to be created on GitHub, where there was
	// none of that name.
	Remote string    `json:"remote,omitempty"`
	At     time.Time `json:"at"`
}

func (s *Service) noteCreating(ctx context.Context, id string, c creating) error {
	c.At = s.now()
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return s.store.KVPut(ctx, kvNamespace, creatingPrefix+id, b)
}

func (s *Service) endCreating(ctx context.Context, id string) {
	_ = s.store.KVDelete(context.WithoutCancel(ctx), kvNamespace, creatingPrefix+id)
}

// clearCreating removes the directory of a creation that ended in the middle
// and returns what is known of it. The caller holds createMu.
func (s *Service) clearCreating(ctx context.Context, id string) (creating, error) {
	var c creating
	b, err := s.store.KVGet(ctx, kvNamespace, creatingPrefix+id)
	if errors.Is(err, core.ErrNotFound) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if json.Unmarshal(b, &c) != nil || c.Slug == "" || c.Slug != slugify(c.Slug) {
		return creating{}, nil
	}
	if _, err := s.store.GetProjectBySlug(ctx, c.Slug); err == nil {
		return c, nil // finished, and only the note was left
	} else if !errors.Is(err, core.ErrNotFound) {
		return c, err
	}
	return c, os.RemoveAll(filepath.Join(s.cfg.ProjectsDir(), c.Slug))
}

// clearCreations does it for those begun before a moment, which nobody asked
// for again.
func (s *Service) clearCreations(ctx context.Context, before time.Time) {
	all, _ := s.store.KVList(ctx, kvNamespace)
	for k, v := range all {
		id, ok := strings.CutPrefix(k, creatingPrefix)
		if !ok {
			continue
		}
		s.createMu.Lock()
		var c creating
		b, err := s.store.KVGet(ctx, kvNamespace, k)
		if err == nil && string(b) == string(v) && json.Unmarshal(b, &c) == nil && c.At.Before(before) {
			if _, err := s.clearCreating(ctx, id); err != nil {
				s.warn("project: cannot remove what an unfinished project left", "slug", c.Slug, "err", err)
			} else {
				s.endCreating(ctx, id)
			}
		}
		s.createMu.Unlock()
	}
}

// Recover finishes what an earlier galactusd left: deliveries, and the remains
// of projects that were not finished.
func (s *Service) Recover(ctx context.Context) {
	began := s.now()
	s.FinishDeliveries(ctx)
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Minute): // long after a page's last repetition
		s.clearCreations(ctx, began)
	}
}

// adoptRemote takes the repository that an earlier attempt created on GitHub.
func (s *Service) adoptRemote(ctx context.Context, p *core.Project, files map[string]file) error {
	if err := os.RemoveAll(s.repoDir(*p)); err != nil {
		return err
	}
	s.forgetFormat(*p)
	empty, err := s.cloneExisting(ctx, p)
	if err != nil || !empty {
		return err
	}
	if err := s.buildInitial(ctx, p, files, formatSHA1); err != nil {
		return err
	}
	return s.firstPush(ctx, p, files)
}

// repoMissing reports whether GitHub says that there is no such repository.
func (c *githubClient) repoMissing(ctx context.Context, repo string) bool {
	var ae *apiError
	err := c.do(ctx, http.MethodGet, "/repos/"+repo, nil, nil)
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}
