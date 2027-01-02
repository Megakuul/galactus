package project

// Going back to an earlier state of the code. The default branch gets a new
// commit whose files are those of an earlier one. Nothing is rewritten:
// what came in between stays in the history, sessions keep their branches, and
// going forward again is going back to a later state.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

const maxUndoneShown = 50

// CodeStates returns the commits of the default branch, newest first. All of
// them, and not only the first parents: a session merges the branch into its
// own and is then what the branch moves to, so that what the branch was before
// is the second parent. before continues a list after the commit it ended
// with, "" starts at the newest.
func (s *Service) CodeStates(ctx context.Context, projectID, before string, limit int) ([]core.CodeState, error) {
	p, err := s.activeProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	unlock := s.lock(p.ID)
	defer unlock()
	if err := s.refresh(ctx, &p, s.RefreshInterval); err != nil {
		s.warn("project: showing the states known here", "project", p.ID, "err", err)
	}
	ref, skip := "refs/heads/"+p.DefaultBranch, 0
	if before != "" {
		if before, err = s.stateOf(ctx, p, before); err != nil {
			return nil, err
		}
		// Not from it onwards: that would leave out what is beside it.
		all, err := s.git(ctx, s.repoDir(p), "log", "--format=%H", ref, "--")
		if err != nil {
			return nil, err
		}
		skip = slices.Index(strings.Fields(all), before) + 1
	}
	return s.codeStates(ctx, p, "--skip="+strconv.Itoa(skip), "--max-count="+strconv.Itoa(limit), ref)
}

func (s *Service) codeStates(ctx context.Context, p core.Project, args ...string) ([]core.CodeState, error) {
	kept, err := s.store.KVList(ctx, kvNamespace)
	if err != nil {
		return nil, err
	}
	repo := s.repoDir(p)
	args = append([]string{"log", "-z", "--format=%H%x1f%cI%x1f%an%x1f%s"}, args...)
	out, err := s.git(ctx, repo, append(args, "--")...)
	if err != nil {
		return nil, err
	}
	states := []core.CodeState{}
	for _, rec := range strings.Split(out, "\x00") {
		f := strings.SplitN(rec, "\x1f", 4)
		if len(f) < 4 {
			continue
		}
		at, _ := time.Parse(time.RFC3339, f[1])
		states = append(states, core.CodeState{Commit: f[0], At: at.UTC(), Author: f[2], Subject: f[3], Delivered: kept[deliveryKey(p.ID, f[0])] != nil})
	}
	return states, nil
}

// stateOf resolves a commit ID a browser sent, which must be in the default
// branch.
func (s *Service) stateOf(ctx context.Context, p core.Project, commit string) (string, error) {
	if len(commit) < 7 || len(commit) > 64 || strings.Trim(commit, "0123456789abcdef") != "" {
		return "", invalid("%q is not a commit", commit)
	}
	repo, ref := s.repoDir(p), "refs/heads/"+p.DefaultBranch
	sha, err := s.revParse(ctx, repo, commit)
	if err != nil {
		return "", invalid("there is no commit %s in this project", shortSHA(commit))
	}
	if sha != "" {
		if in, err := s.isAncestor(ctx, repo, sha, ref); err != nil {
			return "", err
		} else if in {
			return sha, nil
		}
	}
	return "", invalid("%s was never a state of %s", shortSHA(commit), p.DefaultBranch)
}

// LookBack says what GoBack would do.
func (s *Service) LookBack(ctx context.Context, projectID, commit string) (core.GoingBack, error) {
	p, err := s.activeProject(ctx, projectID)
	if err != nil {
		return core.GoingBack{}, err
	}
	unlock := s.lock(p.ID)
	defer unlock()
	return s.lookBack(ctx, &p, commit)
}

func (s *Service) lookBack(ctx context.Context, p *core.Project, commit string) (core.GoingBack, error) {
	var out core.GoingBack
	// Without GitHub's current tip there is nothing to put a commit onto.
	if err := s.refresh(ctx, p, 0); err != nil {
		return out, fmt.Errorf("fetch %s: %w", p.GitHubRepo, err)
	}
	repo, ref := s.repoDir(*p), "refs/heads/"+p.DefaultBranch
	sha, err := s.stateOf(ctx, *p, commit)
	if err != nil {
		return out, err
	}
	for _, x := range []struct {
		to  *core.CodeState
		rev string
	}{{&out.To, sha}, {&out.Tip, ref}} {
		st, err := s.codeStates(ctx, *p, "--max-count=1", x.rev)
		if err != nil {
			return out, err
		}
		if len(st) == 0 {
			return out, fmt.Errorf("default branch %s has no commits", p.DefaultBranch)
		}
		*x.to = st[0]
	}
	files, err := s.git(ctx, repo, "diff-tree", "-r", "-z", "--name-only", "--no-renames", sha, ref)
	if err != nil {
		return out, err
	}
	out.Files = strings.Count(files, "\x00")
	if out.Files == 0 && files != "" {
		out.Files = 1
	}
	if out.Undone, err = s.codeStates(ctx, *p, "--max-count="+strconv.Itoa(maxUndoneShown), sha+".."+ref); err != nil {
		return out, err
	}
	n, err := s.git(ctx, repo, "rev-list", "--count", sha+".."+ref)
	if err != nil {
		return out, err
	}
	out.Count, _ = strconv.Atoi(n)
	out.PullRequest = effectiveDelivery(p.Delivery) == core.DeliveryPullRequest && p.GitHubRepo != ""
	return out, nil
}

// GoBack brings the files of an earlier state back with a new commit on the
// default branch, made as the user of ctx, or with a pull request where the
// project takes changes that way. tip is GoingBack.Tip as the user saw it: if
// the branch has moved since, nothing happens.
func (s *Service) GoBack(ctx context.Context, projectID, commit, tip string) (core.Delivery, error) {
	p, err := s.activeProject(ctx, projectID)
	if err != nil {
		return core.Delivery{}, err
	}
	if s.Gate != nil {
		if err := s.Gate.ByHand(ctx, p.ID); err != nil {
			return core.Delivery{}, err
		}
	}
	// Once begun it does not depend on the page that asked.
	ctx = context.WithoutCancel(ctx)
	unlock := s.lock(p.ID)
	d, rec, err := s.goBack(ctx, &p, commit, tip)
	unlock()
	if err != nil {
		return core.Delivery{}, err
	}
	if !d.PullRequest() {
		s.publish(core.TopicDelivery, rec)
		return d.Delivery, nil
	}
	gh, err := s.github(ctx, p.GitHubRepo)
	if err != nil {
		return core.Delivery{}, err
	}
	pr, err := gh.upsertPR(ctx, p.GitHubRepo, d.Branch, p.DefaultBranch, d.title, d.body)
	if err != nil {
		return core.Delivery{}, err
	}
	s.publish(core.TopicPullRequest, s.recordPR(ctx, core.PullRequestOpened{ProjectID: p.ID, PR: pr, OpenedAt: s.now().UTC()}))
	d.PR, d.URL = &pr, pr.URL
	return d.Delivery, nil
}

type wentBack struct {
	core.Delivery
	title, body string
}

func (w wentBack) PullRequest() bool { return w.Mode == core.DeliveryPullRequest }

func (s *Service) goBack(ctx context.Context, p *core.Project, commit, tip string) (wentBack, core.Delivered, error) {
	var none wentBack
	var rec core.Delivered
	look, err := s.lookBack(ctx, p, commit)
	if err != nil {
		return none, rec, err
	}
	if look.Files == 0 {
		return none, rec, invalid("the files are as they were in %s already", shortSHA(look.To.Commit))
	}
	if look.Tip.Commit != tip {
		return none, rec, fmt.Errorf("%w: %s has moved since you looked, its newest commit is %q. Nothing was changed; look again", core.ErrConflict, p.DefaultBranch, look.Tip.Subject)
	}
	repo, remoteHead := s.repoDir(*p), ""
	if p.GitHubRepo != "" {
		if remoteHead, err = s.remoteDefault(ctx, repo, p.GitHubRepo); err != nil {
			return none, rec, err
		}
	}
	w := wentBack{title: fmt.Sprintf("revert: go back to %s", shortSHA(look.To.Commit))}
	w.body = fmt.Sprintf("The files are as they were on %s:\n%s\n\nWhat came after it (%s) stays in the history.",
		look.To.At.Format("2 January 2006, 15:04 MST"), look.To.Subject, countCommits(look.Count))
	sha, err := s.git(ctx, repo, "commit-tree", look.To.Commit+"^{tree}", "-p", look.Tip.Commit, "-m", w.title, "-m", w.body)
	if err != nil {
		return none, rec, err
	}
	if look.PullRequest {
		branch := NeutralBranchPrefix + "back-to-" + shortSHA(look.To.Commit) + "-" + shortSHA(look.Tip.Commit)
		ref := "refs/heads/" + branch
		if err := checkPushTarget(ref, branch, p.DefaultBranch, remoteHead); err != nil {
			return none, rec, err
		}
		// Its name says what is in it, so one that is there is from an attempt
		// that got no further.
		if _, err := s.gitAuth(ctx, repo, p.GitHubRepo, "push", "--quiet", "--force", "origin", sha+":"+ref); err != nil {
			return none, rec, fmt.Errorf("push %s: %w", branch, err)
		}
		w.Delivery = core.Delivery{Mode: core.DeliveryPullRequest, Commit: sha, Branch: branch}
		return w, rec, nil
	}
	def := p.DefaultBranch
	if err := checkDeliverTarget("refs/heads/"+def, def, "", remoteHead, p.GitHubRepo != ""); err != nil {
		return none, rec, err
	}
	d := core.Delivery{Mode: core.DeliveryPush, Commit: sha, Branch: def, URL: s.commitURL(*p, sha)}
	rec = core.Delivered{ProjectID: p.ID, Mode: d.Mode, Commit: sha, Branch: def, Title: w.title, URL: d.URL, DeliveredAt: s.now().UTC()}
	if err := s.beginDelivery(ctx, rec); err != nil {
		return none, rec, err
	}
	d, err = s.land(ctx, p, d, "", remoteHead, look.Tip.Commit)
	if err != nil {
		if !errors.Is(err, errPushUnknown) {
			s.endDelivery(ctx, rec)
		}
		if errors.Is(err, core.ErrConflict) {
			err = fmt.Errorf("%w: %s has moved at this moment. Nothing was changed; look again", core.ErrConflict, def)
		}
		return none, rec, err
	}
	s.recordDelivery(ctx, rec)
	w.Delivery = d
	return w, rec, nil
}
