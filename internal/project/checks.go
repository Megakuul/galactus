package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/megakuul/galactus/internal/core"
)

// Checks before a delivery: written once for all projects, in the console
// (Service.ConsoleChecks) or under "checks" in galactus.json of the global
// configuration repository, and changed by a project under "checks" in its own
// galactus.json (core.MergeChecks). internal/agentapi runs them.

const checksFile = "galactus.json"

// checksOf returns what is under "checks" of a galactus.json, nil for nothing.
func checksOf(b []byte) (json.RawMessage, error) {
	var m struct {
		Checks json.RawMessage `json:"checks"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%w: not valid JSON: %v", core.ErrInvalid, err)
	}
	return m.Checks, nil
}

// SharedChecks are the checks for all projects.
func (s *Service) SharedChecks(ctx context.Context) ([]core.DeliveryCheck, error) {
	var console []core.DeliveryCheck
	if s.ConsoleChecks != nil {
		console = s.ConsoleChecks()
	}
	g, err := s.globalConfig(ctx)
	if err != nil {
		// Not without them in silence: work would go out unchecked.
		return nil, fmt.Errorf("the checks for all projects cannot be read from the global configuration %s: %w", s.cfg.GlobalConfigRepo, err)
	}
	if g == nil {
		return console, nil
	}
	out, err := core.SharedChecks(console, g.checks)
	if err != nil {
		return nil, fmt.Errorf("galactus.json of the global configuration %s: %w", s.cfg.GlobalConfigRepo, err)
	}
	return out, nil
}

// checksAt returns the checks of a project as commit has them.
func (s *Service) checksAt(ctx context.Context, repo, commit string, shared []core.DeliveryCheck) ([]core.ProjectCheck, error) {
	find := func(name string) (*treeEntry, error) {
		out, err := s.gitWith(ctx, repo, gitOpts{env: []string{"GIT_LITERAL_PATHSPECS=1"}}, "ls-tree", "-z", commit, "--", name)
		if err != nil {
			return nil, err
		}
		for _, e := range parseTree(out) {
			if e.typ == "blob" && e.path == name {
				return &e, nil
			}
		}
		return nil, nil
	}
	var own json.RawMessage
	if e, err := find(checksFile); err != nil {
		return nil, err
	} else if e != nil && e.mode != "120000" {
		b, err := s.blob(ctx, repo, e.sha)
		if err != nil {
			return nil, err
		}
		if own, err = checksOf(b); err != nil {
			return nil, fmt.Errorf("%s: %w", checksFile, err)
		}
	}
	out, err := core.MergeChecks(shared, own, func(name string) (bool, error) {
		e, err := find(name)
		return e != nil, err
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", checksFile, err)
	}
	return out, nil
}

// Checks are the checks of a project as its default branch has them.
func (s *Service) Checks(ctx context.Context, projectID string) ([]core.ProjectCheck, error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	shared, err := s.SharedChecks(ctx)
	if err != nil {
		return nil, err
	}
	return s.checksAt(ctx, s.repoDir(p), "refs/heads/"+p.DefaultBranch, shared)
}

// PlanDelivery says what the work of a checkout has to pass before Deliver. A
// default branch that has moved is found here, before anything runs for long.
func (s *Service) PlanDelivery(ctx context.Context, projectID, checkoutID string) (core.DeliveryPlan, error) {
	return s.planDelivery(ctx, projectID, checkoutID, "")
}

// PlanDeploy says the same of a commit that a session deploys (ref as in
// ResolveCommit). Nothing: it was delivered, and passed then.
func (s *Service) PlanDeploy(ctx context.Context, projectID, checkoutID, ref string) (core.DeliveryPlan, error) {
	_, commit, err := s.ResolveCommit(ctx, projectID, checkoutID, ref)
	if err != nil {
		return core.DeliveryPlan{}, err
	}
	return s.planDelivery(ctx, projectID, checkoutID, commit)
}

// planDelivery is about the tip of the checkout's branch, or about commit,
// which is to be deployed.
func (s *Service) planDelivery(ctx context.Context, projectID, checkoutID, commit string) (core.DeliveryPlan, error) {
	var plan core.DeliveryPlan
	size, err := s.WorkSize(ctx, projectID, checkoutID, "")
	if err != nil {
		return plan, err
	}
	plan.Commit, plan.Uncommitted = size.Head, size.Uncommitted
	if commit != "" {
		plan.Elsewhere, plan.Commit = commit != plan.Commit, commit
	}
	if plan.Commit == "" {
		plan.Nothing = true
		return plan, nil
	}
	shared, err := s.SharedChecks(ctx)
	if err != nil {
		return plan, err
	}
	p, err := s.activeProject(ctx, projectID)
	if err != nil {
		return plan, err
	}
	repo := s.repoDir(p)
	if plan.Checks, err = s.checksAt(ctx, repo, plan.Commit, shared); err != nil {
		return plan, err
	}
	unlock := s.lock(p.ID)
	defer unlock()
	if p.GitHubRepo != "" && slices.ContainsFunc(plan.Checks, func(c core.ProjectCheck) bool { return c.Applies }) {
		// Deliver needs GitHub and says so itself; this only saves time.
		if err := s.refreshBounded(ctx, &p); err != nil {
			s.warn("project: GitHub unreachable before the checks of a delivery", "project", p.Slug, "err", err)
		}
	}
	tip, err := s.revParse(ctx, repo, "refs/heads/"+p.DefaultBranch)
	if err != nil || tip == "" {
		return plan, err
	}
	if plan.Nothing, err = s.isAncestor(ctx, repo, plan.Commit, tip); err != nil || plan.Nothing {
		return plan, err
	}
	if commit == "" && effectiveDelivery(p.Delivery) == core.DeliveryPush {
		if ff, err := s.isAncestor(ctx, repo, tip, plan.Commit); err != nil {
			return plan, err
		} else if !ff {
			return plan, movedError(p.DefaultBranch)
		}
	}
	before, err := s.checksAt(ctx, repo, tip, shared)
	if errors.Is(err, core.ErrInvalid) {
		return plan, nil // this work repairs the file
	}
	plan.Changed = core.ChangedChecks(before, plan.Checks)
	return plan, err
}
