package project

// Repositories that Galactus creates on GitHub are written down until their
// project is finished. GitHub refuses the name the next time, also when it is
// Galactus itself that has used it and was cut off before the first push.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Kept under made/<owner/name, lower case> in Store KV.
type madeRepo struct {
	// Project is the one it was created for, which may not exist.
	Project string `json:"project"`
	// Made: GitHub confirmed it. Else it was about to be, where there was none
	// of that name.
	Made bool      `json:"made"`
	At   time.Time `json:"at"`
}

// unconfirmedFor is how long a repository that appeared after an attempt
// without an answer counts as Galactus's own.
const unconfirmedFor = time.Hour

func madeKey(repo string) string { return "made/" + strings.ToLower(repo) }

func (s *Service) noteMade(ctx context.Context, repo string, m madeRepo) error {
	m.At = s.now()
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return s.store.KVPut(context.WithoutCancel(ctx), kvNamespace, madeKey(repo), b)
}

func (s *Service) madeBefore(ctx context.Context, repo string) (madeRepo, bool) {
	var m madeRepo
	b, err := s.store.KVGet(ctx, kvNamespace, madeKey(repo))
	ok := err == nil && json.Unmarshal(b, &m) == nil && (m.Made || s.now().Sub(m.At) < unconfirmedFor)
	return m, ok
}

func (s *Service) forgetMade(ctx context.Context, repo string) {
	_ = s.store.KVDelete(context.WithoutCancel(ctx), kvNamespace, madeKey(repo))
}

// makeRepo creates a repository for a project. again is set when that exists
// because an earlier attempt of Galactus created it. The caller calls
// forgetMade when the project uses it.
func (s *Service) makeRepo(ctx context.Context, gh *githubClient, owner, name, description, projectID string) (full string, again bool, err error) {
	want := owner + "/" + name
	before, known := s.madeBefore(ctx, want)
	if !known && gh.repoMissing(ctx, want) {
		if err := s.noteMade(ctx, want, madeRepo{Project: projectID}); err != nil {
			return "", false, err
		}
	}
	full, err = gh.createRepo(ctx, owner, name, description)
	var ae *apiError
	switch {
	case err == nil:
		return full, false, s.noteMade(ctx, full, madeRepo{Project: projectID, Made: true})
	case known && errors.Is(err, core.ErrInvalid) && !gh.repoMissing(ctx, want):
		if taken := s.linked(ctx, want); taken || before.Project != projectID && !s.untouched(ctx, want) {
			return "", false, err
		}
		return want, true, nil
	case errors.Is(err, core.ErrInvalid) || errors.As(err, &ae) && ae.Status < 500:
		s.forgetMade(ctx, want) // refused; without an answer it may exist
	}
	return "", false, err
}

func (s *Service) linked(ctx context.Context, repo string) bool {
	all, err := s.store.ListProjects(ctx)
	if err != nil {
		return true
	}
	for _, p := range all {
		if strings.EqualFold(p.GitHubRepo, repo) {
			return true
		}
	}
	return false
}

// untouched reports whether a repository holds no more than Galactus puts into
// a new one: nothing, or one commit.
func (s *Service) untouched(ctx context.Context, repo string) bool {
	tmp, err := os.MkdirTemp(s.cfg.ProjectsDir(), ".look-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(tmp)
	if _, err := s.gitAuth(ctx, tmp, repo, "clone", "--bare", "--quiet", s.remoteURL(repo), "r"); err != nil {
		return false
	}
	n, err := s.git(ctx, tmp+"/r", "rev-list", "--count", "--all")
	return err == nil && (n == "0" || n == "1")
}

// adoptRemote takes a repository that an earlier attempt created on GitHub.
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

// outagePauses are the waits of a new project for a GitHub that cannot be
// reached for a moment.
var outagePauses = []time.Duration{time.Second, 3 * time.Second, 8 * time.Second, 15 * time.Second}

// unreachable reports whether an error is about the way to GitHub or GitHub
// itself being down, and not about what was asked of it.
func unreachable(err error) bool {
	var (
		ae *apiError
		ue *url.Error
		ge *gitError
	)
	switch {
	case errors.As(err, &ae):
		return ae.Status >= 500
	case errors.As(err, &ue):
		return true
	case errors.As(err, &ge):
		for _, s := range []string{"Could not resolve", "Failed to connect", "Couldn't connect", "Connection ", "timed out", "Operation too slow",
			"early EOF", "hung up unexpectedly", "RPC failed", "unexpected disconnect", "SSL_", "TLS ", "returned error: 5"} {
			if strings.Contains(ge.msg, s) {
				return true
			}
		}
	}
	return false
}

// throughOutage repeats what may be repeated while GitHub cannot be reached.
func throughOutage(ctx context.Context, do func() error) error {
	err := do()
	for _, wait := range outagePauses {
		if err == nil || !unreachable(err) {
			break
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
		err = do()
	}
	return err
}
