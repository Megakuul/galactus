package nodes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// ErrJobCanceled is returned by Run when the job was canceled (CancelJob)
// while it was still waiting for a node.
var ErrJobCanceled = errors.New("job was canceled before it started")

// Values of proto.JobExit.Reason this package sets itself.
const (
	reasonCancelled   = "cancelled"
	reasonShutdown    = core.JobReasonShutdown
	reasonStartFailed = "start_failed"
	reasonNodeLost    = core.JobReasonNodeLost
)

// job is one core.Job from Run until its end. It is also the core.JobHandle.
type job struct {
	s    *Service
	id   string
	seq  uint64 // creation order, set when the job is registered
	req  core.JobRequest
	spec proto.JobSpec

	// reserve* is what the job counts for against the node's limits.
	reserveCores float64
	reserveMem   uint64

	// Guarded by Service.mu.
	rec       core.Job
	ns        *nodeState // nil while queued
	started   bool       // job.start has been written
	cancelReq bool
	ended     bool
	placeErr  error
	// attempts counts placements; barred holds the IDs of nodes that may
	// hold a copy of the job from an interrupted start (see Run).
	attempts int
	barred   map[string]bool
	// confirmed: a message about the job has arrived from its node since
	// job.start was written. unlisted: the node reconnected with a hello
	// that does not list the job. See expireLost.
	confirmed bool
	unlisted  bool
	// reservedOn is the node kept free for this job, see "Aging" in sched.go.
	reservedOn *nodeState
	needsKey   string // see classKey
	// scope is the user the job's session works for, "" for none: the job
	// only runs on nodes this user may use (Service.Access).
	scope string
	// writer is who wrote what the session was working on when it asked for the
	// job, "" for nobody in particular. It bounds the job as well.
	writer string
	// detailAt is when the record was last written and published.
	detailAt time.Time
	// Store writes, see saveJob: saveQ holds the states to write, saveReq
	// counts requests, saveDone is the last one written, saving says that
	// the writer goroutine runs.
	saving    bool
	saveQ     []jobSnapshot
	saveReq   uint64
	saveDone  uint64
	saveWaits []saveWait
	// fragile: a restart of galactusd would harm the job, see nsFragile.
	// Guarded by imu.
	fragile bool
	// Input held back while the node is away, see Stdin.
	pendIn     []proto.JobInput
	pendBytes  int
	pendEOF    bool
	pendResize *proto.JobResize
	// lost: the node's connection is gone and the job waits for it to come
	// back; lostTimer fails the job when it does not.
	lost      bool
	lostGen   int
	lostUntil time.Time
	lostWhy   string
	lostTimer *time.Timer

	// placed is closed when a node was assigned or the job ended in the
	// queue; a job that goes back to the queue gets a new one (guarded by
	// Service.mu).
	placed   chan struct{}
	done     chan struct{} // closed when the job ended and its final record is stored
	doneOnce sync.Once
	exit     proto.JobExit // valid after done

	// omu keeps a job's messages in one order on their way to the log and
	// the handle. It is never taken while holding Service.mu.
	omu     sync.Mutex
	lastSeq uint64 // highest JobOutput.Seq seen

	q   *msgQueue
	log *jobLog

	// imu keeps stdin and resize messages in the order they were given,
	// including what was held back while the node was away.
	imu sync.Mutex

	// The manifest the assigned node syncs from, built on first request.
	mmu      sync.Mutex
	manifest *proto.Manifest
	blobs    map[string]bool
}

var _ core.JobHandle = (*job)(nil)

// Resizer is implemented by the handles Run returns. Callers assert it:
//
//	if r, ok := handle.(interface{ Resize(cols, rows int) error }); ok { ... }
type Resizer interface {
	Resize(cols, rows int) error
}

var _ Resizer = (*job)(nil)

func failedExit(reason, msg string) proto.JobExit {
	return proto.JobExit{ExitCode: -1, Error: msg, Reason: reason}
}

// workspaceID is stable per project and session, so the node reuses the same
// directory, and with it build caches, for every job of a session.
func workspaceID(req core.JobRequest) string {
	h := sha256.New()
	if req.ProjectID == "" && req.SessionID == "" {
		// Callers outside a session still get a stable cache per directory.
		h.Write([]byte("dir\x00" + req.Dir))
	} else {
		h.Write([]byte(req.ProjectID + "\x00" + req.SessionID))
	}
	return "ws-" + hex.EncodeToString(h.Sum(nil))[:32]
}

func wantsGPU(n core.JobNeeds) bool {
	return n.GPU || n.GPUVendor != "" || len(n.GPUAPIs) > 0 || n.MinVRAM > 0
}

func invalidf(format string, args ...any) error {
	return fmt.Errorf("nodes: %w: %s", core.ErrInvalid, fmt.Sprintf(format, args...))
}

// Run places the job and starts it. ctx bounds the wait for a node only;
// once Run has returned, the job ends through its handle or CancelJob.
func (s *Service) Run(ctx context.Context, req core.JobRequest) (core.JobHandle, error) {
	switch {
	case len(req.Argv) == 0:
		return nil, invalidf("job has no command")
	case req.Dir == "":
		return nil, invalidf("job has no working tree (Dir)")
	case math.IsNaN(req.Needs.Cores) || math.IsInf(req.Needs.Cores, 0) || req.Needs.Cores < 0:
		return nil, invalidf("job asks for %v cores", req.Needs.Cores)
	case req.TimeoutSec < 0:
		return nil, invalidf("job has a negative timeout")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id := core.NewID()
	j := &job{
		s: s, id: id, req: req,
		spec: proto.JobSpec{
			JobID:       id,
			WorkspaceID: workspaceID(req),
			Argv:        req.Argv,
			Dir:         req.Subdir,
			Env:         req.Env,
			Toolchain:   req.Toolchain,
			Cores:       req.Needs.Cores,
			MemoryBytes: req.Needs.MemoryBytes,
			GPU:         wantsGPU(req.Needs),
			Display:     req.Needs.Display || req.Needs.RealDisplay,
			RealDisplay: req.Needs.RealDisplay,
			KVM:         req.Needs.KVM,
			TimeoutSec:  req.TimeoutSec,
			TTY:         req.TTY,
			// Zero means the helper's default of 120x40; sizes a pty
			// cannot have are treated as unset rather than refusing
			// the job over a cosmetic field.
			TTYCols: ttyDim(req.TTY, req.TTYCols),
			TTYRows: ttyDim(req.TTY, req.TTYRows),
			Detach:  req.Detach,
		},
		reserveCores: req.Needs.Cores,
		reserveMem:   req.Needs.MemoryBytes,
		rec: core.Job{
			ID: id, ProjectID: req.ProjectID, SessionID: req.SessionID,
			Argv: req.Argv, State: core.JobQueued, CreatedAt: s.now(), Detach: req.Detach,
		},
		placed: make(chan struct{}),
		done:   make(chan struct{}),
		q:      newMsgQueue(s.outputBufferBytes, s.abandonAfter),
	}
	if s.Access != nil && req.SessionID != "" {
		j.scope, j.writer = s.Access.SessionActor(ctx, req.SessionID), s.Access.SessionWriter(ctx, req.SessionID)
	}
	j.log = newJobLog(s.cfg.JobLogsDir(), id, s.JobLogBytes, func(err error) {
		s.log.Warn("job output cannot be stored", "job", id, "err", err)
	})

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errors.New("nodes: service is closed")
	}
	// A request no enrolled node can ever satisfy is refused before a job
	// record exists: nothing was queued, nothing ran.
	if err := s.explainJobLocked(s.listLocked(), j); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.jobSeq++
	j.seq = s.jobSeq
	j.fragile = req.TTY // recorded below, without holding mu
	s.jobs[id] = j
	s.queue = append(s.queue, j)
	changed := s.scheduleLocked()
	if j.ns == nil && !j.ended {
		// The first record of a job that has to wait already says why.
		j.rec.Detail = s.waitDetailLocked(j)
	}
	s.mu.Unlock()
	go j.q.pump()
	if req.TTY {
		s.recordFragile(id, true)
	}
	s.saveJobs(without(changed, j))
	// Run may wait for the store, the hub's own goroutines never do: the
	// caller finds the job in Jobs as soon as it has a handle or an error.
	s.saveJobWait(j)
	if err := s.startLoop(ctx, j); err != nil {
		return nil, err
	}
	return j, nil
}

// startLoop waits until the job is placed and hands it to the node. It
// returns nil once job.start is written, or the error the job ended with.
//
// A node can drop between the placement and the moment job.start is
// written. The job then goes back to the queue instead of failing, at
// most Tunables.StartAttempts placements in all.
//
// The protocol has no acknowledgement of job.start, so there are two
// cases. If nothing was written (the node was already offline), the
// helper has never heard of the job and it may be placed anywhere,
// that node included. If the write failed or the connection changed
// while it was written, the helper may or may not have the job: it is
// told to cancel it (now, or as an unknown job when it reconnects) and
// this job is never placed on that node again, because a second start
// under the same ID could not be told apart from the first by its
// output and exit.
func (s *Service) startLoop(ctx context.Context, j *job) error {
	id := j.id
	for {
		s.mu.Lock()
		placed := j.placed
		s.mu.Unlock()
		select {
		case <-placed:
		case <-ctx.Done():
		}
		// The job may have been placed in the same instant ctx ended. The
		// node has not been told anything yet, so giving up here is still
		// clean.
		if err := ctx.Err(); err != nil {
			if errors.Is(context.Cause(ctx), core.ErrRestarting) {
				s.endWait(j, core.JobFailed, failedExit(reasonShutdown, "Galactus was restarted before the job began"))
				return err
			}
			s.endWait(j, core.JobCanceled, failedExit(reasonCancelled, "canceled while waiting for a node: "+err.Error()))
			return err
		}

		s.mu.Lock()
		ns, perr := j.ns, j.placeErr
		var c *conn
		name := ""
		if ns != nil {
			c, name = ns.conn, ns.node.Name
		}
		s.mu.Unlock()
		if perr != nil {
			return perr
		}
		if ns == nil {
			// Cannot happen: placed is only closed with a node or an error.
			err := errors.New("job could not be started: it was neither placed nor refused")
			s.endWait(j, core.JobFailed, failedExit(reasonStartFailed, err.Error()))
			return err
		}
		if c == nil {
			err := fmt.Errorf("node %q went offline before it was told about the job", name)
			if s.retryStart(j, ns, false, err) {
				continue
			}
			return s.startFailed(j, err)
		}
		if err := c.send(proto.MsgJobStart, id, j.spec); err != nil {
			if s.retryStart(j, ns, true, err) {
				continue
			}
			return s.startFailed(j, err)
		}
		s.mu.Lock()
		// A connection that goes away skips jobs that are not started yet,
		// so one that changed while the start was being written is
		// resolved here.
		cur := ns.conn
		if cur != c && !j.ended {
			s.mu.Unlock()
			if cur != nil {
				cur.sendAsync(proto.MsgJobCancel, id, nil)
			}
			err := fmt.Errorf("node %q lost its connection while the job was handed over", name)
			if s.retryStart(j, ns, true, err) {
				continue
			}
			return s.startFailed(j, err)
		}
		if !j.ended {
			// confirmed is not touched: the node's first word about
			// the job may be here before this line runs.
			j.started = true
			ns.counts.run++
			s.totals.run++
		}
		cancelNow := j.cancelReq && !j.ended
		s.mu.Unlock()
		if cancelNow {
			// Cancel raced with the start; now that the node knows the job, tell it.
			_ = j.sendCancel()
		}
		return nil
	}
}

func ttyDim(tty bool, n int) int {
	if !tty || n < 1 || n > 0xffff {
		return 0
	}
	return n
}

// retryStart puts a placed job whose start did not get through back into the
// queue. bar says that the node may have seen the job. It reports false when
// the job has ended or used up its attempts.
func (s *Service) retryStart(j *job, ns *nodeState, bar bool, cause error) bool {
	j.omu.Lock()
	s.mu.Lock()
	if j.ended || j.ns != ns || j.cancelReq || j.attempts >= max(s.StartAttempts, 1) {
		s.mu.Unlock()
		j.omu.Unlock()
		return false
	}
	changed := s.requeueLocked(j, bar)
	s.mu.Unlock()
	s.requeued(j, ns, cause, changed) // releases j.omu
	return true
}

// requeueLocked takes a placed job off its node and puts it back into the
// queue. The caller checked that it may be placed again.
func (s *Service) requeueLocked(j *job, bar bool) []*job {
	ns := j.ns
	delete(ns.jobs, j.id)
	j.ns = nil
	j.started, j.confirmed, j.unlisted = false, false, false
	j.lost = false
	j.lostGen++
	if j.lostTimer != nil {
		j.lostTimer.Stop()
		j.lostTimer = nil
	}
	// Input given to a start that never happened is not kept for the next.
	j.pendIn, j.pendBytes, j.pendEOF, j.pendResize = nil, 0, false, nil
	j.rec.NodeID = ""
	j.rec.State = core.JobQueued
	j.rec.Detail = ""
	if bar {
		if j.barred == nil {
			j.barred = map[string]bool{}
		}
		j.barred[ns.node.ID] = true
	}
	j.placed = make(chan struct{})
	// Back to its place by age, so the retry is not also sent to the end.
	at := sort.Search(len(s.queue), func(i int) bool { return s.queue[i].seq > j.seq })
	s.queue = slices.Insert(s.queue, at, j)
	ns.counts.requeued++
	s.totals.requeued++
	return s.scheduleLocked()
}

// requeued tells the handle and the store about a requeue. The caller holds
// j.omu and not Service.mu; requeued releases j.omu.
func (s *Service) requeued(j *job, ns *nodeState, cause error, changed []*job) {
	s.mu.Lock()
	attempt := j.attempts
	if j.ns != nil {
		attempt-- // already placed again in the same pass
	}
	s.mu.Unlock()
	u := proto.JobStateUpdate{
		Phase: proto.PhaseQueued, Notice: true,
		Detail: fmt.Sprintf("%v; the job is placed again (attempt %d of %d failed)", cause, attempt, max(s.StartAttempts, 1)),
	}
	j.emit(core.JobMessage{State: &u}, stateSize(u), 0)
	j.omu.Unlock()
	s.log.Info("job goes back to the queue", "job", j.id, "node", ns.node.Name, "cause", cause, "attempt", attempt)
	s.saveJob(j)
	s.saveJobs(without(changed, j))
}

func (s *Service) startFailed(j *job, cause error) error {
	err := fmt.Errorf("job could not be started: %w", cause)
	s.mu.Lock()
	if n := j.attempts; n > 1 {
		err = fmt.Errorf("job could not be started in %d attempts, the last one: %w", n, cause)
	}
	canceled := j.cancelReq
	s.mu.Unlock()
	if canceled {
		// The cancel came while the job was handed over; that is how it ends.
		s.endWait(j, core.JobCanceled, failedExit(reasonCancelled, ErrJobCanceled.Error()))
		return ErrJobCanceled
	}
	s.endWait(j, core.JobFailed, failedExit(reasonStartFailed, err.Error()))
	return err
}

func without(list []*job, x *job) []*job {
	out := list[:0:0]
	for _, j := range list {
		if j != x {
			out = append(out, j)
		}
	}
	return out
}

// finishLocked is the single place a job ends. It reports whether this call
// ended it; the caller must then saveJob and kick outside the lock. saveJob
// is also what releases Wait.
func (s *Service) finishLocked(j *job, state core.JobState, exit proto.JobExit) bool {
	if j.ended {
		return false
	}
	j.ended = true
	j.rec.State = state
	j.rec.Exit = &exit
	j.rec.EndedAt = s.now()
	j.rec.Detail = ""
	j.exit = exit
	delete(s.jobs, j.id)
	delete(s.detailDirty, j)
	j.pendIn, j.pendBytes, j.pendResize = nil, 0, nil
	if j.reservedOn != nil {
		j.reservedOn.reservedFor = nil
		j.reservedOn = nil
	}
	if j.ns != nil && state == core.JobFailed {
		j.ns.counts.failed++
		s.totals.failed++
		if exit.Reason == reasonNodeLost {
			j.ns.counts.lost++
			s.totals.lost++
		}
	}
	// Until the final record is in the store, lookups by ID are answered
	// from here; see saveJob.
	s.recent[j.id] = j
	if j.lostTimer != nil {
		j.lostTimer.Stop()
		j.lostTimer = nil
	}
	j.lost = false
	if j.ns != nil {
		delete(j.ns.jobs, j.id)
	} else {
		for i, q := range s.queue {
			if q == j {
				s.queue = append(s.queue[:i], s.queue[i+1:]...)
				break
			}
		}
		if j.placeErr == nil {
			j.placeErr = errors.New(exit.Error)
		}
		close(j.placed)
	}
	// The log and the queue have their own locks and these calls never
	// wait for a consumer, so doing them here keeps "exit is the last
	// message" trivially true.
	j.log.finish(exit)
	e := exit
	j.q.put(core.JobMessage{Exit: &e}, 0, 0)
	j.q.close()
	return true
}

func (s *Service) end(j *job, state core.JobState, exit proto.JobExit) {
	s.mu.Lock()
	ok := s.finishLocked(j, state, exit)
	s.mu.Unlock()
	if ok {
		s.saveJob(j)
		s.kick()
	}
}

// endWait is end for callers that may wait for the store, see saveJobWait.
func (s *Service) endWait(j *job, state core.JobState, exit proto.JobExit) {
	s.end(j, state, exit)
	s.mu.Lock()
	gen := j.saveReq
	done := j.saveDone >= gen
	var ch chan struct{}
	if !done {
		ch = make(chan struct{})
		j.saveWaits = append(j.saveWaits, saveWait{gen, ch})
	}
	s.mu.Unlock()
	if ch != nil {
		<-ch
	}
}

// maxRecentJobs bounds the ended jobs kept in memory because their final
// record could not be stored.
const maxRecentJobs = 1024

type saveWait struct {
	gen uint64
	ch  chan struct{}
}

type jobSnapshot struct {
	gen uint64
	rec core.Job
}

// maxSaveBacklog is how many states of one job may wait for the store before
// the intermediate ones are skipped.
const maxSaveBacklog = 8

// saveJob asks for the job's current record to be persisted and published
// and returns at once. The hub's read loops and timers call it, and they must
// never wait for the store: a store that takes a second per write would
// otherwise stall every job of a node behind one state change.
//
// The record is copied here and written by one goroutine per job, which only
// lives while there is something to write. So the store and the bus see the
// states in the order they happened; when the store cannot keep up, the
// states in between are skipped and the newest is written.
func (s *Service) saveJob(j *job) {
	s.requestSave(j)
}

func (s *Service) requestSave(j *job) uint64 {
	s.mu.Lock()
	j.saveReq++
	gen := j.saveReq
	rec := j.rec
	if rec.Exit != nil {
		e := *rec.Exit
		rec.Exit = &e
	}
	if len(j.saveQ) >= maxSaveBacklog {
		j.saveQ = j.saveQ[:0]
	}
	j.saveQ = append(j.saveQ, jobSnapshot{gen, rec})
	j.detailAt = s.now()
	delete(s.detailDirty, j)
	start := !j.saving
	j.saving = true
	s.mu.Unlock()
	if start {
		go s.jobWriter(j)
	}
	return gen
}

// saveJobWait is saveJob for callers that may wait for the store (Run,
// Cancel, Remove, Close): it returns when the state of the call is written.
func (s *Service) saveJobWait(j *job) {
	gen := s.requestSave(j)
	s.mu.Lock()
	if j.saveDone >= gen {
		s.mu.Unlock()
		return
	}
	ch := make(chan struct{})
	j.saveWaits = append(j.saveWaits, saveWait{gen, ch})
	s.mu.Unlock()
	<-ch
}

func (s *Service) jobWriter(j *job) {
	for {
		s.mu.Lock()
		if len(j.saveQ) == 0 {
			j.saving = false
			j.saveQ = nil
			s.mu.Unlock()
			return
		}
		snap := j.saveQ[0]
		j.saveQ = j.saveQ[1:]
		s.mu.Unlock()

		s.writeJob(j, snap.rec)

		s.mu.Lock()
		j.saveDone = snap.gen
		keep := j.saveWaits[:0]
		for _, w := range j.saveWaits {
			if w.gen <= snap.gen {
				close(w.ch)
			} else {
				keep = append(keep, w)
			}
		}
		j.saveWaits = keep
		s.mu.Unlock()
	}
}

func (s *Service) writeJob(j *job, rec core.Job) {
	// Not bound to s.bg: the final state of a job must still be written
	// while the service shuts down.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := s.store.PutJob(ctx, rec)
	if err != nil {
		s.log.Warn("could not store job", "job", rec.ID, "err", err)
	}
	s.bus.Publish(core.TopicJob, rec)
	if !terminal(rec.State) {
		return
	}
	s.mu.Lock()
	// The store answers for this job from now on. If the write failed,
	// memory is the only place that knows how the job ended.
	if err == nil || len(s.recent) > maxRecentJobs {
		delete(s.recent, rec.ID)
	}
	s.mu.Unlock()
	// Wait is released only now, so a caller that saw the job end also
	// finds its final state in the store and on the bus.
	first := false
	j.doneOnce.Do(func() {
		close(j.done)
		first = true
	})
	if first {
		s.requestPrune()
	}
}

func (s *Service) saveJobs(list []*job) {
	for _, j := range list {
		s.saveJob(j)
	}
}

// setDetailLocked sets core.Job.Detail. The change is published by a timer,
// at once when the job's record was last published at least
// Tunables.DetailInterval ago and otherwise when that time is up, so a queue
// of hundreds of jobs whose reasons flip with every load report does not
// flood the store and the bus. Any other save of the job carries the detail
// too and settles it.
func (s *Service) setDetailLocked(j *job, detail string) {
	if j.ended || j.rec.Detail == detail {
		return
	}
	j.rec.Detail = detail
	s.detailDirty[j] = struct{}{}
	s.armDetailLocked(s.DetailInterval - s.now().Sub(j.detailAt))
}

func (s *Service) armDetailLocked(delay time.Duration) {
	if s.closed || s.detailFlushing {
		return // flushDetails arms the timer itself when it is done
	}
	delay = min(max(delay, 0), max(s.DetailInterval, 0))
	due := time.Now().Add(delay)
	switch {
	case s.detailTimer == nil:
		s.detailTimer = time.AfterFunc(delay, s.flushDetails)
	case due.Before(s.detailDue):
		s.detailTimer.Reset(delay)
	default:
		return
	}
	s.detailDue = due
}

func (s *Service) flushDetails() {
	s.mu.Lock()
	s.detailTimer = nil
	s.detailFlushing = true
	if s.detailStale {
		s.detailStale = false
		s.detailRefreshed = time.Now()
		s.refreshDetailsLocked()
	}
	s.detailFlushing = false
	now := s.now()
	var list []*job
	next := time.Duration(-1)
	for j := range s.detailDirty {
		if left := s.DetailInterval - now.Sub(j.detailAt); left > 0 {
			if next < 0 || left < next {
				next = left
			}
			continue
		}
		list = append(list, j)
	}
	if next >= 0 {
		s.armDetailLocked(next)
	}
	s.mu.Unlock()
	s.saveJobs(list) // takes each job out of detailDirty
}

// lookupLocked finds a job that is open or has just ended.
func (s *Service) lookupLocked(id string) *job {
	if j := s.jobs[id]; j != nil {
		return j
	}
	return s.recent[id]
}

func phaseOf(st core.JobState) proto.JobPhase {
	switch st {
	case core.JobSyncing:
		return proto.PhaseSyncing
	case core.JobPreparing:
		return proto.PhasePreparing
	case core.JobRunning:
		return proto.PhaseRunning
	}
	return proto.PhaseQueued
}

// emit sends one message to the log and the handle. The caller holds j.omu.
func (j *job) emit(m core.JobMessage, size int, wait time.Duration) {
	j.log.append(m)
	j.q.put(m, size, wait)
}

const (
	// detailLost is also core.Job.Detail while the job waits.
	detailLost       = "node lost, waiting for it to reconnect"
	detailReattached = "node reconnected, the job continues"
	detailNodeHolds  = "held by the node"

	// maxDetailBytes and maxExitErrorBytes bound the texts a node can put
	// into job records, the bus and the stored output.
	maxDetailBytes    = 4 << 10
	maxPhaseBytes     = 32
	maxExitErrorBytes = 16 << 10
)

// clip shortens s to at most n bytes without cutting a UTF-8 sequence.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// notify tells the handle something about the job without changing its
// state, and publishes the job so listeners look at it again.
func (s *Service) notify(j *job, detail string) {
	j.omu.Lock()
	s.mu.Lock()
	ended, phase := j.ended, phaseOf(j.rec.State)
	s.mu.Unlock()
	if !ended {
		u := proto.JobStateUpdate{Phase: phase, Detail: detail, Notice: true}
		j.emit(core.JobMessage{State: &u}, stateSize(u), 0)
	}
	j.omu.Unlock()
	if !ended {
		s.saveJob(j)
	}
}

func (s *Service) notifyAll(list []*job, detail string) {
	for _, j := range list {
		s.notify(j, detail)
	}
}

func (s *Service) onJobState(j *job, u proto.JobStateUpdate) {
	u.Detail = clip(u.Detail, maxDetailBytes)
	// A phase this version does not know is passed on: the helper may be
	// newer. None has a long name.
	u.Phase = proto.JobPhase(clip(string(u.Phase), maxPhaseBytes))
	j.omu.Lock()
	s.mu.Lock()
	if j.ended {
		s.mu.Unlock()
		j.omu.Unlock()
		return
	}
	changed := false
	// A notice is about the job (its limit was lowered, ...) and says
	// nothing new about where it is.
	if !u.Notice {
		old := j.rec.State
		switch u.Phase {
		case proto.PhaseQueued:
			// Held by the node, e.g. while it is paused: for the user
			// that is the same as waiting for a node.
			j.rec.State = core.JobQueued
		case proto.PhaseSyncing:
			j.rec.State = core.JobSyncing
		case proto.PhasePreparing:
			j.rec.State = core.JobPreparing
		case proto.PhaseRunning:
			j.rec.State = core.JobRunning
		}
		changed = j.rec.State != old
		// While the node holds the job back, its reason is what the job
		// waits for; any other phase speaks for itself. A job that waits
		// for its node keeps saying so.
		if !j.lost {
			detail := ""
			if j.rec.State == core.JobQueued {
				detail = u.Detail
				if detail == "" {
					detail = detailNodeHolds
				}
			}
			if !changed {
				s.setDetailLocked(j, detail)
			} else {
				j.rec.Detail = detail
			}
		}
		if u.Phase == proto.PhasePreparing || u.Phase == proto.PhaseRunning {
			// Past syncing: the node now holds this workspace, which the
			// scheduler prefers for the session's next job.
			// A job restored after a restart has no workspace ID.
			if j.ns != nil && j.spec.WorkspaceID != "" {
				s.markSyncedLocked(j.ns, j.spec.WorkspaceID)
			}
		}
	}
	s.mu.Unlock()
	j.emit(core.JobMessage{State: &u}, stateSize(u), 0)
	j.omu.Unlock()
	if changed {
		s.saveJob(j)
	}
}

// onJobOutput drops what a reconnect delivered twice and keeps the rest in
// order. A chunk without Seq (proto counts from 1, so a helper never sends
// one) is passed on rather than thrown away.
func (s *Service) onJobOutput(ns *nodeState, j *job, o proto.JobOutput) {
	j.omu.Lock()
	defer j.omu.Unlock()
	if o.Seq != 0 {
		if o.Seq <= j.lastSeq {
			return
		}
		if gap := o.Seq - j.lastSeq - 1; gap > 0 {
			note := noteMessage("%d chunks of output from the node are missing here", gap)
			j.emit(note, len(note.Output.Data), 0)
		}
		j.lastSeq = o.Seq
	}
	if len(o.Data) == 0 {
		// Says nothing, and a message without a size could never be
		// dropped from a queue nobody reads.
		return
	}
	if o.Stream != "stderr" {
		o.Stream = "stdout" // the only two streams there are
	}
	n := uint64(len(o.Data))
	s.ctr.outputBytes.Add(n)
	ns.ctr.outputBytes.Add(n)
	j.emit(core.JobMessage{Output: &o}, len(o.Data), s.stallWait)
}

func (s *Service) onJobExit(j *job, e proto.JobExit) {
	e.Error = clip(e.Error, maxExitErrorBytes)
	e.Reason = clip(e.Reason, 64)
	s.mu.Lock()
	state := core.JobDone
	switch {
	case j.cancelReq || e.Reason == reasonCancelled:
		state = core.JobCanceled
	case e.Error != "" || e.Reason == reasonStartFailed || e.Reason == reasonNodeLost || e.Reason == reasonShutdown:
		state = core.JobFailed
		// Timeout and oom end a job that did run: done, with the reason
		// in its exit.
	}
	ok := s.finishLocked(j, state, e)
	s.mu.Unlock()
	if ok {
		s.saveJob(j)
		s.kick()
	}
}

// Jobs lists a session's jobs from the store, which every state change is
// written to.
func (s *Service) Jobs(ctx context.Context, sessionID string) ([]core.Job, error) {
	return s.store.ListJobs(ctx, sessionID, 500)
}

// GetJob returns an open job from memory and any other from the store.
func (s *Service) GetJob(ctx context.Context, jobID string) (core.Job, error) {
	s.mu.Lock()
	j := s.lookupLocked(jobID)
	s.mu.Unlock()
	if j != nil {
		return j.Job(), nil
	}
	rec, err := s.store.GetJob(ctx, jobID)
	if err != nil {
		return core.Job{}, fmt.Errorf("job %q: %w", jobID, err)
	}
	return rec, nil
}

// CancelJob cancels a queued or running job. Canceling a job that already
// ended succeeds without doing anything; only an unknown ID is an error.
func (s *Service) CancelJob(ctx context.Context, jobID string) error {
	s.mu.Lock()
	j := s.lookupLocked(jobID)
	s.mu.Unlock()
	if j != nil {
		return j.Cancel()
	}
	if _, err := s.store.GetJob(ctx, jobID); err != nil {
		return fmt.Errorf("job %q: %w", jobID, err)
	}
	return nil
}

// ------------------------------------------------------------ JobHandle

func (j *job) Job() core.Job {
	j.s.mu.Lock()
	defer j.s.mu.Unlock()
	rec := j.rec
	if rec.Exit != nil {
		e := *rec.Exit
		rec.Exit = &e
	}
	return rec
}

func (j *job) Output() <-chan core.JobMessage { return j.q.out }

// ErrNodeAway is returned (wrapped) by Stdin when the job's node is
// disconnected and the input cannot be held back for it any more. It is
// temporary: the same call succeeds once the node is back.
var ErrNodeAway = errors.New("node is disconnected")

// inputTarget returns the connection to send the job's input through. While
// the node is away it calls hold instead, under Service.mu, and returns a nil
// connection with hold's result.
func (j *job) inputTarget(hold func() error) (*conn, error) {
	j.s.mu.Lock()
	defer j.s.mu.Unlock()
	switch {
	case j.ended:
		return nil, errors.New("job has ended")
	case j.ns == nil || !j.started:
		return nil, errors.New("job has not started yet")
	case j.ns.conn == nil || j.lost:
		return nil, hold()
	}
	return j.ns.conn, nil
}

// Stdin sends input to the job.
//
// While the job's node is disconnected and the job waits for it (see
// Tunables.ReconnectGrace), input is held back: up to
// Tunables.StdinBufferBytes of stdin, an EOF, and the last terminal size
// given to Resize. It is delivered in order when the node is back with the
// job, before any newer input, and thrown away when the job ends instead. A
// user typing into a terminal during a short network drop therefore loses
// nothing. Input beyond the bound is refused with an error wrapping
// ErrNodeAway; nothing of that call is kept, and the caller may retry it.
func (j *job) Stdin(data []byte, eof bool) error {
	j.imu.Lock()
	defer j.imu.Unlock()
	if !j.spec.TTY && (eof || len(data) > 0) {
		j.setFragile(!eof)
	}
	c, err := j.inputTarget(func() error {
		switch {
		case j.pendEOF:
			return errors.New("stdin of the job is already closed")
		case j.pendBytes+len(data) > j.s.StdinBufferBytes:
			return fmt.Errorf("%w: node %q has not reconnected yet and %d bytes of input are already waiting for it",
				ErrNodeAway, j.ns.node.Name, j.pendBytes)
		}
		if len(data) > 0 || eof {
			j.pendIn = append(j.pendIn, proto.JobInput{Data: append([]byte(nil), data...), EOF: eof})
			j.pendBytes += len(data)
			j.pendEOF = eof
		}
		return nil
	})
	if c == nil {
		return err
	}
	if err := j.flushInputLocked(c); err != nil {
		return err
	}
	return c.send(proto.MsgJobStdin, j.id, proto.JobInput{Data: data, EOF: eof})
}

// Resize sets the terminal size of a TTY job. While the node is away the
// last size is kept and applied when it is back; see Stdin.
func (j *job) Resize(cols, rows int) error {
	if !j.spec.TTY {
		return invalidf("job %s has no terminal to resize", j.id)
	}
	if cols < 1 || rows < 1 || cols > 0xffff || rows > 0xffff {
		return invalidf("terminal size %dx%d", cols, rows)
	}
	j.imu.Lock()
	defer j.imu.Unlock()
	size := proto.JobResize{Cols: cols, Rows: rows}
	c, err := j.inputTarget(func() error {
		j.pendResize = &size
		return nil
	})
	if c == nil {
		return err
	}
	if err := j.flushInputLocked(c); err != nil {
		return err
	}
	return c.send(proto.MsgJobResize, j.id, size)
}

// flushInputLocked delivers what was held back while the node was away. The
// caller holds j.imu. What cannot be sent stays held.
func (j *job) flushInputLocked(c *conn) error {
	s := j.s
	s.mu.Lock()
	in, resize := j.pendIn, j.pendResize
	j.pendIn, j.pendBytes, j.pendEOF, j.pendResize = nil, 0, false, nil
	s.mu.Unlock()
	var err error
	if resize != nil {
		if err = c.send(proto.MsgJobResize, j.id, *resize); err == nil {
			resize = nil
		}
	}
	for err == nil && len(in) > 0 {
		if err = c.send(proto.MsgJobStdin, j.id, in[0]); err == nil {
			in = in[1:]
		}
	}
	if err == nil {
		return nil
	}
	s.mu.Lock()
	if !j.ended {
		// imu is held, so nothing newer was added in between.
		j.pendIn, j.pendResize = in, resize
		for _, m := range in {
			j.pendBytes += len(m.Data)
			j.pendEOF = j.pendEOF || m.EOF
		}
	}
	s.mu.Unlock()
	return err
}

// flushInput runs after a re-attach.
func (j *job) flushInput() {
	j.imu.Lock()
	defer j.imu.Unlock()
	c, _ := j.inputTarget(func() error { return nil })
	if c != nil {
		_ = j.flushInputLocked(c)
	}
}

// Cancel asks the node to stop the job; the job ends when the node confirms
// with its exit message, or after a grace period if it never does.
func (j *job) Cancel() error {
	s := j.s
	s.mu.Lock()
	if j.ended {
		s.mu.Unlock()
		return nil
	}
	if j.ns == nil {
		j.placeErr = ErrJobCanceled
		s.finishLocked(j, core.JobCanceled, failedExit(reasonCancelled, ErrJobCanceled.Error()))
		s.mu.Unlock()
		s.saveJobWait(j)
		s.kick()
		return nil
	}
	first := !j.cancelReq
	j.cancelReq = true
	started := j.started
	s.mu.Unlock()
	if first {
		// A helper that never answers, or never comes back, must not
		// leave the job open forever.
		time.AfterFunc(s.cancelGrace, func() {
			s.end(j, core.JobCanceled, failedExit(reasonCancelled, "canceled; the node did not confirm that the job stopped"))
		})
	}
	if !started {
		return nil // Run sends the cancel right after job.start
	}
	return j.sendCancel()
}

// sendCancel does nothing while the node is away: the cancel is repeated
// when the node reconnects with the job, and a job this side has given up by
// then is canceled there as unknown.
func (j *job) sendCancel() error {
	j.s.mu.Lock()
	var c *conn
	if j.ns != nil {
		c = j.ns.conn
	}
	j.s.mu.Unlock()
	if c == nil {
		return nil
	}
	return c.send(proto.MsgJobCancel, j.id, nil)
}

// Wait blocks until the job ends. The error is only about ctx: a job that
// could not run or was lost reports that in JobExit.Error and Reason.
func (j *job) Wait(ctx context.Context) (proto.JobExit, error) {
	select {
	case <-j.done:
		return j.exit, nil
	case <-ctx.Done():
		return proto.JobExit{}, ctx.Err()
	case <-j.s.bg.Done():
		// Closed: every job that ended has its exit by now. What is left
		// is a detached job kept for the next process (Service.Close).
		select {
		case <-j.done:
			return j.exit, nil
		default:
			return proto.JobExit{}, errors.New("the control plane is shutting down; the job keeps running on its node")
		}
	}
}

// --------------------------------------------------- losing and re-attaching

// noDeadline as the duration of loseLocked: wait for the node however long
// it takes.
const noDeadline time.Duration = -1

// loseLocked puts a started job into "node lost, waiting to reconnect" for at
// most d. A job that already waits keeps its earlier deadline. It reports
// whether the job was not waiting before.
func (s *Service) loseLocked(j *job, d time.Duration, why string) bool {
	now := s.now()
	var until time.Time // zero: no deadline
	if d != noDeadline {
		until = now.Add(d)
	}
	newly := !j.lost
	if !newly && !j.lostUntil.IsZero() && (until.IsZero() || j.lostUntil.Before(until)) {
		until = j.lostUntil
	}
	j.lost = true
	j.rec.Detail = detailLost
	j.lostUntil = until
	j.lostWhy = why
	j.lostGen++
	gen := j.lostGen
	if j.lostTimer != nil {
		j.lostTimer.Stop()
		j.lostTimer = nil
	}
	if !until.IsZero() {
		j.lostTimer = time.AfterFunc(until.Sub(now), func() { s.expireLost(j, gen) })
	}
	return newly
}

// expireLost ends the wait of a job for its node.
//
// Normally the job fails with reason "node_lost". One case is different: the
// node reconnected with a hello that does not list the job, the settle
// window passed without a word about it, and no message about the job has
// ever arrived since job.start was written. Then job.start went down with
// the old connection (a write into a socket whose peer is already gone
// succeeds) and the helper never had the job: it goes back to the queue like
// any other start that did not get through, and may run on the same node,
// since the helper holds nothing under its ID. A job the node has confirmed
// is never started a second time.
func (s *Service) expireLost(j *job, gen int) {
	j.omu.Lock()
	s.mu.Lock()
	if j.ended || !j.lost || j.lostGen != gen {
		s.mu.Unlock()
		j.omu.Unlock()
		return
	}
	if ns := j.ns; ns != nil && j.unlisted && !j.confirmed && !j.cancelReq && j.attempts < max(s.StartAttempts, 1) {
		cause := fmt.Errorf("node %q reconnected without the job and never confirmed that it got it", ns.node.Name)
		changed := s.requeueLocked(j, false)
		s.mu.Unlock()
		s.requeued(j, ns, cause, changed) // releases j.omu
		go func() { _ = s.startLoop(context.Background(), j) }()
		return
	}
	ok := s.finishLocked(j, core.JobFailed, failedExit(reasonNodeLost, j.lostWhy))
	s.mu.Unlock()
	j.omu.Unlock()
	if ok {
		s.saveJob(j)
		s.kick()
	}
}

// reattachLocked ends the waiting. running is set when the helper listed the
// job as still running in its hello.
func (s *Service) reattachLocked(j *job, running bool) bool {
	if !j.lost || j.ended {
		return false
	}
	j.lost = false
	j.unlisted = false
	j.rec.Detail = ""
	j.lostGen++
	if j.lostTimer != nil {
		j.lostTimer.Stop()
		j.lostTimer = nil
	}
	if running {
		j.rec.State = core.JobRunning
	}
	if len(j.pendIn) > 0 || j.pendResize != nil {
		// Not here: the caller holds Service.mu and may be a read loop.
		go j.flushInput()
	}
	return true
}

// ---------------------------------------------------------- msgQueue

// msgQueue carries a job's messages from the node's read loop to whoever
// drains JobHandle.Output. It is bounded by the bytes of output it holds.
//
// Everything is also in the job's stored log (joblog.go), so what a slow
// consumer loses here can be read again with Nodes.Output. The protocol has
// no flow control for job output, so a full queue is handled in two steps:
// the read loop first waits briefly, which lets TCP push back on the node,
// and if the consumer still has not caught up the oldest messages are dropped
// and replaced by a marker. After one timed-out wait the queue stops waiting
// until the consumer reads again, so an unread job cannot slow its node down.
//
// State messages count with a small size of their own (stateSize) and are
// dropped with the output around them: a node that sends state updates
// without end to a handle nobody reads would otherwise grow the queue
// without bound. Only the exit is put with size zero and never dropped.
type msgQueue struct {
	out chan core.JobMessage

	limit        int
	abandonAfter time.Duration

	mu       sync.Mutex
	items    []queued
	bytes    int
	dropped  int // bytes dropped and not yet announced
	overflow bool
	closed   bool

	wake     chan struct{} // items or close, for the pump
	space    chan struct{} // room was made, for put
	closedCh chan struct{}
}

type queued struct {
	m    core.JobMessage
	size int
}

func newMsgQueue(limit int, abandonAfter time.Duration) *msgQueue {
	return &msgQueue{
		out:          make(chan core.JobMessage, 16),
		limit:        limit,
		abandonAfter: abandonAfter,
		wake:         make(chan struct{}, 1),
		space:        make(chan struct{}, 1),
		closedCh:     make(chan struct{}),
	}
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// stateSize is what a state message from a node counts for in a msgQueue.
func stateSize(u proto.JobStateUpdate) int { return 64 + len(u.Phase) + len(u.Detail) }

// put appends a message. size is the number of bytes it counts for; zero
// for messages that must never be dropped. It blocks for at most wait.
func (q *msgQueue) put(m core.JobMessage, size int, wait time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	full := func() bool { return size > 0 && len(q.items) > 0 && q.bytes+size > q.limit }
	if full() && !q.overflow && wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
	waiting:
		for full() && !q.closed {
			q.mu.Unlock()
			select {
			case <-q.space:
				q.mu.Lock()
			case <-timer.C:
				q.mu.Lock()
				break waiting
			}
		}
		if q.closed {
			return
		}
	}
	if full() {
		q.overflow = true
		kept := q.items[:0]
		for _, it := range q.items {
			if it.size > 0 && q.bytes+size > q.limit {
				q.bytes -= it.size
				q.dropped += it.size
				continue
			}
			kept = append(kept, it)
		}
		clear(q.items[len(kept):])
		q.items = kept
	}
	q.items = append(q.items, queued{m, size})
	q.bytes += size
	signal(q.wake)
}

func (q *msgQueue) close() {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		close(q.closedCh)
	}
	q.mu.Unlock()
	signal(q.wake)
}

// abort closes the queue and throws away what it holds.
func (q *msgQueue) abort() {
	q.mu.Lock()
	q.items, q.bytes, q.dropped = nil, 0, 0
	if !q.closed {
		q.closed = true
		close(q.closedCh)
	}
	q.mu.Unlock()
	signal(q.wake)
}

func (q *msgQueue) pop() (m core.JobMessage, ok bool) {
	for {
		q.mu.Lock()
		if q.dropped > 0 {
			n := q.dropped
			q.dropped = 0
			q.mu.Unlock()
			return noteMessage("%d bytes of job output were dropped here because the output was not read fast enough; the stored output of the job has them", n), true
		}
		if len(q.items) > 0 {
			it := q.items[0]
			q.items[0] = queued{}
			q.items = q.items[1:]
			q.bytes -= it.size
			q.overflow = false
			q.mu.Unlock()
			signal(q.space)
			return it.m, true
		}
		closed := q.closed
		q.mu.Unlock()
		if closed {
			return m, false
		}
		<-q.wake
	}
}

// pump feeds the output channel and closes it after the last message.
func (q *msgQueue) pump() {
	defer close(q.out)
	for {
		m, ok := q.pop()
		if !ok {
			return
		}
		select {
		case q.out <- m:
			continue
		case <-q.closedCh:
		}
		// The job has ended. A handle nobody drains (a detached job whose
		// caller left) must not pin this goroutine and its buffer forever,
		// so the remaining messages are given up after a while.
		t := time.NewTimer(q.abandonAfter)
		select {
		case q.out <- m:
			t.Stop()
		case <-t.C:
			return
		}
	}
}
