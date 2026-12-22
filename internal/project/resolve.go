package project

import (
	"context"
	"fmt"
	"os"
	"strings"
	"unicode"

	"github.com/megakuul/galactus/internal/core"
)

// ResolveCommit resolves what a deployment should build, so that callers do
// not need to know the directory layout. sessionID is Session.Checkout() or
// "" for the default branch. ref "" means the tip of that branch; otherwise
// ref is any commit-ish that must be reachable from the session branch or
// from the default branch, so a session cannot name an arbitrary object
// (another session's branch, a dangling commit) - anything else is rejected
// with core.ErrInvalid.
//
// For a session the branch is first collected from its checkout into
// repo.git over upload-pack, as Push does. For the default branch GitHub is
// fetched first (bounded by CheckoutFetchTimeout, falling back to the last
// fetched state). gitDir is repo.git; the caller may only read it, with its
// own scrubbed git invocation (e.g. `git archive`), and commit is the full
// object ID.
func (s *Service) ResolveCommit(ctx context.Context, projectID, sessionID, ref string) (gitDir string, commit string, err error) {
	if err := validCommitish(ref); err != nil {
		return "", "", err
	}
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return "", "", err
	}
	unlock := s.lock(p.ID)
	defer unlock()
	repo := s.repoDir(p)

	if sessionID == "" || ref != "" {
		if err := s.refreshBounded(ctx, &p); err != nil {
			if ctx.Err() != nil {
				return "", "", ctx.Err()
			}
			s.warn("project: GitHub unreachable, resolving against the last fetched state", "project", p.Slug, "err", err)
		}
	}
	defaultTip, err := s.revParse(ctx, repo, "refs/heads/"+p.DefaultBranch)
	if err != nil {
		return "", "", err
	}

	sessionTip := ""
	if sessionID != "" {
		branch, err := s.sessionBranch(ctx, p, sessionID)
		if err != nil {
			return "", "", err
		}
		dir, err := s.sessionDir(p, sessionID)
		if err != nil {
			return "", "", err
		}
		if _, err := os.Lstat(dir); err == nil {
			if has, err := s.sessionHasBranch(ctx, p, dir, branch); err != nil {
				return "", "", err
			} else if has {
				if _, err := s.collect(ctx, p, dir, branch); err != nil {
					return "", "", err
				}
			}
		}
		// A released checkout leaves its branch in repo.git.
		if sessionTip, err = s.revParse(ctx, repo, "refs/heads/"+branch); err != nil {
			return "", "", err
		}
		if sessionTip == "" {
			return "", "", fmt.Errorf("%w: session %s has no branch %s", core.ErrNotFound, sessionID, branch)
		}
	}

	if ref == "" {
		if sessionTip != "" {
			return repo, sessionTip, nil
		}
		if defaultTip == "" {
			return "", "", fmt.Errorf("%w: default branch %s has no commits", core.ErrNotFound, p.DefaultBranch)
		}
		return repo, defaultTip, nil
	}

	commit, err = s.git(ctx, repo, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	format, ferr := s.objectFormat(ctx, p)
	if ferr != nil {
		return "", "", ferr
	}
	if err != nil || !format.isOID(commit) {
		return "", "", invalid("%q does not name a commit in project %s", ref, p.Slug)
	}
	for _, tip := range []string{sessionTip, defaultTip} {
		if tip == "" {
			continue
		}
		if ok, err := s.isAncestor(ctx, repo, commit, tip); err != nil {
			return "", "", err
		} else if ok {
			return repo, commit, nil
		}
	}
	where := "the default branch " + p.DefaultBranch
	if sessionID != "" {
		where = "the session branch or " + where
	}
	return "", "", invalid("commit %s (%q) is not on %s", shortSHA(commit), ref, where)
}

// validCommitish rejects refs that could be read as options or that carry
// anything but a plain revision expression.
func validCommitish(ref string) error {
	if ref == "" {
		return nil
	}
	if len(ref) > 256 || strings.HasPrefix(ref, "-") {
		return invalid("ref %q is not a commit-ish", ref)
	}
	for _, r := range ref {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return invalid("ref %q is not a commit-ish", ref)
		}
	}
	return nil
}
