package project

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// What the lock in front of deliveries (Service.Gate, internal/approval) asks
// about commits. Everything is read from repo.git, which no session can write.

// mayLeave asks the gate about a commit of a session's branch. Callers hold the
// project lock. ask: the owner is asked when it has to wait.
func (s *Service) mayLeave(ctx context.Context, p core.Project, checkoutID, actingSessionID, branch, sha string, ask bool) error {
	if s.Gate == nil {
		return nil
	}
	w, base, err := s.leaving(ctx, p, branch, sha)
	if err != nil {
		return fmt.Errorf("%w: what would be delivered cannot be told: %w", core.ErrApproval, err)
	}
	l := core.Leaving{ProjectID: p.ID, SessionID: actingSessionID, CheckoutID: checkoutID, Action: core.LeaveDelivery, Commit: sha, Base: base, Work: w}
	if ask {
		return s.Gate.Leave(ctx, l)
	}
	return s.Gate.Look(ctx, l)
}

func (s *Service) leaving(ctx context.Context, p core.Project, branch, sha string) (*leavingWork, string, error) {
	repo := s.repoDir(p)
	base := ""
	for _, ref := range []string{"refs/remotes/origin/" + p.DefaultBranch, "refs/heads/" + p.DefaultBranch} {
		if p.GitHubRepo == "" && strings.HasPrefix(ref, "refs/remotes/") {
			continue
		}
		var err error
		if base, err = s.revParse(ctx, repo, ref); err != nil {
			return nil, "", err
		}
		if base != "" {
			break
		}
	}
	if base == "" {
		return nil, "", fmt.Errorf("default branch %s has no commits", p.DefaultBranch)
	}
	return &leavingWork{s: s, repo: repo, base: base, sha: sha, branch: branch}, base, nil
}

// LeavingWork is what deployments ask the gate with. checkoutID is "" without a
// session.
func (s *Service) LeavingWork(ctx context.Context, projectID, checkoutID, commit string) (core.LeavingWork, string, error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return nil, "", err
	}
	branch := ""
	if checkoutID != "" {
		if branch, err = s.sessionBranch(ctx, p, checkoutID); err != nil {
			return nil, "", err
		}
	}
	w, base, err := s.leaving(ctx, p, branch, commit)
	if err != nil {
		return nil, "", err
	}
	return w, base, nil
}

// OnDefault reports whether the project's default branch has the commit.
func (s *Service) OnDefault(ctx context.Context, projectID, commit string) (bool, error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return false, err
	}
	_, base, err := s.leaving(ctx, p, "", commit)
	if err != nil {
		return false, err
	}
	return s.isAncestor(ctx, s.repoDir(p), commit, base)
}

type leavingWork struct {
	s                       *Service
	repo, base, sha, branch string
}

func (w *leavingWork) lines(ctx context.Context, args ...string) ([]string, error) {
	out, err := w.s.git(ctx, w.repo, args...)
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}

func (w *leavingWork) Commits(ctx context.Context) ([]core.LeftCommit, error) {
	lines, err := w.lines(ctx, "log", "--format=%H%x00%an%x00%s", w.base+".."+w.sha)
	if err != nil {
		return nil, err
	}
	out := make([]core.LeftCommit, 0, len(lines))
	for _, l := range lines {
		f := strings.SplitN(l, "\x00", 3)
		if len(f) != 3 {
			return nil, fmt.Errorf("unexpected line of git log: %q", l)
		}
		out = append(out, core.LeftCommit{Commit: f[0], Author: f[1], Subject: f[2]})
	}
	return out, nil
}

func (w *leavingWork) Files(ctx context.Context) ([]core.ChangedFile, error) {
	out, err := w.s.git(ctx, w.repo, "diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", w.base+"..."+w.sha)
	if err != nil {
		return nil, err
	}
	files := []core.ChangedFile{}
	for _, l := range strings.Split(strings.Trim(out, "\x00"), "\x00") {
		f := strings.SplitN(l, "\t", 3)
		if len(f) != 3 {
			continue
		}
		c := core.ChangedFile{Path: f[2], Binary: f[0] == "-"}
		c.Added, _ = strconv.Atoi(f[0])
		c.Deleted, _ = strconv.Atoi(f[1])
		files = append(files, c)
	}
	return files, nil
}

// mergeSubject is what git writes by itself for a merge; anything else could be
// a text nobody approved.
var mergeSubject = regexp.MustCompile(`^Merge (remote-tracking branch|branch|commit) '[\w./-]+'( of [\w./:@-]+)?( into [\w./-]+)?$`)

// SameAs implements core.LeavingWork: the approved commit, or that one merged
// with or rebased onto the default branch, which git must arrive at by itself.
func (w *leavingWork) SameAs(ctx context.Context, approved string) (bool, error) {
	if approved == w.sha {
		return true, nil
	}
	if approved == "" || strings.Trim(approved, "0123456789abcdef") != "" {
		return false, nil
	}
	if _, err := w.s.git(ctx, w.repo, "cat-file", "-e", approved+"^{commit}"); err != nil {
		return false, nil // gone from here, so it cannot be compared
	}
	// As much of the default branch as the work contains.
	onto, err := w.s.git(ctx, w.repo, "merge-base", w.base, w.sha)
	if err != nil {
		return false, err
	}
	tree, err := w.s.git(ctx, w.repo, "merge-tree", "--write-tree", onto, approved)
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return false, nil // a conflict, which somebody solved
		}
		return false, err
	}
	has, err := w.s.git(ctx, w.repo, "rev-parse", "--verify", w.sha+"^{tree}")
	if err != nil || has != tree {
		return false, err
	}
	// The history must be the approved one as well: it is delivered too.
	texts := func(args ...string) ([]string, error) {
		out, err := w.s.git(ctx, w.repo, append([]string{"log", "-z", "--format=%an%n%ae%n%B"}, args...)...)
		if err != nil || out == "" {
			return nil, err
		}
		all := strings.Split(strings.Trim(out, "\x00"), "\x00")
		for i := range all {
			all[i] = strings.TrimSpace(all[i])
		}
		return all, nil
	}
	now, err := texts("--no-merges", onto+".."+w.sha)
	if err != nil {
		return false, err
	}
	were, err := texts("--no-merges", onto+".."+approved)
	if err != nil {
		return false, err
	}
	for _, t := range now {
		i := slices.Index(were, t)
		if i < 0 {
			return false, nil
		}
		were = slices.Delete(were, i, i+1)
	}
	merges, err := texts("--merges", onto+".."+w.sha, "^"+approved)
	if err != nil {
		return false, err
	}
	for _, t := range merges {
		f := strings.SplitN(t, "\n", 3)
		if len(f) != 3 || !mergeSubject.MatchString(strings.TrimSpace(f[2])) {
			return false, nil
		}
	}
	return true, nil
}

// With implements core.LeavingWork. A branch counts when commits were made on
// it that this work took over, not when it took over some of this work.
func (w *leavingWork) With(ctx context.Context) ([]string, error) {
	all, err := w.lines(ctx, "rev-list", w.base+".."+w.sha)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	first, err := w.lines(ctx, "rev-list", "--first-parent", w.base+".."+w.sha)
	if err != nil {
		return nil, err
	}
	in, own := map[string]bool{}, map[string]bool{}
	for _, c := range all {
		in[c] = true
	}
	for _, c := range first {
		own[c] = true
	}
	refs, err := w.lines(ctx, "for-each-ref", "--no-merged="+w.base, "--format=%(objectname) %(refname)", "refs/heads/", "refs/remotes/origin/", "refs/galactus/pushed/")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range refs {
		tip, ref, _ := strings.Cut(l, " ")
		branch := ref
		for _, p := range []string{"refs/heads/", "refs/remotes/origin/", "refs/galactus/pushed/"} {
			branch = strings.TrimPrefix(branch, p)
		}
		if !isSessionBranch(branch) || branch == w.branch || slices.Contains(out, branch) || strings.HasPrefix(path.Base(branch), "back-to-") {
			continue
		}
		made, err := w.lines(ctx, "rev-list", "--first-parent", w.base+".."+tip)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(made, func(c string) bool { return in[c] && (!own[c] || in[tip]) }) {
			out = append(out, branch)
		}
	}
	return out, nil
}

// repoTaken refuses a repository that a project of somebody else delivers to
// already: whoever owned a second project on it would decide alone what goes
// onto the same default branch.
func (s *Service) repoTaken(ctx context.Context, projectID, repo string) error {
	if s.Gate == nil || repo == "" {
		return nil
	}
	names := []string{repo}
	if gh, err := s.github(ctx, repo); err == nil {
		// Its name now: GitHub goes on answering to the ones it had.
		var is struct {
			FullName string `json:"full_name"`
		}
		if err := gh.do(ctx, "GET", "/repos/"+repo, nil, &is); err == nil && is.FullName != "" {
			names = append(names, is.FullName)
		}
	}
	all, err := s.store.ListProjects(ctx)
	if err != nil {
		return err
	}
	for _, p := range all {
		if p.ID == projectID || !slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, p.GitHubRepo) }) {
			continue
		}
		if err := s.Gate.ByHand(ctx, p.ID); err != nil {
			return fmt.Errorf("the project %s is linked to %s already: %w", p.Name, p.GitHubRepo, err)
		}
	}
	return nil
}
