// Package deploy implements core.Deployments (requirement R10): SSH keys held
// by the control plane, NixOS servers as deployment targets, deployments with
// an automatic revert, brokered remote commands, and restic backups.
//
// docs/deployments.md describes the behaviour; this package is its
// implementation. The private keys under <DataDir>/deploy/keys are read by
// exactly one thing, the ssh client this package starts.
package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

var _ core.Deployments = (*Service)(nil)

// KV namespaces of this package.
const (
	nsKeys        = "deploy.keys"
	nsTargets     = "deploy.targets"
	nsDeployments = "deploy.deployments"
	nsAudit       = "deploy.audit"
	nsBackup      = "deploy.backup"
)

// timings are the waits of the pipeline. Tests shrink them.
type timings struct {
	// unit is what one declared "second" lasts.
	unit time.Duration
	// poll is the pause between attempts to reach a target.
	poll time.Duration
	// commitMargin is kept free at the end of the confirm window so the
	// commit cannot race the revert timer.
	commitMargin time.Duration
	// revertGrace is how long after the revert was due the control plane
	// keeps trying to learn its outcome.
	revertGrace time.Duration
	probe       time.Duration
	backup      time.Duration
	upload      time.Duration
	build       time.Duration
	hook        time.Duration
	// clusterTick is the pause between two looks at the cluster's machines,
	// clusterGone how long one must be silent before its services move.
	clusterTick time.Duration
	clusterGone time.Duration
	// installStart is how long the installer may take to start, rejoin how
	// long an installed machine may take to answer after galactusd was away.
	installStart time.Duration
	rejoin       time.Duration
}

func defaultTimings() timings {
	return timings{
		unit:         time.Second,
		poll:         3 * time.Second,
		commitMargin: 15 * time.Second,
		revertGrace:  2 * time.Minute,
		probe:        45 * time.Second,
		backup:       3 * time.Hour,
		upload:       15 * time.Minute,
		build:        3 * time.Hour,
		hook:         10 * time.Minute,
		clusterTick:  30 * time.Second,
		clusterGone:  3 * time.Minute,
		installStart: time.Minute,
		rejoin:       10 * time.Minute,
	}
}

type Service struct {
	cfg      config.Config
	store    core.Store
	projects core.Projects
	nodes    core.Nodes
	bus      core.Bus

	dir string // <DataDir>/deploy
	rem remote
	tm  timings

	ctx    context.Context // ends when the service closes
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.Mutex
	busy   map[string]string        // target ID -> what holds it
	active map[string]chan struct{} // deployment ID -> closed when it ends
	runs   map[string]*run          // deployment ID -> what Cancel needs (cancel.go)
	audits int
	// installs are the machines being installed and those waiting for it, in
	// the order they were asked for (machines.go).
	installs []*machineJob
	// installsPub keeps the published lists of installations in order.
	installsPub sync.Mutex
	// freeMemory is what this server could give to installers, in MB.
	freeMemory func() int
	// saveLock orders the writes of deployment records; it is taken before mu.
	saveLock sync.Mutex
	// stopping: galactusd was told to stop and waits for the installations
	// that would end with it; no further one starts.
	stopping bool
	// installer replaces the program that does it in tests.
	installer string
	// installSurvives: installations go on while galactusd is away.
	installSurvives bool

	// clusterLock is held while what runs in the cluster changes (cluster.go).
	clusterLock chan struct{}
	// The rest is guarded by mu: what the last look at each machine showed,
	// and the services being moved.
	clusterSeen map[string]machineSeen
	clusterBusy map[string]bool

	// keepDeployments is how many finished deployments (records and logs)
	// are kept per project and target; keepAudit how many audit entries per
	// target. Older ones are dropped.
	keepDeployments int
	keepAudit       int
}

// New opens the deployment service. Deployments that an earlier galactusd
// left unfinished are resolved against their targets in the background.
func New(cfg config.Config, store core.Store, projects core.Projects, nodes core.Nodes, bus core.Bus) (*Service, error) {
	dir := filepath.Join(cfg.DataDir, "deploy")
	if err := mkPrivateDir(dir); err != nil {
		return nil, fmt.Errorf("deploy: %w", err)
	}
	x, err := newSSHExec(dir)
	if err != nil {
		return nil, err
	}
	return newService(cfg, store, projects, nodes, bus, newSSHRemote(x), defaultTimings())
}

func newService(cfg config.Config, store core.Store, projects core.Projects, nodes core.Nodes, bus core.Bus, rem remote, tm timings) (*Service, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("deploy: data_dir is not set")
	}
	s := &Service{
		cfg: cfg, store: store, projects: projects, nodes: nodes, bus: bus,
		dir: filepath.Join(cfg.DataDir, "deploy"), rem: rem, tm: tm,
		busy:            map[string]string{},
		keepDeployments: 50, keepAudit: 5000,
		active:      map[string]chan struct{}{},
		runs:        map[string]*run{},
		clusterLock: make(chan struct{}, 1),
		clusterSeen: map[string]machineSeen{},
		clusterBusy: map[string]bool{},
		freeMemory:  availableMemory,
		// The unit is not part of galactusd's.
		installSurvives: cfg.InstallUnit || outlivesUs(),
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	for _, d := range []string{s.dir, s.keysDir(), s.logsDir()} {
		if err := mkPrivateDir(d); err != nil {
			return nil, fmt.Errorf("deploy: %w", err)
		}
	}
	s.pruneAudit(s.ctx)
	if err := s.recoverMachines(); err != nil {
		s.cancel()
		return nil, fmt.Errorf("deploy: settling interrupted installations: %w", err)
	}
	if err := s.recoverInterrupted(); err != nil {
		s.cancel()
		return nil, fmt.Errorf("deploy: resolving interrupted deployments: %w", err)
	}
	s.startCluster()
	return s, nil
}

// Close stops background work. Running deployments are not failed: they stay
// recorded as running and the next start resolves them against the target.
func (s *Service) Close() error {
	s.cancel()
	s.wg.Wait()
	return nil
}

func (s *Service) keysDir() string { return filepath.Join(s.dir, "keys") }
func (s *Service) logsDir() string { return filepath.Join(s.dir, "logs") }

func (s *Service) now() time.Time { return time.Now().UTC() }

func (s *Service) publish(topic string, payload any) {
	if s.bus != nil {
		s.bus.Publish(topic, payload)
	}
}

// acquire takes the target for one operation. Deployments, rollbacks,
// backups and restores exclude each other per target.
func (s *Service) acquire(t core.DeployTarget, what string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if holder, ok := s.busy[t.ID]; ok {
		return fmt.Errorf("%w: target %s is busy with %s", core.ErrConflict, t.Name, holder)
	}
	s.busy[t.ID] = what
	return nil
}

func (s *Service) release(targetID string) {
	s.mu.Lock()
	delete(s.busy, targetID)
	s.mu.Unlock()
}

// ------------------------------------------------------------- KV helpers

func kvPutJSON(ctx context.Context, st core.Store, ns, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return st.KVPut(ctx, ns, key, b)
}

func kvGetJSON(ctx context.Context, st core.Store, ns, key string, v any) error {
	b, err := st.KVGet(ctx, ns, key)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func kvListJSON[T any](ctx context.Context, st core.Store, ns string) ([]T, error) {
	m, err := st.KVList(ctx, ns)
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(m))
	for _, k := range sortedKeys(m) {
		var v T
		if err := json.Unmarshal(m[k], &v); err != nil {
			return nil, fmt.Errorf("%s/%s: %w", ns, k, err)
		}
		out = append(out, v)
	}
	return out, nil
}

// ------------------------------------------------------------------ audit

type auditRecord struct {
	Key string `json:"key"`
	core.AuditEntry
}

// audit records an action when it starts and returns its key and a function that sets
// its result. An action that is cut short (galactusd dies) stays visible as
// "started".
func (s *Service) audit(e core.AuditEntry) (key string, done func(result string)) {
	e.Time = s.now()
	e.Result = "started"
	rec := auditRecord{Key: core.NewID(), AuditEntry: e}
	// The audit trail must not depend on the caller's context: an action
	// whose request was cancelled still happened.
	ctx := context.WithoutCancel(s.ctx)
	_ = kvPutJSON(ctx, s.store, nsAudit, rec.Key, rec)
	s.mu.Lock()
	s.audits++
	prune := s.audits%100 == 0
	s.mu.Unlock()
	if prune {
		s.pruneAudit(ctx)
	}
	return rec.Key, func(result string) {
		rec.Result = result
		_ = kvPutJSON(ctx, s.store, nsAudit, rec.Key, rec)
	}
}

// setAuditResult completes an entry written by an earlier process.
func (s *Service) setAuditResult(key, result string) {
	if key == "" {
		return
	}
	ctx := context.WithoutCancel(s.ctx)
	var rec auditRecord
	if err := kvGetJSON(ctx, s.store, nsAudit, key, &rec); err != nil {
		return
	}
	rec.Result = result
	_ = kvPutJSON(ctx, s.store, nsAudit, key, rec)
}

// pruneAudit drops the oldest entries of every target beyond keepAudit.
func (s *Service) pruneAudit(ctx context.Context) {
	recs, err := kvListJSON[auditRecord](ctx, s.store, nsAudit)
	if err != nil || len(recs) <= s.keepAudit {
		return
	}
	sort.SliceStable(recs, func(i, j int) bool {
		if !recs[i].Time.Equal(recs[j].Time) {
			return recs[i].Time.After(recs[j].Time)
		}
		return recs[i].Key > recs[j].Key
	})
	seen := map[string]int{}
	for _, r := range recs {
		seen[r.TargetID]++
		if seen[r.TargetID] > s.keepAudit {
			_ = s.store.KVDelete(ctx, nsAudit, r.Key)
		}
	}
}

// pruneDeployments keeps the newest keepDeployments finished deployments of
// a project on a target, with their logs. Two older records are kept
// whatever their age, because the service still reads them: the one that
// describes what runs on the target now, and the one that produced the
// system a rollback would return to.
func (s *Service) pruneDeployments(projectID, targetID string) {
	ctx := context.WithoutCancel(s.ctx)
	recs, err := s.records(ctx)
	if err != nil {
		return
	}
	var mine []record
	for _, r := range recs {
		if r.ProjectID == projectID && r.TargetID == targetID {
			mine = append(mine, r)
		}
	}
	if len(mine) <= s.keepDeployments {
		return
	}
	keep := map[string]bool{}
	for i, r := range mine {
		if r.State != core.DeployLive && r.State != core.DeployRolledBack {
			continue
		}
		keep[r.ID] = true
		for _, o := range mine[i+1:] {
			if o.System == r.PreviousSystem && (o.State == core.DeployLive || o.State == core.DeployRolledBack) {
				keep[o.ID] = true
				break
			}
		}
		break
	}
	for _, r := range mine[s.keepDeployments:] {
		if keep[r.ID] || !terminal(r.State) {
			continue
		}
		_ = s.store.KVDelete(ctx, nsDeployments, r.ID)
		_ = os.Remove(s.logPath(r.ID))
	}
}

func (s *Service) Audit(ctx context.Context, targetID string, limit int) ([]core.AuditEntry, error) {
	recs, err := kvListJSON[auditRecord](ctx, s.store, nsAudit)
	if err != nil {
		return nil, err
	}
	// Keys are only ordered to the millisecond; the timestamp decides.
	sort.SliceStable(recs, func(i, j int) bool {
		if !recs[i].Time.Equal(recs[j].Time) {
			return recs[i].Time.After(recs[j].Time)
		}
		return recs[i].Key > recs[j].Key
	})
	out := []core.AuditEntry{}
	for _, r := range recs {
		if targetID != "" && r.TargetID != targetID {
			continue
		}
		out = append(out, r.AuditEntry)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out, nil
}

// ------------------------------------------------------------------- logs

// maxLogBytes caps one deployment log. A build that prints more keeps
// running; the rest of its output is dropped.
const maxLogBytes = 16 << 20

type deployLog struct {
	mu      sync.Mutex
	f       *os.File
	n       int64
	max     int64
	full    bool
	secrets []string
}

func (s *Service) logPath(deploymentID string) string {
	return filepath.Join(s.logsDir(), deploymentID+".log")
}

func (s *Service) openLog(deploymentID string) (*deployLog, error) {
	return openLogFile(s.logPath(deploymentID))
}

func openLogFile(path string) (*deployLog, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	return &deployLog{f: f, n: fi.Size(), max: maxLogBytes}, nil
}

func (l *deployLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(p)
	if l.f == nil || l.full {
		return n, nil
	}
	if len(l.secrets) > 0 {
		p = []byte(redact(string(p), l.secrets))
	}
	if l.n+int64(len(p)) > l.max {
		l.full = true
		p = append(p[:max(0, l.max-l.n)], []byte("\n[log truncated: size limit reached]\n")...)
	}
	w, _ := l.f.Write(p)
	l.n += int64(w)
	return n, nil
}

// Printf writes one line of the pipeline's own narration.
func (l *deployLog) Printf(format string, args ...any) {
	fmt.Fprintf(l, "==> %s %s\n", time.Now().UTC().Format("15:04:05"), fmt.Sprintf(format, args...))
}

func (l *deployLog) addSecrets(s []string) {
	l.mu.Lock()
	l.secrets = append(l.secrets, s...)
	l.mu.Unlock()
}

func (l *deployLog) Close() {
	l.mu.Lock()
	if l.f != nil {
		l.f.Close()
		l.f = nil
	}
	l.mu.Unlock()
}

// invalidError marks an error as core.ErrInvalid (the request itself is
// wrong) without changing its message, which is written for the user.
type invalidError struct{ err error }

func (e invalidError) Error() string        { return e.err.Error() }
func (e invalidError) Unwrap() error        { return e.err }
func (e invalidError) Is(target error) bool { return target == core.ErrInvalid }

func invalid(err error) error {
	if err == nil {
		return nil
	}
	return invalidError{err}
}

func invalidf(format string, args ...any) error {
	return invalidError{fmt.Errorf(format, args...)}
}
