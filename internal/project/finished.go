package project

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Automatic cleanup removes working trees nobody looks at any more, so it
// asks for more than ReleaseCheckout does. There, commits are safe once they
// are anywhere on GitHub. But every session branch is pushed there by itself
// (AutoPush), so that alone does not mean that anybody received the work.

// finishedFetchAge is how old the last look at GitHub may be when deciding
// whether work has arrived: it may have been merged there.
const finishedFetchAge = 10 * time.Minute

// Unfinished says what of a checkout's work was not delivered: changes that
// are not committed, commits that are only here, and commits that are
// neither on the default branch nor what a pull request shows. "" when
// everything is delivered or there is no checkout. An error means that it
// cannot be told. sessionID is Session.Checkout().
func (s *Service) Unfinished(ctx context.Context, projectID, sessionID string) (string, error) {
	return s.finished(ctx, projectID, sessionID, false)
}

// Unsaved says what removing a checkout would lose: changes that are not
// committed and commits that are only there. "" for nothing, also when there
// is no checkout.
func (s *Service) Unsaved(ctx context.Context, projectID, sessionID string) (string, error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return "", err
	}
	unlock := s.lock(p.ID)
	defer unlock()
	dir, err := s.existingCheckout(p, sessionID)
	if errors.Is(err, core.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	in, err := s.inspect(ctx, p, dir)
	if err != nil {
		return "", err
	}
	return in.wouldLose(p), nil
}

// ReleaseFinished removes a checkout if Unfinished has nothing to say about
// it, in one step. Otherwise it returns an error wrapping core.ErrConflict
// with what is missing and leaves the checkout alone.
func (s *Service) ReleaseFinished(ctx context.Context, projectID, sessionID string) error {
	left, err := s.finished(ctx, projectID, sessionID, true)
	if err == nil && left != "" {
		err = fmt.Errorf("%w: %s", core.ErrConflict, left)
	}
	return err
}

func (s *Service) finished(ctx context.Context, projectID, sessionID string, remove bool) (string, error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return "", err
	}
	branch, err := s.sessionBranch(ctx, p, sessionID)
	if err != nil {
		return "", err
	}
	unlock := s.lock(p.ID)
	defer unlock()
	dir, err := s.existingCheckout(p, sessionID)
	if errors.Is(err, core.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if err := s.refreshRecent(ctx, &p); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		// What was fetched last still counts: it can only be behind.
		s.warn("project: GitHub unreachable, judging finished work by the last fetched state", "project", p.Slug, "err", err)
	}
	left, err := s.unfinished(ctx, p, dir, branch)
	if err != nil || left != "" || !remove {
		return left, err
	}
	if has, err := s.sessionHasBranch(ctx, p, dir, branch); err != nil {
		return "", err
	} else if has {
		if _, err := s.collect(ctx, p, dir, branch); err != nil {
			return "", fmt.Errorf("keep session branch before removing checkout: %w", err)
		}
	}
	return "", s.removeCheckout(p, sessionID, dir)
}

func (s *Service) refreshRecent(ctx context.Context, p *core.Project) error {
	if s.CheckoutFetchTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.CheckoutFetchTimeout)
		defer cancel()
	}
	return s.refresh(ctx, p, finishedFetchAge)
}

// unfinished is Unfinished for a checkout that exists. Callers hold the
// project lock.
func (s *Service) unfinished(ctx context.Context, p core.Project, dir, branch string) (string, error) {
	in, err := s.inspect(ctx, p, dir)
	if err != nil {
		return "", err
	}
	if in.Uncommitted > 0 {
		return in.wouldLose(p), nil
	}
	refs, err := s.sessionRefs(ctx, p, dir)
	if err != nil {
		return "", err
	}
	repo := s.repoDir(p)
	def, err := s.revParse(ctx, repo, "refs/heads/"+p.DefaultBranch)
	if err != nil {
		return "", err
	}
	if def == "" {
		return "", fmt.Errorf("default branch %s has no commits", p.DefaultBranch)
	}
	// A pull request that was merged by squashing leaves commits that are
	// nowhere else once GitHub has deleted the branch. They are delivered
	// all the same, so the pull request is asked about before Unpushed.
	tip := refs["refs/heads/"+branch]
	pr, err := s.branchPull(ctx, p, branch)
	if err != nil {
		return "", err
	}
	received := tip != "" && pr != nil && pr.Head.SHA == tip && (pr.State == "open" || pr.MergedAt != nil)
	names := make([]string, 0, len(refs))
	for name := range refs {
		if name == "HEAD" || name == "refs/stash" || strings.HasPrefix(name, "refs/heads/") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		sha := refs[name]
		if received && sha == tip {
			continue
		}
		n, err := s.missingFrom(ctx, repo, sha, def)
		if err != nil {
			return "", err
		}
		if n == 0 {
			continue
		}
		if in.Unpushed > 0 {
			return in.wouldLose(p), nil
		}
		what := fmt.Sprintf("%s on %s that %s does not have and no pull request shows", commits(n), strings.TrimPrefix(name, "refs/heads/"), p.DefaultBranch)
		if pr != nil && pr.State != "open" && pr.MergedAt == nil && sha == pr.Head.SHA {
			what = fmt.Sprintf("%s in pull request #%d, which was closed without being merged", commits(n), pr.Number)
		}
		return what, nil
	}
	return "", nil
}

func commits(n int) string {
	if n == 1 {
		return "1 commit"
	}
	return strconv.Itoa(n) + " commits"
}

// missingFrom counts the commits of sha that def does not contain. A commit
// repo.git does not have at all counts as one: it can only be in the
// checkout.
func (s *Service) missingFrom(ctx context.Context, repo, sha, def string) (int, error) {
	if known, err := s.revParse(ctx, repo, sha); err != nil {
		return 0, err
	} else if known == "" {
		return 1, nil
	}
	out, err := s.git(ctx, repo, "rev-list", "--count", sha, "^"+def)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// ghPullState is a pull request with what became of it.
type ghPullState struct {
	Number   int        `json:"number"`
	State    string     `json:"state"`
	MergedAt *time.Time `json:"merged_at"`
	Head     struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

// branchPull asks GitHub about the newest pull request Galactus opened for
// the branch; nil when it opened none.
func (s *Service) branchPull(ctx context.Context, p core.Project, branch string) (*ghPullState, error) {
	if p.GitHubRepo == "" {
		return nil, nil
	}
	all, err := s.PullRequests(ctx, p.ID, 1<<30)
	if err != nil {
		return nil, err
	}
	number := 0
	for _, rec := range all {
		if rec.PR.Branch == branch {
			number = max(number, rec.PR.Number)
		}
	}
	if number == 0 {
		return nil, nil
	}
	return s.pullState(ctx, p, number)
}

func (s *Service) pullState(ctx context.Context, p core.Project, number int) (*ghPullState, error) {
	gh, err := s.github(ctx, p.GitHubRepo)
	if err != nil {
		return nil, err
	}
	var pr ghPullState
	if err := gh.do(ctx, http.MethodGet, "/repos/"+p.GitHubRepo+"/pulls/"+strconv.Itoa(number), nil, &pr); err != nil {
		return nil, fmt.Errorf("asking GitHub about pull request #%d: %w", number, err)
	}
	return &pr, nil
}

// Handed reports whether one of the sessions put work onto the default
// branch or opened a pull request.
func (s *Service) Handed(ctx context.Context, projectID string, sessionIDs ...string) (bool, error) {
	own := map[string]bool{}
	for _, id := range sessionIDs {
		own[id] = true
	}
	ds, err := s.Deliveries(ctx, projectID, 1<<30)
	if err != nil {
		return false, err
	}
	for _, d := range ds {
		if own[d.SessionID] {
			return true, nil
		}
	}
	prs, err := s.PullRequests(ctx, projectID, 1<<30)
	if err != nil {
		return false, err
	}
	for _, pr := range prs {
		if own[pr.SessionID] {
			return true, nil
		}
	}
	return false, nil
}

// Reached returns the sessions of a project that put work onto the default
// branch, and those that opened a pull request.
func (s *Service) Reached(ctx context.Context, projectID string) (shipped, proposed map[string]bool, err error) {
	ds, err := s.Deliveries(ctx, projectID, 1<<30)
	if err != nil {
		return nil, nil, err
	}
	prs, err := s.PullRequests(ctx, projectID, 1<<30)
	if err != nil {
		return nil, nil, err
	}
	shipped, proposed = map[string]bool{}, map[string]bool{}
	for _, d := range ds {
		shipped[d.SessionID] = true
	}
	for _, pr := range prs {
		proposed[pr.SessionID] = true
	}
	return shipped, proposed, nil
}

// Merged asks GitHub whether the newest pull request of the sessions was
// merged; false when they opened none.
func (s *Service) Merged(ctx context.Context, projectID string, sessionIDs []string) (bool, error) {
	pr, err := s.newestPull(ctx, projectID, sessionIDs)
	return pr != nil && pr.MergedAt != nil, err
}

// PullClosed likewise: whether somebody closed it without merging it.
func (s *Service) PullClosed(ctx context.Context, projectID string, sessionIDs []string) (bool, error) {
	pr, err := s.newestPull(ctx, projectID, sessionIDs)
	return pr != nil && pr.MergedAt == nil && pr.State == "closed", err
}

// newestPull is nil when the sessions opened none.
func (s *Service) newestPull(ctx context.Context, projectID string, sessionIDs []string) (*ghPullState, error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	prs, err := s.PullRequests(ctx, projectID, 1<<30)
	if err != nil {
		return nil, err
	}
	number := 0
	for _, pr := range prs {
		if slices.Contains(sessionIDs, pr.SessionID) {
			number = max(number, pr.PR.Number)
		}
	}
	if number == 0 || p.GitHubRepo == "" {
		return nil, nil
	}
	return s.pullState(ctx, p, number)
}

// Checkouts returns the keys (Session.Checkout()) of the working trees a
// project has on disk, each with the time its directory last changed.
func (s *Service) Checkouts(ctx context.Context, projectID string) (map[string]time.Time, error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	dir, err := s.sessionDir(p, "x")
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Dir(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for _, e := range entries {
		if (!e.IsDir() && e.Type()&os.ModeSymlink == 0) || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if fi, err := e.Info(); err == nil {
			out[e.Name()] = fi.ModTime()
		}
	}
	return out, nil
}

// staleCheckout is the age from which a half-made checkout belongs to no
// Checkout call that is still running.
const staleCheckout = 24 * time.Hour

// SweepCheckouts deletes what interrupted removals and interrupted Checkout
// calls of a project left behind.
func (s *Service) SweepCheckouts(ctx context.Context, projectID string) error {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return err
	}
	unlock := s.lock(p.ID)
	defer unlock()
	dir := filepath.Join(s.projectDir(p), "sessions")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), removingPrefix) {
			fi, err := e.Info()
			if err != nil || !strings.HasPrefix(e.Name(), ".tmp-") || s.now().Sub(fi.ModTime()) < staleCheckout {
				continue
			}
		}
		if _, err := s.disks.Remove(ctx, filepath.Join(dir, e.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
