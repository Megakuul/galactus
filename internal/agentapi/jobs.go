package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// maxJobs bounds how many jobs a session remembers beyond what the scheduler
// stores; the oldest finished ones are forgotten first.
const maxJobs = 64

// resizer is implemented by job handles of TTY jobs. It is optional: a
// scheduler without it runs the job at the default terminal size.
type resizer interface {
	Resize(cols, rows int) error
}

// jobEntry is a job started through this session's socket while its stream
// is, or was, attached. Output and final state live in the scheduler.
type jobEntry struct {
	id       string
	nodeName string
	detached bool

	mu          sync.Mutex
	job         core.Job
	handle      core.JobHandle
	canceled    bool
	cancelRun   context.CancelFunc // aborts placement while queued
	cols, rows  int                // last size the client reported
	test        *core.TestRun      // what it is as a run of tests, nil if it is none (tests.go)
	content     chan struct{}      // closed once the client said what content it got
	contentSaid bool
	notes       []string // what is to be said of its end
}

func (j *jobEntry) info() wire.JobInfo {
	j.mu.Lock()
	defer j.mu.Unlock()
	return wire.JobInfo{Job: j.job, NodeName: j.nodeName, Detached: j.detached}
}

func (j *jobEntry) setState(st core.JobState) {
	j.mu.Lock()
	j.job.State = st
	j.mu.Unlock()
}

func (j *jobEntry) cancel() {
	j.mu.Lock()
	j.canceled = true
	h, stop := j.handle, j.cancelRun
	j.mu.Unlock()
	if stop != nil {
		stop()
	}
	if h != nil {
		if err := h.Cancel(); err != nil {
			slog.Warn("agentapi: cancel job", "job", j.id, "err", err)
		}
	}
}

// resize remembers the size and applies it if the job is placed. It reports
// false when the handle cannot be resized.
func (j *jobEntry) resize(cols, rows int) bool {
	if cols <= 0 || rows <= 0 {
		return true
	}
	j.mu.Lock()
	j.cols, j.rows = cols, rows
	h := j.handle
	j.mu.Unlock()
	if h == nil {
		return true
	}
	rz, ok := h.(resizer)
	if !ok {
		return false
	}
	if err := rz.Resize(cols, rows); err != nil {
		slog.Debug("agentapi: resize", "job", j.id, "err", err)
	}
	return true
}

func (j *jobEntry) finished() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return isFinal(j.job.State)
}

func (ss *session) addJob(j *jobEntry) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	ss.jobs[j.id] = j
	ss.order = append(ss.order, j.id)
	for len(ss.order) > maxJobs {
		i := slices.IndexFunc(ss.order, func(id string) bool { return ss.jobs[id].finished() })
		if i < 0 {
			break
		}
		delete(ss.jobs, ss.order[i])
		ss.order = slices.Delete(ss.order, i, i+1)
	}
}

func (ss *session) job(id string) *jobEntry {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.jobs[id]
}

// ---------------------------------------------------------------- run

func (ss *session) handleRun(w http.ResponseWriter, r *http.Request) {
	var req wire.RunRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if len(req.Argv) == 0 || req.Argv[0] == "" {
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, "no command given")
		return
	}
	subdir, err := ss.resolveSubdir(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, err.Error())
		return
	}
	switch req.Toolchain {
	case proto.ToolchainAuto, proto.ToolchainNix, proto.ToolchainNone:
	default:
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, fmt.Sprintf("unknown toolchain %q", req.Toolchain))
		return
	}
	if req.TTY && req.Detach {
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, "a detached job cannot have a terminal (-t and --detach exclude each other)")
		return
	}
	sc, done, ok := ss.upgrade(w, r)
	if !ok {
		return
	}
	defer done()

	jr := core.JobRequest{
		ProjectID:  ss.s.ProjectID,
		SessionID:  ss.s.ID,
		Dir:        ss.dir,
		Subdir:     subdir,
		Argv:       req.Argv,
		Env:        req.Env,
		Needs:      req.Needs,
		Toolchain:  req.Toolchain,
		Unprepared: req.Unprepared,
		TimeoutSec: req.TimeoutSec,
		TTY:        req.TTY,
		Detach:     req.Detach,
	}
	if req.TTY && req.Cols > 0 && req.Rows > 0 {
		jr.TTYCols, jr.TTYRows = req.Cols, req.Rows
	}
	ss.runJob(sc, jr, req)
}

// resolveSubdir maps the CLI's directory to a path relative to the session's
// working tree and refuses anything outside it.
func (ss *session) resolveSubdir(req wire.RunRequest) (string, error) {
	base := ""
	if req.Cwd != "" {
		if rel, err := filepath.Rel(ss.dir, filepath.Clean(req.Cwd)); err == nil && filepath.IsLocal(rel) {
			base = filepath.ToSlash(rel)
		} else {
			base = filepath.ToSlash(req.GitRel)
		}
	}
	sub := filepath.ToSlash(req.Subdir)
	if strings.HasPrefix(sub, "/") {
		return "", fmt.Errorf("directory %q must be relative to the working directory", req.Subdir)
	}
	p := path.Clean(path.Join(base, sub))
	if p == "." {
		return "", nil
	}
	if !filepath.IsLocal(filepath.FromSlash(p)) {
		return "", fmt.Errorf("directory %q is outside the project working tree; jobs can only run inside it", p)
	}
	return p, nil
}

// queueExplanation is what a queued job waits for. The scheduler's own
// remark (core.Job.Detail) wins when it has one; otherwise it is derived
// from the node list.
func (ss *session) queueExplanation(jr core.JobRequest, since time.Time) string {
	ctx, cancel := context.WithTimeout(ss.ctx, 5*time.Second)
	defer cancel()
	if d := ss.schedulerDetail(ctx, jr, since); d != "" {
		return d
	}
	nodes, err := ss.nodes().List(ctx)
	if err != nil {
		return "waiting for a machine with free capacity"
	}
	return queueDetail(nodes, jr.Needs, time.Now())
}

// downChoice is downChoice with the machines as they are now.
func (ss *session) downChoice(jr core.JobRequest) string {
	ctx, cancel := context.WithTimeout(ss.ctx, 5*time.Second)
	defer cancel()
	nodes, err := ss.nodes().List(ctx)
	if err != nil {
		return ""
	}
	return downChoice(nodes, jr.Needs, time.Now())
}

// schedulerDetail finds the record the scheduler keeps of a job that Run
// has not handed back yet: Run blocks while the job is queued, so its ID is
// not known here. A queued job of this session with the same command,
// created since the request, that no stream of this socket owns, is it; if
// several match, none is used.
func (ss *session) schedulerDetail(ctx context.Context, jr core.JobRequest, since time.Time) string {
	jobs, err := ss.srv.deps.Nodes.Jobs(ctx, ss.s.ID)
	if err != nil {
		return ""
	}
	detail, n := "", 0
	for _, j := range jobs {
		if j.State != core.JobQueued || j.CreatedAt.Before(since.Add(-time.Second)) || !slices.Equal(j.Argv, jr.Argv) || ss.job(j.ID) != nil {
			continue
		}
		detail = j.Detail
		n++
	}
	if n != 1 {
		return ""
	}
	return detail
}

func (ss *session) runJob(sc *streamConn, jr core.JobRequest, req wire.RunRequest) {
	// Placement may wait in the queue. A detached job's placement must not
	// end with the request, but the client can still cancel it explicitly.
	parent := ss.ctx
	if jr.Detach {
		parent = context.WithoutCancel(ss.ctx)
	}
	runCtx, runCancel := context.WithCancel(parent)
	defer runCancel()

	entry := &jobEntry{detached: jr.Detach, cancelRun: runCancel, cols: req.Cols, rows: req.Rows, test: ss.testRun(jr, req.Tree, req.Tests)}

	// Control frames from the client. Stdin frames are only sent by the
	// client once it has seen FrameJob, so the handle is set by then.
	gone := make(chan struct{})
	var stdinUsed atomic.Bool
	go func() {
		defer close(gone)
		warned := false
		for {
			typ, p, err := wire.ReadFrame(sc.br)
			if err != nil {
				return
			}
			switch typ {
			case wire.FrameCancel:
				// At a shutdown the agent and its commands are told to stop,
				// which is not a wish about the job.
				if !ss.srv.stopping.Load() {
					entry.cancel()
				}
			case wire.FrameTree:
				ss.testContent(entry, string(p))
			case wire.FrameResize:
				var rz wire.Resize
				if json.Unmarshal(p, &rz) == nil && !entry.resize(rz.Cols, rz.Rows) && !warned {
					warned = true
					sc.sendJSON(wire.FrameState, proto.JobStateUpdate{Notice: true, Detail: "this machine's helper cannot resize the terminal; it keeps its size"})
				}
			case wire.FrameStdin, wire.FrameStdinEOF:
				entry.mu.Lock()
				h := entry.handle
				entry.mu.Unlock()
				if h == nil {
					continue
				}
				if len(p) > 0 {
					// What was typed or piped in is gone with the run that
					// read it: such a job is not run a second time.
					stdinUsed.Store(true)
				}
				if err := h.Stdin(p, typ == wire.FrameStdinEOF); err != nil {
					slog.Debug("agentapi: stdin", "job", entry.id, "err", err)
				}
			}
		}
	}()
	go func() {
		<-gone
		if !jr.Detach && !entry.finished() && !ss.srv.stopping.Load() {
			entry.cancel()
		}
	}()

	// A job whose machine went away for good (switched off, crashed, off the
	// network for longer than the scheduler waits) runs again from the start:
	// as a new job, on whichever machine fits now, the same one included once
	// it is back. A job killed at its memory limit runs again with more memory,
	// if a machine may give it more, and so does one that was ended to keep its
	// machine from running out of memory. Not when the run cannot be repeated faithfully: someone is
	// at its terminal, it was fed input, or the client asked for one run.
	reruns := ss.srv.jobReruns
	if req.NoRerun || jr.TTY || jr.Detach {
		reruns = 0
	}
	// A machine asked for by name stays the one meant when it is renamed
	// while the job runs: the next run then asks for it by its ID.
	pin := ""
	if jr.Needs.Node != "" {
		if n, err := ss.nodes().Get(ss.ctx, jr.Needs.Node); err == nil {
			pin = n.ID
		}
	}
	if !req.NoHints {
		if hint := ss.betterMachine(jr); hint != "" {
			sc.sendJSON(wire.FrameState, proto.JobStateUpdate{Notice: true, Detail: hint})
		}
	}
	if entry.test != nil && !req.NoHints {
		if hint := ss.srv.deps.Tests.Before(ss.ctx, ss.s.ProjectID, *entry.test, jr.Needs.OS); hint != "" {
			sc.sendJSON(wire.FrameState, proto.JobStateUpdate{Notice: true, Detail: hint})
		}
	}
	var exit *proto.JobExit
	for attempt := 1; ; attempt++ {
		var ok bool
		exit, ok = ss.runAttempt(runCtx, runCancel, sc, gone, entry, jr, req)
		if !ok {
			return
		}
		entry.mu.Lock()
		canceled := entry.canceled
		entry.mu.Unlock()
		if canceled || attempt > reruns || stdinUsed.Load() || runCtx.Err() != nil {
			break
		}
		if pin != "" {
			if n, err := ss.nodes().Get(ss.ctx, jr.Needs.Node); err != nil || n.ID != pin {
				jr.Needs.Node = pin
			}
		}
		why := ss.runAgain(&jr.Needs, exit)
		if why == "" {
			break
		}
		select {
		case <-gone:
			// Nobody is left to read the second run.
		default:
			sc.sendJSON(wire.FrameState, proto.JobStateUpdate{Phase: wire.PhaseQueued, Notice: true,
				Detail: fmt.Sprintf("%s %s; running it again from the start, attempt %d of %d", entry.id, why, attempt+1, reruns+1)})
			entry.mu.Lock()
			entry.handle = nil
			entry.mu.Unlock()
			continue
		}
		break
	}

	entry.end(exit)
	sc.sendJSON(wire.FrameExit, exit)
}

// end records how the job ended, as the scheduler decides: a canceled job is
// canceled even when its exit carries an error (a cancel the node never
// confirmed has one).
func (j *jobEntry) end(exit *proto.JobExit) {
	j.mu.Lock()
	defer j.mu.Unlock()
	switch {
	case j.canceled:
		j.job.State = core.JobCanceled
	case exit.Error != "":
		j.job.State = core.JobFailed
	default:
		j.job.State = core.JobDone
	}
	j.job.Exit = exit
	j.job.EndedAt = time.Now()
}

// runAgain says why a job that ended is worth another run from the start, ""
// if it is not, and raises what it needs.
func (ss *session) runAgain(needs *core.JobNeeds, exit *proto.JobExit) string {
	switch exit.Reason {
	case core.JobReasonNodeLost:
		return fmt.Sprintf("lost its machine (%s)", exit.Error)
	case core.JobReasonOOM:
		nodes, err := ss.nodes().List(ss.ctx)
		if err != nil {
			slog.Warn("agentapi: no rerun with more memory, listing nodes failed", "session", ss.s.ID, "err", err)
			return ""
		}
		if more := moreMemory(nodes, *needs, exit.PeakMemoryBytes, time.Now()); more > 0 {
			needs.MemoryBytes = more
			return fmt.Sprintf("ran out of memory at %s and gets %s now", wire.FormatBytes(exit.PeakMemoryBytes), wire.FormatBytes(more))
		}
	case core.JobReasonLowMemory:
		nodes, err := ss.nodes().List(ss.ctx)
		if err != nil {
			slog.Warn("agentapi: no rerun after a machine ran short of memory, listing nodes failed", "session", ss.s.ID, "err", err)
			return ""
		}
		// Half more than it held, so that it lands where there is room for it
		// to grow.
		held := exit.PeakMemoryBytes
		needs.MemoryBytes = max(needs.MemoryBytes, min(held+held/2, mostMemory(nodes, *needs, time.Now())))
		return fmt.Sprintf("was ended because its machine ran short of memory while it held %s", wire.FormatBytes(held))
	}
	return ""
}

// runAttempt places the job once and relays it to the client until it ends.
// ok is false when the client has already been told how the request ended
// (the job could not be placed).
func (ss *session) runAttempt(runCtx context.Context, runCancel context.CancelFunc, sc *streamConn, gone <-chan struct{}, entry *jobEntry, jr core.JobRequest, req wire.RunRequest) (exit *proto.JobExit, ok bool) {
	// While the scheduler holds the job, say what it waits for: an agent
	// that only sees silence cannot tell a busy machine from one that is
	// switched off for the night.
	stopQueue := make(chan struct{})
	queueDone := make(chan struct{})
	queuedAt := time.Now()
	gaveUp := "" // why the wait was given up; read after queueDone
	go func() {
		defer close(queueDone)
		var downSince time.Time
		t := time.NewTimer(ss.srv.queuedAfter)
		defer t.Stop()
		var last string
		var lastSent time.Time
		for {
			select {
			case <-stopQueue:
				return
			case <-t.C:
			}
			detail := ss.queueExplanation(jr, queuedAt)
			down := ""
			if req.QueueTimeoutMS == 0 {
				down = ss.downChoice(jr)
			}
			select {
			case <-stopQueue:
				return
			default:
			}
			switch {
			case down == "":
				downSince = time.Time{}
			case downSince.IsZero():
				downSince = time.Now()
			}
			// Nobody may be there to switch the machine on, and the agent
			// would wait with everything else it has to do.
			if down != "" && time.Since(downSince) >= ss.srv.downPatience {
				gaveUp = down
				runCancel()
				return
			}
			if detail != last || time.Since(lastSent) >= ss.srv.queueRepeat {
				text := detail
				if !lastSent.IsZero() {
					text = "still queued after " + ago(time.Since(queuedAt)) + ": " + detail
				}
				sc.sendJSON(wire.FrameState, proto.JobStateUpdate{Phase: wire.PhaseQueued, Detail: text})
				last, lastSent = detail, time.Now()
			}
			t.Reset(ss.srv.queueRefresh)
		}
	}()
	var timedOut atomic.Bool
	var giveUp *time.Timer
	if req.QueueTimeoutMS > 0 {
		giveUp = time.AfterFunc(time.Duration(req.QueueTimeoutMS)*time.Millisecond, func() {
			timedOut.Store(true)
			runCancel()
		})
	}
	h, err := ss.srv.deps.Nodes.Run(runCtx, jr)
	if giveUp != nil {
		giveUp.Stop()
	}
	close(stopQueue)
	<-queueDone
	if err != nil {
		if gaveUp != "" && errors.Is(err, context.Canceled) {
			sc.sendJSON(wire.FrameError, wire.Error{
				Code:         wire.CodeNoCapacity,
				QueueTimeout: true,
				Message:      fmt.Sprintf("%s. If the job really needs a machine that is down, --queue-timeout says how long to wait for it", gaveUp),
			})
			return nil, false
		}
		if timedOut.Load() && errors.Is(err, context.Canceled) {
			sc.sendJSON(wire.FrameError, wire.Error{
				Code:         wire.CodeNoCapacity,
				QueueTimeout: true,
				Message:      fmt.Sprintf("no machine became free within %s: %s", time.Duration(req.QueueTimeoutMS)*time.Millisecond, ss.queueExplanation(jr, queuedAt)),
			})
			return nil, false
		}
		sc.sendJSON(wire.FrameError, ss.runError(jr.Needs, err))
		return nil, false
	}

	job := h.Job()
	nodeName := job.NodeID
	unprepared := ""
	var node core.Node
	if n, err := ss.nodes().Get(ss.ctx, job.NodeID); err == nil {
		node = n
		if n.Name != "" {
			nodeName = n.Name
		}
		if p := platform(n); slices.Contains(jr.Unprepared, p) {
			unprepared = fmt.Sprintf("%s is %s, which the project's toolchain is not declared for: if the command fails for that reason, add the platform (galactus nodes says how) or ask for another with --os", nodeName, p)
		}
	}
	entry.mu.Lock()
	entry.id = job.ID
	entry.job = job
	entry.nodeName = nodeName
	entry.handle = h
	cancelNow := entry.canceled
	cols, rows := entry.cols, entry.rows
	entry.mu.Unlock()
	if cancelNow {
		_ = h.Cancel()
	}
	ss.addJob(entry)
	if entry.test != nil {
		ss.testBegan(entry, *entry.test, node)
	}
	// Close may have run between Run returning and addJob; it would then
	// have missed this job.
	ss.mu.Lock()
	closed := ss.closed
	ss.mu.Unlock()
	if closed && !jr.Detach && !ss.srv.stopping.Load() {
		entry.cancel()
	}

	sc.sendJSON(wire.FrameJob, entry.info())
	if jr.TTY {
		// The size went with the request (TTYCols/TTYRows). It is applied
		// once more through the handle: the client's terminal may have
		// changed size while the job was queued, and the latest size is the
		// one this side knows.
		if rz, ok := h.(resizer); !ok {
			if cols > 0 {
				sc.sendJSON(wire.FrameState, proto.JobStateUpdate{Notice: true, Detail: "this machine's helper cannot resize the terminal; it runs at the default size"})
			}
		} else if cols > 0 && rows > 0 {
			if err := rz.Resize(cols, rows); err != nil {
				slog.Debug("agentapi: resize", "job", job.ID, "err", err)
			}
		}
	}

	if unprepared != "" {
		sc.sendJSON(wire.FrameState, proto.JobStateUpdate{Notice: true, Detail: unprepared})
	}

	var tail []byte
	started := false
	for msg := range h.Output() {
		switch {
		case msg.State != nil:
			if !msg.State.Notice {
				entry.setState(phaseState(msg.State.Phase))
				started = started || msg.State.Phase == proto.PhaseRunning
			}
			sc.sendJSON(wire.FrameState, msg.State)
		case msg.Output != nil:
			stream := wire.FrameStdout
			if msg.Output.Stream == "stderr" {
				stream = wire.FrameStderr
			}
			sc.send(stream, msg.Output.Data)
			if entry.test != nil {
				tail = keepTail(tail, msg.Output.Data)
			}
		case msg.Exit != nil:
			e := *msg.Exit
			exit = &e
		}
	}
	if exit == nil {
		// Output closed without an exit message; ask the handle.
		e, err := h.Wait(context.WithoutCancel(ss.ctx))
		if err != nil {
			e = proto.JobExit{ExitCode: -1, Error: err.Error()}
		}
		exit = &e
	}
	if entry.test != nil {
		if started && entry.test.Tree != "" {
			entry.awaitContent(gone)
		}
		for _, note := range ss.testEnded(entry, *exit, tail) {
			sc.sendJSON(wire.FrameState, proto.JobStateUpdate{Notice: true, Detail: note})
		}
	}
	return exit, true
}

func phaseState(p proto.JobPhase) core.JobState {
	switch p {
	case proto.PhaseSyncing:
		return core.JobSyncing
	case proto.PhasePreparing:
		return core.JobPreparing
	case proto.PhaseRunning:
		return core.JobRunning
	}
	return core.JobQueued
}

// runError turns a placement error into what the agent is told. The
// scheduler's own account of which need excluded which machine is used when
// it gives one; the local derivation only covers errors that carry none.
func (ss *session) runError(needs core.JobNeeds, err error) wire.Error {
	var nc *core.NoCapacityError
	if errors.As(err, &nc) {
		we := wire.Error{Code: wire.CodeNoCapacity, Message: core.ErrNoCapacity.Error()}
		if nc.Needs != "" {
			we.Message += ": job needs " + nc.Needs
		}
		names := make([]string, 0, len(nc.Excluded))
		for n := range nc.Excluded {
			names = append(names, n)
		}
		slices.Sort(names)
		for _, n := range names {
			we.Excluded = append(we.Excluded, wire.Exclusion{Node: n, Reasons: nc.Excluded[n]})
		}
		if len(we.Excluded) == 0 {
			we.Excluded = []wire.Exclusion{{Node: "(none)", Reasons: []string{"no machines are enrolled; the user has to add one in the control panel"}}}
		}
		return we
	}
	if errors.Is(err, core.ErrNoCapacity) || errors.Is(err, core.ErrNotFound) {
		nodes, lerr := ss.nodes().List(ss.ctx)
		if lerr != nil {
			return wire.Error{Code: wire.CodeNoCapacity, Message: err.Error()}
		}
		return wire.Error{Code: wire.CodeNoCapacity, Message: err.Error(), Excluded: explain(nodes, needs, time.Now())}
	}
	if errors.Is(err, context.Canceled) {
		return wire.Error{Code: wire.CodeInternal, Message: "canceled before the job started"}
	}
	return wire.Error{Code: wire.CodeInternal, Message: "could not start the job: " + err.Error()}
}

// ---------------------------------------------------------------- jobs

// sessionJobs merges what the scheduler stores with the jobs whose stream
// this socket still knows, which are ahead of the store by a moment.
func (ss *session) sessionJobs(ctx context.Context) ([]wire.JobInfo, error) {
	remote, err := ss.srv.deps.Nodes.Jobs(ctx, ss.s.ID)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	if nodes, err := ss.nodes().List(ctx); err == nil {
		for _, n := range nodes {
			names[n.ID] = n.Name
		}
	}
	ss.mu.Lock()
	local := make([]*jobEntry, 0, len(ss.order))
	for _, id := range ss.order {
		local = append(local, ss.jobs[id])
	}
	ss.mu.Unlock()

	out := []wire.JobInfo{}
	index := map[string]int{}
	for _, j := range local {
		info := j.info()
		index[info.ID] = len(out)
		out = append(out, info)
	}
	for _, j := range remote {
		if !ss.lineage[j.SessionID] {
			continue
		}
		if i, ok := index[j.ID]; ok {
			// The scheduler's record wins once it is final or while ours is
			// not; ours wins in the moment between exit and the store.
			if isFinal(j.State) || !isFinal(out[i].State) {
				out[i].Job = j
			}
			out[i].Detached = out[i].Detached || j.Detach
			continue
		}
		name := names[j.NodeID]
		if name == "" {
			name = j.NodeID
		}
		out = append(out, wire.JobInfo{Job: j, NodeName: name, Detached: j.Detach})
	}
	slices.SortStableFunc(out, func(a, b wire.JobInfo) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out, nil
}

func isFinal(s core.JobState) bool {
	return s == core.JobDone || s == core.JobFailed || s == core.JobCanceled
}

func (ss *session) handleJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := ss.sessionJobs(r.Context())
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, jobs)
}

// ownJob returns a job of this session. Another session's job is reported
// as missing, not forbidden, so its existence does not leak.
func (ss *session) ownJob(w http.ResponseWriter, r *http.Request, id string) (core.Job, bool) {
	j, err := ss.srv.deps.Nodes.GetJob(r.Context(), id)
	if err == nil && ss.lineage[j.SessionID] {
		return j, true
	}
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		writeCoreErr(w, err)
		return core.Job{}, false
	}
	writeErr(w, http.StatusNotFound, wire.CodeNotFound, "no job "+id+" in this session (see galactus jobs)")
	return core.Job{}, false
}

func (ss *session) handleCancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if e := ss.job(id); e != nil {
		e.cancel()
		writeJSON(w, e.info())
		return
	}
	j, ok := ss.ownJob(w, r, id)
	if !ok {
		return
	}
	if err := ss.srv.deps.Nodes.CancelJob(r.Context(), id); err != nil {
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, wire.JobInfo{Job: j, Detached: j.Detach})
}

// handleLogs replays a job's stored output and, with follow, stays on it
// until the job ends. The output is the scheduler's, kept on disk, so it is
// there after a restart of the control plane too.
func (ss *session) handleLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !ss.readableJob(w, r, id) {
		return
	}
	follow := r.URL.Query().Get("follow") == "1"
	if follow {
		defer ss.enter()()
	}
	ctx := r.Context()
	ch, err := ss.srv.deps.Nodes.Output(ctx, id, follow)
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	send := func(typ byte, p []byte) error {
		for {
			n := min(len(p), wire.MaxFrame)
			if err := wire.WriteFrame(w, typ, p[:n]); err != nil {
				return err
			}
			p = p[n:]
			if len(p) == 0 {
				return nil
			}
		}
	}

	var exit *proto.JobExit
loop:
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-ch:
			if !ok {
				break loop
			}
			switch {
			case msg.Output != nil:
				stream := wire.FrameStdout
				if msg.Output.Stream == "stderr" {
					stream = wire.FrameStderr
				}
				if send(stream, msg.Output.Data) != nil {
					return
				}
				if follow && len(ch) == 0 {
					_ = rc.Flush()
				}
			case msg.Exit != nil:
				e := *msg.Exit
				exit = &e
			}
		}
	}
	if exit == nil {
		// A replay of a finished job may end without the exit message.
		if j, err := ss.srv.deps.Nodes.GetJob(ctx, id); err == nil && j.Exit != nil {
			exit = j.Exit
		}
	}
	if exit != nil {
		if e := ss.job(id); e != nil {
			e.mu.Lock()
			notes := e.notes
			e.mu.Unlock()
			for _, note := range notes {
				b, _ := json.Marshal(proto.JobStateUpdate{Notice: true, Detail: note})
				_ = send(wire.FrameState, b)
			}
		}
		b, _ := json.Marshal(exit)
		_ = send(wire.FrameExit, b)
	}
}
