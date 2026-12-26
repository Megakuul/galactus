package agentapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
)

// Deployments (requirement R10). The session of a user who may deploy (an
// administrator or maintainer, as in the console) and one that works for
// nobody in particular may deploy to every cluster, but only its own project,
// and always under its own ID so the audit log names it. Any other sees
// nothing of this. What stays with the user is not reachable from here at all: restore,
// keys, the clusters and their machines, moving services, and deploying
// without the preceding backup.

const deployOff = "deployments are not available on this control plane"

const deployRefused = "only administrators and maintainers may deploy or see the clusters, and the user this session works for or who wrote the last message is neither: ask an administrator or maintainer to write into a session of theirs. Finish and deliver the work, tell the user this, and do not retry"

// deployments returns the service, or nil after answering that there is none
// or none for this session.
func (ss *session) deployments(w http.ResponseWriter, r *http.Request) core.Deployments {
	if ss.srv.deps.Deployments == nil {
		writeUnavailable(w, deployOff)
		return nil
	}
	if !ss.mayUse(r.Context(), core.KindCluster, "") {
		writeErr(w, http.StatusForbidden, wire.CodeForbidden, deployRefused)
		return nil
	}
	return ss.srv.deps.Deployments
}

// cluster resolves the name of a cluster. ok is false after the error was
// written.
func (ss *session) cluster(w http.ResponseWriter, r *http.Request, d core.Deployments, name string) (core.ClusterView, bool) {
	c, err := d.Cluster(r.Context(), name)
	if err != nil {
		if errors.Is(err, core.ErrNotFound) {
			writeErr(w, http.StatusNotFound, wire.CodeNotFound, "no cluster "+strconv.Quote(name)+" (see galactus clusters)")
		} else {
			writeCoreErr(w, err)
		}
		return core.ClusterView{}, false
	}
	return c, true
}

// hostKeyAdvice follows every core.ErrHostKeyChanged an agent sees.
const hostKeyAdvice = "The server now identifies itself with another SSH key than the one it was added with: it was reinstalled, or the connection is being intercepted. Nothing was done on it. Only the user can check that and add the machine again; report it with galactus ask --no-wait (the machine and what you were doing) and do not retry"

// outcome reads a deployment's end more finely than its state does, from
// core.Deployment.Outcome.
func outcome(d core.Deployment) string {
	switch d.State {
	case core.DeployLive:
		return wire.OutcomeLive
	case core.DeployRolledBack:
		return wire.OutcomeRolledBack
	case core.DeployCanceled:
		return wire.OutcomeCanceled
	case core.DeployFailed:
		switch d.Outcome {
		case "unchanged", "":
			return wire.OutcomeFailed
		case "reverted":
			return wire.OutcomeReverted
		}
		// "unknown", or one this side does not know yet: assume the worst.
		return wire.OutcomeAttention
	}
	return wire.OutcomeRunning
}

// deploymentView names the cluster from names (ID -> name).
func (ss *session) deploymentView(d core.Deployment, names map[string]string) wire.DeploymentView {
	return wire.DeploymentView{
		Deployment:     d,
		ClusterName:    cmp.Or(names[d.ClusterID], d.ClusterID),
		Outcome:        outcome(d),
		ClusterOutcome: d.Outcome,
		ByThisSession:  d.SessionID != "" && d.SessionID == ss.s.ID,
	}
}

func clusterNames(ctx context.Context, d core.Deployments) map[string]string {
	m := map[string]string{}
	if cs, err := d.Clusters(ctx); err == nil {
		for _, c := range cs {
			m[c.ID] = c.Name
		}
	}
	return m
}

// --------------------------------------------------------------- clusters

func (ss *session) handleClusters(w http.ResponseWriter, r *http.Request) {
	d := ss.deployments(w, r)
	if d == nil {
		return
	}
	clusters, err := d.Clusters(r.Context())
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	// The state of backups is read from the machines; a dead one must not
	// hold up the listing for long.
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	views := make([]wire.ClusterView, len(clusters))
	var wg sync.WaitGroup
	for i, c := range clusters {
		wg.Go(func() { views[i] = ss.clusterView(ctx, d, c) })
	}
	wg.Wait()
	writeJSON(w, views)
}

func (ss *session) clusterView(ctx context.Context, d core.Deployments, c core.ClusterView) wire.ClusterView {
	v := wire.ClusterView{Name: c.Name, Machines: []wire.ClusterMachine{}, Services: []wire.ProjectService{}}
	machines := map[string]string{}
	for _, m := range c.Machines {
		machines[m.ID] = m.Name
		v.Machines = append(v.Machines, wire.ClusterMachine{Name: m.Name, System: m.System, Reachable: m.Reachable, Drained: m.Drained, Error: m.Error})
	}
	for _, s := range c.Services {
		if s.ProjectID == ss.s.ProjectID {
			lost := ""
			if s.IfLost != nil {
				lost = s.IfLost.Text
			}
			moved := s.MoveError
			if moved != "" {
				moved = "could not be moved: " + moved
			}
			v.Services = append(v.Services, wire.ProjectService{IfLost: lost, Name: s.Name, State: s.State, Machine: machines[s.MachineID], Commit: s.Commit, Domains: s.Spec.Domains, URL: s.URL, Error: cmp.Or(moved, s.Halted), FailoverMinutes: s.FailoverMinutes})
		}
	}
	for _, x := range c.Secrets {
		switch {
		case x.ProjectID != ss.s.ProjectID:
		case x.Missing:
			v.MissingSecrets = append(v.MissingSecrets, x.Name)
		default:
			v.Secrets = append(v.Secrets, x.Name)
		}
	}
	names := map[string]string{c.ID: c.Name}
	if deps, err := d.List(ctx, ss.s.ProjectID, c.ID, 20); err == nil {
		for i, dep := range deps {
			if dep.ProjectID != ss.s.ProjectID {
				continue
			}
			dv := ss.deploymentView(dep, names)
			if dep.State == core.DeployLive || dep.State == core.DeployRolledBack {
				v.Current = &dv
				break
			}
			if i == 0 {
				v.Last = &dv
			}
		}
	}
	if len(v.Services) > 0 {
		if bs, err := d.BackupStatus(ctx, ss.s.ProjectID, c.ID); err == nil {
			v.Backup = &bs
		}
	}
	return v
}

// ---------------------------------------------------------------- deploy

func (ss *session) handleDeploy(w http.ResponseWriter, r *http.Request) {
	var req wire.DeployRequest
	if !decodeBody(w, r, &req) {
		return
	}
	d := ss.deployments(w, r)
	if d == nil {
		return
	}
	c, ok := ss.cluster(w, r, d, req.Cluster)
	if !ok {
		return
	}
	delivered := ss.mayDeliver(w, r, req.Despite)
	if delivered == nil {
		return
	}
	plan := ss.passChecks(w, r, leaving{command: "galactus deploy " + c.Name, deploy: true, ref: req.Ref, unprepared: req.Unprepared})
	if plan == nil {
		return
	}
	defer ss.enter()()
	// SkipBackup stays false: a session cannot deploy without the backup
	// before it.
	dep, err := d.Deploy(r.Context(), core.DeployRequest{
		ProjectID: ss.s.ProjectID,
		SessionID: ss.s.ID,
		Cluster:   c.ID,
		Ref:       plan.commit, // what was looked at, also if a branch moved since
		Address:   req.Address,
	})
	if err != nil {
		writeDeployErr(w, err, c.Name)
		return
	}
	delivered()
	ss.tellChanged(r.Context(), plan.changed)
	v := ss.deploymentView(dep, map[string]string{c.ID: c.Name})
	v.ChangedChecks = plan.changed
	writeJSON(w, v)
}

// writeDeployErr adds what a session does about secrets nobody has entered.
func writeDeployErr(w http.ResponseWriter, err error, cluster string) {
	missing := (*core.MissingSecretsError)(nil)
	if errors.As(err, &missing) {
		names := strings.Join(missing.Names, ", ")
		err = fmt.Errorf("%w. You cannot do that, and must not ask for a value here or put one into a file. Say what each is and where the user gets it, with: galactus ask --no-wait \"%s needs %s in %s. Enter it under Deploy, %s, Secrets.\" --option \"Entered | I deploy again\" --option \"Later | it stays undeployed\" --recommend \"Entered\" --details \"...\". Deploy again when the answer says it is entered", err, missing.Project, names, cluster, cluster)
	}
	writeCoreErr(w, err)
}

func (ss *session) handleRollback(w http.ResponseWriter, r *http.Request) {
	d := ss.deployments(w, r)
	if d == nil {
		return
	}
	c, ok := ss.cluster(w, r, d, r.PathValue("cluster"))
	if !ok {
		return
	}
	defer ss.enter()()
	dep, err := d.Rollback(r.Context(), ss.s.ProjectID, c.ID, ss.s.ID)
	if err != nil {
		writeDeployErr(w, err, c.Name)
		return
	}
	writeJSON(w, ss.deploymentView(dep, map[string]string{c.ID: c.Name}))
}

func (ss *session) handleDeployments(w http.ResponseWriter, r *http.Request) {
	d := ss.deployments(w, r)
	if d == nil {
		return
	}
	q := r.URL.Query()
	clusterID := ""
	if name := q.Get("cluster"); name != "" {
		c, ok := ss.cluster(w, r, d, name)
		if !ok {
			return
		}
		clusterID = c.ID
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 20
	}
	deps, err := d.List(r.Context(), ss.s.ProjectID, clusterID, limit)
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	names := clusterNames(r.Context(), d)
	out := []wire.DeploymentView{}
	for _, dep := range deps {
		if dep.ProjectID == ss.s.ProjectID {
			out = append(out, ss.deploymentView(dep, names))
		}
	}
	writeJSON(w, out)
}

// deployment resolves {id}, which may be "latest", to a deployment of this
// session's project. Another project's deployment is reported as missing.
func (ss *session) deployment(w http.ResponseWriter, r *http.Request, d core.Deployments) (core.Deployment, bool) {
	id := r.PathValue("id")
	if id == "latest" {
		clusterID := ""
		if name := r.URL.Query().Get("cluster"); name != "" {
			c, ok := ss.cluster(w, r, d, name)
			if !ok {
				return core.Deployment{}, false
			}
			clusterID = c.ID
		}
		deps, err := d.List(r.Context(), ss.s.ProjectID, clusterID, 1)
		if err != nil {
			writeCoreErr(w, err)
			return core.Deployment{}, false
		}
		if len(deps) == 0 || deps[0].ProjectID != ss.s.ProjectID {
			writeErr(w, http.StatusNotFound, wire.CodeNotFound, "this project has not been deployed there yet (see galactus clusters)")
			return core.Deployment{}, false
		}
		return deps[0], true
	}
	dep, err := d.Get(r.Context(), id)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		writeCoreErr(w, err)
		return core.Deployment{}, false
	}
	if err != nil || dep.ProjectID != ss.s.ProjectID {
		writeErr(w, http.StatusNotFound, wire.CodeNotFound, "no deployment "+id+" of this project (see galactus deployments)")
		return core.Deployment{}, false
	}
	return dep, true
}

func (ss *session) handleDeployment(w http.ResponseWriter, r *http.Request) {
	d := ss.deployments(w, r)
	if d == nil {
		return
	}
	dep, ok := ss.deployment(w, r, d)
	if !ok {
		return
	}
	writeJSON(w, ss.deploymentView(dep, clusterNames(r.Context(), d)))
}

// flushWriter pushes every write to the client, so a followed log is live.
type flushWriter struct {
	w  io.Writer
	rc *http.ResponseController
}

func (f flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err == nil {
		err = f.rc.Flush()
	}
	return n, err
}

func (ss *session) handleDeploymentLogs(w http.ResponseWriter, r *http.Request) {
	d := ss.deployments(w, r)
	if d == nil {
		return
	}
	dep, ok := ss.deployment(w, r, d)
	if !ok {
		return
	}
	follow := r.URL.Query().Get("follow") == "1"
	if follow {
		defer ss.enter()()
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	fw := flushWriter{w, http.NewResponseController(w)}
	_ = fw.rc.Flush()
	// The status line is out; an error can only end the stream. The client
	// reads the deployment afterwards and reports from that.
	_ = d.Logs(r.Context(), dep.ID, fw, follow)
}

// ---------------------------------------------------------------- backups

func (ss *session) handleBackups(w http.ResponseWriter, r *http.Request) {
	d := ss.deployments(w, r)
	if d == nil {
		return
	}
	c, ok := ss.cluster(w, r, d, r.PathValue("cluster"))
	if !ok {
		return
	}
	st, err := d.BackupStatus(r.Context(), ss.s.ProjectID, c.ID)
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	out := wire.Backups{Status: st, Snapshots: []core.BackupSnapshot{}}
	if snaps, err := d.Snapshots(r.Context(), ss.s.ProjectID, c.ID); err == nil {
		out.Snapshots = append(out.Snapshots, snaps...)
	} else if out.Status.LastError == "" {
		out.Status.LastError = "the snapshots could not be listed: " + err.Error()
	}
	writeJSON(w, out)
}

func (ss *session) handleBackup(w http.ResponseWriter, r *http.Request) {
	d := ss.deployments(w, r)
	if d == nil {
		return
	}
	c, ok := ss.cluster(w, r, d, r.PathValue("cluster"))
	if !ok {
		return
	}
	defer ss.enter()()
	snap, err := d.Backup(r.Context(), ss.s.ProjectID, c.ID, ss.s.ID)
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, snap)
}
