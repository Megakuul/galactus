package agentapitest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func (f *Projects) PullRequests(ctx context.Context, projectID string, limit int) ([]core.PullRequestOpened, error) {
	return nil, errNotImplemented
}

// Calls returns the (projectID, checkout ID) pairs OpenPR received.
func (f *Projects) Calls() [][2]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.PRCalls)
}

// SyncProjects is Projects with the optional SyncCheckout and
// CheckoutStatus capabilities, shaped like *project.Service.
type SyncProjects struct {
	*Projects
	Result core.SyncResult
	Err    error
	// Status is what CheckoutStatus returns; StatusErr its error.
	Status    core.CheckoutStatus
	StatusErr error

	mu    sync.Mutex
	calls [][2]string
}

func (f *SyncProjects) SyncCheckout(ctx context.Context, projectID, sessionID string) (core.SyncResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, [2]string{projectID, sessionID})
	f.mu.Unlock()
	return f.Result, f.Err
}

func (f *SyncProjects) CheckoutStatus(ctx context.Context, projectID, sessionID string) (core.CheckoutStatus, error) {
	return f.Status, f.StatusErr
}

// SyncCalls returns the (projectID, checkout ID) pairs SyncCheckout received.
func (f *SyncProjects) SyncCalls() [][2]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// ---------------------------------------------------------------- previews

// Previews is an in-memory core.Previews. With an empty Domain, Create
// fails the way the real service does without a configured preview domain.
type Previews struct {
	Domain string

	mu sync.Mutex
	ps []core.Preview
	n  int
}

func (f *Previews) Create(ctx context.Context, p core.Preview) (core.Preview, error) {
	if f.Domain == "" {
		return core.Preview{}, fmt.Errorf("%w: no preview domain is configured", core.ErrInvalid)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.ps {
		if e.NodeID == p.NodeID && e.JobID == p.JobID && e.Port == p.Port {
			return e, nil
		}
	}
	f.n++
	p.ID = fmt.Sprintf("pv%014d", f.n)
	p.URL = "https://" + p.ID + "." + f.Domain + "/"
	p.CreatedAt = time.Now()
	f.ps = append(f.ps, p)
	return p, nil
}

func (f *Previews) Get(ctx context.Context, id string) (core.Preview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.ps {
		if e.ID == id {
			return e, nil
		}
	}
	return core.Preview{}, core.ErrNotFound
}

func (f *Previews) List(ctx context.Context, sessionID string) ([]core.Preview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Preview
	for i := len(f.ps) - 1; i >= 0; i-- {
		if sessionID == "" || f.ps[i].SessionID == sessionID {
			out = append(out, f.ps[i])
		}
	}
	return out, nil
}

func (f *Previews) Delete(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := len(f.ps)
	f.ps = slices.DeleteFunc(f.ps, func(e core.Preview) bool { return e.ID == id })
	if len(f.ps) == n {
		return core.ErrNotFound
	}
	return nil
}

// ---------------------------------------------------------------- deployments

// DeployScript plays a deployment or rollback. It runs in its own goroutine
// and returns the error the deployment ends with; nil ends it live (or
// rolled back).
type DeployScript func(d *Deploy) error

// Deploy is one running fake deployment.
type Deploy struct {
	f  *Deployments
	id string
}

// Log appends a line to the deployment's log.
func (d *Deploy) Log(line string) {
	d.f.mu.Lock()
	d.f.logs[d.id] += line + "\n"
	d.f.wake()
	d.f.mu.Unlock()
}

// State moves the deployment to a state.
func (d *Deploy) State(st core.DeploymentState) {
	d.f.mu.Lock()
	d.f.update(d.id, func(dep *core.Deployment) { dep.State = st })
	d.f.mu.Unlock()
}

// ErrCanceled, returned by a Script, ends the deployment as canceled.
var ErrCanceled = errors.New("canceled")

// Outcome sets core.Deployment.Outcome, which internal/deploy fills when a
// deployment fails: "unchanged", "reverted" or "unknown".
func (d *Deploy) Outcome(o string) {
	d.f.mu.Lock()
	d.f.update(d.id, func(dep *core.Deployment) { dep.Outcome = o })
	d.f.mu.Unlock()
}

// Deployment is the record as it is now.
func (d *Deploy) Deployment() core.Deployment {
	dep, _ := d.f.Get(context.Background(), d.id)
	return dep
}

// Deployments is an in-memory core.Deployments. Key management is not
// implemented; add clusters with AddCluster.
type Deployments struct {
	Script DeployScript
	// DeployErr, if set, is returned by Deploy as an immediate rejection.
	DeployErr error
	// Backups is the BackupStatus per cluster ID.
	Backups map[string]core.BackupStatus

	mu        sync.Mutex
	clusters  []core.ClusterView
	deps      []core.Deployment // newest first
	logs      map[string]string
	running   map[string]bool // by cluster ID
	changed   chan struct{}
	snapshots map[string][]core.BackupSnapshot // by project/cluster
	audit     []core.AuditEntry
	requests  []core.DeployRequest
}

func NewDeployments(clusters ...core.ClusterView) *Deployments {
	f := &Deployments{logs: map[string]string{}, running: map[string]bool{}, changed: make(chan struct{}), snapshots: map[string][]core.BackupSnapshot{}}
	for _, c := range clusters {
		f.AddCluster(c)
	}
	return f
}

// NewCluster is a cluster with one machine that answers, for NewDeployments.
func NewCluster(name string) core.ClusterView {
	return core.ClusterView{
		Cluster:  core.Cluster{ID: "c-" + name, Name: name},
		Machines: []core.ClusterMachine{{ID: "m-" + name, Name: name + "-1", System: "x86_64-linux", Reachable: true}},
	}
}

func (f *Deployments) AddCluster(c core.ClusterView) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clusters = append(f.clusters, c)
}

func (f *Deployments) wake() {
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *Deployments) update(id string, fn func(*core.Deployment)) {
	for i := range f.deps {
		if f.deps[i].ID == id {
			fn(&f.deps[i])
		}
	}
	f.wake()
}

func (f *Deployments) GenerateKey(ctx context.Context, name string) (core.SSHKey, error) {
	return core.SSHKey{}, errNotImplemented
}
func (f *Deployments) ImportKey(ctx context.Context, name string, private []byte) (core.SSHKey, error) {
	return core.SSHKey{}, errNotImplemented
}
func (f *Deployments) ListKeys(ctx context.Context) ([]core.SSHKey, error) {
	return nil, errNotImplemented
}
func (f *Deployments) DeleteKey(ctx context.Context, id string) error { return errNotImplemented }

func (f *Deployments) Cluster(ctx context.Context, idOrName string) (core.ClusterView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.clusters {
		if c.ID == idOrName || c.Name == idOrName {
			return c, nil
		}
	}
	return core.ClusterView{}, fmt.Errorf("cluster %q: %w", idOrName, core.ErrNotFound)
}

func (f *Deployments) Clusters(ctx context.Context) ([]core.ClusterView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.clusters), nil
}

func (f *Deployments) start(c core.ClusterView, dep core.Deployment, okState core.DeploymentState, action string) (core.Deployment, error) {
	f.mu.Lock()
	if f.running[c.ID] {
		f.mu.Unlock()
		return core.Deployment{}, fmt.Errorf("%w: cluster %s is busy with a deployment", core.ErrConflict, c.Name)
	}
	f.running[c.ID] = true
	dep.ID = core.NewID()
	dep.ClusterID = c.ID
	dep.State = core.DeployPending
	dep.StartedAt = time.Now()
	f.deps = append([]core.Deployment{dep}, f.deps...)
	f.audit = append(f.audit, core.AuditEntry{Time: dep.StartedAt, ClusterID: c.ID, ProjectID: dep.ProjectID, SessionID: dep.SessionID, Action: action})
	script := f.Script
	f.wake()
	f.mu.Unlock()
	go func() {
		var err error
		if script != nil {
			err = script(&Deploy{f: f, id: dep.ID})
		}
		f.mu.Lock()
		f.update(dep.ID, func(d *core.Deployment) {
			d.EndedAt = time.Now()
			if err != nil {
				d.State, d.Error = core.DeployFailed, err.Error()
				if errors.Is(err, ErrCanceled) {
					d.State = core.DeployCanceled
				}
			} else {
				d.State = okState
			}
		})
		delete(f.running, c.ID)
		f.mu.Unlock()
	}()
	return dep, nil
}

func (f *Deployments) Deploy(ctx context.Context, req core.DeployRequest) (core.Deployment, error) {
	c, err := f.Cluster(ctx, req.Cluster)
	if err != nil {
		return core.Deployment{}, err
	}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	rejected := f.DeployErr
	f.mu.Unlock()
	if rejected != nil {
		return core.Deployment{}, rejected
	}
	if len(c.Machines) == 0 {
		return core.Deployment{}, fmt.Errorf("%w: the cluster %s has no machines yet", core.ErrInvalid, c.Name)
	}
	commit := req.Ref
	if commit == "" {
		commit = strings.Repeat("0", 40)
	}
	return f.start(c, core.Deployment{ProjectID: req.ProjectID, SessionID: req.SessionID, Commit: commit}, core.DeployLive, "deploy")
}

// Requests returns what Deploy was called with.
func (f *Deployments) Requests() []core.DeployRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

func (f *Deployments) Get(ctx context.Context, id string) (core.Deployment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.deps {
		if d.ID == id {
			return d, nil
		}
	}
	return core.Deployment{}, fmt.Errorf("deployment %s: %w", id, core.ErrNotFound)
}

func (f *Deployments) List(ctx context.Context, projectID, clusterID string, limit int) ([]core.Deployment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Deployment
	for _, d := range f.deps {
		if (projectID != "" && d.ProjectID != projectID) || (clusterID != "" && d.ClusterID != clusterID) {
			continue
		}
		out = append(out, d)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out, nil
}

func (f *Deployments) Logs(ctx context.Context, id string, w io.Writer, follow bool) error {
	if _, err := f.Get(ctx, id); err != nil {
		return err
	}
	sent := 0
	for {
		f.mu.Lock()
		log := f.logs[id]
		var ended bool
		for _, d := range f.deps {
			if d.ID == id {
				ended = !d.EndedAt.IsZero()
			}
		}
		wait := f.changed
		f.mu.Unlock()
		if len(log) > sent {
			if _, err := io.WriteString(w, log[sent:]); err != nil {
				return err
			}
			sent = len(log)
			continue
		}
		if !follow || ended {
			return nil
		}
		select {
		case <-wait:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Cancel is not reachable for sessions.
func (f *Deployments) Cancel(context.Context, string) (core.Deployment, error) {
	return core.Deployment{}, core.ErrForbidden
}

// Updates returns the clusters with a live deployment of the project.
func (f *Deployments) Updates(ctx context.Context, projectID string) ([]core.UpdatedPlace, error) {
	all, err := f.List(ctx, projectID, "", 0)
	if err != nil {
		return nil, err
	}
	var out []core.UpdatedPlace
	for _, d := range all {
		if d.State != core.DeployLive || slices.ContainsFunc(out, func(p core.UpdatedPlace) bool { return p.ClusterID == d.ClusterID }) {
			continue
		}
		c, err := f.Cluster(ctx, d.ClusterID)
		if err != nil {
			return nil, err
		}
		out = append(out, core.UpdatedPlace{ClusterID: c.ID, Cluster: c.Name, URL: "https://" + projectID + "." + c.Name + ".example.com"})
	}
	return out, nil
}

func (f *Deployments) Rollback(ctx context.Context, projectID, clusterID, sessionID string) (core.Deployment, error) {
	c, err := f.Cluster(ctx, clusterID)
	if err != nil {
		return core.Deployment{}, err
	}
	live, _ := f.List(ctx, projectID, c.ID, 0)
	i := slices.IndexFunc(live, func(d core.Deployment) bool { return d.State == core.DeployLive })
	if i < 0 {
		return core.Deployment{}, fmt.Errorf("project %s has no live deployment on %s: %w", projectID, c.Name, core.ErrNotFound)
	}
	return f.start(c, core.Deployment{ProjectID: projectID, SessionID: sessionID, Commit: live[i].Commit, Rollback: true}, core.DeployRolledBack, "rollback")
}

func (f *Deployments) Backup(ctx context.Context, projectID, clusterID, sessionID string) (core.BackupSnapshot, error) {
	c, err := f.Cluster(ctx, clusterID)
	if err != nil {
		return core.BackupSnapshot{}, err
	}
	deps, _ := f.List(ctx, projectID, c.ID, 1)
	if len(deps) == 0 {
		return core.BackupSnapshot{}, fmt.Errorf("project %s has no deployment on %s: %w", projectID, c.Name, core.ErrNotFound)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := projectID + "/" + c.ID
	snap := core.BackupSnapshot{ID: fmt.Sprintf("snap%04d", len(f.snapshots[key])+1), Time: time.Now(), SizeBytes: 5 << 20, Commit: deps[0].Commit}
	f.snapshots[key] = append(f.snapshots[key], snap)
	f.audit = append(f.audit, core.AuditEntry{Time: snap.Time, ClusterID: c.ID, ProjectID: projectID, SessionID: sessionID, Action: "backup"})
	return snap, nil
}

func (f *Deployments) Snapshots(ctx context.Context, projectID, clusterID string) ([]core.BackupSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.snapshots[projectID+"/"+clusterID]), nil
}

func (f *Deployments) BackupStatus(ctx context.Context, projectID, clusterID string) (core.BackupStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.Backups[clusterID]
	if !ok {
		return core.BackupStatus{}, errors.New("no backup status in fake")
	}
	st.ProjectID, st.ClusterID = projectID, clusterID
	return st, nil
}

func (f *Deployments) Audit(ctx context.Context, clusterID string, limit int) ([]core.AuditEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.AuditEntry
	for _, e := range f.audit {
		if clusterID == "" || e.ClusterID == clusterID {
			out = append(out, e)
		}
	}
	return out, nil
}

// Deliver is shaped like *project.Service.Deliver: a pull request (OpenPR)
// for a project set to pull requests, otherwise a push onto the default
// branch. DeliverErr, if set, is returned instead (a moved default branch).
func (f *Projects) Deliver(ctx context.Context, projectID, checkoutID, actingSessionID, title, body string) (core.Delivery, error) {
	f.mu.Lock()
	p, ok := f.Projects[projectID]
	err := f.DeliverErr
	f.mu.Unlock()
	if !ok {
		return core.Delivery{}, core.ErrNotFound
	}
	if err != nil {
		return core.Delivery{}, err
	}
	if p.Delivery == core.DeliveryPullRequest {
		pr, err := f.OpenPR(ctx, projectID, checkoutID, title, body)
		if err != nil {
			return core.Delivery{}, err
		}
		return core.Delivery{Mode: core.DeliveryPullRequest, Branch: pr.Branch, PR: &pr, URL: pr.URL}, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Delivered = append(f.Delivered, [3]string{projectID, checkoutID, actingSessionID})
	commit := fmt.Sprintf("%040x", len(f.Delivered))
	d := core.Delivery{Mode: core.DeliveryPush, Commit: commit, Branch: p.DefaultBranch}
	if p.GitHubRepo != "" {
		d.URL = "https://github.com/" + p.GitHubRepo + "/commit/" + commit
	}
	if f.Bus != nil {
		f.Bus.Publish(core.TopicDelivery, core.Delivered{ProjectID: projectID, SessionID: actingSessionID, Mode: d.Mode, Commit: commit, Branch: d.Branch, Title: title, URL: d.URL, DeliveredAt: time.Now()})
	}
	return d, nil
}

// SetDelivery changes a project's delivery mode and what Deliver fails with.
func (f *Projects) SetDelivery(projectID, mode string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.Projects[projectID]
	p.Delivery = mode
	f.Projects[projectID] = p
	f.DeliverErr = err
}
