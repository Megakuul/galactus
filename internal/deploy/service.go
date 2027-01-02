// Package deploy implements core.Deployments (requirement R10): SSH keys held
// by the control plane, clusters of NixOS servers, deployments of projects'
// services to them, and restic backups.
//
// docs/cluster.md describes the behaviour; this package is its
// implementation. The private keys under <DataDir>/deploy/keys are read by
// exactly one thing, the ssh client this package starts.
package deploy

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/clusteragent"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/dnsapi"
)

var _ core.Deployments = (*Service)(nil)

// KV namespaces of this package.
const (
	nsKeys        = "deploy.keys"
	nsDeployments = "deploy.deployments"
	nsAudit       = "deploy.audit"
	nsBackupSent  = "deploy.backup_sent"
	nsBackup      = "deploy.backup"
	nsRestores    = "deploy.restores"
)

// timings are the waits of the pipeline. Tests shrink them.
type timings struct {
	// poll is the pause between attempts to reach a machine.
	poll   time.Duration
	probe  time.Duration
	backup time.Duration
	upload time.Duration
	build  time.Duration
	hook   time.Duration
	// clusterTick is the pause between two looks at the machines,
	// clusterGone how long one must be silent before its services move.
	clusterTick time.Duration
	clusterGone time.Duration
	// takeover is how long after that the servers may take to move them by
	// themselves, before Galactus does; vouch the pause between two words of
	// it to clusters that need its vote (guard.go), agent the waits of the
	// agents.
	takeover time.Duration
	vouch    time.Duration
	agent    clusteragent.Timing
	// installStart is how long the installer may take to start, rejoin how
	// long an installed machine may take to answer after galactusd was away.
	installStart time.Duration
	rejoin       time.Duration
	// dnsTick is the pause between two looks at the DNS records that Galactus
	// keeps (dnskeep.go).
	dnsTick time.Duration
	// follow is the pause between two looks at the default branches of the
	// projects that run somewhere (follow.go).
	follow time.Duration
	// certTick is the pause between two looks at the certificates.
	certTick time.Duration
	// again are the pauses before what failed because a server could not be
	// reached is done again.
	again []time.Duration
}

func defaultTimings() timings {
	return timings{
		poll:         3 * time.Second,
		probe:        45 * time.Second,
		backup:       3 * time.Hour,
		upload:       15 * time.Minute,
		build:        3 * time.Hour,
		hook:         10 * time.Minute,
		clusterTick:  30 * time.Second,
		clusterGone:  3 * time.Minute,
		takeover:     150 * time.Second,
		vouch:        20 * time.Second,
		agent:        clusteragent.DefaultTiming(),
		installStart: time.Minute,
		rejoin:       10 * time.Minute,
		certTick:     time.Minute,
		dnsTick:      30 * time.Second,
		follow:       2 * time.Minute,
		again:        []time.Duration{10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute},
	}
}

type Service struct {
	cfg      config.Config
	store    core.Store
	projects core.Projects
	nodes    core.Nodes
	bus      core.Bus

	// Gate, when set, is asked before anything but an update of the default
	// branch is deployed (internal/approval). Set before use.
	Gate core.Gate

	dir string // <DataDir>/deploy
	rem remote
	tm  timings

	ctx    context.Context // ends when the service closes
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.Mutex
	busy   map[hold]string          // what a project's services in a cluster are busy with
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
	// lookup asks the DNS for the addresses of a name (dns.go).
	lookup func(ctx context.Context, name string) ([]netip.Addr, error)
	// openDNS makes a client for the user's DNS provider.
	openDNS func(provider, token string) (*dnsapi.Client, error)
	// ask gets a file of a host over HTTP (httpAsk).
	ask func(ctx context.Context, host, path string, at netip.Addr, may func(netip.Addr) bool) (status int, body string, err error)
	// saveLock orders the writes of deployment records; it is taken before mu.
	saveLock sync.Mutex
	// stopping: galactusd was told to stop and waits for the installations
	// that would end with it; no further one starts.
	stopping bool
	// installer replaces the program that does it in tests.
	installer string
	// installSurvives: installations go on while galactusd is away.
	installSurvives bool

	// The rest is guarded by mu. clusterLocks has a lock for each cluster,
	// held while what runs there changes (cluster.go); clusterSeen what the
	// last look at each machine showed; clusterBusy the services being moved;
	// evacuating the clusters whose services are being moved off machines.
	clusterLocks map[string]chan struct{}
	clusterSeen  map[string]machineSeen
	updatesBack  map[string]bool // nsUpdatesBack
	clusterBusy  map[string]bool
	evacuating   map[string]bool
	// agents is what the last word with each agent said, unarmed why another
	// server would not go on with a service, spareTries and spareBusy the
	// packages being built where one would (guard.go). dnsSaw is how the DNS
	// records are kept, publics the addresses of machines (dnskeep.go).
	agents     map[string]agentSeen
	unarmed    map[string]string
	spareTries map[string]spareTry
	spareBusy  map[string]bool // cluster ID
	dnsSaw     map[string]dnsSeen
	publics    map[string][]string
	dnsWake    chan struct{}
	// guardLock orders the changes of guards.
	guardLock sync.Mutex
	// addresses are the names projects have (address.go), by name. addressLock orders their changes.
	addresses   map[string]address
	addressLock sync.Mutex
	// domains are those of the clusters that have one, by cluster ID; certs
	// the certificates for addresses under them, and certTries how the last
	// attempts to get one went, by host name (certs.go).
	domains   map[string]string
	certs     map[string]hostCert
	certTries map[string]certTry
	certWake  chan struct{}
	// followWake has the loop of follow.go look now.
	followWake chan struct{}
	// certBusy are the hosts a certificate is being ordered for.
	certBusy map[string]bool
	// obtain gets a certificate for a host name, as PEM with its key.
	obtain func(ctx context.Context, host string) ([]byte, error)
	acme   acmeState
	// How a check looks at a domain from outside (domaincheck.go): whether an
	// address leads to the cluster, and the certificate that visitors get.
	probeAddress func(ctx context.Context, host string) error
	servedCert   func(ctx context.Context, host string) (*x509.Certificate, error)
	// ownDomains are the user's own host names of projects (owndomain.go).
	ownDomains map[hold][]string
	// secrets are those of projects (secrets.go); secretsLock orders their
	// changes.
	secrets     map[hold]projectSecrets
	secretsLock sync.Mutex
	// clustersLock orders changes of the list of clusters.
	clustersLock sync.Mutex
	// updatesLock is held while the machine whose updates are turned on next is
	// chosen and started (updates.go).
	updatesLock sync.Mutex
	// joinLock lets one machine at a time into a cluster.
	joinLock sync.Mutex

	// backupSource is where the repository for backups comes from, nil: the
	// configuration. backupWake has the loop of backupsettings.go look now;
	// backingUp: everything is being backed up on request; backupsSeen is when
	// the last look at how the backups went began. Guarded by mu.
	backupSource func() (core.BackupRepository, error)
	restores     map[string]core.ServiceRestore // by service ID
	backupWake   chan struct{}
	// backupsSet is closed once backupSource is known.
	backupsSet  chan struct{}
	backupsOnce sync.Once
	backingUp   bool
	backupsSeen time.Time

	// began is closed when galactusd is complete (Begin). works are the moves,
	// restores and backups under way (work.go), guarded by mu.
	began     chan struct{}
	beginOnce sync.Once
	works     map[string]*work

	// keepDeployments is how many finished deployments (records and logs)
	// are kept per project and cluster; keepAudit how many audit entries per
	// cluster. Older ones are dropped.
	keepDeployments int
	keepAudit       int
}

// New opens the deployment service. Deployments that an earlier galactusd
// left unfinished go on once Begin is called.
func New(cfg config.Config, store core.Store, projects core.Projects, nodes core.Nodes, bus core.Bus) (*Service, error) {
	dir := filepath.Join(cfg.DataDir, "deploy")
	if err := mkPrivateDir(dir); err != nil {
		return nil, fmt.Errorf("deploy: %w", err)
	}
	x, err := newSSHExec(dir)
	if err != nil {
		return nil, err
	}
	rem := newSSHRemote(x)
	rem.agents = agentPrograms(cfg.ClusterAgents)
	return newService(cfg, store, projects, nodes, bus, rem, defaultTimings())
}

func newService(cfg config.Config, store core.Store, projects core.Projects, nodes core.Nodes, bus core.Bus, rem remote, tm timings) (*Service, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("deploy: data_dir is not set")
	}
	s := &Service{
		cfg: cfg, store: store, projects: projects, nodes: nodes, bus: bus,
		dir: filepath.Join(cfg.DataDir, "deploy"), rem: rem, tm: tm,
		busy:            map[hold]string{},
		keepDeployments: KeepDeployments, keepAudit: 5000,
		active:       map[string]chan struct{}{},
		runs:         map[string]*run{},
		began:        make(chan struct{}),
		works:        map[string]*work{},
		clusterLocks: map[string]chan struct{}{},
		clusterSeen:  map[string]machineSeen{},
		updatesBack:  map[string]bool{},
		clusterBusy:  map[string]bool{},
		evacuating:   map[string]bool{},
		agents:       map[string]agentSeen{},
		unarmed:      map[string]string{},
		spareTries:   map[string]spareTry{},
		spareBusy:    map[string]bool{},
		dnsSaw:       map[string]dnsSeen{},
		publics:      map[string][]string{},
		dnsWake:      make(chan struct{}, 1),
		restores:     map[string]core.ServiceRestore{},
		backupWake:   make(chan struct{}, 1),
		backupsSet:   make(chan struct{}),
		freeMemory:   availableMemory,
		domains:      map[string]string{},
		certs:        map[string]hostCert{},
		certTries:    map[string]certTry{},
		certWake:     make(chan struct{}, 1),
		followWake:   make(chan struct{}, 1),
		certBusy:     map[string]bool{},
		servedCert: func(ctx context.Context, host string) (*x509.Certificate, error) {
			return dialCert(ctx, net.JoinHostPort(host, "443"), host, nil)
		},
		lookup:  lookupHost,
		openDNS: func(provider, token string) (*dnsapi.Client, error) { return dnsapi.New(provider, token, "") },
		ask:     httpAsk,
		// The unit is not part of galactusd's.
		installSurvives: cfg.InstallUnit || outlivesUs(),
	}
	s.obtain = s.orderCert
	s.probeAddress = s.checkHost
	s.ctx, s.cancel = context.WithCancel(context.Background())
	for _, d := range []string{s.dir, s.keysDir(), s.logsDir(), s.certsDir(), s.secretsDir()} {
		if err := mkPrivateDir(d); err != nil {
			return nil, fmt.Errorf("deploy: %w", err)
		}
	}
	if err := s.migrateCluster(s.ctx); err != nil {
		s.cancel()
		return nil, fmt.Errorf("deploy: giving the cluster a name: %w", err)
	}
	if err := s.loadOwnDomains(s.ctx); err != nil {
		s.cancel()
		return nil, fmt.Errorf("deploy: loading the domains of projects: %w", err)
	}
	if err := s.loadSecrets(); err != nil {
		s.cancel()
		return nil, fmt.Errorf("deploy: loading the secrets of projects: %w", err)
	}
	if err := s.loadAddresses(s.ctx); err != nil {
		s.cancel()
		return nil, fmt.Errorf("deploy: loading the addresses of projects: %w", err)
	}
	if err := s.loadCerts(); err != nil {
		s.cancel()
		return nil, fmt.Errorf("deploy: loading the certificates of addresses: %w", err)
	}
	if err := s.loadDNS(); err != nil {
		s.cancel()
		return nil, fmt.Errorf("deploy: loading the access to DNS providers: %w", err)
	}
	if err := s.defaultFailovers(); err != nil {
		s.cancel()
		return nil, fmt.Errorf("deploy: the services of clusters: %w", err)
	}
	s.pruneAudit(s.ctx)
	if err := s.recoverMachines(); err != nil {
		s.cancel()
		return nil, fmt.Errorf("deploy: settling interrupted installations: %w", err)
	}
	if err := errors.Join(s.recoverInterrupted(), s.recoverWork(), s.recoverBackupAll()); err != nil {
		s.cancel()
		return nil, fmt.Errorf("deploy: taking up what a restart cut off: %w", err)
	}
	if err := s.resumeRestores(); err != nil {
		s.cancel()
		return nil, fmt.Errorf("deploy: going on with interrupted restores: %w", err)
	}
	back, err := s.store.KVList(s.ctx, nsUpdatesBack)
	if err != nil {
		s.cancel()
		return nil, fmt.Errorf("deploy: %w", err)
	}
	for id := range back {
		s.updatesBack[id] = true
	}
	s.startCluster()
	s.startVouching()
	s.startCerts()
	s.startDNS()
	s.startFollowing()
	return s, nil
}

// Close stops background work. Running deployments are not failed: they stay
// recorded as running and go on at the next start.
func (s *Service) Close() error {
	s.cancel()
	s.wg.Wait()
	s.rem.close()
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

// hold is what an operation occupies: the services of one project in one
// cluster. Deployments, rollbacks, moves, backups and restores exclude each
// other there.
type hold struct{ clusterID, projectID string }

// errBusy is an error of acquire.
var errBusy = fmt.Errorf("%w: the project's services there are busy", core.ErrConflict)

func (s *Service) acquire(h hold, what string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if holder, ok := s.busy[h]; ok {
		return fmt.Errorf("%w with %s", errBusy, holder)
	}
	s.busy[h] = what
	return nil
}

func (s *Service) release(h hold) {
	s.mu.Lock()
	delete(s.busy, h)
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

// pruneAudit drops the oldest entries of every cluster beyond keepAudit.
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
		seen[r.ClusterID]++
		if seen[r.ClusterID] > s.keepAudit {
			_ = s.store.KVDelete(ctx, nsAudit, r.Key)
		}
	}
}

// KeepDeployments is how many ended deployments stay, with their logs.
const KeepDeployments = 50

// pruneDeployments keeps the newest keepDeployments finished deployments of
// a project in a cluster, with their logs. Older ones stay while a rollback
// needs them: the last two versions that went live.
func (s *Service) pruneDeployments(projectID, clusterID string) {
	ctx := context.WithoutCancel(s.ctx)
	recs, err := s.records(ctx)
	if err != nil {
		return
	}
	var mine []record
	for _, r := range recs {
		if r.ProjectID == projectID && r.ClusterID == clusterID {
			mine = append(mine, r)
		}
	}
	if len(mine) <= s.keepDeployments {
		return
	}
	keep := map[string]bool{}
	live := lastLive(recs, projectID, clusterID)
	for _, r := range live[:min(2, len(live))] {
		keep[r.ID] = true
	}
	for _, r := range mine[s.keepDeployments:] {
		if keep[r.ID] || !terminal(r.State) {
			continue
		}
		_ = s.store.KVDelete(ctx, nsDeployments, r.ID)
		_ = os.Remove(s.logPath(r.ID))
	}
}

func (s *Service) Audit(ctx context.Context, clusterID string, limit int) ([]core.AuditEntry, error) {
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
		if clusterID != "" && r.ClusterID != clusterID {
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
	// mask, if set, gives what takes the secrets of the project out, or nil.
	// It works on whole lines, so part is the beginning of the next one.
	mask func() *strings.Replacer
	part []byte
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
	if l.f == nil {
		return n, nil
	}
	if l.mask != nil {
		if r := l.mask(); r != nil || len(l.part) > 0 {
			l.part = append(l.part, p...)
			i := bytes.LastIndexByte(l.part, '\n') + 1
			if len(l.part)-i > maxLogLine {
				i = len(l.part)
			}
			p, l.part = bytes.Clone(l.part[:i]), append([]byte(nil), l.part[i:]...)
			if r != nil {
				p = []byte(r.Replace(string(p)))
			}
		}
	}
	l.write(p)
	return n, nil
}

// maxLogLine: a longer line is written before it ends.
const maxLogLine = 1 << 20

// write is for Write and Close, which hold mu.
func (l *deployLog) write(p []byte) {
	if l.full || len(p) == 0 {
		return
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
		if len(l.part) > 0 {
			if r := l.mask(); r != nil {
				l.part = []byte(r.Replace(string(l.part)))
			}
			l.write(l.part)
			l.part = nil
		}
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
