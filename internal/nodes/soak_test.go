package nodes

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"runtime"
	"runtime/pprof"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// Load and soak test of the hub: every job of every agent goes through it.
//
//	nix develop -c go test ./internal/nodes -run TestSoak -v
//
// It is skipped with -short. GALACTUS_SOAK_PROCS sets GOMAXPROCS for the run
// (default 4, the size of the server the hub must fit on; the fake nodes and
// the consumers share those cores, so the numbers are conservative).
// Under -race the data volumes are scaled down.

// discardBus is a bus nobody listens to.
type discardBus struct{}

func (discardBus) Publish(string, any) {}
func (discardBus) Subscribe(...string) (<-chan core.Message, func()) {
	ch := make(chan core.Message)
	close(ch)
	return ch, func() {}
}

// ------------------------------------------------------- test data

// soakBlock is the content of every output chunk and of the tunnel streams.
var soakBlock = func() []byte {
	b := make([]byte, 64<<10)
	rand.New(rand.NewSource(1)).Read(b)
	return b
}()

// soakChunk is output chunk seq of n bytes (n >= 8): the sequence number
// followed by the block, so a chunk in the wrong place or with the wrong
// content is recognised.
func soakChunk(seq uint64, n int) []byte {
	b := make([]byte, n)
	copy(b, soakBlock[:n])
	binary.BigEndian.PutUint64(b, seq)
	return b
}

func soakChunkOK(seq uint64, data []byte) bool {
	return len(data) >= 8 && len(data) <= len(soakBlock) &&
		binary.BigEndian.Uint64(data) == seq && bytes.Equal(data[8:], soakBlock[8:len(data)])
}

// soakProveEvery is how often a fake node proves delivery. The protocol has
// no acknowledgements, and a write that succeeded proves nothing: tens of
// MiB sit in socket buffers and are gone when the connection dies. What the
// node can use is a WebSocket ping: the hub answers it from its read loop, in
// order, so a pong proves that everything written before the ping was read
// and processed. After a reconnect the node resends, with the original Seq,
// what no pong has covered.
const soakProveEvery = 50 * time.Millisecond

// --------------------------------------------------------- fake node

var errSoakDown = errors.New("node is down")

// soakNode is a helper that runs synthetic jobs and echo tunnels and survives
// its connection being cut: jobs keep running, wait while it is down and
// resend the recent past after the reconnect, as the real helper does.
type soakNode struct {
	t    *testing.T
	r    *rig
	id   string
	name string
	cert tls.Certificate

	wmu sync.Mutex // serialises writes of one connection

	mu      sync.Mutex
	cond    *sync.Cond
	ws      *websocket.Conn
	gen     int
	up      bool
	stopped bool
	jobs    map[string]*soakJob
	tunnels map[string]*soakTunnel

	reconnects atomic.Int64
	cycling    atomic.Bool // a drop and reconnect is in progress
	// kicked counts connections that ended without the test cutting them:
	// the hub closed them. A helper reconnects then, and so does this one.
	kicked atomic.Int64
	connMu sync.Mutex // one connect at a time
	wg     sync.WaitGroup
}

type soakJob struct {
	id        string
	size      int64
	chunk     int
	total     uint64
	cancelled atomic.Bool

	proven atomic.Uint64 // highest Seq a pong has covered

	// Guarded by soakNode.mu.
	finished bool
	exit     proto.JobExit
	// What was written to the connection of generation writtenGen; a pong
	// on another connection proves nothing about it.
	writtenGen  int
	written     uint64
	exitWritten bool
}

// wrote records a successful write on the connection of generation gen.
func (n *soakNode) wrote(j *soakJob, gen int, seq uint64, exit bool) {
	n.mu.Lock()
	if j.writtenGen != gen {
		j.writtenGen, j.written, j.exitWritten = gen, 0, false
	}
	j.written = max(j.written, seq)
	j.exitWritten = j.exitWritten || exit
	n.mu.Unlock()
}

func (j *soakJob) chunkLen(seq uint64) int {
	if seq == j.total && j.size%int64(j.chunk) != 0 {
		return int(j.size % int64(j.chunk))
	}
	return j.chunk
}

func newSoakNode(r *rig, name string) *soakNode {
	fn := r.enrol(name)
	n := &soakNode{t: r.t, r: r, id: fn.id, name: name, cert: fn.cert, jobs: map[string]*soakJob{}, tunnels: map[string]*soakTunnel{}}
	n.cond = sync.NewCond(&n.mu)
	n.wg.Add(1)
	go n.supervise()
	return n
}

// supervise reconnects the node when its connection ended and the test did
// not cut it.
func (n *soakNode) supervise() {
	defer n.wg.Done()
	for {
		n.mu.Lock()
		for (n.up || n.gen == 0 || n.cycling.Load()) && !n.stopped {
			n.cond.Wait()
		}
		stopped := n.stopped
		n.mu.Unlock()
		if stopped {
			return
		}
		time.Sleep(100 * time.Millisecond)
		if n.cycling.Load() {
			continue
		}
		n.kicked.Add(1)
		_ = n.connect()
	}
}

func soakCaps() proto.Capabilities {
	return proto.Capabilities{
		Hostname: "soak", OS: "linux", Arch: "amd64",
		CPU:         proto.CPU{Model: "soak", Cores: 4, Threads: 8},
		MemoryBytes: 16 << 30, Isolation: "container",
	}
}

func (n *soakNode) write(ws *websocket.Conn, t proto.MsgType, id string, payload any) error {
	data, err := encodeEnvelope(t, id, payload)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	n.wmu.Lock()
	defer n.wmu.Unlock()
	return ws.Write(ctx, websocket.MessageText, data)
}

// send writes on the connection of generation gen, if that is still the
// current one.
func (n *soakNode) send(gen int, t proto.MsgType, id string, payload any) error {
	n.mu.Lock()
	if !n.up || n.gen != gen {
		n.mu.Unlock()
		return errSoakDown
	}
	ws := n.ws
	n.mu.Unlock()
	if err := n.write(ws, t, id, payload); err != nil {
		n.down(gen)
		return err
	}
	return nil
}

// waitUp blocks until the node is connected and returns that connection's
// generation; false when the node was stopped.
func (n *soakNode) waitUp() (int, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for !n.up && !n.stopped {
		n.cond.Wait()
	}
	return n.gen, !n.stopped
}

func (n *soakNode) connect() error {
	n.connMu.Lock()
	defer n.connMu.Unlock()
	n.mu.Lock()
	up, stopped := n.up, n.stopped
	n.mu.Unlock()
	if up {
		return nil
	}
	if stopped {
		return errSoakDown
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	hc := n.r.client(&n.cert)
	hc.Timeout = 0
	ws, _, err := websocket.Dial(ctx, "wss://"+n.r.addr+proto.PathConnect, &websocket.DialOptions{HTTPClient: hc})
	if err != nil {
		return err
	}
	ws.SetReadLimit(maxMessageBytes)

	n.mu.Lock()
	var running []string
	var ended []*soakJob
	for id, j := range n.jobs {
		if j.finished {
			ended = append(ended, j)
		} else {
			running = append(running, id)
		}
	}
	n.mu.Unlock()
	if err := n.write(ws, proto.MsgHello, "", proto.Hello{Protocol: proto.Version, HelperVer: "soak", Jobs: running, Capabilities: soakCaps()}); err != nil {
		ws.CloseNow()
		return err
	}
	if _, _, err := ws.Read(ctx); err != nil { // welcome
		ws.CloseNow()
		return err
	}
	// First the end of the jobs that finished without proof of delivery,
	// then everything else: the order the helper keeps.
	for _, j := range ended {
		for seq := j.proven.Load() + 1; seq <= j.total && j.exit.Reason == ""; seq++ {
			if err := n.write(ws, proto.MsgJobOutput, j.id, proto.JobOutput{Stream: "stdout", Seq: seq, Data: soakChunk(seq, j.chunkLen(seq))}); err != nil {
				ws.CloseNow()
				return err
			}
		}
		if err := n.write(ws, proto.MsgJobExit, j.id, j.exit); err != nil {
			ws.CloseNow()
			return err
		}
	}
	n.mu.Lock()
	if n.stopped {
		n.mu.Unlock()
		ws.CloseNow()
		return errSoakDown
	}
	n.ws = ws
	n.gen++
	gen := n.gen
	for _, j := range ended {
		j.writtenGen, j.written, j.exitWritten = gen, j.proven.Load(), true
		if j.exit.Reason == "" {
			j.written = j.total
		}
	}
	n.up = true
	n.cond.Broadcast()
	n.mu.Unlock()
	n.wg.Add(2)
	go n.readLoop(ws, gen)
	go n.proveLoop(ws, gen)
	return nil
}

// proveLoop pings the hub and records what each pong proves.
func (n *soakNode) proveLoop(ws *websocket.Conn, gen int) {
	defer n.wg.Done()
	type mark struct {
		j       *soakJob
		written uint64
		exit    bool
	}
	for {
		time.Sleep(soakProveEvery)
		// Taken with the write lock held: nothing is half written, and
		// everything counted here is on the wire before the ping.
		n.wmu.Lock()
		n.mu.Lock()
		live := n.up && n.gen == gen
		marks := make([]mark, 0, len(n.jobs))
		for _, j := range n.jobs {
			if j.writtenGen == gen {
				marks = append(marks, mark{j, j.written, j.exitWritten})
			}
		}
		n.mu.Unlock()
		n.wmu.Unlock()
		if !live {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		err := ws.Ping(ctx)
		cancel()
		if err != nil {
			return
		}
		n.mu.Lock()
		for _, m := range marks {
			if m.written > m.j.proven.Load() {
				m.j.proven.Store(m.written)
			}
			if m.exit {
				delete(n.jobs, m.j.id)
			}
		}
		n.mu.Unlock()
	}
}

// down marks the connection of generation gen as gone.
func (n *soakNode) down(gen int) {
	n.mu.Lock()
	if n.gen != gen || !n.up {
		n.mu.Unlock()
		return
	}
	n.up = false
	ws := n.ws
	n.ws = nil
	tunnels := n.tunnels
	n.tunnels = map[string]*soakTunnel{}
	n.cond.Broadcast()
	n.mu.Unlock()
	ws.CloseNow()
	for _, t := range tunnels {
		t.close()
	}
}

// drop cuts the connection without a close handshake.
func (n *soakNode) drop() {
	n.mu.Lock()
	gen, up := n.gen, n.up
	n.mu.Unlock()
	if up {
		n.down(gen)
	}
}

func (n *soakNode) stop() {
	n.mu.Lock()
	n.stopped = true
	gen := n.gen
	n.cond.Broadcast()
	n.mu.Unlock()
	n.down(gen)
	n.wg.Wait()
}

func (n *soakNode) readLoop(ws *websocket.Conn, gen int) {
	defer n.wg.Done()
	defer n.down(gen)
	for {
		_, data, err := ws.Read(context.Background())
		if err != nil {
			return
		}
		var env proto.Envelope
		if json.Unmarshal(data, &env) != nil {
			continue
		}
		switch env.Type {
		case proto.MsgJobStart:
			var spec proto.JobSpec
			if json.Unmarshal(env.Payload, &spec) != nil || len(spec.Argv) != 3 {
				continue
			}
			size, _ := strconv.ParseInt(spec.Argv[1], 10, 64)
			chunk, _ := strconv.Atoi(spec.Argv[2])
			j := &soakJob{id: spec.JobID, size: size, chunk: chunk}
			j.total = uint64((size + int64(chunk) - 1) / int64(chunk))
			n.mu.Lock()
			n.jobs[j.id] = j
			n.mu.Unlock()
			n.wg.Add(1)
			go n.runJob(j, gen)
		case proto.MsgJobCancel:
			n.mu.Lock()
			j := n.jobs[env.ID]
			n.mu.Unlock()
			if j != nil {
				j.cancelled.Store(true)
			}
		case proto.MsgTunnelOpen:
			t := &soakTunnel{n: n, id: env.ID, gen: gen, sendWin: proto.TunnelInitialWindow}
			t.cond = sync.NewCond(&t.mu)
			n.mu.Lock()
			live := n.up && n.gen == gen
			if live {
				n.tunnels[t.id] = t
			}
			n.mu.Unlock()
			if live {
				n.wg.Add(1)
				go t.run()
			}
		case proto.MsgTunnelData, proto.MsgTunnelWindow, proto.MsgTunnelClose:
			n.mu.Lock()
			t := n.tunnels[env.ID]
			n.mu.Unlock()
			if t == nil {
				continue
			}
			switch env.Type {
			case proto.MsgTunnelData:
				var d proto.TunnelData
				if json.Unmarshal(env.Payload, &d) == nil {
					t.push(d.Data)
				}
			case proto.MsgTunnelWindow:
				var w proto.TunnelWindow
				if json.Unmarshal(env.Payload, &w) == nil {
					t.grant(w.Bytes)
				}
			default:
				t.close()
			}
		}
	}
}

func (n *soakNode) runJob(j *soakJob, gen int) {
	defer n.wg.Done()
	seq := uint64(1)
	_ = n.send(gen, proto.MsgJobState, j.id, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	exit := proto.JobExit{}
	for {
		cur, ok := n.waitUp()
		if !ok {
			return
		}
		if cur != gen {
			// A new connection: what no pong has covered is sent
			// again, with its original Seq.
			seq = j.proven.Load() + 1
			gen = cur
		}
		if j.cancelled.Load() {
			exit = proto.JobExit{ExitCode: 130, Reason: "cancelled"}
			break
		}
		if seq > j.total {
			break
		}
		if n.send(gen, proto.MsgJobOutput, j.id, proto.JobOutput{Stream: "stdout", Seq: seq, Data: soakChunk(seq, j.chunkLen(seq))}) != nil {
			continue
		}
		n.wrote(j, gen, seq, false)
		seq++
	}
	// Marked as finished before the exit is written: from here on every
	// new connection resends the end of the job until it counts as
	// delivered. The loop covers a hello that still listed the job as
	// running because it was built just before this point.
	n.mu.Lock()
	j.finished, j.exit = true, exit
	n.mu.Unlock()
	for {
		cur, ok := n.waitUp()
		if !ok {
			return
		}
		if n.send(cur, proto.MsgJobExit, j.id, exit) == nil {
			n.wrote(j, cur, 0, true)
			return
		}
	}
}

// soakTunnel echoes what it receives, within the window the hub grants, and
// grants the hub what it has echoed.
type soakTunnel struct {
	n   *soakNode
	id  string
	gen int

	mu      sync.Mutex
	cond    *sync.Cond
	pend    [][]byte
	sendWin int
	closed  bool
}

func (t *soakTunnel) push(data []byte) {
	t.mu.Lock()
	t.pend = append(t.pend, data)
	t.cond.Broadcast()
	t.mu.Unlock()
}

func (t *soakTunnel) grant(n int) {
	t.mu.Lock()
	t.sendWin += n
	t.cond.Broadcast()
	t.mu.Unlock()
}

func (t *soakTunnel) close() {
	t.mu.Lock()
	t.closed = true
	t.cond.Broadcast()
	t.mu.Unlock()
}

func (t *soakTunnel) run() {
	defer t.n.wg.Done()
	if t.n.send(t.gen, proto.MsgTunnelOpened, t.id, nil) != nil {
		return
	}
	echoed := 0
	for {
		t.mu.Lock()
		for !t.closed && (len(t.pend) == 0 || t.sendWin == 0) {
			if echoed > 0 {
				break // grant before waiting, or the hub may wait for us
			}
			t.cond.Wait()
		}
		if t.closed {
			t.mu.Unlock()
			return
		}
		var data []byte
		if len(t.pend) > 0 && t.sendWin > 0 {
			data = t.pend[0]
			if len(data) > t.sendWin {
				t.pend[0] = data[t.sendWin:]
				data = data[:t.sendWin]
			} else {
				t.pend = t.pend[1:]
			}
			t.sendWin -= len(data)
		}
		idle := len(t.pend) == 0 || t.sendWin == 0
		t.mu.Unlock()
		if data != nil {
			if t.n.send(t.gen, proto.MsgTunnelData, t.id, proto.TunnelData{Data: data}) != nil {
				return
			}
			echoed += len(data)
		}
		if echoed >= 256<<10 || (idle && echoed > 0) {
			if t.n.send(t.gen, proto.MsgTunnelWindow, t.id, proto.TunnelWindow{Bytes: echoed}) != nil {
				return
			}
			echoed = 0
		}
	}
}

// ------------------------------------------------------------- the plan

type soakKind int

const (
	soakNormal soakKind = iota
	soakUnread          // the handle is never read while the job runs
	soakFollow          // a slow follower reads the stored output alongside
	soakCancel          // canceled while running
)

type soakSpec struct {
	session int
	size    int64
	chunk   int
	kind    soakKind
}

type soakResult struct {
	spec     soakSpec
	err      error
	attempts int
	lost     int // attempts that ended with node_lost
	refused  int // attempts Run gave up on (start_failed)
	bytes    int64
	lostWhy  []string
	started  time.Time // when the first attempt was handed to a node
	done     time.Duration
}

func (sp soakSpec) argv() string { return fmt.Sprintf("%d/%d/kind%d", sp.size, sp.chunk, sp.kind) }

func soakRequest(sp soakSpec) core.JobRequest {
	return core.JobRequest{
		ProjectID: "soak", SessionID: fmt.Sprintf("session-%02d", sp.session), Dir: "/soak",
		Argv: []string{"soak", strconv.FormatInt(sp.size, 10), strconv.Itoa(sp.chunk)},
	}
}

// soakVerify reads a job's messages and checks that every chunk arrives
// exactly once, in order and intact. It returns the output bytes and the
// exit.
func soakVerify(ch <-chan core.JobMessage, sp soakSpec, pace time.Duration) (int64, *proto.JobExit, error) {
	var next uint64 = 1
	var n int64
	var exit *proto.JobExit
	var problem error
	for m := range ch {
		if pace > 0 {
			time.Sleep(pace)
		}
		switch {
		case m.Exit != nil:
			exit = m.Exit
		case m.Output != nil && problem == nil:
			o := m.Output
			switch {
			case o.Seq == 0:
				problem = fmt.Errorf("marker in the output: %q", o.Data)
			case o.Seq != next:
				problem = fmt.Errorf("chunk %d arrived where %d was expected", o.Seq, next)
			case !soakChunkOK(o.Seq, o.Data):
				problem = fmt.Errorf("chunk %d is corrupt (%d bytes)", o.Seq, len(o.Data))
			}
			next++
			n += int64(len(o.Data))
		}
	}
	return n, exit, problem
}

func soakRunOne(svc *Service, sp soakSpec, t0 time.Time) soakResult {
	res := soakResult{spec: sp}
	ctx := context.Background()
	for res.attempts < 6 {
		res.attempts++
		h, err := svc.Run(ctx, soakRequest(sp))
		if err != nil {
			// The node dropped during the handover more often than
			// Tunables.StartAttempts allows; the session tries again,
			// as an agent would.
			if strings.Contains(err.Error(), "could not be started") {
				res.refused++
				continue
			}
			res.err = fmt.Errorf("Run: %w", err)
			return res
		}
		if res.started.IsZero() {
			res.started = time.Now()
		}
		id := h.Job().ID
		var n int64
		var exit *proto.JobExit
		var problem error
		switch sp.kind {
		case soakUnread:
			// Nobody reads the handle; the stored output must be whole.
			if _, err := h.Wait(ctx); err != nil {
				res.err = err
				return res
			}
			stored, err := svc.Output(ctx, id, false)
			if err != nil {
				res.err = err
				return res
			}
			n, exit, problem = soakVerify(stored, sp, 0)
			for range h.Output() { // let the handle's goroutine go
			}
		case soakFollow:
			slow, err := svc.Output(ctx, id, true)
			if err != nil {
				res.err = err
				return res
			}
			followed := make(chan error, 1)
			go func() {
				// The follower may lose messages (with a marker) but
				// must end with the exit.
				_, exit, _ := soakVerify(slow, sp, 2*time.Millisecond)
				if exit == nil {
					followed <- errors.New("the slow follower's stream ended without the exit")
					return
				}
				followed <- nil
			}()
			n, exit, problem = soakVerify(h.Output(), sp, 0)
			if err := <-followed; err != nil && problem == nil {
				problem = err
			}
		case soakCancel:
			go func() {
				time.Sleep(50 * time.Millisecond)
				_ = svc.CancelJob(ctx, id)
			}()
			n, exit, problem = soakVerify(h.Output(), sp, 0)
		default:
			n, exit, problem = soakVerify(h.Output(), sp, 0)
		}
		final, err := h.Wait(ctx)
		if err != nil {
			res.err = err
			return res
		}
		if final.Reason == reasonNodeLost {
			// job.start (or everything after it) was lost with the
			// connection and the helper came back without the job.
			res.lost++
			res.lostWhy = append(res.lostWhy, fmt.Sprintf("%s after %d bytes: %s", sp.argv(), n, final.Error))
			continue
		}
		res.bytes = n
		res.done = time.Since(t0)
		rec := h.Job()
		switch {
		case problem != nil:
			res.err = fmt.Errorf("job %s: %w", id, problem)
		case exit == nil:
			res.err = fmt.Errorf("job %s: the output ended without the exit", id)
		case sp.kind == soakCancel:
			if rec.State != core.JobCanceled {
				res.err = fmt.Errorf("job %s: canceled job ended as %s (%+v)", id, rec.State, final)
			}
		case rec.State != core.JobDone || final.ExitCode != 0:
			res.err = fmt.Errorf("job %s: ended as %s with %+v", id, rec.State, final)
		case n != sp.size:
			res.err = fmt.Errorf("job %s: %d bytes of output, want %d", id, n, sp.size)
		}
		return res
	}
	res.err = fmt.Errorf("gave up after %d attempts (%d lost, %d refused)", res.attempts, res.lost, res.refused)
	return res
}

func soakTunnelRun(svc *Service, nodeID string, total int64) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	conn, err := svc.Dial(ctx, nodeID, "", 8080)
	if err != nil {
		return err
	}
	defer conn.Close()
	werr := make(chan error, 1)
	go func() {
		for off := int64(0); off < total; {
			at := int(off % int64(len(soakBlock)))
			n := int(min(int64(len(soakBlock)-at), total-off))
			if _, err := conn.Write(soakBlock[at : at+n]); err != nil {
				werr <- fmt.Errorf("write at %d: %w", off, err)
				return
			}
			off += int64(n)
		}
		werr <- nil
	}()
	buf := make([]byte, 64<<10)
	for off := int64(0); off < total; {
		n, err := conn.Read(buf[:min(int64(len(buf)), total-off)])
		if err != nil {
			return fmt.Errorf("read at %d: %w", off, err)
		}
		for i := 0; i < n; {
			at := int((off + int64(i)) % int64(len(soakBlock)))
			m := min(n-i, len(soakBlock)-at)
			if !bytes.Equal(buf[i:i+m], soakBlock[at:at+m]) {
				return fmt.Errorf("echo differs at offset %d", off+int64(i))
			}
			i += m
		}
		off += int64(n)
	}
	return <-werr
}

func TestSoak(t *testing.T) {
	if testing.Short() {
		t.Skip("soak test is skipped with -short")
	}
	procs := 4
	if v, err := strconv.Atoi(os.Getenv("GALACTUS_SOAK_PROCS")); err == nil && v > 0 {
		procs = v
	}
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(procs))

	const (
		nodeCount   = 30
		stableCount = 6 // carry the tunnels, which do not survive a drop by design
		sessions    = 20
		jobCount    = 500
		tunnelCount = 8
	)
	bigBytes, tunnelBytes, scale := int64(100<<20), int64(64<<20), int64(1)
	if raceEnabled {
		// The race detector makes the data paths an order of magnitude
		// slower; the interleavings matter there, not the volume.
		bigBytes, tunnelBytes, scale = 6<<20, 2<<20, 16
	}

	// The plan: 25 jobs per session, mixed sizes.
	rng := rand.New(rand.NewSource(42))
	var plan []soakSpec
	var wantBytes int64
	for i := 0; i < jobCount; i++ {
		sp := soakSpec{session: i % sessions, kind: soakNormal}
		switch {
		case i < 4: // "a few 100 MiB streams"
			sp.size, sp.chunk = bigBytes, 32<<10
		case i < 9:
			sp.size, sp.chunk, sp.kind = (12<<20)/scale, 32<<10, soakUnread
		case i < 14:
			sp.size, sp.chunk, sp.kind = (12<<20)/scale, 32<<10, soakFollow
		case i < 24:
			sp.size, sp.chunk, sp.kind = 64<<20, 4<<10, soakCancel
		case i%10 == 0:
			sp.size, sp.chunk = 0, 1<<10 // no output at all
		case i%10 < 6:
			sp.size, sp.chunk = int64(1+rng.Intn(64))<<10, 1<<10
		case i%10 < 9:
			sp.size, sp.chunk = (1<<20)/scale+int64(rng.Intn(1000)), 4<<10
		default:
			sp.size, sp.chunk = (8<<20)/scale+int64(rng.Intn(1000)), 32<<10
		}
		sp.size &^= 15 // no chunk shorter than the sequence number in it
		if sp.kind != soakCancel {
			wantBytes += sp.size
		}
		plan = append(plan, sp)
	}

	store := newMemStore()
	r := newRigBus(t, store, discardBus{}, func(s *Service) {
		// Defaults everywhere except the two test-rig shortcuts undone
		// here: the soak runs with production timings.
		s.cancelGrace = 30 * time.Second
		s.stallWait = 2 * time.Second
		s.ReattachSettle = 10 * time.Second
		s.pruneEvery = 5 * time.Second
		s.limiter = newRateLimiter(1000, time.Minute) // thirty enrolments from one address
	})
	runtime.GC()
	time.Sleep(100 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)

	nodes := make([]*soakNode, nodeCount)
	for i := range nodes {
		nodes[i] = newSoakNode(r, fmt.Sprintf("node-%02d", i))
		if err := nodes[i].connect(); err != nil {
			t.Fatalf("connect %s: %v", nodes[i].name, err)
		}
	}
	eventually(t, func() bool {
		list, _ := r.svc.List(context.Background())
		online := 0
		for _, n := range list {
			if n.Online {
				online++
			}
		}
		return online == nodeCount
	})

	// Peak heap, sampled.
	var peakHeap atomic.Uint64
	stopSampling := make(chan struct{})
	var bg sync.WaitGroup
	bg.Add(1)
	go func() {
		defer bg.Done()
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stopSampling:
				return
			case <-tick.C:
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				if m.HeapInuse > peakHeap.Load() {
					peakHeap.Store(m.HeapInuse)
				}
			}
		}
	}()

	// Nodes drop and come back at random, all but the stable ones.
	stopDropping := make(chan struct{})
	var drops atomic.Int64
	bg.Add(1)
	go func() {
		defer bg.Done()
		drng := rand.New(rand.NewSource(7))
		var wg sync.WaitGroup
		defer wg.Wait()
		for {
			select {
			case <-stopDropping:
				return
			case <-time.After(time.Duration(100+drng.Intn(300)) * time.Millisecond):
			}
			n := nodes[stableCount+drng.Intn(nodeCount-stableCount)]
			away := time.Duration(10+drng.Intn(250)) * time.Millisecond
			if !n.cycling.CompareAndSwap(false, true) {
				continue // still on its way back from the last drop
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() {
					n.cycling.Store(false)
					n.mu.Lock()
					n.cond.Broadcast()
					n.mu.Unlock()
				}()
				n.drop()
				drops.Add(1)
				time.Sleep(away)
				for i := 0; i < 50; i++ {
					n.mu.Lock()
					up := n.up
					n.mu.Unlock()
					if up || n.connect() == nil {
						n.reconnects.Add(1)
						return
					}
					time.Sleep(50 * time.Millisecond)
				}
				t.Errorf("%s could not reconnect", n.name)
			}()
		}
	}()

	t0 := time.Now()
	results := make(chan soakResult, len(plan))
	for _, sp := range plan {
		go func() { results <- soakRunOne(r.svc, sp, t0) }()
	}
	tunnelErrs := make(chan error, tunnelCount)
	for i := 0; i < tunnelCount; i++ {
		go func() { tunnelErrs <- soakTunnelRun(r.svc, nodes[i%stableCount].id, tunnelBytes) }()
	}

	// No deadlock: everything ends, or the goroutines say where it hangs.
	watchdog := time.AfterFunc(8*time.Minute, func() {
		pprof.Lookup("goroutine").WriteTo(os.Stderr, 1)
		panic("soak test did not finish: deadlock or livelock")
	})
	var all []soakResult
	var jobsDone time.Duration
	for range plan {
		res := <-results
		if res.err != nil {
			t.Errorf("session %d, %d bytes: %v", res.spec.session, res.spec.size, res.err)
		}
		all = append(all, res)
	}
	jobsDone = time.Since(t0)
	for i := 0; i < tunnelCount; i++ {
		if err := <-tunnelErrs; err != nil {
			t.Errorf("tunnel: %v", err)
		}
	}
	tunnelsDone := time.Since(t0)
	watchdog.Stop()
	close(stopDropping)
	close(stopSampling)
	bg.Wait()
	st := r.svc.Stats()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	const mib = 1 << 20
	// ---- what the hub must guarantee
	var gotBytes int64
	attempts, lost, refused := 0, 0, 0
	for _, res := range all {
		if res.spec.kind != soakCancel {
			gotBytes += res.bytes
		}
		attempts += res.attempts
		lost += res.lost
		for _, why := range res.lostWhy {
			t.Logf("lost attempt: %s", why)
		}
		refused += res.refused
	}
	if gotBytes != wantBytes {
		t.Errorf("consumers verified %d bytes of output, the jobs wrote %d", gotBytes, wantBytes)
	}
	if st.QueueLength != 0 || st.OpenJobs != 0 {
		t.Errorf("after the run: %d queued, %d open jobs", st.QueueLength, st.OpenJobs)
	}
	if st.Total.TunnelBytesIn != uint64(tunnelCount)*uint64(tunnelBytes) || st.Total.TunnelBytesOut != st.Total.TunnelBytesIn {
		t.Errorf("tunnel bytes in %d, out %d, want %d each", st.Total.TunnelBytesIn, st.Total.TunnelBytesOut, int64(tunnelCount)*tunnelBytes)
	}
	// A job is only ever lost because its job.start went down with a
	// connection; that must stay the exception.
	if lost+refused > jobCount/10 {
		t.Errorf("%d attempts were lost and %d refused: too many for %d drops", lost, refused, drops.Load())
	}

	// Fairness: all sessions queue their 25 jobs at once. In the order in
	// which jobs were handed to nodes, no session may be ahead of or behind
	// its fair share by more than a few jobs at any point.
	sort.Slice(all, func(a, b int) bool { return all[a].started.Before(all[b].started) })
	counts := make([]int, sessions)
	worst := 0.0
	for k, res := range all {
		counts[res.spec.session]++
		fair := float64(k+1) / sessions
		for _, c := range counts {
			worst = max(worst, float64(c)-fair, fair-float64(c))
		}
	}
	const fairnessBound = 6
	if worst > fairnessBound {
		t.Errorf("a session was %.1f jobs away from its fair share, bound %d", worst, fairnessBound)
	}

	// ---- capacity, with the chaos over: how much the hub moves when
	// nothing else limits it.
	steady := func(streams int, size int64, chunk int) (mibPerSec, allocsPerMiB, bytesPerMiB float64) {
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		start := time.Now()
		res := make(chan soakResult, streams)
		for i := 0; i < streams; i++ {
			go func() { res <- soakRunOne(r.svc, soakSpec{session: i, size: size, chunk: chunk}, start) }()
		}
		for i := 0; i < streams; i++ {
			if got := <-res; got.err != nil {
				t.Errorf("steady phase: %v", got.err)
			}
		}
		took := time.Since(start).Seconds()
		runtime.ReadMemStats(&m1)
		total := float64(int64(streams)*size) / mib
		return total / took, float64(m1.Mallocs-m0.Mallocs) / total, float64(m1.TotalAlloc-m0.TotalAlloc) / mib / total
	}
	streamBytes := int64(256 << 20)
	burst := 2000
	if raceEnabled {
		streamBytes, burst = 4<<20, 200
	}
	one, oneAllocs, oneBytes := steady(1, streamBytes, 32<<10)
	eight, eightAllocs, eightBytes := steady(8, streamBytes/2, 32<<10)
	small, _, _ := steady(8, streamBytes/8, 1<<10)
	burstStart := time.Now()
	burstRes := make(chan soakResult, burst)
	for i := 0; i < burst; i++ {
		go func() {
			burstRes <- soakRunOne(r.svc, soakSpec{session: i % sessions, size: 1 << 10, chunk: 1 << 10}, burstStart)
		}()
	}
	for i := 0; i < burst; i++ {
		if got := <-burstRes; got.err != nil {
			t.Errorf("burst phase: %v", got.err)
		}
	}
	jobsPerSec := float64(burst) / time.Since(burstStart).Seconds()

	// ---- resources
	kicked := int64(0)
	for _, n := range nodes {
		kicked += n.kicked.Load()
		n.stop()
	}
	// The hub closes a connection when a ping goes unanswered or a write
	// does not complete: under load that would mean its own read loops
	// did not get to run.
	if kicked > 0 {
		t.Errorf("the hub closed %d connections of healthy nodes", kicked)
	}
	deadline := time.Now().Add(20 * time.Second)
	goroutines := runtime.NumGoroutine()
	for goroutines > baseGoroutines+2 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		goroutines = runtime.NumGoroutine()
	}
	if goroutines > baseGoroutines+2 {
		pprof.Lookup("goroutine").WriteTo(os.Stderr, 1)
		t.Errorf("%d goroutines after the run, %d before it", goroutines, baseGoroutines)
	}
	runtime.GC()
	var end runtime.MemStats
	runtime.ReadMemStats(&end)
	// 8 GiB machine, shared with the agents: the hub, with thirty fake
	// helpers and all consumers in the same process, must stay far below.
	const heapBound = 1 << 30
	if peakHeap.Load() > heapBound {
		t.Errorf("peak heap %d MiB, bound %d MiB", peakHeap.Load()/mib, heapBound/mib)
	}
	if end.HeapInuse > base.HeapInuse+64*mib {
		t.Errorf("heap in use after the run and a GC: %d MiB, before it %d MiB", end.HeapInuse/mib, base.HeapInuse/mib)
	}

	outMiB := float64(st.Total.OutputBytes) / mib
	tunMiB := float64(st.Total.TunnelBytesIn+st.Total.TunnelBytesOut) / mib
	allMiB := outMiB + tunMiB
	t.Logf("GOMAXPROCS=%d race=%v: %d nodes, %d jobs from %d sessions, %d drops, %d reconnects seen by the hub",
		procs, raceEnabled, nodeCount, jobCount, sessions, drops.Load(), st.Total.Reconnects)
	t.Logf("chaos phase: %.0f MiB of job output in %.1fs = %.1f MiB/s; %.1f jobs/s (%d attempts, %d requeued, %d lost, %d refused); the time is mostly settle windows, not load",
		outMiB, jobsDone.Seconds(), outMiB/jobsDone.Seconds(), float64(jobCount)/jobsDone.Seconds(), attempts, st.Total.JobsRequeued, lost, refused)
	t.Logf("steady throughput of job output, end to end (fake node, TLS, hub, log on disk, consumer):")
	t.Logf("  1 stream, 32 KiB chunks:  %6.1f MiB/s, %5.0f allocs and %.2f MiB allocated per MiB", one, oneAllocs, oneBytes)
	t.Logf("  8 streams, 32 KiB chunks: %6.1f MiB/s, %5.0f allocs and %.2f MiB allocated per MiB", eight, eightAllocs, eightBytes)
	t.Logf("  8 streams, 1 KiB chunks:  %6.1f MiB/s", small)
	t.Logf("  %d jobs of 1 KiB from %d sessions: %.0f jobs/s", burst, sessions, jobsPerSec)
	t.Logf("tunnels: %.0f MiB (both directions) in %.1fs", tunMiB, tunnelsDone.Seconds())
	t.Logf("heap: peak %d MiB in use (whole test process), %d MiB after GC, %d MiB before",
		peakHeap.Load()/mib, end.HeapInuse/mib, base.HeapInuse/mib)
	t.Logf("allocations (whole test process, fake nodes included): %.0f allocs and %.2f MiB allocated per MiB of payload",
		float64(after.Mallocs-base.Mallocs)/allMiB, float64(after.TotalAlloc-base.TotalAlloc)/mib/allMiB)
	t.Logf("fairness: worst distance of a session from its fair share: %.1f jobs (bound %d)", worst, fairnessBound)
	t.Logf("goroutines: %d before, %d after", baseGoroutines, goroutines)
}
