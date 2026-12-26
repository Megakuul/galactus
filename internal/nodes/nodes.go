// Package nodes is the control-plane side of node management: the private CA
// and enrolment, the hub that holds one WebSocket per node, the scheduler
// that places jobs, workspace downloads, TCP tunnels and screenshots.
//
// One Service owns all node state of a galactusd process. Live state (online,
// load, connections, running jobs) is kept in memory; the store holds what
// must survive a restart.
//
// Where things are written down: the scheduling rule including aging at the
// top of sched.go, the caps and time bounds in tunables.go, what happens to a
// job whose node goes away in job.go (startLoop, expireLost, Stdin), the
// stored output in joblog.go, the numbers for the owner in stats.go.
//
// Two conventions of the helper that this package passes through without
// knowing them: a job whose argv is "galactus-node cat <file>" or
// "galactus-node tar <path>" is run by the helper binary itself on the node,
// and GALACTUS_NIX_FRESH=1 in the job's environment forces a fresh
// evaluation of the flake.
package nodes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
	"github.com/megakuul/galactus/internal/wsync"
)

// Service implements core.Nodes.
type Service struct {
	cfg   config.Config
	store core.Store
	bus   core.Bus
	log   *slog.Logger
	ca    *authority
	now   func() time.Time

	// bg lives as long as the service; background store writes and node
	// connections hang off it.
	bg     context.Context
	bgStop context.CancelFunc

	// Tunables are the documented caps and time bounds (tunables.go). Set
	// them before the handler serves.
	Tunables

	// Access, when set before the handler serves, restricts every job to
	// the nodes that the user its session works for may use, and makes the
	// user who created an enrolment token the owner of the node enrolled
	// with it. Nil: every job may run on every node.
	Access core.Access

	// Internal timings, fixed after New. Tests shorten them.
	helloTimeout      time.Duration
	pingInterval      time.Duration
	pingTimeout       time.Duration
	writeTimeout      time.Duration
	cancelGrace       time.Duration
	screenshotTimeout time.Duration
	lastSeenEvery     time.Duration
	stallWait         time.Duration
	abandonAfter      time.Duration
	outputBufferBytes int
	// tunnelBufferBytes is the hard cap on what one tunnel buffers. Flow
	// control keeps a tunnel at proto.TunnelInitialWindow; only a helper
	// that ignores its window gets here.
	tunnelBufferBytes int
	tunnelOpenTimeout time.Duration
	// ageClass is the width of the scheduler's age classes, see sched.go.
	ageClass time.Duration
	// pruneEvery is the shortest time between two scans of the job log
	// directory, see requestPrune. The rest is guarded by mu.
	pruneEvery     time.Duration
	pruneMu        sync.Mutex
	pruneScheduled bool
	pruneRunning   bool
	pruneAgain     bool
	pruneLast      time.Time

	// Workspace access (internal/wsync); fields so tests can observe calls.
	buildManifest func(ctx context.Context, dir, workspaceID string) (proto.Manifest, error)
	openBlob      func(dir string, m proto.Manifest, sha256 string) (io.ReadCloser, error)

	enrolMu sync.Mutex // makes token check and consumption one step
	limiter *rateLimiter

	mu     sync.Mutex
	nodes  map[string]*nodeState
	jobs   map[string]*job // every job that has not ended
	recent map[string]*job // ended jobs whose final record is not in the store yet
	queue  []*job          // subset of jobs waiting for a node, oldest first
	closed bool
	jobSeq uint64 // orders jobs by creation; IDs only order to the millisecond
	// served remembers when each session last had a job placed, as a value
	// of serveSeq; the scheduler's round-robin reads it.
	served   map[string]uint64
	serveSeq uint64

	hsmu       sync.Mutex
	handshakes map[string][]*handshake // by node, oldest first; see awaitHello

	// treeSize is how many bytes the last manifest of a workspace listed.
	treeSize map[string]int64
	// detailDirty holds the jobs whose Detail changed without having been
	// published yet; detailTimer flushes them (see touchDetailLocked).
	detailDirty map[*job]struct{}
	detailTimer *time.Timer
	detailDue   time.Time
	// detailStale: the queue was scheduled since the details of the queued
	// jobs were last refreshed, at detailRefreshed (wall clock).
	detailStale     bool
	detailRefreshed time.Time
	detailFlushing  bool
	// totals count everything since the process started, including what
	// happened on nodes that were removed since (see Stats).
	totals jobCounts
	// removedReconnects keeps the reconnect count of removed nodes.
	removedReconnects uint64

	ctr counters // not guarded by mu
}

var _ core.Nodes = (*Service)(nil)

type nodeState struct {
	// pmu serialises store writes for this node so an older snapshot never
	// overwrites a newer one and a removed node is never written back.
	pmu sync.Mutex

	// Everything below is guarded by Service.mu.
	node   core.Node // Online and Load are live, the rest mirrors the store
	serial string
	conn   *conn
	// jobs are the open jobs placed on this node. They belong to the node,
	// not to a connection: a job outlives a dropped connection for
	// Service.ReconnectGrace.
	jobs map[string]*job
	// synced lists the workspace IDs this node has a copy of, the most
	// recently used last, at most Tunables.SyncedWorkspaces. It is mirrored
	// in the store (nsSynced) so the preference survives a restart.
	synced []string
	// removals are the workspaces the node is still to delete (nsRemovals).
	removals     []string
	syncedSaving bool // a store write of synced is scheduled and has not taken its snapshot yet
	nodeSaving   bool // the same for the node record, see saveNodeBG
	lastPersist  time.Time
	// reservedFor is the starving job this node is kept free for, see
	// "Aging" in sched.go.
	reservedFor *job

	connectedSince time.Time // zero while offline
	connects       uint64    // connections accepted since the process started
	counts         jobCounts

	ctr counters // not guarded by Service.mu
}

func newNodeState(n core.Node, serial string) *nodeState {
	return &nodeState{node: n, serial: serial, jobs: map[string]*job{}}
}

// New loads the CA (creating it on first start) and the enrolled nodes.
func New(cfg config.Config, store core.Store, bus core.Bus) (*Service, error) {
	if store == nil || bus == nil {
		return nil, errors.New("nodes: store and bus are required")
	}
	ctx, stop := context.WithCancel(context.Background())
	s := &Service{
		cfg:    cfg,
		store:  store,
		bus:    bus,
		log:    slog.Default().With("component", "nodes"),
		now:    time.Now,
		bg:     ctx,
		bgStop: stop,

		Tunables: defaultTunables(),

		helloTimeout:      10 * time.Second,
		pingInterval:      15 * time.Second,
		pingTimeout:       10 * time.Second,
		writeTimeout:      30 * time.Second,
		cancelGrace:       30 * time.Second,
		screenshotTimeout: 30 * time.Second,
		lastSeenEvery:     time.Minute,
		stallWait:         2 * time.Second,
		abandonAfter:      5 * time.Minute,
		outputBufferBytes: 8 << 20,
		tunnelBufferBytes: 4 * proto.TunnelInitialWindow,
		tunnelOpenTimeout: 30 * time.Second,
		ageClass:          15 * time.Second,
		pruneEvery:        5 * time.Second,

		buildManifest: wsync.BuildManifest,
		openBlob:      wsync.OpenBlob,

		limiter: newRateLimiter(enrolAttemptsPerWindow, enrolWindow),
		nodes:   map[string]*nodeState{},
		jobs:    map[string]*job{},
		recent:  map[string]*job{},
		served:  map[string]uint64{},

		handshakes: map[string][]*handshake{},

		detailDirty: map[*job]struct{}{},
	}
	ca, err := loadAuthority(ctx, store, cfg.NodeURL, func() time.Time { return s.now() })
	if err != nil {
		stop()
		return nil, err
	}
	s.ca = ca

	list, err := store.ListNodes(ctx)
	if err != nil {
		stop()
		return nil, fmt.Errorf("nodes: list nodes: %w", err)
	}
	serials, err := store.KVList(ctx, nsSerial)
	if err != nil {
		stop()
		return nil, fmt.Errorf("nodes: list certificate serials: %w", err)
	}
	// Losing this list only costs a re-sync preference, so a read error
	// does not stop the service.
	synced, err := store.KVList(ctx, nsSynced)
	if err != nil {
		s.log.Warn("could not load the synced workspaces of the nodes", "err", err)
	}
	removals, err := store.KVList(ctx, nsRemovals)
	if err != nil {
		stop()
		return nil, fmt.Errorf("nodes: list workspaces to delete: %w", err)
	}
	for _, n := range list {
		n.Online = false
		n.Load = proto.Load{}
		// A node without a serial record stays listed but cannot connect.
		ns := newNodeState(n, string(serials[n.ID]))
		ns.synced = decodeSynced(synced[n.ID], s.SyncedWorkspaces)
		ns.removals = decodeSynced(removals[n.ID], 0)
		s.nodes[n.ID] = ns
	}
	for id := range synced {
		if s.nodes[id] == nil {
			_ = store.KVDelete(ctx, nsSynced, id) // left over from a removed node
		}
	}
	s.recoverJobs(ctx)
	return s, nil
}

// detailRestarted is core.Job.Detail of a job that was carried over a restart
// of the control plane until its node is back.
const detailRestarted = "control plane restarted; waiting for the node to reconnect"

// graceOfRestored is the ReconnectGrace of jobs that were carried over: New
// restores them before the caller can set the Tunables.
var graceOfRestored = 60 * time.Second

// nsFragile holds the IDs of the open jobs that a restart of the control plane
// ends: someone is at their terminal, or they were fed input that is not
// complete, and would take the end of it for the whole.
const nsFragile = "job_fragile"

// survivesRestart says whether an open job is kept over a restart of the
// control plane, if it is not fragile: one that its node has started. The
// helper keeps a detached job running however long the connection is gone, any
// other for its grace period, and delivers the output when it is back. A job
// that is still syncing needs its working tree from this process and is not
// kept.
func survivesRestart(rec core.Job) bool {
	return rec.NodeID != "" && (rec.State == core.JobRunning || rec.State == core.JobPreparing)
}

// setFragile says whether a restart ends the job. The caller holds j.imu.
func (j *job) setFragile(on bool) {
	if j.fragile != on {
		j.fragile = on
		j.s.recordFragile(j.id, on)
	}
}

func (s *Service) recordFragile(id string, on bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var err error
	if on {
		err = s.store.KVPut(ctx, nsFragile, id, []byte("1"))
	} else if err = s.store.KVDelete(ctx, nsFragile, id); errors.Is(err, core.ErrNotFound) {
		err = nil
	}
	if err != nil {
		s.log.Warn("could not record whether a restart ends the job", "job", id, "err", err)
	}
}

// recoverJobs settles the jobs that were still open when the previous process
// stopped. Detached jobs that had started on a node stay open and wait for
// that node: when it reconnects and lists them in its hello they are
// re-attached like after a network drop, when it comes back without them they
// fail. Every other record is closed: its handle is gone, and a helper that
// still runs the job lists it in its next hello and is told to cancel it.
func (s *Service) recoverJobs(ctx context.Context) {
	jobs, err := s.store.ListJobs(ctx, "", 0)
	if err != nil {
		s.log.Warn("could not check for stale jobs", "err", err)
		return
	}
	fragile, err := s.store.KVList(ctx, nsFragile)
	if err != nil {
		s.log.Warn("could not check which jobs end with a restart", "err", err)
	}
	for _, j := range jobs {
		if terminal(j.State) {
			continue
		}
		_, ends := fragile[j.ID]
		if ns := s.nodes[j.NodeID]; ns != nil && survivesRestart(j) && !ends {
			j = s.restoreJob(j, ns)
		} else {
			j.State = core.JobFailed
			j.EndedAt = s.now()
			j.Detail = ""
			j.Exit = &proto.JobExit{ExitCode: -1, Error: "the control plane restarted while the job was open", Reason: reasonShutdown}
		}
		if err := s.store.PutJob(ctx, j); err != nil {
			s.log.Warn("could not update the record of a job from before the restart", "job", j.ID, "err", err)
		}
	}
	for id := range fragile {
		_ = s.store.KVDelete(ctx, nsFragile, id)
	}
}

// restoreJob makes a job of the previous process an open job again, waiting
// for its node without a deadline. Nobody holds its handle: its output goes
// to the stored log only, which continues in the same files.
//
// What the record does not hold is gone: the job's needs (it counts with the
// default reservation on its node until it ends) and its working tree (it is
// past syncing and does not ask for it again).
func (s *Service) restoreJob(rec core.Job, ns *nodeState) core.Job {
	j := &job{
		s: s, id: rec.ID,
		req:  core.JobRequest{ProjectID: rec.ProjectID, SessionID: rec.SessionID, Argv: rec.Argv, Detach: rec.Detach},
		spec: proto.JobSpec{JobID: rec.ID, Argv: rec.Argv, Detach: rec.Detach},
		rec:  rec,
		ns:   ns,
		// The node had the job: it is never started a second time.
		started: true, confirmed: true, attempts: 1,
		placed: make(chan struct{}),
		done:   make(chan struct{}),
		q:      newMsgQueue(s.outputBufferBytes, s.abandonAfter),
	}
	close(j.placed)
	j.q.abort()
	close(j.q.out)
	j.log, j.lastSeq = resumeJobLog(s.cfg.JobLogsDir(), rec.ID, s.JobLogBytes, func(err error) {
		s.log.Warn("job output cannot be stored", "job", rec.ID, "err", err)
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobSeq++
	j.seq = s.jobSeq
	s.jobs[j.id] = j
	ns.jobs[j.id] = j
	wait := noDeadline
	if !rec.Detach {
		wait = graceOfRestored
		// Who could have given it input went with the previous process.
		j.pendIn, j.pendEOF = []proto.JobInput{{EOF: true}}, true
	}
	s.loseLocked(j, wait, fmt.Sprintf("node %q did not reconnect after the control plane restarted", ns.node.Name))
	j.rec.Detail = detailRestarted
	return j.rec
}

// suspendLocked lets go of a job that outlives this process without ending
// it: the record stays open, the stored output is closed where it is, and the
// handle and the followers of its output end without an exit message.
func (s *Service) suspendLocked(j *job) {
	j.ended = true
	j.rec.Detail = detailRestarted
	delete(s.jobs, j.id)
	delete(s.detailDirty, j)
	delete(j.ns.jobs, j.id)
	if j.lostTimer != nil {
		j.lostTimer.Stop()
		j.lostTimer = nil
	}
	j.lost = false
	j.pendIn, j.pendBytes, j.pendResize = nil, 0, nil
	j.log.suspend()
	j.q.close()
}

func terminal(st core.JobState) bool {
	return st == core.JobDone || st == core.JobFailed || st == core.JobCanceled
}

// Handler serves the node-facing endpoints of proto. It must be mounted on a
// listener using TLSConfig: authentication reads the verified client
// certificate of the connection.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+proto.PathEnrol, s.handleEnrol)
	mux.HandleFunc("GET "+proto.PathConnect, s.handleConnect)
	mux.HandleFunc("GET "+proto.PathWorkspaces+"{workspace}/manifest", s.handleManifest)
	mux.HandleFunc("GET "+proto.PathWorkspaces+"{workspace}/blob/{sha256}", s.handleBlob)
	return mux
}

// authenticate returns the node ID of the request's client certificate.
func (s *Service) authenticate(w http.ResponseWriter, r *http.Request) (string, bool) {
	// VerifiedChains is only filled when the TLS layer verified the
	// certificate against our CA, so a listener with a different
	// configuration fails closed here.
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 || len(r.TLS.VerifiedChains) == 0 {
		http.Error(w, "client certificate required", http.StatusUnauthorized)
		return "", false
	}
	id, err := s.checkCert(r.TLS.PeerCertificates[0])
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return "", false
	}
	return id, true
}

// Close drops every node connection and fails the jobs that are still open,
// except those running on a node (survivesRestart).
func (s *Service) Close() error {
	fragile := map[string]bool{}
	s.mu.Lock()
	open := slices.Collect(maps.Values(s.jobs))
	s.mu.Unlock()
	for _, j := range open {
		j.imu.Lock()
		fragile[j.id] = j.fragile
		j.imu.Unlock()
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	if s.detailTimer != nil {
		s.detailTimer.Stop()
		s.detailTimer = nil
	}
	var conns []*conn
	for _, ns := range s.nodes {
		if ns.conn != nil {
			conns = append(conns, ns.conn)
		}
	}
	// Nothing waits for a reconnect here: the handles die with the process.
	// Jobs running on a node stay open in the store and the next process
	// picks them up, see recoverJobs. Of the others the helpers are told to
	// cancel what they have when they reach the next process.
	var ended []*job
	for _, j := range s.jobs {
		if j.started && j.ns != nil && !j.cancelReq && !fragile[j.id] && survivesRestart(j.rec) {
			s.suspendLocked(j)
			ended = append(ended, j)
			continue
		}
		if s.finishLocked(j, core.JobFailed, failedExit(reasonShutdown, "the control plane is shutting down")) {
			ended = append(ended, j)
		}
	}
	s.mu.Unlock()
	// The process may exit right after Close: the final records must be
	// written by then.
	for _, j := range ended {
		s.saveJobWait(j)
	}
	for _, c := range conns {
		s.dropConn(c, "the control plane is shutting down")
		c.kill(websocket.StatusGoingAway, "control plane shutting down")
	}
	s.bgStop()
	return nil
}

// ------------------------------------------------------------- registry

func (s *Service) List(ctx context.Context) ([]core.Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listLocked(), nil
}

func (s *Service) listLocked() []core.Node {
	out := make([]core.Node, 0, len(s.nodes))
	for _, ns := range s.nodes {
		out = append(out, ns.node)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (s *Service) Get(ctx context.Context, idOrName string) (core.Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ns := s.findLocked(idOrName)
	if ns == nil {
		return core.Node{}, fmt.Errorf("node %q: %w", idOrName, core.ErrNotFound)
	}
	return ns.node, nil
}

// findLocked resolves an ID first and a name second, so a node named like
// another node's ID cannot shadow it.
func (s *Service) findLocked(idOrName string) *nodeState {
	if ns := s.nodes[idOrName]; ns != nil {
		return ns
	}
	for _, ns := range s.nodes {
		if strings.EqualFold(ns.node.Name, idOrName) {
			return ns
		}
	}
	return nil
}

// Remove deletes a node and revokes its certificate. The registry entry goes
// first: from that moment no handshake or request of the node is accepted,
// whatever happens to the store writes after it.
func (s *Service) Remove(ctx context.Context, id string) error {
	s.mu.Lock()
	ns := s.nodes[id]
	if ns == nil {
		s.mu.Unlock()
		return fmt.Errorf("node %q: %w", id, core.ErrNotFound)
	}
	delete(s.nodes, id)
	ns.reservedFor = nil
	if ns.connects > 1 {
		s.removedReconnects += ns.connects - 1
	}
	c := ns.conn
	final := ns.node
	// A removed node cannot come back, so its jobs do not wait for it.
	reason := fmt.Sprintf("node %q was removed from the control plane", final.Name)
	var ended []*job
	for _, j := range ns.jobs {
		if s.finishLocked(j, core.JobFailed, failedExit(reasonNodeLost, reason)) {
			ended = append(ended, j)
		}
	}
	s.mu.Unlock()
	for _, j := range ended {
		s.saveJobWait(j)
	}

	if c != nil {
		s.dropConn(c, reason)
		c.kill(websocket.StatusPolicyViolation, "node removed")
	}

	ns.pmu.Lock()
	err := s.store.KVDelete(ctx, nsSerial, id)
	if errors.Is(err, core.ErrNotFound) {
		err = nil
	}
	if derr := s.store.DeleteNode(ctx, id); derr != nil && !errors.Is(derr, core.ErrNotFound) {
		err = errors.Join(err, derr)
	}
	if derr := s.store.KVDelete(ctx, nsSynced, id); derr != nil && !errors.Is(derr, core.ErrNotFound) {
		err = errors.Join(err, derr)
	}
	if derr := s.store.KVDelete(ctx, nsRemovals, id); derr != nil && !errors.Is(derr, core.ErrNotFound) {
		err = errors.Join(err, derr)
	}
	ns.pmu.Unlock()

	s.bus.Publish(core.TopicNodeRemoved, id)
	// Queued jobs pinned to this node can no longer be placed.
	s.kick()
	if err != nil {
		return fmt.Errorf("nodes: node %q is revoked, but removing it from the store failed: %w", id, err)
	}
	return nil
}

// Rename gives a node another name. Everything stored goes by the node's ID,
// so only what was asked for by name has to follow: jobs that have not ended
// and are pinned to the old name stay pinned to the machine.
func (s *Service) Rename(ctx context.Context, id, name string) error {
	if !nodeNameRE.MatchString(name) {
		return invalidf("%s", nodeNameRule)
	}
	// Enrolment checks and takes a name under the same lock.
	s.enrolMu.Lock()
	defer s.enrolMu.Unlock()

	s.mu.Lock()
	ns := s.nodes[id]
	if ns == nil {
		s.mu.Unlock()
		return fmt.Errorf("node %q: %w", id, core.ErrNotFound)
	}
	if other := s.findLocked(name); other != nil && other != ns {
		s.mu.Unlock()
		return fmt.Errorf("nodes: %w: another node is already called %q", core.ErrConflict, other.node.Name)
	}
	old := ns.node.Name
	if old == name {
		s.mu.Unlock()
		return nil
	}
	ns.node.Name = name
	if ns.conn != nil {
		ns.conn.nodeName.Store(&name)
	}
	for _, j := range s.jobs {
		if strings.EqualFold(j.req.Needs.Node, old) {
			j.req.Needs.Node, j.needsKey = id, ""
		}
	}
	s.mu.Unlock()

	if err := s.saveNode(ctx, ns); err != nil {
		s.mu.Lock()
		ns.node.Name = old
		if ns.conn != nil {
			ns.conn.nodeName.Store(&old)
		}
		s.mu.Unlock()
		return fmt.Errorf("nodes: store name: %w", err)
	}
	s.mu.Lock()
	snap, removed := ns.node, s.nodes[id] != ns
	s.mu.Unlock()
	if removed {
		return fmt.Errorf("node %q: %w", id, core.ErrNotFound)
	}
	s.log.Info("node renamed", "node", name, "was", old, "id", id)
	s.bus.Publish(core.TopicNode, snap)
	s.kick() // what waiting jobs say they wait for names the node
	return nil
}

// SetLimits stores what the user grants on a node and applies it to the
// connected helper at once (requirement R7.3).
func (s *Service) SetLimits(ctx context.Context, id string, l proto.Limits) error {
	if math.IsNaN(l.Cores) || math.IsInf(l.Cores, 0) || l.Cores < 0 {
		return invalidf("core limit %v", l.Cores)
	}
	if l.Isolation != "" {
		level, err := proto.ParseIsolation(string(l.Isolation))
		if err != nil {
			return invalidf("%v", err)
		}
		l.Isolation = level
	}
	s.mu.Lock()
	ns := s.nodes[id]
	if ns == nil {
		s.mu.Unlock()
		return fmt.Errorf("node %q: %w", id, core.ErrNotFound)
	}
	old := ns.node.Limits
	ns.node.Limits = l
	c := ns.conn
	snap := ns.node
	// Limits below what the node's jobs were promised are allowed: the
	// jobs keep running and the helper squeezes them into what is left. The
	// scheduler simply places nothing more there until they have drained.
	limCores, limMem := effectiveLimits(snap)
	usedCores, usedMem := usedLocked(ns, limCores, false)
	over := len(ns.jobs) > 0 && (usedCores > limCores+capacityEps || usedMem > limMem)
	s.mu.Unlock()
	if over {
		s.log.Info("node limits are now below what its running jobs were promised",
			"node", snap.Name, "jobs_cores", usedCores, "limit_cores", limCores, "jobs_memory", usedMem, "limit_memory", limMem)
	}

	if err := s.saveNode(ctx, ns); err != nil {
		s.mu.Lock()
		if ns.node.Limits == l {
			ns.node.Limits = old
		}
		s.mu.Unlock()
		return fmt.Errorf("nodes: store limits: %w", err)
	}
	if c != nil {
		// A failed push is not an error for the caller: the write failure
		// closes the connection and the node gets the limits in its next welcome.
		if err := c.send(proto.MsgLimits, "", l); err != nil {
			s.log.Warn("could not push limits", "node", snap.Name, "err", err)
		}
	}
	s.bus.Publish(core.TopicNode, snap)
	s.kick()
	return nil
}

// saveNode writes the node's current persistent state.
func (s *Service) saveNode(ctx context.Context, ns *nodeState) error {
	ns.pmu.Lock()
	defer ns.pmu.Unlock()
	return s.saveNodeLocked(ctx, ns)
}

// saveNodeLocked is saveNode for a caller that holds ns.pmu.
func (s *Service) saveNodeLocked(ctx context.Context, ns *nodeState) error {
	s.mu.Lock()
	n := ns.node
	removed := s.nodes[n.ID] != ns
	if !removed {
		ns.lastPersist = s.now()
	}
	s.mu.Unlock()
	if removed {
		return nil
	}
	// Online and Load are live state: a record claiming "online" would be
	// wrong after a crash.
	n.Online = false
	n.Load = proto.Load{}
	return s.store.PutNode(ctx, n)
}

// saveNodeBG stores the node without making the caller wait: it is called
// from the node's read loop, which a slow store must not stall. One pending
// write is enough, it takes its snapshot when it runs.
func (s *Service) saveNodeBG(ns *nodeState) {
	s.mu.Lock()
	pending := ns.nodeSaving
	ns.nodeSaving = true
	id := ns.node.ID
	s.mu.Unlock()
	if pending {
		return
	}
	go func() {
		ns.pmu.Lock()
		defer ns.pmu.Unlock()
		// Cleared before the write takes its snapshot, so no change is
		// missed, and inside pmu, so at most one write waits behind the
		// one in progress.
		s.mu.Lock()
		ns.nodeSaving = false
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(s.bg, 10*time.Second)
		defer cancel()
		if err := s.saveNodeLocked(ctx, ns); err != nil && s.bg.Err() == nil {
			s.log.Warn("could not store node", "node", id, "err", err)
		}
	}()
}

// ------------------------------------------------- synced workspaces

// nsSynced: node ID -> JSON array of workspace IDs the node holds a copy of,
// most recently used last.
const nsSynced = "nodes.synced"

func decodeSynced(raw []byte, limit int) []string {
	var list []string
	if len(raw) == 0 || json.Unmarshal(raw, &list) != nil {
		return nil
	}
	if limit > 0 && len(list) > limit {
		list = list[len(list)-limit:]
	}
	return list
}

func (ns *nodeState) hasSynced(workspace string) bool {
	return slices.Contains(ns.synced, workspace)
}

// markSyncedLocked records that the node holds the workspace and schedules
// the store write when the set changed. Only a change of the set is written:
// the order is refreshed in memory on every job and reaches the store with
// the next change, which is precise enough for "which to forget first".
func (s *Service) markSyncedLocked(ns *nodeState, workspace string) {
	if i := slices.Index(ns.synced, workspace); i >= 0 {
		ns.synced = append(slices.Delete(ns.synced, i, i+1), workspace)
		return
	}
	ns.synced = append(ns.synced, workspace)
	if limit := max(s.SyncedWorkspaces, 1); len(ns.synced) > limit {
		ns.synced = slices.Delete(ns.synced, 0, len(ns.synced)-limit)
	}
	// One pending write is enough: it takes its snapshot when it runs. That
	// also keeps a slow store from piling up goroutines.
	if ns.syncedSaving {
		return
	}
	ns.syncedSaving = true
	go s.saveSynced(ns)
}

func (s *Service) saveSynced(ns *nodeState) {
	ns.pmu.Lock()
	defer ns.pmu.Unlock()
	s.mu.Lock()
	ns.syncedSaving = false
	removed := s.nodes[ns.node.ID] != ns
	id := ns.node.ID
	raw, err := json.Marshal(ns.synced)
	s.mu.Unlock()
	if removed || err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(s.bg, 10*time.Second)
	defer cancel()
	if err := s.store.KVPut(ctx, nsSynced, id, raw); err != nil && s.bg.Err() == nil {
		s.log.Warn("could not store the synced workspaces of a node", "node", id, "err", err)
	}
}
