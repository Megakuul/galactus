package project

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

func effectiveAutoPush(v string) string {
	if v == core.AutoPushOff {
		return core.AutoPushOff
	}
	return core.AutoPushOn
}

func checkAutoPushValue(v string) (string, error) {
	switch v {
	case "", core.AutoPushOn, core.AutoPushOff:
		return effectiveAutoPush(v), nil
	}
	return "", invalid("auto_push must be %q or %q, not %q", core.AutoPushOn, core.AutoPushOff, v)
}

// AutoPush sends what a session committed to its branch on GitHub, for a
// project that has this on. sessionID is Session.Checkout(). It does
// nothing, and returns the zero result, when there is nothing new.
//
// While a pull request of the branch is open, the branch is what the user is
// reviewing: only OpenPR moves it then, and the result names the pull
// request that held the commits back.
func (s *Service) AutoPush(ctx context.Context, projectID, sessionID string) (core.PushResult, error) {
	var res core.PushResult
	p, err := s.activeProject(ctx, projectID)
	if err != nil {
		return res, err
	}
	if p.GitHubRepo == "" || effectiveAutoPush(p.AutoPush) != core.AutoPushOn {
		return res, nil
	}
	unlock := s.lock(p.ID)
	defer unlock()
	branch, err := s.sessionBranch(ctx, p, sessionID)
	if err != nil {
		return res, err
	}
	n, err := s.newCommits(ctx, p, sessionID, branch)
	if err != nil || n == 0 {
		return res, err
	}
	gh, err := s.github(ctx, p.GitHubRepo)
	if err != nil {
		return res, err
	}
	open, err := gh.openPulls(ctx, p.GitHubRepo, branch)
	if err != nil {
		return res, err
	}
	res = core.PushResult{Branch: branch, Commits: n}
	if len(open) > 0 {
		res.HeldBy = open[0].Number
		return res, nil
	}
	if _, err := s.push(ctx, p, sessionID, sessionID, false); errors.Is(err, core.ErrApproval) {
		return core.PushResult{}, nil // it goes there once the owner approved it
	} else if err != nil {
		return core.PushResult{}, err
	}
	return res, nil
}

// newCommits counts the commits of the session branch that are neither in
// what Galactus pushed last nor in the default branch. It asks nobody but
// the local repositories. Callers hold the project lock.
func (s *Service) newCommits(ctx context.Context, p core.Project, sessionID, branch string) (int, error) {
	dir, err := s.existingCheckout(p, sessionID)
	if err != nil {
		return 0, err
	}
	sha, err := s.collect(ctx, p, dir, branch)
	if err != nil || sha == "" {
		return 0, err
	}
	repo := s.repoDir(p)
	args := []string{"rev-list", "--count", sha}
	for _, ref := range []string{"refs/galactus/pushed/" + branch, "refs/remotes/origin/" + branch, "refs/heads/" + p.DefaultBranch} {
		known, err := s.revParse(ctx, repo, ref)
		if err != nil {
			return 0, err
		}
		if known != "" {
			args = append(args, "^"+known)
		}
	}
	out, err := s.git(ctx, repo, args...)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// openPulls lists the open pull requests of a branch.
func (c *githubClient) openPulls(ctx context.Context, repo, branch string) ([]ghPull, error) {
	owner, _, _ := strings.Cut(repo, "/")
	q := url.Values{"state": {"open"}, "head": {owner + ":" + branch}}
	var open []ghPull
	err := c.do(ctx, http.MethodGet, "/repos/"+repo+"/pulls?"+q.Encode(), nil, &open)
	return open, err
}
