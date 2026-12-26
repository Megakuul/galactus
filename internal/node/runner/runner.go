// Package runner executes jobs on a node and keeps them inside the limits the
// user grants.
//
// On Linux with a working rootless container runtime every job gets its own
// container; everywhere else it is a child process of the helper, running as
// the user in the workspace directory (decision D5). Either way the limits
// can change while jobs run: SetLimits re-divides the node budget among the
// running jobs and applies it without restarting anything.
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// Sink receives what a job produces. JobOutput may block: that is the
// back-pressure that keeps a chatty job from filling the helper's memory
// when the control plane reads slowly. JobExit is the last call for a job.
type Sink interface {
	JobState(jobID string, u proto.JobStateUpdate)
	JobOutput(jobID string, o proto.JobOutput)
	JobExit(jobID string, e proto.JobExit)
}

// SyncFunc brings the workspace tree at dir up to date and returns the
// slash-separated paths it manages (used to tell nix which files belong to
// the flake). A nil slice means "unknown".
type SyncFunc func(ctx context.Context, workspaceID, jobID, dir string) (files []string, err error)

type Config struct {
	// WorkRoot holds one directory per workspace: <id>/tree is the working
	// tree, <id>/home the persistent home and cache of containerised jobs.
	WorkRoot string
	// HelperPath is a binary that calls MaybeHelper, normally the running
	// executable.
	HelperPath string
	// Sync is called before every job. Nil runs jobs on the tree as it is.
	Sync SyncFunc
	// Mode forces "container" or "native"; empty picks containers when a
	// rootless runtime works.
	Mode string
	// Limiter forces how native jobs are limited on Linux: "cgroup"
	// (delegated cgroup), "scope" (systemd transient scope) or "soft".
	Limiter string
	// Runtime is the container runtime binary; empty tries podman, then
	// rootless docker, then the bubblewrap that comes with the helper.
	// "bubblewrap" takes that one at once.
	Runtime string
	// BundledRuntime is a podman that comes with the helper, used when the
	// machine has none of its own.
	BundledRuntime string
	// Image runs container jobs in an OCI image instead of a read-only view
	// of the host's own system directories.
	Image string
	// Network is passed to the runtime's --network; empty keeps its default
	// (a private network namespace with outbound access).
	Network string
	// Threads and MemoryBytes describe the machine; zero detects them.
	Threads     int
	MemoryBytes uint64
	// KillGrace is how long a cancelled job gets between the polite signal
	// and the kill. Default 5s.
	KillGrace time.Duration
	// SampleInterval is how often usage is read. Default 1s.
	SampleInterval time.Duration
	Logf           func(format string, args ...any)
	// Policy returns what the machine's owner allows beyond running jobs;
	// it is asked every time, so a change applies at once. Nil allows
	// nothing extra.
	Policy func() Policy
	// VirtualDisplay makes a display of its own for a job that asks for one;
	// note tells the job's user what takes long. It returns nil where the
	// machine makes none: the job then gets the real one, if it may.
	VirtualDisplay func(ctx context.Context, jobID string, note func(string)) (*JobDisplay, error)
	// IsolationChanged is called after SetIsolation changed the level. It
	// must not block.
	IsolationChanged func()
	// FreeMemory is how much memory the machine has available; nil asks the
	// system.
	FreeMemory func() (uint64, bool)
}

// JobDisplay is a display that exists for one job.
type JobDisplay struct {
	// Env makes programs use it and no other display.
	Env map[string]string
	// Mounts are the sockets an isolated job needs to see, at their paths.
	Mounts []string
	Close  func()
}

// Info describes how this runner executes jobs.
type Info struct {
	Isolation   string // IsolatedContainer, IsolatedSandbox or NotIsolated
	HardLimits  bool   // kernel-enforced CPU and memory limits
	EndsAtLimit bool   // without them: the helper itself ends a job above its memory limit
	ContainerRT string // e.g. "podman 5.4.0" or "bubblewrap 0.13.1" when Isolation is "container"
	Limiter     string // mechanism, for humans and logs
	Notes       []string
	// Level is the isolation level in force, and Refused why no job runs
	// with it here. Unavailable has the reason for each level that does not
	// work on this machine. Only Runner.Info sets these.
	Level       proto.Isolation
	Refused     string
	Unavailable map[proto.Isolation]string
}

type usage struct {
	cpuSeconds float64
	memCurrent uint64
	memPeak    uint64
	oomKills   uint64
}

// control is the handle on one running job's process tree.
type control interface {
	// started is called once the command runs.
	started(pid int)
	// setLimits applies cores and memory. memHigh is a reclaim threshold
	// (0 = none), memMax the hard limit (0 = none).
	setLimits(cores float64, memHigh, memMax uint64) error
	stats() (usage, bool)
	freeze(on bool) error
	// signal asks the whole tree to stop (kill=false) or kills it.
	signal(kill bool)
	// dial connects to a TCP port as the job sees it.
	dial(ctx context.Context, port int) (io.ReadWriteCloser, error)
	// close releases resources after the command has exited.
	close()
}

type launchSpec struct {
	jobID   string
	argv    []string
	env     map[string]string
	tree    string // workspace root on the host
	dir     string // working directory on the host
	home    string
	runDir  string // per-job scratch on the host
	lim     alloc
	tty     bool
	gpu     bool
	display bool
	kvm     bool
	// readOnly are extra host directories the job must be able to read.
	readOnly []string
	// sockets are of the job's own display, seen at the same path.
	sockets []string
	// note reports something to the job's owner.
	note func(string)
}

// launcher turns a launchSpec into a command and its control.
type launcher interface {
	info() Info
	prepare(ls launchSpec) (*exec.Cmd, control, error)
	// rusage reports whether the command's own rusage describes the job
	// (false when the command is only a client of the container runtime).
	rusage() bool
}

// The values of proto.JobExit.Reason.
const (
	ReasonTimeout     = "timeout"
	ReasonCancelled   = "cancelled"
	ReasonOOM         = "oom"
	ReasonShutdown    = "shutdown"
	ReasonStartFailed = "start_failed"
	// ReasonNodeLost: the helper stopped the job itself because the control
	// plane was unreachable for longer than the disconnect grace period.
	ReasonNodeLost = "node_lost"
	// ReasonLowMemory: the machine itself was about to run out of memory
	// (guard.go).
	ReasonLowMemory = "low_memory"
)

// stopped is the cancellation cause of a job that was ended from outside.
type stopped struct{ reason string }

func (s stopped) Error() string { return "the job was stopped: " + s.reason }

var errShutdown = errors.New("helper is shutting down")

// stopReason returns why the job's context ended, "" if it did not.
func stopReason(ctx context.Context) string {
	var s stopped
	if errors.As(context.Cause(ctx), &s) {
		return s.reason
	}
	return ""
}

type job struct {
	spec proto.JobSpec
	sink Sink
	ctx  context.Context
	stop context.CancelCauseFunc
	done chan struct{}

	stdinQ chan proto.JobInput
	limitQ chan limitReq

	mu         sync.Mutex
	running    bool
	ctl        control
	hardLimits bool   // going above the memory limit ends this job
	squeezed   bool   // and the kernel can make it give memory back before
	target     alloc  // what the job should have
	appliedMax uint64 // hard memory limit currently in force
	memPending bool   // hard limit deferred because usage is above target
	frozen     bool
	resize     func(cols, rows int) error // nil without a terminal
	last       usage
	lastAt     time.Time
	cores      float64 // recent CPU use
	phase      proto.JobPhase
	since      time.Time // when the command was started
	held       uint64    // what it kept from the machine when the guard ended it
}

type Runner struct {
	cfg       Config
	launchers *launchers
	nix       string   // resolved nix binary, empty if none
	notes     []string // remarks beyond the launcher's, for Info
	storeNote string   // one more, where jobs are isolated

	mu     sync.Mutex
	jobs   map[string]*job
	limits proto.Limits
	asked  proto.Isolation // by the control plane; see SetIsolation
	resume chan struct{}   // closed while not paused
	closed bool

	// applyMu serialises everything that changes limits of running jobs,
	// so two rebalances cannot interleave their writes.
	applyMu sync.Mutex
	wsLocks sync.Map // workspace ID -> *sync.Mutex
	// pkgToolchain is the package-manager toolchain fallback; nil where
	// the platform has none.
	pkgToolchain *pkgToolchain

	stopSampler chan struct{}
	wg          sync.WaitGroup
}

// New detects how jobs can run on this machine. It fails only when the
// configuration asks for something the machine cannot do.
func New(cfg Config) (*Runner, error) {
	if cfg.WorkRoot == "" {
		return nil, errors.New("runner: WorkRoot is required")
	}
	abs, err := filepath.Abs(cfg.WorkRoot)
	if err != nil {
		return nil, err
	}
	cfg.WorkRoot = abs
	if err := os.MkdirAll(cfg.WorkRoot, 0o700); err != nil {
		return nil, err
	}
	if cfg.HelperPath == "" {
		cfg.HelperPath, _ = os.Executable()
	}
	if cfg.Threads <= 0 {
		cfg.Threads = runtime.NumCPU()
	}
	if cfg.MemoryBytes == 0 {
		cfg.MemoryBytes = systemMemory()
	}
	if cfg.FreeMemory == nil {
		cfg.FreeMemory = availableMemory
	}
	if cfg.KillGrace <= 0 {
		cfg.KillGrace = 5 * time.Second
	}
	if cfg.SampleInterval <= 0 {
		cfg.SampleInterval = time.Second
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	l, err := detectLaunchers(&cfg)
	if err != nil {
		return nil, err
	}
	r := &Runner{
		cfg:         cfg,
		launchers:   l,
		jobs:        map[string]*job{},
		resume:      make(chan struct{}),
		stopSampler: make(chan struct{}),
	}
	close(r.resume)
	r.pkgToolchain = platformToolchain()
	if p, err := exec.LookPath("nix"); err == nil {
		// The resolved store path stays valid inside a container, where
		// the profile symlinks of the host are not mounted.
		if rp, err := filepath.EvalSymlinks(p); err == nil {
			p = rp
		}
		r.nix = p
		if n := nixTrustNote(p); n != "" && os.Getuid() != 0 {
			r.notes = append(r.notes, n)
		}
		if os.Getuid() != 0 {
			r.storeNote = singleUserNixNote("/nix")
		}
	}
	r.wg.Add(1)
	go r.sampler()
	return r, nil
}

// EndLeftovers ends what jobs of an earlier helper left running under workRoot.
// Only for the helper that is about to serve it, while it holds the lock on its
// state: for anybody else those are the running jobs of the helper.
func EndLeftovers(workRoot string, logf func(string, ...any)) { endLeftovers(workRoot, logf) }

var idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// WorkspaceDir is where the tree of a workspace lives on this node.
func (r *Runner) WorkspaceDir(workspaceID string) (string, error) {
	if !idRe.MatchString(workspaceID) || strings.Contains(workspaceID, "..") {
		return "", fmt.Errorf("invalid workspace id %q", workspaceID)
	}
	return filepath.Join(r.cfg.WorkRoot, workspaceID, "tree"), nil
}

// Start accepts a job. It returns an error only when the job cannot be
// accepted at all; everything later is reported through the sink.
func (r *Runner) Start(spec proto.JobSpec, sink Sink) error {
	if !idRe.MatchString(spec.JobID) {
		return fmt.Errorf("invalid job id %q", spec.JobID)
	}
	if len(spec.Argv) == 0 || spec.Argv[0] == "" {
		return errors.New("empty argv")
	}
	if _, err := r.WorkspaceDir(spec.WorkspaceID); err != nil {
		return err
	}
	if d := spec.Dir; d != "" {
		c := path.Clean(filepath.ToSlash(d))
		if path.IsAbs(c) || c == ".." || strings.HasPrefix(c, "../") || filepath.VolumeName(d) != "" {
			return fmt.Errorf("job dir %q leaves the workspace", d)
		}
	}
	// Before anything is fetched or written for the job.
	if _, err := r.choose(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	j := &job{spec: spec, sink: sink, ctx: ctx, stop: cancel, done: make(chan struct{}), stdinQ: make(chan proto.JobInput, 256), limitQ: make(chan limitReq, 1)}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		cancel(nil)
		return errShutdown
	}
	if _, dup := r.jobs[spec.JobID]; dup {
		r.mu.Unlock()
		cancel(nil)
		return fmt.Errorf("job %s is already running", spec.JobID)
	}
	r.jobs[spec.JobID] = j
	r.mu.Unlock()
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		exit := r.run(j)
		r.mu.Lock()
		delete(r.jobs, spec.JobID)
		r.mu.Unlock()
		cancel(nil)
		// The others inherit what this job no longer needs.
		r.rebalance(nil)
		sink.JobExit(spec.JobID, exit)
		close(j.done)
	}()
	return nil
}

// Stdin queues input for a job. It never blocks: a job that does not read
// must not stall the connection that carries everyone else's messages.
func (r *Runner) Stdin(jobID string, in proto.JobInput) error {
	r.mu.Lock()
	j := r.jobs[jobID]
	r.mu.Unlock()
	if j == nil {
		return fmt.Errorf("no job %s", jobID)
	}
	select {
	case j.stdinQ <- in:
		return nil
	default:
		return fmt.Errorf("job %s does not read its input: buffer full", jobID)
	}
}

// Cancel stops a job and everything it started.
func (r *Runner) Cancel(jobID string) { r.Stop(jobID, ReasonCancelled) }

// Stop ends a job and everything it started; reason is reported as its
// JobExit.Reason.
func (r *Runner) Stop(jobID, reason string) {
	r.mu.Lock()
	j := r.jobs[jobID]
	r.mu.Unlock()
	if j != nil {
		j.stop(stopped{reason})
	}
}

// Resize changes the terminal size of a TTY job (proto.MsgJobResize).
func (r *Runner) Resize(jobID string, cols, rows int) error {
	r.mu.Lock()
	j := r.jobs[jobID]
	r.mu.Unlock()
	if j == nil {
		return fmt.Errorf("no job %s", jobID)
	}
	if cols <= 0 || rows <= 0 || cols > 0xffff || rows > 0xffff {
		return fmt.Errorf("job %s: invalid terminal size %dx%d", jobID, cols, rows)
	}
	j.mu.Lock()
	resize := j.resize
	if resize == nil {
		// Not started yet: the terminal is created with this size.
		j.spec.TTYCols, j.spec.TTYRows = cols, rows
	}
	tty := j.spec.TTY
	j.mu.Unlock()
	if !tty {
		return fmt.Errorf("job %s has no terminal", jobID)
	}
	if resize == nil {
		return nil
	}
	return resize(cols, rows)
}

// Jobs lists the jobs the runner currently holds and whether each was
// started detached.
func (r *Runner) Jobs() map[string]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]bool, len(r.jobs))
	for id, j := range r.jobs {
		out[id] = j.spec.Detach
	}
	return out
}

// Wait blocks until the job has reported its exit, or returns at once if
// there is no such job.
func (r *Runner) Wait(jobID string) {
	r.mu.Lock()
	j := r.jobs[jobID]
	r.mu.Unlock()
	if j != nil {
		<-j.done
	}
}

// CloseIfIdle stops accepting jobs if there are none, and reports whether it
// did. Shutdown is still needed.
func (r *Runner) CloseIfIdle() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.jobs) > 0 {
		return false
	}
	r.closed = true
	return true
}

// Limits returns the limits last set by the control plane.
func (r *Runner) Limits() proto.Limits {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.limits
}

// SetLimits applies new node limits to all running jobs at once
// (requirement R7.3) and freezes or thaws them when Paused changes.
func (r *Runner) SetLimits(l proto.Limits) {
	r.mu.Lock()
	was := r.limits.Paused
	r.limits = l
	if l.Paused && !was {
		r.resume = make(chan struct{})
	} else if !l.Paused && was {
		close(r.resume)
	}
	r.mu.Unlock()
	r.rebalance(nil)
	if l.Paused != was {
		r.applyMu.Lock()
		for _, j := range r.runningJobs() {
			r.setFrozen(j, l.Paused)
		}
		r.applyMu.Unlock()
	}
}

func (r *Runner) setFrozen(j *job, on bool) {
	j.mu.Lock()
	ctl, was := j.ctl, j.frozen
	j.mu.Unlock()
	if ctl == nil || was == on {
		return
	}
	if err := ctl.freeze(on); err != nil {
		r.cfg.Logf("job %s: freeze=%v: %v", j.spec.JobID, on, err)
		j.note(fmt.Sprintf("could not %s the job: %v", map[bool]string{true: "freeze", false: "resume"}[on], err))
		return
	}
	j.mu.Lock()
	j.frozen = on
	j.mu.Unlock()
	if on {
		j.note("frozen: the node was paused by its user")
	} else {
		j.note("resumed")
	}
}

// note reports something about a running job without changing its phase.
func (j *job) note(detail string) {
	j.mu.Lock()
	phase := j.phase
	j.mu.Unlock()
	if phase == "" {
		phase = proto.PhaseRunning
	}
	j.sink.JobState(j.spec.JobID, proto.JobStateUpdate{Phase: phase, Detail: detail, Notice: true})
}

func (j *job) setPhase(p proto.JobPhase, detail string) {
	j.mu.Lock()
	j.phase = p
	j.mu.Unlock()
	j.sink.JobState(j.spec.JobID, proto.JobStateUpdate{Phase: p, Detail: detail})
}

func (r *Runner) runningJobs() []*job {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*job
	for _, j := range r.jobs {
		j.mu.Lock()
		if j.running {
			out = append(out, j)
		}
		j.mu.Unlock()
	}
	sort.Slice(out, func(a, b int) bool { return out[a].spec.JobID < out[b].spec.JobID })
	return out
}

// rebalance divides the node budget among the running jobs and applies the
// result. starting, if not nil, is a job about to launch: it takes part in
// the division and gets its share returned, so the others shrink before it
// starts rather than after.
func (r *Runner) rebalance(starting *job) alloc {
	r.applyMu.Lock()
	defer r.applyMu.Unlock()
	return r.rebalanceLocked(starting)
}

func (r *Runner) rebalanceLocked(starting *job) alloc {
	jobs := r.runningJobs()
	all := jobs
	if starting != nil {
		all = append(append([]*job{}, jobs...), starting)
	}
	reqs := make([]alloc, len(all))
	for i, j := range all {
		reqs[i] = alloc{cores: j.spec.Cores, mem: j.spec.MemoryBytes}
	}
	r.mu.Lock()
	b := r.ownerPolicy().clamp(budget(r.limits, r.cfg.Threads, r.cfg.MemoryBytes))
	r.mu.Unlock()
	allocs := allocate(b, reqs)
	for i, j := range jobs {
		r.applyLimit(j, allocs[i])
	}
	if starting != nil {
		return allocs[len(allocs)-1]
	}
	return alloc{}
}

// limitReq is one desired state of a job's limits.
type limitReq struct {
	cores        float64
	high, max    uint64
	okNote       string // reported once applied
	settlesLimit bool   // applying it ends a deferred memory reduction
}

// post hands the newest desired limits to the job's applier. Only the
// latest request matters, so an unapplied older one is dropped. Callers
// hold applyMu, which makes this the only sender.
func (j *job) post(req limitReq) {
	select {
	case <-j.limitQ:
	default:
	}
	j.limitQ <- req
}

// applier writes limits for one job, one request at a time. It runs apart
// from the callers because a write can take long: lowering memory.high
// makes the kernel reclaim on the spot, and with slow swap that is seconds
// during which new jobs and other limit changes must not wait.
func (r *Runner) applier(j *job, ctl control, exited <-chan struct{}) {
	for {
		var req limitReq
		select {
		case <-exited:
			return
		case req = <-j.limitQ:
		}
		if err := ctl.setLimits(req.cores, req.high, req.max); err != nil {
			select {
			case <-exited:
				return // the job ended under us; nothing to report
			default:
			}
			r.cfg.Logf("job %s: apply limits: %v", j.spec.JobID, err)
			j.note(fmt.Sprintf("could not apply new limits (%.2f cores, %s): %v", req.cores, human(req.max), err))
			continue
		}
		if req.settlesLimit {
			j.mu.Lock()
			j.memPending = false
			j.mu.Unlock()
		}
		if req.okNote != "" {
			j.note(req.okNote)
		}
	}
}

// applyLimit moves one running job to a new allocation.
//
// Lowering memory below what the job uses right now would make the kernel
// kill it on the spot. Instead the reclaim threshold (memory.high) is set to
// the new value, which squeezes and slows the job, the old hard limit stays,
// and the job's owner is told before anything is written. The sampler
// installs the hard limit once usage fits.
func (r *Runner) applyLimit(j *job, a alloc) {
	j.mu.Lock()
	ctl, hard, squeezed := j.ctl, j.hardLimits, j.squeezed
	prevTarget, prevMax, wasPending := j.target, j.appliedMax, j.memPending
	j.target = a
	j.mu.Unlock()
	if ctl == nil {
		return
	}
	if prevTarget == a && !wasPending {
		return
	}
	req := limitReq{cores: a.cores, max: a.mem}
	pending := false
	st, ok := ctl.stats()
	if ok && st.memCurrent > a.mem && hard {
		pending = true
		req.high = a.mem
		req.max = prevMax
		if req.max != 0 && req.max < a.mem {
			req.max = a.mem
		}
	}
	switch {
	case pending && !wasPending:
		if !squeezed {
			j.note(fmt.Sprintf("memory limit lowered to %s while the job uses %s: not ending it; the new limit is in force as soon as its usage fits", human(a.mem), human(st.memCurrent)))
			break
		}
		j.note(fmt.Sprintf("memory limit lowered to %s while the job uses %s: not killing it; it is being squeezed (memory.high) and slowed until its usage fits, then the hard limit follows", human(a.mem), human(st.memCurrent)))
	case pending:
		// Still above the target after another change; already reported.
	case prevTarget != a:
		req.okNote = fmt.Sprintf("limits now %.2f cores, %s", a.cores, human(a.mem))
	}
	j.mu.Lock()
	j.appliedMax, j.memPending = req.max, pending
	j.mu.Unlock()
	j.post(req)
}

func human(b uint64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%d MiB", b>>20)
	}
	return fmt.Sprintf("%d KiB", b>>10)
}

// sampler reads the usage of running jobs: for the load report, for peak
// figures of jobs whose accounting disappears with them, and to finish
// deferred memory limit changes. It also runs the guard over the machine's
// memory.
func (r *Runner) sampler() {
	defer r.wg.Done()
	t := time.NewTicker(r.cfg.SampleInterval)
	defer t.Stop()
	var g guard
	for {
		select {
		case <-r.stopSampler:
			return
		case <-t.C:
		}
		for _, j := range r.runningJobs() {
			r.sample(j)
		}
		g.check(r, time.Now())
	}
}

func (r *Runner) sample(j *job) {
	j.mu.Lock()
	ctl := j.ctl
	j.mu.Unlock()
	if ctl == nil {
		return
	}
	st, ok := ctl.stats()
	if !ok {
		return
	}
	now := time.Now()
	j.mu.Lock()
	if !j.lastAt.IsZero() && st.cpuSeconds >= j.last.cpuSeconds {
		if dt := now.Sub(j.lastAt).Seconds(); dt > 0 {
			j.cores = (st.cpuSeconds - j.last.cpuSeconds) / dt
		}
	}
	if st.memPeak < j.last.memPeak {
		st.memPeak = j.last.memPeak
	}
	if st.memPeak < st.memCurrent {
		st.memPeak = st.memCurrent
	}
	if st.cpuSeconds < j.last.cpuSeconds {
		st.cpuSeconds = j.last.cpuSeconds
	}
	j.last, j.lastAt = st, now
	pending, target := j.memPending, j.target
	j.mu.Unlock()

	if pending && st.memCurrent <= target.mem {
		r.applyMu.Lock()
		j.mu.Lock()
		still := j.memPending && j.target == target
		if still {
			j.appliedMax = target.mem
		}
		j.mu.Unlock()
		if still {
			j.post(limitReq{cores: target.cores, max: target.mem, settlesLimit: true,
				okNote: fmt.Sprintf("memory usage is back under %s; the hard limit is now in force", human(target.mem))})
		}
		r.applyMu.Unlock()
	}
}

// Usage reports what jobs use right now, for proto.Load.
func (r *Runner) Usage() (cores float64, mem uint64, running int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, j := range r.jobs {
		j.mu.Lock()
		if j.running {
			running++
			cores += j.cores
			mem += j.last.memCurrent
		}
		j.mu.Unlock()
	}
	return
}

// Dial opens a TCP connection to a port on the node's loopback interface,
// or inside the network namespace of the given job when it has its own.
func (r *Runner) Dial(ctx context.Context, jobID string, port int) (io.ReadWriteCloser, error) {
	if port <= 0 || port > 65535 {
		return nil, fmt.Errorf("invalid port %d", port)
	}
	if jobID == "" {
		// The node's own loopback: everything the machine serves to
		// itself. Only with its owner's consent.
		if !r.policy().AllowLocalTunnels {
			return nil, errLocalTunnels
		}
		return dialLocal(port)
	}
	r.mu.Lock()
	j := r.jobs[jobID]
	r.mu.Unlock()
	if j == nil {
		return nil, fmt.Errorf("no job %s", jobID)
	}
	j.mu.Lock()
	ctl := j.ctl
	j.mu.Unlock()
	if ctl == nil {
		return nil, fmt.Errorf("job %s has not started yet", jobID)
	}
	return ctl.dial(ctx, port)
}

// Shutdown kills every job and waits for them, up to the context.
func (r *Runner) Shutdown(ctx context.Context) {
	r.mu.Lock()
	r.closed = true
	jobs := make([]*job, 0, len(r.jobs))
	for _, j := range r.jobs {
		jobs = append(jobs, j)
	}
	r.mu.Unlock()
	for _, j := range jobs {
		j.stop(stopped{ReasonShutdown})
	}
	done := make(chan struct{})
	go func() {
		for _, j := range jobs {
			<-j.done
		}
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	select {
	case <-r.stopSampler:
	default:
		close(r.stopSampler)
	}
}

func failed(format string, args ...any) proto.JobExit {
	return proto.JobExit{ExitCode: -1, Error: fmt.Sprintf(format, args...), Reason: ReasonStartFailed}
}

// unstarted is the exit of a job that ended before its command ran: stopped
// from outside if its context says so, otherwise unable to start.
func (j *job) unstarted(format string, args ...any) proto.JobExit {
	switch reason := stopReason(j.ctx); reason {
	case "":
		return failed(format, args...)
	case ReasonTimeout:
		return proto.JobExit{ExitCode: 124, Reason: reason}
	default:
		return proto.JobExit{ExitCode: 130, Reason: reason}
	}
}

func (r *Runner) wsLock(id string) *sync.Mutex {
	m, _ := r.wsLocks.LoadOrStore(id, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// hold keeps a job from going on while the node is paused
// (proto.Limits.Paused) and reports it as queued meanwhile. It returns
// false when the job was stopped while waiting.
func (r *Runner) hold(j *job) bool {
	for {
		r.mu.Lock()
		resume := r.resume
		r.mu.Unlock()
		select {
		case <-resume:
			return j.ctx.Err() == nil
		default:
		}
		j.setPhase(proto.PhaseQueued, "the node is paused by its user")
		select {
		case <-resume:
		case <-j.ctx.Done():
			return false
		}
	}
}

// sinkWriter turns what a preparation step prints into output of the job.
type sinkWriter struct {
	j      *job
	stream string
}

func (w sinkWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		w.j.sink.JobOutput(w.j.spec.JobID, proto.JobOutput{Stream: w.stream, Data: append([]byte(nil), p...)})
	}
	return len(p), nil
}

// selfArgv resolves the reserved command name "galactus-node" to the helper
// itself. A job is just a command, and `galactus-node cat <file>` (or tar)
// is how build results travel back through the job's stdout on every
// platform, including those without cat.
func selfArgv(argv []string, helper string) []string {
	if len(argv) < 2 || argv[0] != "galactus-node" {
		return argv
	}
	sub, ok := map[string]string{"cat": helperCat, "tar": helperTar}[argv[1]]
	if !ok {
		return argv
	}
	return append([]string{helper, sub}, argv[2:]...)
}

// run takes a job from sync to exit.
func (r *Runner) run(j *job) proto.JobExit {
	spec := j.spec
	tree, _ := r.WorkspaceDir(spec.WorkspaceID)
	wsRoot := filepath.Dir(tree)
	home := filepath.Join(wsRoot, "home")
	runDir := filepath.Join(wsRoot, "run", spec.JobID)
	// Held for the whole job: the garbage collector, in this process or
	// in `galactus-node gc`, never removes a workspace that is in use.
	release, err := r.useWorkspace(spec.WorkspaceID)
	if err != nil {
		return failed("prepare workspace: %v", err)
	}
	defer release()
	for _, d := range []string{tree, home, filepath.Join(runDir, "tmp"), filepath.Join(runDir, "xdg")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return failed("prepare workspace: %v", err)
		}
	}
	defer removeAll(runDir)

	// A paused node starts nothing new, and that includes fetching: the
	// tree is synced when the job is about to run, not when it was queued.
	if !r.hold(j) {
		return j.unstarted("")
	}
	var files []string
	if r.cfg.Sync != nil {
		j.setPhase(proto.PhaseSyncing, "")
		// Two jobs of one workspace must not rewrite the tree at once.
		l := r.wsLock(spec.WorkspaceID)
		l.Lock()
		var err error
		files, err = r.cfg.Sync(j.ctx, spec.WorkspaceID, spec.JobID, tree)
		l.Unlock()
		if err != nil {
			return j.unstarted("workspace sync: %v", err)
		}
	}
	if !r.hold(j) {
		return j.unstarted("")
	}

	dir := filepath.Join(tree, filepath.FromSlash(spec.Dir))
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return failed("working directory %q does not exist in the workspace", spec.Dir)
	}
	// Asked again: the level may have been raised while the job was queued or
	// its tree was being fetched.
	how, err := r.choose()
	if err != nil {
		return failed("%v", err)
	}
	helper := r.helperFor(how)
	// Read again: a resize may have arrived while the job was waiting.
	j.mu.Lock()
	cols, rows := j.spec.TTYCols, j.spec.TTYRows
	j.mu.Unlock()
	if cols <= 0 {
		cols = 120
	}
	if rows <= 0 {
		rows = 40
	}
	ls := launchSpec{
		jobID: spec.JobID, argv: selfArgv(spec.Argv, helper), env: map[string]string{}, tree: tree, dir: dir, home: home, runDir: runDir,
		tty: spec.TTY, gpu: spec.GPU, display: spec.Display, kvm: spec.KVM, note: j.note,
	}
	if spec.Display && !spec.RealDisplay && r.cfg.VirtualDisplay != nil {
		if r.Level() == proto.IsolationStrong {
			return failed("the job asks for a display, which strongly isolated jobs never get")
		}
		d, err := r.cfg.VirtualDisplay(j.ctx, spec.JobID, func(what string) { j.setPhase(proto.PhasePreparing, what) })
		if err != nil {
			return j.unstarted("no display for this job: %v", err)
		}
		if d != nil {
			defer d.Close()
			ls.display, ls.sockets = false, d.Mounts
			for k, v := range d.Env {
				ls.env[k] = v
			}
		}
	}
	// An isolated job sees the display only if it is handed in, so
	// there the owner's word can be kept. A native job runs as the user
	// and can reach the user's display whatever the helper does.
	if ls.display && how.info().Isolated() && !r.policy().AllowDisplay {
		if r.Level() == proto.IsolationStrong {
			return failed("the job asks for this machine's display, which strongly isolated jobs never get")
		}
		return failed("the job asks for this machine's display, which its owner has not allowed: a program on the display can see and control the whole session (the owner allows it by starting the helper with %s)", FlagDisplay)
	}
	if spec.KVM && r.Level() == proto.IsolationStrong {
		return failed("the job asks for /dev/kvm, which strongly isolated jobs never get: it opens too much of the machine's kernel")
	}
	fold := runtime.GOOS == "windows"
	// The package-manager toolchain of Windows nodes (requirement R8.2).
	if r.pkgToolchain != nil && spec.Toolchain == proto.ToolchainAuto && r.pkgToolchain.detect(tree) {
		j.setPhase(proto.PhasePreparing, "making the project's Scoop toolchain present")
		env, err := r.pkgToolchain.ensure(j.ctx, tree, filepath.Join(r.cfg.WorkRoot, ".toolchain"), j.note, sinkWriter{j, "stderr"})
		if err != nil {
			return j.unstarted("toolchain: %v", err)
		}
		for k, v := range env {
			setEnv(ls.env, k, v, fold)
		}
	}
	for k, v := range spec.Env {
		setEnv(ls.env, k, v, fold)
	}
	ready := ""
	cached := false
	wrapped, flakeDir, err := r.wantNix(spec, tree, dir)
	if err != nil {
		return failed("%v", err)
	}
	if wrapped && !cached {
		ready = filepath.Join(runDir, "ready")
		key := nixEnvKey(r.nix, tree, flakeDir, files)
		shadow, err := r.flakeShadow(tree, files)
		if err != nil {
			return failed("prepare flake source: %v", err)
		}
		if shadow != tree {
			ls.readOnly = append(ls.readOnly, shadow)
			flakeDir = shadowFlakeDir(tree, shadow, flakeDir)
		}
		// Under the persistent home: it is mounted into containers at the
		// same path, which the garbage collector root nix registers for
		// the profile relies on.
		cache := filepath.Join(".cache", "galactus-nix-env")
		cacheDir := filepath.Join(home, cache)
		if spec.Env[EnvNixFresh] == "1" {
			removeWithin(home, filepath.Join(cache, "key"))
		}
		_, sh := nixEnvCached(home, cache, key)
		cached = sh != ""
		ls.argv = r.nixArgv(helper, cacheDir, key, flakeDir, ready, ls.argv)
	}

	// Launch under applyMu so that the division of the budget this job
	// was started with is the one in force.
	r.applyMu.Lock()
	ls.lim = r.rebalanceLocked(j)
	if r.nix != "" {
		inherited, ok := ls.env["NIX_CONFIG"]
		if !ok {
			inherited = os.Getenv("NIX_CONFIG")
		}
		ls.env["NIX_CONFIG"] = nixLimits(inherited, ls.lim.cores)
	}
	cmd, ctl, err := how.prepare(ls)
	if err != nil {
		r.applyMu.Unlock()
		return failed("%v", err)
	}
	io_, err := setupStdio(cmd, spec.TTY, cols, rows)
	if err != nil {
		r.applyMu.Unlock()
		ctl.close()
		return failed("%v", err)
	}
	if spec.TTY && !io_.tty {
		j.note("no pseudo-terminal support on this platform: the job runs on pipes")
	}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		r.applyMu.Unlock()
		io_.closeChild()
		io_.closeParent()
		ctl.close()
		return failed("start: %v", err)
	}
	io_.closeChild()
	ctl.started(cmd.Process.Pid)
	if how.rusage() {
		sacrificeFirst(cmd.Process.Pid)
	}
	j.mu.Lock()
	j.since = start
	j.ctl, j.running, j.target, j.appliedMax = ctl, true, ls.lim, ls.lim.mem
	j.resize = io_.resize
	j.hardLimits = how.info().HardLimits || how.info().EndsAtLimit
	j.squeezed = how.info().HardLimits
	j.mu.Unlock()
	r.applyMu.Unlock()

	if wrapped && !cached {
		j.setPhase(proto.PhasePreparing, "building the nix environment")
	} else {
		j.setPhase(proto.PhaseRunning, "")
	}
	// The node may have been paused while this job was launching.
	if r.Limits().Paused {
		r.applyMu.Lock()
		r.setFrozen(j, true)
		r.applyMu.Unlock()
	}

	exited := make(chan struct{})
	var bg sync.WaitGroup
	if wrapped && !cached {
		bg.Add(1)
		go func() {
			defer bg.Done()
			t := time.NewTicker(50 * time.Millisecond)
			defer t.Stop()
			for {
				if _, err := os.Stat(ready); err == nil {
					j.setPhase(proto.PhaseRunning, "")
					return
				}
				select {
				case <-exited:
					return
				case <-t.C:
				}
			}
		}()
	}
	bg.Add(1)
	go func() {
		defer bg.Done()
		r.applier(j, ctl, exited)
	}()
	// Input.
	bg.Add(1)
	go func() {
		defer bg.Done()
		for {
			select {
			case <-exited:
				return
			case in := <-j.stdinQ:
				if len(in.Data) > 0 {
					if _, err := io_.stdin.Write(in.Data); err != nil {
						return
					}
				}
				if in.EOF {
					io_.eof()
					return
				}
			}
		}
	}()
	// Output: one reader per stream, each holding a single buffer.
	var pumps sync.WaitGroup
	for name, rd := range io_.outs {
		pumps.Add(1)
		go func() {
			defer pumps.Done()
			buf := make([]byte, 32<<10)
			for {
				n, err := rd.Read(buf)
				if n > 0 {
					j.sink.JobOutput(spec.JobID, proto.JobOutput{Stream: name, Data: append([]byte(nil), buf[:n]...)})
				}
				if err != nil {
					return
				}
			}
		}()
	}
	// Timeout and cancellation.
	if spec.TimeoutSec > 0 {
		timer := time.AfterFunc(time.Duration(spec.TimeoutSec)*time.Second, func() { j.stop(stopped{ReasonTimeout}) })
		defer timer.Stop()
	}
	bg.Add(1)
	go func() {
		defer bg.Done()
		select {
		case <-exited:
			return
		case <-j.ctx.Done():
		}
		j.mu.Lock()
		frozen := j.frozen
		j.mu.Unlock()
		// A frozen tree cannot react to a polite signal.
		if !frozen {
			ctl.signal(false)
			select {
			case <-exited:
				return
			case <-time.After(r.cfg.KillGrace):
			}
		}
		ctl.signal(true)
	}()

	waitErr := cmd.Wait()
	wall := time.Since(start)
	final, haveFinal := ctl.stats()
	close(exited)

	// Children the command left behind may still hold the output pipes.
	// Give buffered output a moment, then end the whole tree: the job is
	// over when its command is.
	pumped := make(chan struct{})
	go func() { pumps.Wait(); close(pumped) }()
	select {
	case <-pumped:
	case <-time.After(2 * time.Second):
	}
	ctl.signal(true)
	io_.closeParent()
	<-pumped
	bg.Wait()
	if wrapped && !cached {
		// A command quicker than the watcher's tick still ran.
		j.mu.Lock()
		phase := j.phase
		j.mu.Unlock()
		if _, err := os.Stat(ready); err == nil && phase != proto.PhaseRunning {
			j.setPhase(proto.PhaseRunning, "")
		}
	}

	j.mu.Lock()
	j.running = false
	j.resize = nil
	j.ctl = nil
	last, held := j.last, j.held
	j.mu.Unlock()
	ctl.close()

	exit := proto.JobExit{WallSeconds: wall.Seconds(), ExitCode: exitCode(cmd, waitErr)}
	u := last
	if haveFinal {
		if final.cpuSeconds > u.cpuSeconds {
			u.cpuSeconds = final.cpuSeconds
		}
		if final.memPeak > u.memPeak {
			u.memPeak = final.memPeak
		}
		if final.oomKills > u.oomKills {
			u.oomKills = final.oomKills
		}
	}
	// Exact totals written by the init wrapper, where one was used.
	if b, err := readWithin(runDir, usageFileName, maxNoteFile); err == nil {
		var rec usageRecord
		if json.Unmarshal(b, &rec) == nil {
			u.cpuSeconds = max(u.cpuSeconds, rec.CPUSeconds)
			u.memPeak = max(u.memPeak, rec.MemPeak)
			u.oomKills = max(u.oomKills, rec.OOMKills)
		}
	}
	if how.rusage() {
		cpu, rss := rusageOf(cmd)
		if cpu > u.cpuSeconds {
			u.cpuSeconds = cpu
		}
		if rss > u.memPeak {
			u.memPeak = rss
		}
	}
	exit.CPUSeconds, exit.PeakMemoryBytes = u.cpuSeconds, u.memPeak

	switch reason := stopReason(j.ctx); {
	case reason == ReasonTimeout:
		exit.ExitCode = 124
		exit.Reason = reason
	case reason != "":
		exit.Reason = reason
		if reason == ReasonLowMemory {
			// Without the page cache, which the peak includes: what
			// another run has to find free.
			exit.PeakMemoryBytes = held
		}
		if exit.ExitCode == 0 {
			exit.ExitCode = 130
		}
	case u.oomKills > 0 && exit.ExitCode != 0:
		exit.Reason = ReasonOOM
		switch {
		case how.info().EndsAtLimit: // has said so already
		case runtime.GOOS == "windows":
			j.note(fmt.Sprintf("out of memory: the job ran into its %s limit and Windows refused it more", human(ls.lim.mem)))
		default:
			j.note(fmt.Sprintf("out of memory: the kernel killed a process of the job at its %s limit", human(ls.lim.mem)))
		}
	case exit.ExitCode == -1 && waitErr != nil:
		exit.Error = waitErr.Error()
	}
	return exit
}

// Ensure the interface the tunnel code needs is what dialLocal returns.
var _ io.ReadWriteCloser = (net.Conn)(nil)
