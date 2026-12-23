package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

const (
	kindDeploy   = "deploy"
	kindRollback = "rollback"
)

// record is a deployment as persisted: the public Deployment plus what the
// pipeline needs.
type record struct {
	core.Deployment
	Kind       string `json:"kind"`
	SkipBackup bool   `json:"skip_backup"`
	AuditKey   string `json:"audit_key"`
	// Services is what the project declared at Commit.
	Services map[string]core.ClusterServiceSpec `json:"cluster,omitempty"`

	run *run // while it is in progress
}

func terminal(st core.DeploymentState) bool {
	return st == core.DeployLive || st == core.DeployFailed || st == core.DeployRolledBack || st == core.DeployCanceled
}

func (s *Service) save(rec *record) {
	s.saveLock.Lock()
	defer s.saveLock.Unlock()
	if rec.run != nil {
		s.mu.Lock()
		rec.Canceling = rec.run.canceled
		s.mu.Unlock()
	}
	if terminal(rec.State) {
		rec.Canceling = false
	}
	s.put(rec)
}

// put is for save and Cancel, which hold saveLock.
func (s *Service) put(rec *record) {
	// Deployment state must be written even when the request that started
	// it is long gone.
	_ = kvPutJSON(context.WithoutCancel(s.ctx), s.store, nsDeployments, rec.ID, rec)
	s.publish(core.TopicDeployment, rec.Deployment)
}

func (s *Service) setState(rec *record, st core.DeploymentState) {
	rec.State = st
	s.save(rec)
}

func (s *Service) records(ctx context.Context) ([]record, error) {
	recs, err := kvListJSON[record](ctx, s.store, nsDeployments)
	if err != nil {
		return nil, err
	}
	// What was deployed to a server of its own, before there were only
	// clusters, has no cluster.
	recs = slices.DeleteFunc(recs, func(r record) bool { return r.ClusterID == "" })
	// Newest first. IDs are only ordered to the millisecond.
	sort.SliceStable(recs, func(i, j int) bool {
		if !recs[i].StartedAt.Equal(recs[j].StartedAt) {
			return recs[i].StartedAt.After(recs[j].StartedAt)
		}
		return recs[i].ID > recs[j].ID
	})
	return recs, nil
}

func (s *Service) Get(ctx context.Context, deploymentID string) (core.Deployment, error) {
	var rec record
	if err := kvGetJSON(ctx, s.store, nsDeployments, deploymentID, &rec); err != nil {
		return core.Deployment{}, err
	}
	return rec.Deployment, nil
}

func (s *Service) List(ctx context.Context, projectID, clusterID string, limit int) ([]core.Deployment, error) {
	recs, err := s.records(ctx)
	if err != nil {
		return nil, err
	}
	out := []core.Deployment{}
	for _, r := range recs {
		if (projectID != "" && r.ProjectID != projectID) || (clusterID != "" && r.ClusterID != clusterID) {
			continue
		}
		out = append(out, r.Deployment)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out, nil
}

func (s *Service) Logs(ctx context.Context, deploymentID string, w io.Writer, follow bool) error {
	if _, err := s.Get(ctx, deploymentID); err != nil {
		return err
	}
	return s.copyLog(ctx, deploymentID, w, follow)
}

// copyLog writes the log of a deployment or a machine's installation to w;
// with follow, until that ends.
func (s *Service) copyLog(ctx context.Context, id string, w io.Writer, follow bool) error {
	s.mu.Lock()
	done := s.active[id]
	s.mu.Unlock()
	f, err := os.Open(s.logPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		if _, err := io.Copy(w, f); err != nil {
			return err
		}
		if !follow || done == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
			// One more pass picks up what was written before the end.
			done = nil
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// start registers a running deployment and returns its log.
func (s *Service) start(rec *record) (*deployLog, error) {
	lg, err := s.openLog(rec.ID)
	if err != nil {
		return nil, err
	}
	rec.run = &run{canceled: rec.Canceling}
	rec.run.ctx, rec.run.cancel = context.WithCancel(withMark(s.ctx, rec.ID))
	s.mu.Lock()
	s.runs[rec.ID] = rec.run
	s.active[rec.ID] = make(chan struct{})
	s.mu.Unlock()
	return lg, nil
}

// end closes the log, wakes log followers and frees what it occupied.
func (s *Service) end(rec *record, lg *deployLog) {
	lg.Close()
	rec.run.cancel()
	s.mu.Lock()
	delete(s.runs, rec.ID)
	if ch, ok := s.active[rec.ID]; ok {
		close(ch)
		delete(s.active, rec.ID)
	}
	s.mu.Unlock()
	s.release(hold{rec.ClusterID, rec.ProjectID})
}

// finish records the final state, unless the service is shutting down: then
// the deployment is left as it is and settled at the next start.
func (s *Service) finish(rec *record, lg *deployLog, okState core.DeploymentState, err error) {
	if s.ctx.Err() != nil {
		lg.Printf("galactusd is stopping; the cluster goes back to what ran before when it starts again")
		return
	}
	canceled := !s.settle(rec)
	rec.EndedAt = s.now()
	if err != nil {
		rec.Error = err.Error()
		rec.Outcome = failureOutcome(err)
		if canceled && rec.Outcome != outcomeUnknown {
			lg.Printf("%s", rec.Error)
			s.setState(rec, core.DeployCanceled)
			s.setAuditResult(rec.AuditKey, rec.Error)
			s.pruneDeployments(rec.ProjectID, rec.ClusterID)
			return
		}
		lg.Printf("FAILED: %s", rec.Error)
		s.setState(rec, core.DeployFailed)
		s.setAuditResult(rec.AuditKey, "failed: "+rec.Error)
		s.pruneDeployments(rec.ProjectID, rec.ClusterID)
		return
	}
	lg.Printf("done: %s", okState)
	s.setState(rec, okState)
	s.setAuditResult(rec.AuditKey, string(okState))
	s.pruneDeployments(rec.ProjectID, rec.ClusterID)
}

// beforeActivation is how a deployment ended, given what its pipeline
// returned: if it was canceled before it touched what the machines run, the
// error is about a connection that was cut and says nothing to the user.
func (s *Service) beforeActivation(rec *record, lg *deployLog, err error, machines ...clusterMachine) error {
	var oe *outcomeError
	if err == nil || errors.As(err, &oe) || rec.run.ctx.Err() == nil || s.ctx.Err() != nil {
		return err
	}
	lg.Printf("canceled; stopping what still runs")
	return fmt.Errorf("%w while %s; nothing was changed%s", errCanceled, stateWords[rec.State], s.stopLeft(rec, lg, machines...))
}

var stateWords = map[core.DeploymentState]string{
	core.DeployPending: "starting", core.DeployBackingUp: "backing up", core.DeployBuilding: "building", core.DeployActivating: "starting to activate",
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func (s *Service) sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// recoverInterrupted settles deployments that a previous galactusd left
// running. What they had started is undone by the next look at the machines,
// which run what is recorded, and that is what ran before.
func (s *Service) recoverInterrupted() error {
	recs, err := s.records(s.ctx)
	if err != nil {
		return err
	}
	for i := range recs {
		rec := &recs[i]
		if terminal(rec.State) {
			continue
		}
		rec.EndedAt, rec.Outcome = s.now(), outcomeUnchanged
		rec.Error = fmt.Sprintf("galactusd restarted while the deployment was %s; the cluster goes back to what ran before", rec.State)
		state, said := core.DeployFailed, "failed: "
		if rec.Canceling {
			state, said = core.DeployCanceled, ""
			rec.Error = "canceled; " + rec.Error
			s.appendLog(rec.ID, rec.Error)
		} else {
			s.appendLog(rec.ID, "FAILED: "+rec.Error)
		}
		s.setState(rec, state)
		s.setAuditResult(rec.AuditKey, said+rec.Error)
	}
	return nil
}

func (s *Service) appendLog(deploymentID, line string) {
	if lg, err := s.openLog(deploymentID); err == nil {
		lg.Printf("%s", line)
		lg.Close()
	}
}

// Values of Deployment.Outcome for failed deployments.
const (
	outcomeUnchanged = "unchanged" // nothing was started
	outcomeReverted  = "reverted"  // started, then taken back
	outcomeUnknown   = "unknown"   // not every machine could be put back
)

// outcomeError carries the outcome of a failure up to finish.
type outcomeError struct {
	outcome string
	err     error
}

func (e *outcomeError) Error() string { return e.err.Error() }
func (e *outcomeError) Unwrap() error { return e.err }

func withOutcome(outcome string, err error) error {
	return &outcomeError{outcome: outcome, err: err}
}

// failureOutcome is the Outcome of a deployment that failed with err. A
// failure that does not say otherwise happened before anything was started.
func failureOutcome(err error) string {
	var oe *outcomeError
	if errors.As(err, &oe) {
		return oe.outcome
	}
	return outcomeUnchanged
}
