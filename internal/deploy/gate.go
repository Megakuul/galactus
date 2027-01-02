package deploy

import (
	"context"
	"errors"
	"fmt"

	"github.com/megakuul/galactus/internal/core"
)

// leavingProjects is what the gate needs to know of a commit
// (*project.Service has it).
type leavingProjects interface {
	LeavingWork(ctx context.Context, projectID, checkoutID, commit string) (core.LeavingWork, string, error)
	OnDefault(ctx context.Context, projectID, commit string) (bool, error)
}

// mayDeploy asks the gate. What a session deploys or rolls back needs the
// approval of the project's owner when somebody else had a part in its work. A
// person may deploy by hand what the default branch has, which the owner let
// onto it, and go back to what ran before; other commits only the owner and
// whom they trust.
func (s *Service) mayDeploy(ctx context.Context, c core.Cluster, projectID, sessionID, commit, action string) error {
	if s.Gate == nil {
		return nil
	}
	look, ok := s.projects.(leavingProjects)
	if !ok {
		return fmt.Errorf("%w: what would be deployed cannot be told", core.ErrApproval)
	}
	if sessionID == "" {
		if action == core.LeaveRollback {
			return nil
		}
		if has, err := look.OnDefault(ctx, projectID, commit); err != nil {
			return fmt.Errorf("%w: what would be deployed cannot be told: %w", core.ErrApproval, err)
		} else if has {
			return nil
		}
		if err := s.Gate.ByHand(ctx, projectID); err != nil {
			return fmt.Errorf("commit %.12s is not on the default branch: %w", commit, err)
		}
		return nil
	}
	x, err := s.store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if x.ProjectID != projectID {
		return fmt.Errorf("%w: the session belongs to another project", core.ErrForbidden)
	}
	w, base, err := look.LeavingWork(ctx, projectID, x.Checkout(), commit)
	if err != nil {
		return errors.Join(core.ErrApproval, err)
	}
	return s.Gate.Leave(ctx, core.Leaving{ProjectID: projectID, SessionID: sessionID, CheckoutID: x.Checkout(), Action: action,
		Target: c.Name, TargetID: c.ID, Commit: commit, Base: base, Work: w})
}
