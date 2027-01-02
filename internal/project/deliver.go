package project

// Delivery: how a session's finished work reaches the repository
// (core.Project.Delivery; docs/DECISIONS.md, D8 as reversed on 2026-12-22).
//
// "pull_request" is OpenPRAs, unchanged. "push" (the default) puts the
// session branch's commit onto the default branch, and is the only code that
// ever writes the default branch on GitHub. What keeps that safe:
//
//   - The commit is collected exactly as Push collects it (snapshot.go), so
//     the object-format checks and the isolation of the snapshot apply.
//   - Only a fast-forward: the commit must contain GitHub's default branch
//     tip as fetched a moment before, and the push carries no force flag
//     and no "+", so git refuses it too if GitHub moved in between. Nothing
//     is merged, rebased or rewritten here; the agent does that in its
//     checkout after `galactus sync`.
//   - The destination is the project's default branch and nothing else, and
//     GitHub must name the same branch as its default (ls-remote --symref)
//     at this moment (checkDeliverTarget). Push and OpenPR keep refusing the
//     default branch (checkPushTarget).
//   - The AI traces check runs on the commits about to land.
//   - What others than the project's owner asked for waits until the owner
//     approved exactly these commits (Service.Gate).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// effectiveDelivery reads an empty or unknown stored value as push.
func effectiveDelivery(v string) string {
	if v == core.DeliveryPullRequest {
		return core.DeliveryPullRequest
	}
	return core.DeliveryPush
}

func checkDeliveryValue(v string) (string, error) {
	switch v {
	case "", core.DeliveryPush:
		return core.DeliveryPush, nil
	case core.DeliveryPullRequest:
		return core.DeliveryPullRequest, nil
	}
	return "", invalid("delivery must be %q or %q, not %q", core.DeliveryPush, core.DeliveryPullRequest, v)
}

// Deliver hands a session's committed work over the way the project is set
// up for: as a pull request (exactly OpenPRAs), or by fast-forwarding the
// default branch to the session branch. checkoutID is Session.Checkout(),
// actingSessionID the session that delivers ("" means the checkout's own).
//
// In push mode the title is optional (the commit's subject stands in) and
// the body is not used: the commits are the description. A default branch
// that has commits the session branch lacks is refused with an error
// wrapping core.ErrConflict. A successful push is recorded (Deliveries) and
// published as core.TopicDelivery; a session whose work the default branch
// already contains gets Unchanged and nothing is published.
func (s *Service) Deliver(ctx context.Context, projectID, checkoutID, actingSessionID, title, body string) (core.Delivery, error) {
	p, err := s.activeProject(ctx, projectID)
	if err != nil {
		return core.Delivery{}, err
	}
	if effectiveDelivery(p.Delivery) == core.DeliveryPullRequest {
		pr, err := s.OpenPRAs(ctx, projectID, checkoutID, actingSessionID, title, body)
		if err != nil {
			return core.Delivery{}, err
		}
		commit, _ := s.revParse(ctx, s.repoDir(p), "refs/heads/"+pr.Branch)
		return core.Delivery{Mode: core.DeliveryPullRequest, Commit: commit, Branch: pr.Branch, PR: &pr, URL: pr.URL}, nil
	}
	if actingSessionID == "" {
		actingSessionID = checkoutID
	}
	unlock := s.lock(p.ID)
	var rec core.Delivered
	d, err := s.deliverPush(ctx, &p, checkoutID, actingSessionID, func(d core.Delivery) error {
		if strings.TrimSpace(title) == "" {
			title, _ = s.git(ctx, s.repoDir(p), "log", "-1", "--format=%s", d.Commit)
		}
		rec = core.Delivered{
			ProjectID: p.ID, SessionID: actingSessionID, Mode: d.Mode, Commit: d.Commit, Branch: d.Branch,
			Title: strings.TrimSpace(title), URL: d.URL, DeliveredAt: s.now().UTC(),
		}
		return s.beginDelivery(ctx, rec)
	})
	if err == nil && d.Unchanged {
		// Unless that is the doing of a push whose end nobody saw.
		if begun, ok := s.begunDelivery(ctx, p.ID, d.Commit); ok {
			rec, d.Unchanged = begun, false
		}
	}
	switch {
	case err == nil && !d.Unchanged:
		s.recordDelivery(ctx, rec)
	case rec.Commit != "" && !errors.Is(err, errPushUnknown):
		s.endDelivery(ctx, rec)
	}
	unlock()
	if err == nil && !d.Unchanged {
		s.publish(core.TopicDelivery, rec)
	}
	return d, err
}

// deliverPush fast-forwards the default branch to the session branch.
// Callers hold the project lock. p follows a change of GitHub's default
// branch. begin is called when everything is checked and the push is next. An
// error that wraps errPushUnknown leaves open whether the push arrived.
func (s *Service) deliverPush(ctx context.Context, p *core.Project, checkoutID, actingSessionID string, begin func(core.Delivery) error) (core.Delivery, error) {
	none := core.Delivery{}
	branch, err := s.sessionBranch(ctx, *p, checkoutID)
	if err != nil {
		return none, err
	}
	dir, err := s.existingCheckout(*p, checkoutID)
	if err != nil {
		return none, err
	}
	repo := s.repoDir(*p)
	hasRemote := p.GitHubRepo != ""
	remoteHead := ""
	if hasRemote {
		// The fetch is not optional here: without GitHub's current tip there
		// is nothing to prove a fast-forward against.
		if err := s.refresh(ctx, p, 0); err != nil {
			return none, fmt.Errorf("fetch %s before delivering: %w", p.GitHubRepo, err)
		}
		if remoteHead, err = s.remoteDefault(ctx, repo, p.GitHubRepo); err != nil {
			return none, err
		}
	}
	def := p.DefaultBranch
	ref := "refs/heads/" + def
	if err := checkDeliverTarget(ref, def, branch, remoteHead, hasRemote); err != nil {
		return none, err
	}

	sha, err := s.collect(ctx, *p, dir, branch)
	if err != nil {
		return none, err
	}
	if sha == "" {
		return none, fmt.Errorf("session has no branch %s", branch)
	}
	// What the default branch is now: GitHub's as just fetched, or for a
	// project without GitHub the one in repo.git.
	tracking := "refs/remotes/origin/" + def
	base := tracking
	if !hasRemote {
		base = ref
	}
	tip, err := s.revParse(ctx, repo, base)
	if err != nil {
		return none, err
	}
	if tip == "" {
		return none, fmt.Errorf("default branch %s has no commits", def)
	}
	d := core.Delivery{Mode: core.DeliveryPush, Commit: sha, Branch: def, URL: s.commitURL(*p, sha)}
	if has, err := s.isAncestor(ctx, repo, sha, tip); err != nil {
		return none, err
	} else if has {
		d.Unchanged = true
		return d, nil
	}
	if ff, err := s.isAncestor(ctx, repo, tip, sha); err != nil {
		return none, err
	} else if !ff {
		return none, movedError(def)
	}
	if err := s.checkTraces(ctx, *p, repo, sha); err != nil {
		return none, err
	}
	if err := s.checkLargeFiles(ctx, *p, repo, sha); err != nil {
		return none, err
	}
	if err := s.checkMemoryOnly(ctx, repo, tip, sha); err != nil {
		return none, err
	}

	// Last, so that the owner is asked only about what could go out.
	if err := s.mayLeave(ctx, *p, checkoutID, actingSessionID, branch, sha, true); err != nil {
		return none, err
	}

	if err := begin(d); err != nil {
		return none, err
	}
	return s.land(ctx, p, d, branch, remoteHead, tip)
}

// land puts d.Commit, a descendant of tip, onto the default branch d.Branch.
// Everything about it was checked; not is a branch that must not be meant.
func (s *Service) land(ctx context.Context, p *core.Project, d core.Delivery, not, remoteHead, tip string) (core.Delivery, error) {
	none := core.Delivery{}
	repo, def, sha, hasRemote := s.repoDir(*p), d.Branch, d.Commit, p.GitHubRepo != ""
	ref, tracking := "refs/heads/"+def, "refs/remotes/origin/"+def
	if hasRemote {
		// Checked again right before the one command that writes it.
		if err := checkDeliverTarget(ref, def, not, remoteHead, hasRemote); err != nil {
			return none, err
		}
		// No force flag, no lease, no "+": git refuses whatever is not a
		// fast-forward of what GitHub holds when the push arrives.
		if _, err := s.gitAuth(ctx, repo, p.GitHubRepo, "push", "--quiet", "--porcelain", "origin", sha+":"+ref); err != nil {
			// Someone else may have pushed between the fetch and the push,
			// or it arrived and only the answer did not.
			if _, ferr := s.gitAuth(ctx, repo, p.GitHubRepo, "fetch", "--quiet", "--no-tags", "origin", "+"+ref+":"+tracking); ferr != nil {
				return none, fmt.Errorf("%w: %w", errPushUnknown, err)
			}
			now, rerr := s.revParse(ctx, repo, tracking)
			has := false
			if rerr == nil {
				has, rerr = s.isAncestor(ctx, repo, sha, tracking)
			}
			if rerr != nil {
				return none, fmt.Errorf("%w: %w", errPushUnknown, rerr)
			}
			if has {
				return s.pushed(ctx, p, d, now)
			}
			if now != "" && now != tip {
				return none, movedError(def)
			}
			return none, fmt.Errorf("push to %s was refused (if the branch is protected on GitHub, set the project to open pull requests instead): %w", def, err)
		}
		if _, err := s.git(ctx, repo, "update-ref", tracking, sha); err != nil {
			return none, fmt.Errorf("%w: %w", errPushUnknown, err)
		}
	}
	if !hasRemote {
		local, err := s.revParse(ctx, repo, ref)
		if err != nil {
			return none, err
		}
		if local != tip {
			return none, movedError(def)
		}
	}
	return s.pushed(ctx, p, d, sha)
}

// pushed moves repo.git's default branch to tip, which holds what was
// delivered.
func (s *Service) pushed(ctx context.Context, p *core.Project, d core.Delivery, tip string) (core.Delivery, error) {
	repo, ref := s.repoDir(*p), "refs/heads/"+d.Branch
	local, err := s.revParse(ctx, repo, ref)
	if err == nil {
		_, err = s.git(ctx, repo, "update-ref", ref, tip, local)
	}
	if err != nil {
		return core.Delivery{}, fmt.Errorf("%w: %w", errPushUnknown, err)
	}
	s.iconMoved(p.ID)
	return d, nil
}

// errPushUnknown: the connection ended during a push.
var errPushUnknown = errors.New("whether the push arrived could not be told, run it again")

// movedError is the refusal of a delivery that would not be a fast-forward.
func movedError(def string) error {
	return fmt.Errorf("%w: nothing was pushed: %s has moved and your branch does not contain its latest commits. "+
		"Run `galactus sync`, then `git rebase origin/%s` or `git merge origin/%s`, resolve conflicts, and run `galactus ship` again",
		core.ErrConflict, def, def, def)
}

// checkDeliverTarget is the last gate before the default branch is written,
// the one exception to checkPushTarget: the destination is exactly the
// project's default branch, that is not a session branch, and (with a
// GitHub repository) GitHub names the same branch as its default right now.
func checkDeliverTarget(ref, defaultBranch, sessionBranch, remoteHead string, hasRemote bool) error {
	branch, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok || defaultBranch == "" || branch != defaultBranch || strings.ContainsAny(branch, "*:^~ ") {
		return fmt.Errorf("refusing to deliver to %q: not the project's default branch", ref)
	}
	if isSessionBranch(branch) || branch == sessionBranch {
		return fmt.Errorf("refusing to deliver to %q: it is a session branch", ref)
	}
	if hasRemote && remoteHead != defaultBranch {
		return fmt.Errorf("refusing to deliver to %q: GitHub's default branch is %q", ref, remoteHead)
	}
	return nil
}

// commitURL is the commit's page on GitHub, "" for a project without a
// GitHub repository (or when the git URL is not a web address, as in tests).
func (s *Service) commitURL(p core.Project, sha string) string {
	base := strings.TrimRight(s.GitHubGit, "/")
	if p.GitHubRepo == "" || !strings.HasPrefix(base, "http") {
		return ""
	}
	return base + "/" + p.GitHubRepo + "/commit/" + sha
}

// Deliveries are kept under delivery/<projectID>/<commit> in Store KV, next
// to the pull request records.
func deliveryKey(projectID, commit string) string {
	return "delivery/" + projectID + "/" + commit
}

// recordDelivery stores the record. A store failure is logged, not
// returned: the commits are on the default branch either way, and the begun
// delivery stays for FinishDeliveries.
func (s *Service) recordDelivery(ctx context.Context, rec core.Delivered) {
	ctx = context.WithoutCancel(ctx)
	b, err := json.Marshal(rec)
	if err == nil {
		err = s.store.KVPut(ctx, kvNamespace, deliveryKey(rec.ProjectID, rec.Commit), b)
	}
	if err != nil {
		s.warn("project: cannot record delivery", "project", rec.ProjectID, "commit", rec.Commit, "err", err)
		return
	}
	s.endDelivery(ctx, rec)
}

// Deliveries returns the recorded pushes onto default branches, newest
// first. projectID "" = all projects; limit <= 0 = 100.
func (s *Service) Deliveries(ctx context.Context, projectID string, limit int) ([]core.Delivered, error) {
	if limit <= 0 {
		limit = 100
	}
	all, err := s.store.KVList(ctx, kvNamespace)
	if err != nil {
		return nil, err
	}
	prefix := "delivery/"
	if projectID != "" {
		prefix += projectID + "/"
	}
	out := []core.Delivered{}
	for k, v := range all {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		var rec core.Delivered
		if err := json.Unmarshal(v, &rec); err != nil {
			s.warn("project: skipping unreadable delivery record", "key", k, "err", err)
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].DeliveredAt.Equal(out[j].DeliveredAt) {
			return out[i].DeliveredAt.After(out[j].DeliveredAt)
		}
		return out[i].Commit > out[j].Commit
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
