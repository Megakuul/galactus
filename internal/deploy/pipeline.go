package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

const (
	kindDeploy   = "deploy"
	kindRollback = "rollback"
)

// record is a deployment as persisted: the public Deployment plus what the
// pipeline needs to resume or undo it after a restart.
type record struct {
	core.Deployment
	Kind       string     `json:"kind"`
	TargetName string     `json:"target_name"`
	Decl       TargetDecl `json:"decl"`
	SkipBackup bool       `json:"skip_backup"`
	// Armed is saved before the revert timer is set on the target. From
	// then on the target may have changed and only it knows the outcome.
	Armed       bool          `json:"armed"`
	ArmedAt     time.Time     `json:"armed_at"`
	RevertAfter time.Duration `json:"revert_after"`
	AuditKey    string        `json:"audit_key"`
	// Activated is saved before switch-to-configuration is started.
	Activated bool `json:"activated"`
	// Cluster is what the project declared for the cluster at Commit.
	Cluster map[string]core.ClusterServiceSpec `json:"cluster,omitempty"`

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
	// Newest first. IDs are only ordered to the millisecond.
	sort.SliceStable(recs, func(i, j int) bool {
		if !recs[i].StartedAt.Equal(recs[j].StartedAt) {
			return recs[i].StartedAt.After(recs[j].StartedAt)
		}
		return recs[i].ID > recs[j].ID
	})
	return recs, nil
}

// current is the newest deployment that changed what runs on the target for
// the project: its Commit and Decl describe the running system.
func (s *Service) current(ctx context.Context, projectID, targetID string) (*record, error) {
	recs, err := s.records(ctx)
	if err != nil {
		return nil, err
	}
	for i := range recs {
		r := &recs[i]
		if r.ProjectID == projectID && r.TargetID == targetID && (r.State == core.DeployLive || r.State == core.DeployRolledBack) {
			return r, nil
		}
	}
	return nil, nil
}

func (s *Service) Get(ctx context.Context, deploymentID string) (core.Deployment, error) {
	var rec record
	if err := kvGetJSON(ctx, s.store, nsDeployments, deploymentID, &rec); err != nil {
		return core.Deployment{}, err
	}
	return rec.Deployment, nil
}

func (s *Service) List(ctx context.Context, projectID, targetID string, limit int) ([]core.Deployment, error) {
	recs, err := s.records(ctx)
	if err != nil {
		return nil, err
	}
	out := []core.Deployment{}
	for _, r := range recs {
		if (projectID != "" && r.ProjectID != projectID) || (targetID != "" && r.TargetID != targetID) {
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

// end closes the log, wakes log followers and frees the target.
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
	s.release(rec.holds())
}

// holds is what a deployment occupies: its target, or, in the cluster, only
// its own project's services there.
func (r *record) holds() string {
	if r.TargetID == core.ClusterTarget {
		return clusterHold(r.ProjectID).ID
	}
	return r.TargetID
}

// finish records the final state, unless the service is shutting down: then
// the deployment is left as it is and resolved at the next start.
func (s *Service) finish(rec *record, lg *deployLog, okState core.DeploymentState, err error) {
	if s.ctx.Err() != nil {
		lg.Printf("galactusd is stopping; this deployment is resolved against the target when it starts again")
		return
	}
	canceled := !s.settle(rec)
	rec.EndedAt = s.now()
	if err != nil {
		rec.Error = err.Error()
		rec.Outcome = failureOutcome(rec, err)
		if canceled && rec.Outcome != outcomeUnknown {
			lg.Printf("%s", rec.Error)
			s.setState(rec, core.DeployCanceled)
			s.setAuditResult(rec.AuditKey, rec.Error)
			s.pruneDeployments(rec.ProjectID, rec.TargetID)
			return
		}
		lg.Printf("FAILED: %s", rec.Error)
		s.setState(rec, core.DeployFailed)
		s.setAuditResult(rec.AuditKey, "failed: "+rec.Error)
		s.pruneDeployments(rec.ProjectID, rec.TargetID)
		return
	}
	lg.Printf("done: %s", okState)
	s.setState(rec, okState)
	s.setAuditResult(rec.AuditKey, string(okState))
	s.pruneDeployments(rec.ProjectID, rec.TargetID)
}

func (s *Service) Deploy(ctx context.Context, req core.DeployRequest) (core.Deployment, error) {
	t, err := s.GetTarget(ctx, req.Target)
	if err != nil {
		return core.Deployment{}, err
	}
	if isClusterTarget(t) {
		return s.deployCluster(ctx, req)
	}
	detail := fmt.Sprintf("deploy project=%s ref=%s flake_attr=%s skip_backup=%t", req.ProjectID, orDash(req.Ref), orDash(req.FlakeAttr), req.SkipBackup)
	key, done := s.audit(core.AuditEntry{TargetID: t.ID, ProjectID: req.ProjectID, SessionID: req.SessionID, Action: "deploy", Detail: detail})
	rec, lg, src, err := s.prepareDeploy(ctx, req, t)
	if err != nil {
		done("rejected: " + err.Error())
		return core.Deployment{}, err
	}
	// The pipeline finishes this audit entry.
	rec.AuditKey = key
	done("running")
	s.save(rec)
	dep := rec.Deployment
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.end(rec, lg)
		err := s.beforeActivation(rec, lg, s.deploy(rec, t, src, lg), t)
		s.finish(rec, lg, core.DeployLive, err)
		if err == nil && s.ctx.Err() == nil {
			s.afterLive(rec, t, lg)
		}
	}()
	return dep, nil
}

// beforeActivation is how a deployment ended, given what its pipeline
// returned: if it was canceled before it touched what the targets run, the
// error is about a connection that was cut and says nothing to the user.
func (s *Service) beforeActivation(rec *record, lg *deployLog, err error, targets ...core.DeployTarget) error {
	var oe *outcomeError
	if err == nil || rec.Armed || errors.As(err, &oe) || rec.run.ctx.Err() == nil || s.ctx.Err() != nil {
		return err
	}
	lg.Printf("canceled; stopping what still runs")
	return fmt.Errorf("%w while %s; nothing was changed%s", errCanceled, stateWords[rec.State], s.stopLeft(rec, lg, targets...))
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

// prepareDeploy does everything that can be refused at once: the caller gets
// an error it can act on (bad ref, invalid declaration, busy target) instead
// of a deployment that fails a second later.
func (s *Service) prepareDeploy(ctx context.Context, req core.DeployRequest, t core.DeployTarget) (*record, *deployLog, source, error) {
	p, err := s.projects.Get(ctx, req.ProjectID)
	if err != nil {
		return nil, nil, source{}, fmt.Errorf("project %q: %w", req.ProjectID, err)
	}
	if t.HostKey == "" {
		return nil, nil, source{}, errNotChecked(t)
	}
	if t.BuildOn != "" && t.BuildOn != buildOnTarget {
		return nil, nil, source{}, fmt.Errorf("target %s builds on %q: building on a node is not implemented", t.Name, t.BuildOn)
	}
	if req.FlakeAttr != "" && !flakeAttrRE.MatchString(req.FlakeAttr) {
		return nil, nil, source{}, invalidf("flake_attr %q is not a nixosConfigurations attribute name", req.FlakeAttr)
	}
	if req.SkipBackup && req.SessionID != "" && t.Kind == core.TargetProduction {
		return nil, nil, source{}, fmt.Errorf("%w: a session may not skip the backup before a production deploy; only the owner can", core.ErrForbidden)
	}
	if err := s.acquire(t, "a deployment"); err != nil {
		return nil, nil, source{}, err
	}
	ok := false
	defer func() {
		if !ok {
			s.release(t.ID)
		}
	}()
	src, err := s.resolveSource(ctx, p, req.SessionID, req.Ref)
	if err != nil {
		return nil, nil, source{}, err
	}
	decl := defaultTargetDecl()
	data, found, err := s.readFile(ctx, src, DeclarationFile)
	if err != nil {
		return nil, nil, source{}, err
	}
	if found {
		d, err := ParseDeclaration(data)
		if err != nil {
			return nil, nil, source{}, err
		}
		td, has := d.forTarget(t.Name)
		if !has {
			return nil, nil, source{}, invalidf("%s (commit %s) declares no target %q; it declares: %s. Add a \"%s\" entry under \"targets\" (it may be empty: {})",
				DeclarationFile, src.commit[:12], t.Name, strings.Join(sortedKeys(d.Targets), ", "), t.Name)
		}
		decl = td
		if err := checkHealthURL(decl, t); err != nil {
			return nil, nil, source{}, err
		}
	}
	attr := req.FlakeAttr
	if attr == "" {
		attr = decl.FlakeAttr
	}
	if attr == "" {
		attr = t.Name
	}
	rec := &record{
		Deployment: core.Deployment{
			ID: core.NewID(), ProjectID: p.ID, TargetID: t.ID, SessionID: req.SessionID,
			Commit: src.commit, FlakeAttr: attr, State: core.DeployPending, StartedAt: s.now(),
		},
		Kind: kindDeploy, TargetName: t.Name, Decl: decl, SkipBackup: req.SkipBackup,
	}
	lg, err := s.start(rec)
	if err != nil {
		return nil, nil, source{}, err
	}
	if !found {
		lg.Printf("commit %s has no %s: deploying with defaults (no declared state, no health check)", src.commit[:12], DeclarationFile)
	}
	ok = true
	return rec, lg, src, nil
}

// deploy is the pipeline of one deployment. It returns nil when the new
// system is live and confirmed.
func (s *Service) deploy(rec *record, t core.DeployTarget, src source, lg *deployLog) error {
	ctx := rec.run.ctx
	lg.Printf("deploying commit %s as nixosConfigurations.%s to %s (%s, %s@%s)", rec.Commit, rec.FlakeAttr, t.Name, t.Kind, t.User, t.Host)

	pctx, cancel := context.WithTimeout(ctx, s.tm.probe)
	info, err := s.rem.probe(pctx, t)
	cancel()
	if err != nil {
		return fmt.Errorf("cannot reach the target: %w", err)
	}
	if !info.NixOS {
		return errors.New("the target is not running NixOS")
	}
	if !info.CanActivate {
		return fmt.Errorf("user %s cannot activate a system on the target (not root, and sudo asks for a password)", t.User)
	}
	if !storePathRE.MatchString(info.Current) {
		return fmt.Errorf("cannot determine the running system of the target (got %q)", info.Current)
	}
	rec.PreviousSystem = info.Current
	s.save(rec)
	lg.Printf("target runs %s (NixOS %s)", info.Current, info.Version)

	if t.Kind == core.TargetProduction {
		if err := s.preDeployBackup(ctx, rec, t, lg); err != nil {
			return err
		}
	}

	s.setState(rec, core.DeployBuilding)
	lg.Printf("copying the source of commit %s to the target", rec.Commit[:12])
	uctx, cancel := context.WithTimeout(ctx, s.tm.upload)
	tar, wait, err := s.archive(uctx, src)
	if err != nil {
		cancel()
		return err
	}
	srcDir, err := s.rem.upload(uctx, t, rec.ProjectID, rec.Commit, tar, lg)
	tar.Close()
	werr := wait()
	cancel()
	if err != nil {
		return err
	}
	if werr != nil {
		return werr
	}
	lg.Printf("building on the target")
	bctx, cancel := context.WithTimeout(ctx, s.tm.build)
	system, err := s.rem.build(bctx, t, rec.ProjectID, srcDir, rec.FlakeAttr, lg)
	cancel()
	if err != nil {
		return fmt.Errorf("build failed: %w (nothing was changed on the target)", err)
	}
	rec.System = system
	s.save(rec)
	lg.Printf("built %s", system)

	for _, c := range rec.Decl.PreActivate {
		lg.Printf("pre_activate: %s", c)
		if err := s.rem.hook(ctx, t, c, s.tm.hook, false, lg); err != nil {
			return fmt.Errorf("pre_activate command %q failed: %w (nothing was activated)", c, err)
		}
	}
	return s.activateConfirmed(rec, t, lg)
}

// preDeployBackup saves the project's data before a production deploy. Any
// failure fails the deployment: an unattended deploy to production without a
// way back for the data is exactly what must not happen silently.
func (s *Service) preDeployBackup(ctx context.Context, rec *record, t core.DeployTarget, lg *deployLog) error {
	if rec.SkipBackup {
		lg.Printf("backup before the deploy skipped on request (skip_backup)")
		return nil
	}
	prev, err := s.current(ctx, rec.ProjectID, rec.TargetID)
	if err != nil {
		return err
	}
	// What is on the target now was written under the declaration of the
	// running deployment; back that up, plus anything the new one adds.
	state := rec.Decl.State
	commit := ""
	if prev != nil {
		state = mergeState(prev.Decl.State, rec.Decl.State)
		commit = prev.Commit
	}
	if state.empty() {
		lg.Printf("the project declares no persistent state for %s: there is nothing to back up", t.Name)
		return nil
	}
	creds, err := s.backupCreds(t.Kind)
	if err != nil {
		return fmt.Errorf("backup before the production deploy is not possible: %w. Nothing was changed on the target. Configure backup_production; the owner (not a session) can also deploy with skip_backup", err)
	}
	lg.addSecrets(creds.secrets())
	s.setState(rec, core.DeployBackingUp)
	lg.Printf("backing up before the production deploy")
	bctx, cancel := context.WithTimeout(ctx, s.tm.backup)
	defer cancel()
	id, err := s.rem.backup(bctx, t, backupSpec{
		ProjectID: rec.ProjectID, TargetID: t.ID, TargetName: t.Name, Commit: commit, Reason: "pre-deploy",
		State: state, Retention: rec.Decl.Backup.Retention, Creds: creds,
		// On the first deploy the data directories do not exist yet.
		AllowMissing: prev == nil,
	}, lg)
	if errors.Is(err, errSkipped) {
		lg.Printf("nothing to back up yet (first deployment)")
		return nil
	}
	if err != nil {
		if rec.run.ctx.Err() == nil {
			s.noteBackup(rec.ProjectID, t.ID, time.Time{}, err.Error())
		}
		return fmt.Errorf("backup before the production deploy failed: %w (nothing was changed on the target)", err)
	}
	s.noteBackup(rec.ProjectID, t.ID, s.now(), "")
	lg.Printf("backup snapshot %s", id)
	return nil
}

// mergeState is the union of two declarations: directories and databases of
// the old one that the new one dropped are still on the target.
func mergeState(old, new StateDecl) StateDecl {
	out := StateDecl{Services: new.Services}
	seen := map[string]bool{}
	for _, d := range append(append([]string{}, new.Directories...), old.Directories...) {
		if !seen[d] {
			seen[d] = true
			out.Directories = append(out.Directories, d)
		}
	}
	names := map[string]bool{}
	for _, db := range append(append([]Database{}, new.Databases...), old.Databases...) {
		if !names[db.Name] {
			names[db.Name] = true
			out.Databases = append(out.Databases, db)
		}
	}
	return out
}

// activateConfirmed activates rec.System with the automatic revert armed,
// confirms it over a new connection, runs the health check and makes the
// system the boot default. On any failure the target is returned to
// rec.PreviousSystem, by this function if it can reach the target and by
// the target's own timer if it cannot.
func (s *Service) activateConfirmed(rec *record, t core.DeployTarget, lg *deployLog) error {
	ctx := rec.run.ctx
	if ctx.Err() != nil {
		return ctx.Err()
	}
	window := time.Duration(rec.Decl.ConfirmTimeoutSeconds) * s.tm.unit
	if window <= 0 {
		window = defaultConfirmTimeout * s.tm.unit
	}
	// Saved first: if galactusd dies right after the timer is set, the next
	// start must know that the target may be mid-activation.
	rec.Armed, rec.ArmedAt, rec.RevertAfter = true, s.now(), window
	s.setState(rec, core.DeployActivating)

	// Not cut short by Cancel: it is quick, and must not still be going on
	// when the revert it sets up is run.
	if err := s.rem.arm(s.ctx, t, rec.ID, rec.PreviousSystem, window, lg); err != nil {
		if !errors.Is(err, errConn) && s.ctx.Err() == nil {
			// The target refused: nothing is armed and nothing was activated.
			rec.Armed = false
			s.save(rec)
			return fmt.Errorf("%w (nothing was activated)", err)
		}
		return s.failArmed(rec, t, lg, fmt.Errorf("could not arm the automatic revert: %w", err))
	}
	if ctx.Err() != nil {
		return s.failArmed(rec, t, lg, ctx.Err())
	}
	deadline := rec.ArmedAt.Add(window).Add(-s.tm.commitMargin)

	// Saved first, like Armed: from here on a failure is "reverted", before
	// it the target is "unchanged".
	rec.Activated = true
	s.save(rec)
	lg.Printf("activating %s (switch-to-configuration test)", rec.System)
	actx, cancel := context.WithDeadline(ctx, deadline)
	err := s.rem.activate(actx, t, rec.ID, rec.System, lg)
	cancel()
	if ctx.Err() != nil {
		return s.failArmed(rec, t, lg, ctx.Err())
	}
	switch {
	case err == nil:
	case exitCode(err) >= 0:
		return s.failArmed(rec, t, lg, fmt.Errorf("activation failed: %w", err))
	default:
		// The connection broke or the wait ran out. The activation runs in
		// its own unit on the target; whether it worked is found out below.
		lg.Printf("lost contact during the activation (%v); checking over a new connection", err)
	}
	// Everything from here on must work over connections made after the
	// activation.
	s.rem.disconnect(t)

	if err := s.awaitActivation(ctx, rec, t, deadline, lg); err != nil {
		return s.failArmed(rec, t, lg, err)
	}
	lg.Printf("the target answers on a new connection and runs %s", rec.System)

	for _, c := range rec.Decl.PostActivate {
		lg.Printf("post_activate: %s", c)
		if err := s.rem.hook(ctx, t, c, clampTimeout(s.tm.hook, deadline), true, lg); err != nil {
			return s.failArmed(rec, t, lg, fmt.Errorf("post_activate command %q failed: %w", c, err))
		}
	}
	if err := s.healthCheck(ctx, t, rec.Decl, deadline, lg); err != nil {
		return s.failArmed(rec, t, lg, err)
	}
	if !time.Now().Before(deadline) {
		return s.failArmed(rec, t, lg, errors.New("the confirm window ran out before the deployment could be confirmed"))
	}
	if !s.settle(rec) {
		return s.failArmed(rec, t, lg, errCanceled)
	}
	cctx, cancel := context.WithDeadline(s.ctx, rec.ArmedAt.Add(window))
	err = s.rem.commit(cctx, t, rec.ID, rec.System, lg)
	cancel()
	if err != nil {
		return s.failArmed(rec, t, lg, fmt.Errorf("could not confirm the deployment on the target: %w", err))
	}
	return nil
}

func clampTimeout(d time.Duration, deadline time.Time) time.Duration {
	if left := time.Until(deadline); left < d {
		d = left
	}
	if d < time.Millisecond {
		d = time.Millisecond
	}
	return d
}

func (s *Service) sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// awaitActivation polls the target over new connections until the
// activation is known to have succeeded, or failed, or the deadline passes.
func (s *Service) awaitActivation(ctx context.Context, rec *record, t core.DeployTarget, deadline time.Time, lg *deployLog) error {
	var last error
	for {
		cctx, cancel := context.WithTimeout(ctx, clampTimeout(s.tm.probe, deadline))
		st, err := s.rem.activation(cctx, t, rec.ID)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch {
		case err != nil:
			last = err
		case st.Reverted:
			return errors.New("the revert timer on the target fired before the activation was confirmed")
		case !st.Known:
			return fmt.Errorf("the target restarted during the activation and now runs %s", st.Current)
		case st.ActivateDone && st.ActivateExit != 0:
			return fmt.Errorf("activation failed: switch-to-configuration exited with %d", st.ActivateExit)
		case st.ActivateDone && st.Current != rec.System:
			return fmt.Errorf("after the activation the target runs %s, not %s", st.Current, rec.System)
		case st.ActivateDone:
			return nil
		default:
			last = errors.New("the activation is still running")
		}
		if !time.Now().Add(s.tm.poll).Before(deadline) {
			return fmt.Errorf("the target could not be confirmed within the confirm window: %v", last)
		}
		if !s.sleep(ctx, s.tm.poll) {
			return ctx.Err()
		}
	}
}

func (s *Service) healthCheck(ctx context.Context, t core.DeployTarget, decl TargetDecl, deadline time.Time, lg *deployLog) error {
	h := decl.HealthCheck
	if h == nil {
		lg.Printf("no health check declared")
		return nil
	}
	timeout := time.Duration(h.TimeoutSeconds) * s.tm.unit
	var last error
	for i := 1; i <= h.Retries; i++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			break
		}
		to := timeout
		if !deadline.IsZero() {
			to = clampTimeout(timeout, deadline)
		}
		if h.URL != "" {
			last = s.httpCheck(ctx, t, decl, h.URL, to)
		} else {
			// A new connection each time: the check doubles as proof that
			// the target still accepts logins.
			last = s.rem.hook(ctx, t, h.Command, to, true, lg)
		}
		if last == nil {
			lg.Printf("health check passed (attempt %d of %d)", i, h.Retries)
			return nil
		}
		lg.Printf("health check attempt %d of %d failed: %v", i, h.Retries, last)
		if i < h.Retries && !s.sleep(ctx, time.Duration(h.IntervalSeconds)*s.tm.unit) {
			return ctx.Err()
		}
	}
	return fmt.Errorf("health check failed: %v", last)
}

// failArmed ends a deployment whose revert is armed: it makes the target run
// the previous system again, or establishes that the target's timer did, and
// returns the failure with what became of the target.
func (s *Service) failArmed(rec *record, t core.DeployTarget, lg *deployLog, cause error) error {
	if s.ctx.Err() != nil {
		return s.ctx.Err()
	}
	note := ""
	if !s.settle(rec) {
		cause = errCanceled
		// A post_activate command would go on beside the revert.
		note = s.stopLeft(rec, lg, t)
	}
	lg.Printf("%v", cause)
	lg.Printf("returning the target to %s", rec.PreviousSystem)
	outcome, text := s.resolveRevert(rec, t, lg)
	if s.ctx.Err() != nil {
		return s.ctx.Err()
	}
	return withOutcome(outcome, fmt.Errorf("%w; %s%s", cause, text, note))
}

// resolveRevert runs the revert if the target is reachable and otherwise
// waits for the target's timer to have done it. It always returns: the
// wait ends a grace period after the timer was due.
func (s *Service) resolveRevert(rec *record, t core.DeployTarget, lg *deployLog) (outcome, text string) {
	ctx := s.ctx
	due := rec.ArmedAt.Add(rec.RevertAfter)
	giveUp := due.Add(s.tm.revertGrace)
	s.rem.disconnect(t)
	var revertErr error
	for {
		rctx, cancel := context.WithDeadline(ctx, giveUp.Add(s.tm.revertGrace))
		revertErr = s.rem.revert(rctx, t, rec.ID, lg)
		cancel()
		if ctx.Err() != nil {
			return outcomeUnknown, "interrupted"
		}
		if revertErr == nil || exitCode(revertErr) >= 0 {
			break
		}
		if time.Now().After(giveUp) {
			return outcomeUnknown, fmt.Sprintf("the target could not be reached to verify the revert (%v). Its own timer was set to return it to %s at %s; check the target",
				revertErr, rec.PreviousSystem, due.Format(time.RFC3339))
		}
		if !s.sleep(ctx, s.tm.poll) {
			return outcomeUnknown, "interrupted"
		}
	}
	cctx, cancel := context.WithTimeout(ctx, s.tm.probe)
	st, err := s.rem.activation(cctx, t, rec.ID)
	cancel()
	switch {
	case err != nil:
		return outcomeUnknown, fmt.Sprintf("the revert was run but its result could not be read (%v); check the target", err)
	case st.Current == rec.PreviousSystem:
		return rec.revertedOutcome(), fmt.Sprintf("the target runs the previous system %s again", rec.PreviousSystem)
	case revertErr != nil:
		return outcomeUnknown, fmt.Sprintf("REVERT FAILED (%v): the target runs %s, not the previous system %s. It needs attention", revertErr, st.Current, rec.PreviousSystem)
	default:
		return outcomeUnknown, fmt.Sprintf("the revert ran, but the target runs %s, not the previous system %s. It needs attention", st.Current, rec.PreviousSystem)
	}
}

// afterLive runs once a system is confirmed: it refreshes what the scheduled
// backup on the target needs and removes old source trees. None of it can
// fail the deployment, which is already live.
func (s *Service) afterLive(rec *record, t core.DeployTarget, lg *deployLog) {
	ctx, cancel := context.WithTimeout(s.ctx, s.tm.hook)
	defer cancel()
	if rec.Commit != "" {
		s.rem.cleanup(ctx, t, rec.ProjectID, rec.Commit)
	}
	// What the scheduled job needs is delivered only if this target's own
	// kind has a repository and the commit declares state. Otherwise whatever
	// an earlier deployment delivered is removed: after a target changed its
	// kind, the other kind's credentials must not stay on it.
	creds, err := s.backupCreds(t.Kind)
	if rec.Decl.State.empty() || err != nil {
		if !rec.Decl.State.empty() {
			lg.Printf("warning: scheduled backups are not set up: %v", err)
		}
		if rerr := s.rem.removeBackup(ctx, t, rec.ProjectID, lg); rerr != nil {
			lg.Printf("warning: could not remove earlier backup credentials from the target: %v", rerr)
		}
		return
	}
	lg.addSecrets(creds.secrets())
	bcfg, _ := s.backupConfig(t.Kind)
	timer, err := s.rem.installBackup(ctx, t, backupSpec{
		ProjectID: rec.ProjectID, TargetID: t.ID, TargetName: t.Name, Commit: rec.Commit,
		State: rec.Decl.State, Retention: rec.Decl.Backup.Retention, Creds: creds,
	}, bcfg.Schedule, lg)
	switch {
	case err != nil:
		lg.Printf("warning: could not set up the scheduled backup on the target: %v", err)
	case !timer:
		lg.Printf("warning: the target has no galactus-backup.timer, so NO scheduled backups run. Import Galactus' deploy-target module in the target's NixOS configuration")
	default:
		lg.Printf("scheduled backup on the target updated")
	}
}

// Rollback activates the system that ran before the project's latest live
// deployment on the target, through the same guarded activation as a
// deployment. It returns at once; the returned deployment ends in state
// rolled_back or failed. Data is not touched: restoring a backup is a
// separate, user-only action.
func (s *Service) Rollback(ctx context.Context, projectID, targetID, sessionID string) (core.Deployment, error) {
	t, err := s.GetTarget(ctx, targetID)
	if err != nil {
		return core.Deployment{}, err
	}
	if isClusterTarget(t) {
		return s.rollbackCluster(ctx, projectID, sessionID)
	}
	key, done := s.audit(core.AuditEntry{TargetID: t.ID, ProjectID: projectID, SessionID: sessionID, Action: "rollback", Detail: "rollback project=" + projectID})
	rec, lg, err := s.prepareRollback(ctx, projectID, sessionID, t)
	if err != nil {
		done("rejected: " + err.Error())
		return core.Deployment{}, err
	}
	rec.AuditKey = key
	done("running")
	s.save(rec)
	dep := rec.Deployment
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.end(rec, lg)
		err := s.beforeActivation(rec, lg, s.rollback(rec, t, lg), t)
		s.finish(rec, lg, core.DeployRolledBack, err)
		if err == nil && s.ctx.Err() == nil {
			s.afterLive(rec, t, lg)
		}
	}()
	return dep, nil
}

func (s *Service) prepareRollback(ctx context.Context, projectID, sessionID string, t core.DeployTarget) (*record, *deployLog, error) {
	if t.HostKey == "" {
		return nil, nil, errNotChecked(t)
	}
	if err := s.acquire(t, "a rollback"); err != nil {
		return nil, nil, err
	}
	ok := false
	defer func() {
		if !ok {
			s.release(t.ID)
		}
	}()
	recs, err := s.records(ctx)
	if err != nil {
		return nil, nil, err
	}
	var live *record
	var older []record
	for i := range recs {
		r := &recs[i]
		if r.ProjectID != projectID || r.TargetID != t.ID {
			continue
		}
		if live == nil {
			if r.State == core.DeployRolledBack {
				return nil, nil, fmt.Errorf("%w: the latest change on %s already was a rollback; deploy a commit instead of rolling back further", core.ErrConflict, t.Name)
			}
			if r.State == core.DeployLive {
				live = r
			}
			continue
		}
		older = append(older, *r)
	}
	if live == nil {
		return nil, nil, fmt.Errorf("project %s has no live deployment on %s: %w", projectID, t.Name, core.ErrNotFound)
	}
	if !storePathRE.MatchString(live.PreviousSystem) {
		return nil, nil, errors.New("the live deployment did not record a previous system to return to")
	}
	rec := &record{
		Deployment: core.Deployment{
			ID: core.NewID(), ProjectID: projectID, TargetID: t.ID, SessionID: sessionID,
			System: live.PreviousSystem, FlakeAttr: live.FlakeAttr, State: core.DeployPending, StartedAt: s.now(), Rollback: true,
		},
		Kind: kindRollback, TargetName: t.Name, Decl: defaultTargetDecl(),
	}
	// If the system we return to was deployed by Galactus, its commit and
	// its own health check are known.
	for _, r := range older {
		if r.System == live.PreviousSystem && (r.State == core.DeployLive || r.State == core.DeployRolledBack) {
			rec.Commit, rec.Decl, rec.FlakeAttr = r.Commit, r.Decl, r.FlakeAttr
			break
		}
	}
	rec.Decl.PreActivate, rec.Decl.PostActivate = nil, nil
	lg, err := s.start(rec)
	if err != nil {
		return nil, nil, err
	}
	lg.Printf("rolling back deployment %s (commit %s) on %s: returning to %s", live.ID, orDash(live.Commit), t.Name, live.PreviousSystem)
	ok = true
	return rec, lg, nil
}

func (s *Service) rollback(rec *record, t core.DeployTarget, lg *deployLog) error {
	pctx, cancel := context.WithTimeout(rec.run.ctx, s.tm.probe)
	info, err := s.rem.probe(pctx, t)
	cancel()
	if err != nil {
		return fmt.Errorf("cannot reach the target: %w", err)
	}
	if !storePathRE.MatchString(info.Current) {
		return fmt.Errorf("cannot determine the running system of the target (got %q)", info.Current)
	}
	rec.PreviousSystem = info.Current
	s.save(rec)
	lg.Printf("target runs %s", info.Current)
	return s.activateConfirmed(rec, t, lg)
}

// recoverInterrupted resolves deployments that a previous galactusd left
// running. Those that had not armed a revert changed nothing on the target
// and are failed at once; the others are settled against the target in the
// background, with the target held so nothing else deploys to it meanwhile.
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
		if !rec.Armed {
			rec.EndedAt = s.now()
			rec.Error = fmt.Sprintf("galactusd restarted while the deployment was %s; nothing had been activated on the target", rec.State)
			if rec.TargetID == core.ClusterTarget {
				rec.Error = fmt.Sprintf("galactusd restarted while the deployment was %s; the cluster goes back to what ran before", rec.State)
			}
			rec.Outcome = outcomeUnchanged
			if rec.Canceling {
				rec.Error = "canceled; " + rec.Error
				s.appendLog(rec.ID, rec.Error)
				s.setState(rec, core.DeployCanceled)
				s.setAuditResult(rec.AuditKey, rec.Error)
				continue
			}
			s.appendLog(rec.ID, "FAILED: "+rec.Error)
			s.setState(rec, core.DeployFailed)
			s.setAuditResult(rec.AuditKey, "failed: "+rec.Error)
			continue
		}
		t, err := s.GetTarget(s.ctx, rec.TargetID)
		if err != nil {
			rec.EndedAt = s.now()
			rec.Error = "galactusd restarted during the activation and the target no longer exists; its revert timer was armed"
			rec.Outcome = outcomeUnknown
			s.setState(rec, core.DeployFailed)
			s.setAuditResult(rec.AuditKey, "failed: "+rec.Error)
			continue
		}
		lg, err := s.start(rec)
		if err != nil {
			return err
		}
		// It is confirmed or undone, whatever the target says.
		s.settle(rec)
		s.mu.Lock()
		s.busy[t.ID] = "a deployment interrupted by a restart"
		s.mu.Unlock()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.end(rec, lg)
			okState := core.DeployLive
			if rec.Kind == kindRollback {
				okState = core.DeployRolledBack
			}
			err := s.resolveInterrupted(rec, t, lg)
			s.finish(rec, lg, okState, err)
			if err == nil && s.ctx.Err() == nil {
				s.afterLive(rec, t, lg)
			}
		}()
	}
	return nil
}

func (s *Service) appendLog(deploymentID, line string) {
	if lg, err := s.openLog(deploymentID); err == nil {
		lg.Printf("%s", line)
		lg.Close()
	}
}

// resolveInterrupted settles a deployment whose activation an earlier
// process started. It does not try to finish the confirmation: the health
// check state is lost, so anything not already committed is reverted.
func (s *Service) resolveInterrupted(rec *record, t core.DeployTarget, lg *deployLog) error {
	ctx := s.ctx
	lg.Printf("galactusd restarted during the activation; checking the target")
	cause := errors.New("galactusd restarted before the deployment was confirmed")
	giveUp := rec.ArmedAt.Add(rec.RevertAfter).Add(s.tm.revertGrace)
	for {
		cctx, cancel := context.WithTimeout(ctx, s.tm.probe)
		st, err := s.rem.activation(cctx, t, rec.ID)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch {
		case err != nil:
			if time.Now().After(giveUp) {
				return withOutcome(outcomeUnknown, fmt.Errorf("%w; the target could not be reached afterwards (%v). Its own timer was set to return it to %s at %s; check the target",
					cause, err, rec.PreviousSystem, rec.ArmedAt.Add(rec.RevertAfter).Format(time.RFC3339)))
			}
		case st.Committed:
			// The commit had started. Running it again completes it; it
			// changes nothing if it was complete.
			cctx, cancel := context.WithTimeout(ctx, s.tm.hook)
			err := s.rem.commit(cctx, t, rec.ID, rec.System, lg)
			cancel()
			if err == nil {
				lg.Printf("the deployment had been confirmed on the target")
				return nil
			}
			return s.failArmed(rec, t, lg, fmt.Errorf("%w and completing the confirmation failed: %v", cause, err))
		case !st.Known && st.Current == rec.System && st.Profile == rec.System:
			lg.Printf("the target runs %s as its boot default: the deployment had been confirmed", rec.System)
			return nil
		case !st.Known:
			if st.Current == rec.PreviousSystem {
				return withOutcome(rec.revertedOutcome(), fmt.Errorf("%w; the target has restarted since and runs the previous system %s", cause, st.Current))
			}
			return withOutcome(outcomeUnknown, fmt.Errorf("%w; the target has restarted since and runs %s", cause, st.Current))
		case st.RevertDone && st.Current == rec.PreviousSystem:
			return withOutcome(rec.revertedOutcome(), fmt.Errorf("%w; the revert timer returned the target to the previous system %s", cause, rec.PreviousSystem))
		case st.RevertDone:
			return withOutcome(outcomeUnknown, fmt.Errorf("%w; the revert timer ran (exit %d) but the target runs %s, not the previous system %s. It needs attention",
				cause, st.RevertExit, st.Current, rec.PreviousSystem))
		case st.Reverted:
			// The revert is running; wait for its result.
		default:
			return s.failArmed(rec, t, lg, cause)
		}
		if !s.sleep(ctx, s.tm.poll) {
			return ctx.Err()
		}
	}
}

// Values of Deployment.Outcome for failed deployments.
const (
	outcomeUnchanged = "unchanged" // nothing was activated
	outcomeReverted  = "reverted"  // activated, then returned to the previous system
	outcomeUnknown   = "unknown"   // what the target runs is not established, or is not what it should be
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

// revertedOutcome is the outcome when the target verifiably runs the
// previous system again: "reverted" if the new one had been started,
// "unchanged" if the revert was only armed.
func (r *record) revertedOutcome() string {
	if r.Activated {
		return outcomeReverted
	}
	return outcomeUnchanged
}

// failureOutcome is the Outcome of a deployment that failed with err. A
// failure that does not say otherwise happened before the revert was armed
// and left the target alone. If it was armed and nothing established what
// became of the target, the honest answer is "unknown".
func failureOutcome(rec *record, err error) string {
	var oe *outcomeError
	if errors.As(err, &oe) {
		return oe.outcome
	}
	if rec.Armed {
		return outcomeUnknown
	}
	return outcomeUnchanged
}
