// Package agent is the helper's side of the node protocol: it keeps one
// WebSocket to the control plane open, forever, and translates between its
// messages and the runner.
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/node/runner"
	"github.com/megakuul/galactus/internal/proto"
)

// Runner is what the agent needs from the job runner.
type Runner interface {
	Start(spec proto.JobSpec, sink runner.Sink) error
	Stdin(jobID string, in proto.JobInput) error
	Resize(jobID string, cols, rows int) error
	// Stop ends a job; reason becomes JobExit.Reason.
	Stop(jobID, reason string)
	SetLimits(l proto.Limits)
	// SetIsolation must return at once; see runner.Runner.
	SetIsolation(level proto.Isolation)
	Usage() (cores float64, mem uint64, running int)
	Jobs() map[string]bool
	Dial(ctx context.Context, jobID string, port int) (io.ReadWriteCloser, error)
}

type Config struct {
	// URL is the control plane's node endpoint (https://host[:port][/prefix]).
	URL        string
	HTTPClient *http.Client // carries the client certificate
	Version    string

	Runner Runner
	// Capabilities is called before every connection attempt, so a report
	// is never older than the connection it travels on.
	Capabilities func(ctx context.Context) proto.Capabilities
	// Load fills the machine-wide part of a load report.
	Load func(ctx context.Context) proto.Load
	// Screenshot returns a PNG of the machine's real display session. It
	// is called only while AllowScreenshots says the owner permits it.
	Screenshot func(ctx context.Context) ([]byte, error)
	// AllowScreenshots reports whether the owner of this machine allows
	// captures of its real display. It is asked for every request, so a
	// change applies at once. Nil means no.
	AllowScreenshots func() bool
	// VirtualScreenshot is the seam for displays the helper itself creates
	// for a job (internal/screencast, not built yet): it is offered every
	// screenshot request first and reports handled=true when the request
	// is for such a display. Those captures show only what the job drew,
	// so the owner's switch does not apply to them. Nil: there are none.
	VirtualScreenshot func(ctx context.Context, requestID string) (png []byte, handled bool, err error)

	LoadInterval time.Duration // default 3s
	// DisconnectGrace is how long jobs that were not started detached may
	// keep running without a connection to the control plane. Default 60s.
	DisconnectGrace time.Duration
	// MinBackoff and MaxBackoff bound the reconnect delay. Defaults 1s, 60s.
	MinBackoff, MaxBackoff time.Duration

	// SpoolDir holds one file per job whose undelivered output no longer
	// fits in memory. The agent owns the directory and empties it when it
	// starts. Empty keeps everything in memory, within MemLimit.
	SpoolDir string
	// MemLimit bounds the undelivered output of one job held in memory.
	// Default 4 MiB.
	MemLimit int
	// SpillLimit bounds the spool file of one job. Default 1 GiB.
	SpillLimit int64
	// AckWindow bounds what is written but not yet known to have been read
	// by the control plane, over all jobs. Default 16 MiB.
	AckWindow int

	// OnStatus is told about changes of the connection and of the number of
	// running jobs (for `galactus-node status`, the tray, machine updates).
	OnStatus func(Status)
	Logf     func(format string, args ...any)
}

// Status is the agent's view of its connection.
type Status struct {
	Connected bool         `json:"connected"`
	Since     time.Time    `json:"since"`
	NodeID    string       `json:"node_id,omitempty"`
	Limits    proto.Limits `json:"limits"`
	LastError string       `json:"last_error,omitempty"`
	Jobs      int          `json:"running_jobs"`
}

// maxMessage bounds one WebSocket message in either direction. Job output
// and tunnel data travel in pieces of at most a few hundred KiB; a
// screenshot is the largest.
const maxMessage = 64 << 20

type Agent struct {
	cfg Config

	// mu guards the outboxes (see outbox.go) and the connection state.
	mu        sync.Mutex
	space     *sync.Cond // producers waiting for room in an outbox
	jobs      map[string]*outbox
	order     []string // job IDs in arrival order, for taking turns
	rr        int
	unacked   int
	connected bool
	closed    bool
	sess      *session
	caps      []byte // the capability report the control plane has, as JSON
	wake      chan struct{}

	smu     sync.Mutex
	pubmu   sync.Mutex // one OnStatus at a time, the newest last
	status  Status
	limitsQ chan proto.Limits
}

func New(cfg Config) (*Agent, error) {
	if cfg.URL == "" || cfg.HTTPClient == nil || cfg.Runner == nil || cfg.Capabilities == nil {
		return nil, errors.New("agent: URL, HTTPClient, Runner and Capabilities are required")
	}
	if cfg.LoadInterval <= 0 {
		cfg.LoadInterval = 3 * time.Second
	}
	if cfg.DisconnectGrace <= 0 {
		cfg.DisconnectGrace = 60 * time.Second
	}
	if cfg.MinBackoff <= 0 {
		cfg.MinBackoff = time.Second
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = 60 * time.Second
	}
	if cfg.MemLimit <= 0 {
		cfg.MemLimit = 4 << 20
	}
	if cfg.SpillLimit <= 0 {
		cfg.SpillLimit = 1 << 30
	}
	if cfg.AckWindow <= 0 {
		cfg.AckWindow = 16 << 20
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	if cfg.SpoolDir != "" {
		if err := os.MkdirAll(cfg.SpoolDir, 0o700); err != nil {
			return nil, fmt.Errorf("agent: spool directory: %w", err)
		}
		// Whatever a previous helper left belongs to jobs that died with it.
		stale, _ := filepath.Glob(filepath.Join(cfg.SpoolDir, "*.spill"))
		for _, f := range stale {
			os.Remove(f)
		}
	}
	a := &Agent{cfg: cfg, jobs: map[string]*outbox{}, wake: make(chan struct{}, 1), limitsQ: make(chan proto.Limits, 1)}
	a.space = sync.NewCond(&a.mu)
	return a, nil
}

func (a *Agent) wakeWriter() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func envelope(t proto.MsgType, id string, payload any) []byte {
	e := proto.Envelope{Type: t, ID: id}
	if payload != nil {
		e.Payload, _ = json.Marshal(payload)
	}
	b, _ := json.Marshal(e)
	return b
}

func (a *Agent) Status() Status {
	a.smu.Lock()
	defer a.smu.Unlock()
	return a.status
}

func (a *Agent) setStatus(f func(*Status)) {
	a.pubmu.Lock()
	defer a.pubmu.Unlock()
	a.smu.Lock()
	f(&a.status)
	s := a.status
	a.smu.Unlock()
	if a.cfg.OnStatus != nil {
		_, _, s.Jobs = a.cfg.Runner.Usage()
		a.cfg.OnStatus(s)
	}
}

// Republish hands the unchanged status to OnStatus again, for what the
// helper adds to it.
func (a *Agent) Republish() { a.setStatus(func(*Status) {}) }

func (a *Agent) setConnected(on bool, s *session) {
	a.mu.Lock()
	a.connected, a.sess = on, s
	a.mu.Unlock()
	// A job held back for a reader that has gone may take the disk now.
	a.space.Broadcast()
}

// Closing tells the agent that the helper is about to kill its jobs: from
// here on no job waits for room to put its output, so a slow or absent
// control plane cannot hold up the shutdown.
func (a *Agent) Closing() {
	a.mu.Lock()
	for _, o := range a.jobs {
		o.nonblocking = true
	}
	a.mu.Unlock()
	a.space.Broadcast()
}

// unblock stops a job's output from ever waiting again.
func (a *Agent) unblock(id string) {
	a.mu.Lock()
	if o := a.jobs[id]; o != nil {
		o.nonblocking = true
	}
	a.mu.Unlock()
	a.space.Broadcast()
}

// Run connects and serves until ctx is cancelled, reconnecting with
// jittered exponential backoff. It never gives up on its own: a helper
// outlives control plane restarts and network outages.
func (a *Agent) Run(ctx context.Context) error {
	defer func() {
		// Nobody will send what jobs produce from here on.
		a.mu.Lock()
		a.closed = true
		for _, o := range a.jobs {
			o.spill.remove()
		}
		a.mu.Unlock()
		a.space.Broadcast()
	}()
	// Limits are applied off the read loop: changing them can take a
	// moment per running job, and only the newest setting matters.
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case l := <-a.limitsQ:
				a.cfg.Runner.SetLimits(l)
			}
		}
	}()

	backoff := a.cfg.MinBackoff
	var graceTimer *time.Timer
	stopGrace := func() {
		if graceTimer != nil {
			graceTimer.Stop()
			graceTimer = nil
		}
	}
	defer stopGrace()
	for {
		connected, err := a.connect(ctx, stopGrace)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		msg := "connection closed"
		if err != nil {
			msg = err.Error()
		}
		a.setStatus(func(s *Status) {
			if s.Connected || s.Since.IsZero() {
				s.Since = time.Now()
			}
			s.Connected, s.LastError = false, msg
		})
		if connected {
			backoff = a.cfg.MinBackoff
			// Without the control plane nobody waits for the output of
			// ordinary jobs; detached ones (dev servers) keep running.
			if graceTimer == nil {
				grace := a.cfg.DisconnectGrace
				graceTimer = time.AfterFunc(grace, func() {
					for id, detached := range a.cfg.Runner.Jobs() {
						if !detached {
							a.cfg.Logf("job %s: stopped, no connection to the control plane for %v", id, grace)
							// Its remaining output is kept as far as the
							// spool allows, but must not hold up the kill.
							a.unblock(id)
							a.cfg.Runner.Stop(id, runner.ReasonNodeLost)
						}
					}
				})
			}
		}
		// Full jitter: a control plane coming back must not be met by
		// all its nodes in the same instant.
		delay := backoff/2 + time.Duration(rand.Int64N(int64(backoff/2)+1))
		a.cfg.Logf("disconnected (%s); reconnecting in %v", msg, delay.Round(time.Millisecond))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		if backoff *= 2; backoff > a.cfg.MaxBackoff {
			backoff = a.cfg.MaxBackoff
		}
	}
}

// session is one established connection.
type session struct {
	a    *Agent
	ctx  context.Context
	conn *websocket.Conn

	// Three ways to the writer, in the order it serves them: ctl holds
	// small replies and never blocks its sender (the reader must not wait
	// for the writer, or a stalled link stops limits and cancels from being
	// read); bulk carries tunnel data, load and screenshots and blocks its
	// sender when the link is slow; job messages come from the outboxes.
	cmu  sync.Mutex
	ctl  [][]byte
	bulk chan []byte

	errc chan error
	wg   sync.WaitGroup

	tmu     sync.Mutex
	tunnels map[string]*tunnel
}

func (s *session) fail(err error) {
	select {
	case s.errc <- err:
	default:
	}
}

// reply queues a small message without ever blocking.
func (s *session) reply(t proto.MsgType, id string, payload any) {
	b := envelope(t, id, payload)
	s.cmu.Lock()
	s.ctl = append(s.ctl, b)
	s.cmu.Unlock()
	s.a.wakeWriter()
}

// send queues a message behind the others of its kind; false when the
// connection ended first.
func (s *session) send(t proto.MsgType, id string, payload any) bool {
	select {
	case s.bulk <- envelope(t, id, payload):
		return true
	case <-s.ctx.Done():
		return false
	}
}

func (s *session) write(b []byte) error {
	ctx, cancel := context.WithTimeout(s.ctx, 60*time.Second)
	defer cancel()
	return s.conn.Write(ctx, websocket.MessageText, b)
}

// connect runs one connection. connected reports whether the handshake
// completed; onWelcome is called when it does.
func (a *Agent) connect(ctx context.Context, onWelcome func()) (connected bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	caps := a.cfg.Capabilities(ctx)
	dialCtx, dialCancel := context.WithTimeout(ctx, 30*time.Second)
	conn, _, err := websocket.Dial(dialCtx, strings.TrimRight(a.cfg.URL, "/")+proto.PathConnect, &websocket.DialOptions{HTTPClient: a.cfg.HTTPClient})
	dialCancel()
	if err != nil {
		return false, fmt.Errorf("connect: %w", err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxMessage)
	s := &session{a: a, ctx: ctx, conn: conn, bulk: make(chan []byte, 64), errc: make(chan error, 1), tunnels: map[string]*tunnel{}}

	read := func(ctx context.Context) (proto.Envelope, error) {
		var e proto.Envelope
		typ, b, err := conn.Read(ctx)
		if err != nil {
			return e, err
		}
		if typ != websocket.MessageText {
			return e, errors.New("binary frame from the control plane")
		}
		if err := json.Unmarshal(b, &e); err != nil {
			return e, fmt.Errorf("malformed envelope: %w", err)
		}
		return e, nil
	}

	hello := proto.Hello{Protocol: proto.Version, HelperVer: a.cfg.Version, Jobs: a.running(), Capabilities: caps}
	if err := s.write(envelope(proto.MsgHello, "", hello)); err != nil {
		return false, fmt.Errorf("hello: %w", err)
	}
	hsCtx, hsCancel := context.WithTimeout(ctx, 30*time.Second)
	first, err := read(hsCtx)
	hsCancel()
	if err != nil {
		return false, fmt.Errorf("waiting for welcome: %w", err)
	}
	if first.Type != proto.MsgWelcome {
		return false, fmt.Errorf("expected welcome, got %q", first.Type)
	}
	var welcome proto.Welcome
	if err := json.Unmarshal(first.Payload, &welcome); err != nil {
		return false, fmt.Errorf("welcome: %w", err)
	}
	a.postLimits(welcome.Limits)
	onWelcome()
	a.mu.Lock()
	a.caps = capsKey(caps)
	a.mu.Unlock()
	a.setConnected(true, s)
	for id, u := range a.phases() {
		s.reply(proto.MsgJobState, id, u)
	}
	a.setStatus(func(st *Status) {
		st.Connected, st.Since, st.NodeID, st.Limits, st.LastError = true, time.Now(), welcome.NodeID, welcome.Limits, ""
	})
	a.cfg.Logf("connected to %s as node %s (%d job(s) carried over)", a.cfg.URL, welcome.NodeID, len(hello.Jobs))

	s.wg.Add(4)
	go s.writer()
	go s.acker()
	go s.ticker()
	go func() {
		defer s.wg.Done()
		for {
			e, err := read(ctx)
			if err != nil {
				s.fail(err)
				return
			}
			s.handle(e)
		}
	}()

	select {
	case err = <-s.errc:
	case <-ctx.Done():
		err = ctx.Err()
		conn.Close(websocket.StatusGoingAway, "helper shutting down")
	}
	a.setConnected(false, nil)
	cancel()
	conn.CloseNow()
	s.closeTunnels()
	s.wg.Wait()
	// Only now, with the acker gone: what was written but not proven read
	// goes out again on the next connection.
	a.requeue()
	return true, err
}

// writer is the only goroutine that writes data frames, so the messages of
// one job stay in the order the runner produced them.
func (s *session) writer() {
	defer s.wg.Done()
	for {
		s.cmu.Lock()
		ctl := s.ctl
		s.ctl = nil
		s.cmu.Unlock()
		for _, b := range ctl {
			if err := s.write(b); err != nil {
				s.fail(err)
				return
			}
		}
		// One of each per round: neither a busy tunnel nor a chatty job
		// can keep the other from the wire.
		busy := len(ctl) > 0
		select {
		case <-s.ctx.Done():
			return
		case b := <-s.bulk:
			if err := s.write(b); err != nil {
				s.fail(err)
				return
			}
			busy = true
		default:
		}
		if b := s.a.nextDurable(); b != nil {
			if err := s.write(b); err != nil {
				s.fail(err)
				return
			}
			busy = true
		}
		if busy {
			continue
		}
		select {
		case <-s.ctx.Done():
			return
		case b := <-s.bulk:
			if err := s.write(b); err != nil {
				s.fail(err)
				return
			}
		case <-s.a.wake:
		}
	}
}

// acker turns pongs into acknowledgements (see outbox.go) and, on an idle
// connection, detects one that died without a FIN.
func (s *session) acker() {
	defer s.wg.Done()
	idle := time.NewTimer(20 * time.Second)
	defer idle.Stop()
	for {
		mark := s.a.ackMark()
		if len(mark) == 0 {
			// Nothing in flight: wait for traffic, or for the keep-alive.
			select {
			case <-s.ctx.Done():
				return
			case <-idle.C:
			case <-time.After(50 * time.Millisecond):
				continue
			}
		}
		pctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
		err := s.conn.Ping(pctx)
		cancel()
		if err != nil {
			if s.ctx.Err() == nil {
				s.fail(fmt.Errorf("ping: %w", err))
			}
			return
		}
		s.a.acked(mark)
		if !idle.Stop() {
			select {
			case <-idle.C:
			default:
			}
		}
		idle.Reset(20 * time.Second)
		// A pause between barriers, so that a stream is acknowledged in
		// batches and not once per message.
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// ticker sends the load reports.
func (s *session) ticker() {
	defer s.wg.Done()
	a := s.a
	t := time.NewTicker(a.cfg.LoadInterval)
	defer t.Stop()
	jobs := -1
	for {
		var l proto.Load
		if a.cfg.Load != nil {
			l = a.cfg.Load(s.ctx)
		}
		if l.Time.IsZero() {
			l.Time = time.Now().UTC()
		}
		l.JobCores, l.JobMemoryBytes, l.RunningJobs = a.cfg.Runner.Usage()
		if l.RunningJobs != jobs {
			// The tray icon shows the number, and a machine's update waits
			// for it to be 0.
			jobs = l.RunningJobs
			a.setStatus(func(*Status) {})
		}
		if !s.send(proto.MsgLoad, "", l) {
			return
		}
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
		}
	}
}

func startFailed(format string, args ...any) proto.JobExit {
	return proto.JobExit{ExitCode: -1, Error: fmt.Sprintf(format, args...), Reason: runner.ReasonStartFailed}
}

// handle processes one message from the control plane. It runs on the read
// loop and must not block.
func (s *session) handle(e proto.Envelope) {
	a := s.a
	switch e.Type {
	case proto.MsgWelcome:
		var w proto.Welcome
		if json.Unmarshal(e.Payload, &w) == nil {
			a.postLimits(w.Limits)
		}
	case proto.MsgLimits:
		var l proto.Limits
		if err := json.Unmarshal(e.Payload, &l); err != nil {
			a.cfg.Logf("malformed limits: %v", err)
			return
		}
		a.postLimits(l)
		a.setStatus(func(st *Status) { st.Limits = l })
	case proto.MsgJobStart:
		var spec proto.JobSpec
		if err := json.Unmarshal(e.Payload, &spec); err != nil {
			a.cfg.Logf("malformed job spec: %v", err)
			if e.ID != "" {
				a.startJob(proto.JobSpec{JobID: e.ID}, fmt.Errorf("malformed job spec: %w", err))
			}
			return
		}
		if spec.JobID == "" {
			spec.JobID = e.ID
		}
		a.startJob(spec, nil)
	case proto.MsgJobStdin:
		var in proto.JobInput
		if json.Unmarshal(e.Payload, &in) == nil {
			if err := a.cfg.Runner.Stdin(e.ID, in); err != nil {
				a.cfg.Logf("stdin: %v", err)
			}
		}
	case proto.MsgJobResize:
		var rs proto.JobResize
		if json.Unmarshal(e.Payload, &rs) == nil {
			if err := a.cfg.Runner.Resize(e.ID, rs.Cols, rs.Rows); err != nil {
				a.cfg.Logf("resize: %v", err)
			}
		}
	case proto.MsgJobCancel:
		a.cancelJob(e.ID)
	case proto.MsgTunnelOpen:
		s.tunnelOpen(e)
	case proto.MsgTunnelData:
		var d proto.TunnelData
		if json.Unmarshal(e.Payload, &d) == nil {
			s.tunnelData(e.ID, d.Data)
		}
	case proto.MsgTunnelWindow:
		var w proto.TunnelWindow
		if json.Unmarshal(e.Payload, &w) == nil {
			s.tunnelWindow(e.ID, w.Bytes)
		}
	case proto.MsgTunnelClose:
		var c proto.TunnelClose
		json.Unmarshal(e.Payload, &c)
		s.tunnelClosed(e.ID, c.Error)
	case proto.MsgScreenshot:
		s.wg.Add(1)
		go func(id string) {
			defer s.wg.Done()
			// The envelope ID is the request ID; the result echoes it.
			s.send(proto.MsgScreenshotResult, id, a.screenshot(s.ctx, id))
		}(e.ID)
	case proto.MsgWorkspacesRemove:
		var w proto.Workspaces
		rm, ok := a.cfg.Runner.(interface {
			RemoveWorkspaces(ctx context.Context, ids []string) ([]string, error)
		})
		if json.Unmarshal(e.Payload, &w) != nil || !ok {
			return
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			gone, err := rm.RemoveWorkspaces(s.ctx, w.IDs)
			answer := proto.Workspaces{IDs: gone}
			if err != nil {
				answer.Error = err.Error()
			}
			a.cfg.Logf("deleted %d of %d workspace(s) of a deleted project", len(gone), len(w.IDs))
			s.send(proto.MsgWorkspacesRemoved, "", answer)
		}()
	default:
		// A newer control plane may send what this helper does
		// not know; ignoring it keeps old helpers working.
		a.cfg.Logf("ignoring unknown message type %q", e.Type)
	}
}

// startJob hands a job to the runner. Whatever happens, the job gets an
// exit that survives a reconnect like any other.
func (a *Agent) startJob(spec proto.JobSpec, bad error) {
	a.mu.Lock()
	if a.jobs[spec.JobID] != nil {
		a.mu.Unlock()
		// Reporting an exit here would end the job that is running under
		// this ID in the eyes of the control plane.
		a.cfg.Logf("job %s: ignoring a second job.start for a job this node already holds", spec.JobID)
		return
	}
	a.outboxFor(spec.JobID, spec.Detach)
	a.mu.Unlock()
	if bad == nil {
		bad = a.cfg.Runner.Start(spec, a)
	}
	if bad != nil {
		a.JobExit(spec.JobID, startFailed("%v", bad))
	}
}

// cancelJob handles job.cancel. For a running job it is a request to stop
// it, which ends with the job's exit. For a job that has already ended and
// is only kept for an exit that was not yet proven delivered, it means the
// control plane no longer tracks it (proto.Hello.Jobs): the rest is dropped.
func (a *Agent) cancelJob(id string) {
	a.mu.Lock()
	o := a.jobs[id]
	if o != nil && o.exited {
		a.removeOutbox(o)
		a.mu.Unlock()
		a.cfg.Logf("job %s: the control plane no longer tracks it; dropped its remaining output", id)
		return
	}
	a.mu.Unlock()
	a.cfg.Runner.Stop(id, runner.ReasonCancelled)
}

// capsKey renders a capability report without what changes by itself, so
// two reports can be compared for "the machine changed".
func capsKey(c proto.Capabilities) []byte {
	disks := make([]proto.Disk, len(c.Disks))
	copy(disks, c.Disks)
	for i := range disks {
		disks[i].FreeBytes = 0
	}
	c.Disks = disks
	b, _ := json.Marshal(c)
	return b
}

// UpdateCapabilities reports a new capability probe. If the helper is
// connected and the report differs from what the control plane has, it is
// sent (proto.MsgCapabilities); otherwise the next hello carries it.
func (a *Agent) UpdateCapabilities(c proto.Capabilities) bool {
	cmp := capsKey(c)
	a.mu.Lock()
	s := a.sess
	if s == nil || bytes.Equal(cmp, a.caps) {
		a.mu.Unlock()
		return false
	}
	a.caps = cmp
	a.mu.Unlock()
	s.reply(proto.MsgCapabilities, "", c)
	return true
}

// postLimits hands limits to the applier, replacing an unapplied older value.
// The isolation level is set right here: the next message may be a job.
func (a *Agent) postLimits(l proto.Limits) {
	a.cfg.Runner.SetIsolation(l.Isolation)
	for {
		select {
		case a.limitsQ <- l:
			return
		default:
		}
		select {
		case <-a.limitsQ:
		default:
		}
	}
}

// Drain waits until every job message has been written and read by the
// control plane, or ctx ends. The helper calls it on shutdown, after
// killing its jobs, so that their exits still arrive.
func (a *Agent) Drain(ctx context.Context) {
	t := time.NewTicker(10 * time.Millisecond)
	defer t.Stop()
	for a.undelivered() {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Delivered reports whether the control plane has everything about the jobs
// of this node, and none of them goes on.
func (a *Agent) Delivered() bool { return !a.undelivered() }

// ScreenshotsOff is the refusal a screenshot request gets while the owner
// of the machine has not allowed captures of its display.
const ScreenshotsOff = "screenshots of this machine's display are off: its owner has not allowed them (on the node: galactus-node run --allow-screenshots)"

// screenshot answers one request. What is on the owner's screen is the
// owner's: the control plane, and any agent session behind it, gets it only
// if the owner said so on the machine itself.
func (a *Agent) screenshot(ctx context.Context, requestID string) proto.Screenshot {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if a.cfg.VirtualScreenshot != nil {
		if png, handled, err := a.cfg.VirtualScreenshot(ctx, requestID); handled {
			if err != nil {
				return proto.Screenshot{Error: err.Error()}
			}
			return proto.Screenshot{PNG: png}
		}
	}
	if a.cfg.AllowScreenshots == nil || !a.cfg.AllowScreenshots() {
		a.cfg.Logf("refused a screenshot request from the control plane: screenshots are off")
		return proto.Screenshot{Error: ScreenshotsOff}
	}
	if a.cfg.Screenshot == nil {
		return proto.Screenshot{Error: "screenshots are not available on this node"}
	}
	a.cfg.Logf("the control plane took a screenshot of this machine's display")
	png, err := a.cfg.Screenshot(ctx)
	if err != nil {
		return proto.Screenshot{Error: err.Error()}
	}
	return proto.Screenshot{PNG: png}
}
