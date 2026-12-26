package nodes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

const (
	// maxMessageBytes bounds one WebSocket message from a node. Screenshots
	// travel as base64 PNG inside one message, so this is generous.
	maxMessageBytes = 64 << 20
	// tunnelChunk is the largest payload of one tunnel.data message we send.
	tunnelChunk = 32 << 10
	// maxReportBytes bounds a hello, capabilities or load payload. These are
	// kept in memory per node, stored and published on the bus, so a node
	// must not be able to make them large. A real report is a few KiB.
	maxReportBytes = 1 << 20
	// maxHelloBytes bounds the first message of a connection: the payload
	// above and its envelope. The large limit is for nodes that have
	// introduced themselves and hold their one connection.
	maxHelloBytes = maxReportBytes + 4<<10
	// maxHandshakes is how many connections of one node may owe their hello.
	// A helper has one at a time; those before it can be leftovers of a
	// network that went away.
	maxHandshakes = 4
	// maxHelloJobs bounds the jobs a hello may list; far more than a node
	// can run.
	maxHelloJobs = 4096
	// asyncSendBacklog is how many replies of the read loop (job.cancel for
	// unknown jobs, tunnel.close) may wait to be written. A node that makes
	// more of them necessary than it reads is disconnected.
	asyncSendBacklog = 256
)

// socket is what the hub needs of a node's WebSocket (*websocket.Conn). The
// benchmark and the fuzz target put their own behind it.
type socket interface {
	Reader(ctx context.Context) (websocket.MessageType, io.Reader, error)
	Write(ctx context.Context, typ websocket.MessageType, p []byte) error
	Ping(ctx context.Context) error
	Close(code websocket.StatusCode, reason string) error
	CloseNow() error
}

// conn is one node's WebSocket.
//
// Rules that keep the hub free of deadlocks: the read loop never writes to
// the socket and never blocks for longer than Service.stallWait (and that only
// for job output; tunnels have flow control and never make it wait); writers
// hold wmu only, never Service.mu.
type conn struct {
	s        *Service
	nodeID   string
	nodeName atomic.Pointer[string] // for messages, see name; Rename replaces it
	ns       *nodeState             // set at registration, for its counters
	async    chan []byte
	ws       socket
	ctx      context.Context
	cancel   context.CancelFunc

	wmu      sync.Mutex // serialises writes; held across registration so welcome is first
	killOnce sync.Once

	// Guarded by Service.mu.
	dropped bool

	// Only touched by the read loop.
	orphans map[string]bool

	tmu     sync.Mutex
	gone    string // non-empty once the connection is dead: the reason
	tunnels map[string]*tunnel
	shots   map[string]chan proto.Screenshot // by request ID
}

func (c *conn) send(t proto.MsgType, id string, payload any) error {
	data, err := encodeEnvelope(t, id, payload)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.writeLocked(data)
}

// name is what the node is called now, readable under any lock.
func (c *conn) name() string {
	if p := c.nodeName.Load(); p != nil {
		return *p
	}
	return c.nodeID
}

func (c *conn) writeLocked(data []byte) error {
	// A write that cannot complete in time means the node is not reading;
	// the websocket library closes the connection when this context
	// expires, which the read loop then notices.
	ctx, cancel := context.WithTimeout(c.ctx, c.s.writeTimeout)
	defer cancel()
	if err := c.ws.Write(ctx, websocket.MessageText, data); err != nil {
		return fmt.Errorf("node %q is not reachable: %w", c.name(), err)
	}
	return nil
}

// sendAsync is for replies the read loop wants to make: it must not write
// itself. The backlog is bounded; a goroutine per reply would let a node that
// provokes replies and does not read them pile up goroutines without limit.
func (c *conn) sendAsync(t proto.MsgType, id string, payload any) {
	data, err := encodeEnvelope(t, id, payload)
	if err != nil {
		return
	}
	select {
	case c.async <- data:
	default:
		c.kill(websocket.StatusPolicyViolation, "too many replies are waiting to be read")
	}
}

func (c *conn) asyncLoop() {
	for {
		select {
		case <-c.ctx.Done():
			return
		case data := <-c.async:
			c.wmu.Lock()
			err := c.writeLocked(data)
			c.wmu.Unlock()
			if err != nil {
				return
			}
		}
	}
}

// kill closes the socket with a reason the helper can log. It does not wait.
func (c *conn) kill(code websocket.StatusCode, reason string) {
	c.killOnce.Do(func() {
		go func() {
			_ = c.ws.Close(code, reason)
			c.cancel()
		}()
	})
}

func (s *Service) handleConnect(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept has written the error response
	}
	ws.SetReadLimit(maxHelloBytes)
	s.serveNode(nodeID, ws)
}

// awaitHello counts a connection that has not said hello yet and ends the
// node's oldest one when there are too many. The newest is never the one to
// go: it is the one a helper that lost its network is waiting for. The
// returned function ends the count.
func (s *Service) awaitHello(nodeID string, cancel context.CancelFunc) func() {
	h := &handshake{cancel}
	s.hsmu.Lock()
	defer s.hsmu.Unlock()
	list := append(s.handshakes[nodeID], h)
	if len(list) > maxHandshakes {
		list[0].cancel()
		list = slices.Delete(list, 0, 1)
	}
	s.handshakes[nodeID] = list
	return func() {
		s.hsmu.Lock()
		defer s.hsmu.Unlock()
		left := slices.DeleteFunc(s.handshakes[nodeID], func(o *handshake) bool { return o == h })
		if len(left) == 0 {
			delete(s.handshakes, nodeID)
		} else {
			s.handshakes[nodeID] = left
		}
	}
}

type handshake struct{ cancel context.CancelFunc }

// serveNode runs one authenticated node connection until it ends.
func (s *Service) serveNode(nodeID string, ws socket) {
	hctx, hcancel := context.WithTimeout(s.bg, s.helloTimeout)
	greeted := s.awaitHello(nodeID, hcancel)
	env, err := readEnvelope(hctx, ws)
	greeted()
	hcancel()
	if err != nil {
		_ = ws.Close(websocket.StatusPolicyViolation, "expected hello")
		return
	}
	var hello proto.Hello
	if env.Type != proto.MsgHello || len(env.Payload) > maxReportBytes || json.Unmarshal(env.Payload, &hello) != nil {
		_ = ws.Close(websocket.StatusPolicyViolation, "first message must be hello")
		return
	}
	if len(hello.Jobs) > maxHelloJobs {
		_ = ws.Close(websocket.StatusPolicyViolation, "hello lists more jobs than a node can run")
		return
	}
	if hello.Protocol != proto.Version {
		_ = ws.Close(websocket.StatusPolicyViolation,
			fmt.Sprintf("protocol version %d not supported, control plane speaks %d", hello.Protocol, proto.Version))
		return
	}
	if l, ok := ws.(interface{ SetReadLimit(int64) }); ok {
		l.SetReadLimit(maxMessageBytes)
	}

	ctx, cancel := context.WithCancel(s.bg)
	defer cancel()
	c := &conn{
		s: s, nodeID: nodeID, ws: ws, ctx: ctx, cancel: cancel,
		async:   make(chan []byte, asyncSendBacklog),
		orphans: map[string]bool{},
		tunnels: map[string]*tunnel{},
		shots:   map[string]chan proto.Screenshot{},
	}
	listed := make(map[string]bool, len(hello.Jobs))
	for _, id := range hello.Jobs {
		listed[id] = true
	}

	// wmu is taken before the connection becomes visible so that nothing
	// (a limits push, a job start) can be written ahead of the welcome, and
	// the welcome carries exactly the limits current at registration.
	c.wmu.Lock()
	s.mu.Lock()
	ns := s.nodes[nodeID]
	if ns == nil || s.closed {
		s.mu.Unlock()
		c.wmu.Unlock()
		_ = ws.Close(websocket.StatusPolicyViolation, "node removed")
		return
	}
	old := ns.conn
	ns.conn = c
	c.ns = ns
	ns.connects++
	ns.connectedSince = s.now()
	name := ns.node.Name
	c.nodeName.Store(&name)
	ns.node.Capabilities = hello.Capabilities
	ns.node.HelperVersion = hello.HelperVer
	ns.node.Online = true
	ns.node.LastSeen = s.now()
	ns.node.Load = proto.Load{}
	welcome := proto.Welcome{NodeID: nodeID, Limits: ns.node.Limits}
	snap := ns.node

	// Sort the node's jobs against what the helper says it still runs.
	var reattached, lost []*job
	var cancelIDs []string
	for id, j := range ns.jobs {
		if !j.started {
			continue // Run settles these when its job.start write returns
		}
		if listed[id] {
			j.confirmed = true
			if s.reattachLocked(j, true) {
				reattached = append(reattached, j)
			}
			if j.cancelReq {
				// The cancel may have gone down with the old connection.
				cancelIDs = append(cancelIDs, id)
			}
			continue
		}
		// Not listed: the helper was restarted, or the job ended while the
		// node was away and its exit is about to follow. It gets a short
		// time to show up (see jobFor) before it counts as lost for good.
		why := fmt.Sprintf("node %q reconnected without this job: its helper was restarted or gave the job up", snap.Name)
		j.unlisted = true
		if s.loseLocked(j, s.ReattachSettle, why) {
			lost = append(lost, j)
		}
	}
	for _, id := range hello.Jobs {
		if ns.jobs[id] == nil && validJobID(id) {
			// Nobody waits for this job any more (it was canceled, given
			// up after the grace period, or belongs to a previous
			// galactusd process): it must not keep running.
			cancelIDs = append(cancelIDs, id)
			c.orphans[id] = true
		}
	}
	s.mu.Unlock()

	data, err := encodeEnvelope(proto.MsgWelcome, "", welcome)
	if err == nil {
		err = c.writeLocked(data)
	}
	c.wmu.Unlock()

	if old != nil {
		// The helper reconnected before the old connection was seen to
		// die. Its jobs were sorted above; the rest of it ends here.
		s.dropConn(old, fmt.Sprintf("node %q reconnected and its previous connection was replaced", snap.Name))
		old.kill(websocket.StatusPolicyViolation, "replaced by a newer connection of the same node")
	}
	if err != nil {
		s.dropConn(c, "connection lost during handshake")
		_ = ws.CloseNow()
		return
	}
	for _, id := range cancelIDs {
		if err := c.send(proto.MsgJobCancel, id, nil); err != nil {
			break
		}
	}
	s.log.Info("node connected", "node", snap.Name, "helper", hello.HelperVer,
		"reattached", len(reattached), "cancelled", len(cancelIDs))
	s.notifyAll(lost, detailLost)
	s.notifyAll(reattached, detailReattached)
	s.saveNodeBG(ns)
	s.bus.Publish(core.TopicNode, snap)
	s.kick()

	go c.pingLoop()
	go c.asyncLoop()
	go s.sendRemovals(ns)
	reason := c.readLoop()
	s.dropConn(c, fmt.Sprintf("node %q disconnected (%s)", snap.Name, reason))
	_ = ws.CloseNow()
}

// maxKeptFrameBuffer is the largest read buffer a connection keeps between
// messages; one that had to grow beyond it for a large message is released.
const maxKeptFrameBuffer = 1 << 20

// readFrame reads one message into *buf, which is reused from call to call
// (a fresh slice per message was a third of the hub's allocations). The
// returned slice is only valid until the next call.
func readFrame(ctx context.Context, ws socket, buf *[]byte) (websocket.MessageType, []byte, error) {
	typ, r, err := ws.Reader(ctx)
	if err != nil {
		return 0, nil, err
	}
	b := (*buf)[:0]
	if cap(b) == 0 {
		b = make([]byte, 0, 64<<10)
	}
	for {
		if len(b) == cap(b) {
			b = append(b, 0)[:len(b)]
		}
		n, err := r.Read(b[len(b):cap(b)])
		b = b[:len(b)+n]
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, nil, err
		}
	}
	if cap(b) <= maxKeptFrameBuffer {
		*buf = b
	} else {
		*buf = nil
	}
	return typ, b, nil
}

func readEnvelope(ctx context.Context, ws socket) (proto.Envelope, error) {
	var env proto.Envelope
	var buf []byte
	typ, data, err := readFrame(ctx, ws, &buf)
	if err != nil {
		return env, err
	}
	if typ != websocket.MessageText {
		return env, errors.New("binary frame")
	}
	err = json.Unmarshal(data, &env)
	return env, err
}

// pingLoop detects dead peers: a node that vanished without closing TCP
// would otherwise look online until the kernel gives up.
func (c *conn) pingLoop() {
	t := time.NewTicker(c.s.pingInterval)
	defer t.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(c.ctx, c.s.pingTimeout)
		err := c.ws.Ping(ctx)
		cancel()
		if err != nil {
			c.cancel()
			_ = c.ws.CloseNow()
			return
		}
	}
}

// readLoop dispatches messages until the connection ends and returns why.
func (c *conn) readLoop() string {
	var buf []byte
	for {
		typ, data, err := readFrame(c.ctx, c.ws, &buf)
		if err != nil {
			var ce websocket.CloseError
			switch {
			case errors.As(err, &ce):
				return fmt.Sprintf("closed: %d %s", ce.Code, ce.Reason)
			case c.ctx.Err() != nil:
				return "connection closed or timed out"
			default:
				return "connection lost"
			}
		}
		if typ != websocket.MessageText {
			continue
		}
		if !c.handleFrame(data) {
			c.kill(websocket.StatusInvalidFramePayloadData, "invalid envelope")
			return "protocol error: invalid envelope"
		}
	}
}

// handleFrame processes one message of the node. It reports false when the
// frame is not an envelope at all, which ends the connection. data is not
// kept: everything that outlives the call is copied out of it.
func (c *conn) handleFrame(data []byte) bool {
	// The two messages that carry bulk data, in their usual form; see
	// codec.go. Everything else takes the general path below.
	if id, o, ok := parseOutputFrame(data); ok {
		if j := c.jobFor(id, true); j != nil {
			c.s.onJobOutput(c.ns, j, o)
		}
		return true
	}
	if id, d, ok := parseTunnelFrame(data); ok {
		c.onTunnelData(id, d)
		return true
	}
	return c.handleFrameJSON(data)
}

// handleFrameJSON is the general path of handleFrame.
func (c *conn) handleFrameJSON(data []byte) bool {
	var env proto.Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return false
	}
	c.dispatch(env)
	return true
}

func (c *conn) dispatch(env proto.Envelope) {
	s := c.s
	switch env.Type {
	case proto.MsgCapabilities:
		var caps proto.Capabilities
		if len(env.Payload) > maxReportBytes || json.Unmarshal(env.Payload, &caps) != nil {
			return
		}
		s.onCapabilities(c, caps)
	case proto.MsgLoad:
		var l proto.Load
		if len(env.Payload) > maxReportBytes || json.Unmarshal(env.Payload, &l) != nil {
			return
		}
		s.onLoad(c, l)
	case proto.MsgJobState:
		var u proto.JobStateUpdate
		if json.Unmarshal(env.Payload, &u) != nil {
			return
		}
		if j := c.jobFor(env.ID, true); j != nil {
			s.onJobState(j, u)
		}
	case proto.MsgJobOutput:
		var o proto.JobOutput
		if json.Unmarshal(env.Payload, &o) != nil {
			return
		}
		if j := c.jobFor(env.ID, true); j != nil {
			s.onJobOutput(c.ns, j, o)
		}
	case proto.MsgJobExit:
		var e proto.JobExit
		if json.Unmarshal(env.Payload, &e) != nil {
			e = proto.JobExit{ExitCode: -1, Error: "node sent an unreadable exit message"}
		}
		// An exit for a job nobody tracks needs no cancel: the job is
		// over there too. The helper resends messages it could not prove
		// delivered, so a second exit for a job that ended here is normal.
		if j := c.jobFor(env.ID, false); j != nil {
			s.onJobExit(j, e)
		}
	case proto.MsgTunnelData:
		var d proto.TunnelData
		if json.Unmarshal(env.Payload, &d) != nil {
			return
		}
		c.onTunnelData(env.ID, d.Data)
	case proto.MsgTunnelOpened:
		c.onTunnelOpened(env.ID)
	case proto.MsgTunnelWindow:
		var w proto.TunnelWindow
		if json.Unmarshal(env.Payload, &w) != nil {
			return
		}
		c.onTunnelWindow(env.ID, w.Bytes)
	case proto.MsgTunnelClose:
		var tc proto.TunnelClose
		_ = json.Unmarshal(env.Payload, &tc)
		c.onTunnelClose(env.ID, tc)
	case proto.MsgScreenshotResult:
		var shot proto.Screenshot
		if json.Unmarshal(env.Payload, &shot) != nil {
			shot = proto.Screenshot{Error: "node sent an unreadable screenshot"}
		}
		c.onScreenshot(env.ID, shot)
	case proto.MsgWorkspacesRemoved:
		var r proto.Workspaces
		if json.Unmarshal(env.Payload, &r) == nil {
			c.onWorkspacesRemoved(r)
		}
	default:
		// Unknown types are ignored so a newer helper with additive
		// messages keeps working.
	}
}

// jobFor returns the open job with this ID on this node. A job that was
// waiting for the node to come back is re-attached by the first message about
// it: that covers a job the hello did not list because it ended while the
// node was away, whose buffered output and exit arrive now. For an ID nobody
// tracks the node is told once to cancel (if cancelUnknown): the job ended
// here and must not keep running there. Whatever the node still sends about
// such a job (a resent state or exit, the rest of its output) is ignored.
func (c *conn) jobFor(id string, cancelUnknown bool) *job {
	s := c.s
	s.mu.Lock()
	ns := s.nodes[c.nodeID]
	if ns == nil || ns.conn != c || s.closed {
		// A replaced connection has no say any more; the current one
		// carries the node's jobs. While the service closes nothing is
		// answered either: a detached job kept for the next process is
		// no longer tracked here and must not be canceled as unknown.
		s.mu.Unlock()
		return nil
	}
	j := ns.jobs[id]
	if j != nil {
		j.confirmed = true
	}
	back := j != nil && s.reattachLocked(j, false)
	s.mu.Unlock()
	if back {
		s.notify(j, detailReattached)
	}
	// Only IDs this package could have issued are remembered or answered.
	if j == nil && cancelUnknown && validJobID(id) && !c.orphans[id] {
		if len(c.orphans) > 1024 {
			c.orphans = map[string]bool{}
		}
		c.orphans[id] = true
		c.sendAsync(proto.MsgJobCancel, id, nil)
	}
	return j
}

func (s *Service) onCapabilities(c *conn, caps proto.Capabilities) {
	s.mu.Lock()
	ns := s.nodes[c.nodeID]
	if ns == nil || ns.conn != c {
		s.mu.Unlock()
		return
	}
	ns.node.Capabilities = caps
	ns.node.LastSeen = s.now()
	snap := ns.node
	s.mu.Unlock()
	s.saveNodeBG(ns)
	s.bus.Publish(core.TopicNode, snap)
	// Queued jobs may fit now, or no longer fit anywhere.
	s.kick()
}

func (s *Service) onLoad(c *conn, l proto.Load) {
	s.mu.Lock()
	ns := s.nodes[c.nodeID]
	if ns == nil || ns.conn != c {
		s.mu.Unlock()
		return
	}
	now := s.now()
	ns.node.Load = l
	ns.node.LastSeen = now
	// Load arrives every few seconds; the database only needs LastSeen
	// roughly right.
	persist := now.Sub(ns.lastPersist) >= s.lastSeenEvery
	waiting := len(s.queue) > 0
	snap := ns.node
	s.mu.Unlock()
	if persist {
		s.saveNodeBG(ns)
	}
	s.bus.Publish(core.TopicNode, snap)
	if waiting {
		s.kick()
	}
}

// dropConn detaches a dead or replaced connection: the node goes offline
// (unless a newer connection took over) and its started jobs begin to wait
// for it to reconnect; tunnels and screenshot requests end. It is idempotent.
// It does not close the socket: the caller does, with kill when the helper
// should learn why.
func (s *Service) dropConn(c *conn, reason string) {
	s.mu.Lock()
	if c.dropped {
		s.mu.Unlock()
		return
	}
	c.dropped = true
	ns := s.nodes[c.nodeID]
	var snap *core.Node
	var lost []*job
	if ns != nil && ns.conn == c {
		ns.conn = nil
		ns.connectedSince = time.Time{}
		ns.node.Online = false
		ns.node.LastSeen = s.now()
		ns.node.Load = proto.Load{}
		n := ns.node
		snap = &n
		why := fmt.Sprintf("%s and did not reconnect within %s", reason, s.ReconnectGrace)
		for _, j := range ns.jobs {
			if !j.started {
				continue // its start is still being written: Run settles it
			}
			// The helper stops ordinary jobs after its grace period but
			// keeps detached ones (dev servers) running however long the
			// connection is gone, so those are not given up on a timer:
			// they end when the helper reports it, comes back without
			// them, is removed, or the job is canceled.
			d := s.ReconnectGrace
			if j.rec.Detach {
				d = noDeadline
			}
			if s.loseLocked(j, d, why) {
				lost = append(lost, j)
			}
		}
	}
	s.mu.Unlock()

	c.tmu.Lock()
	c.gone = reason
	tunnels := c.tunnels
	shots := c.shots
	c.tunnels, c.shots = map[string]*tunnel{}, map[string]chan proto.Screenshot{}
	c.tmu.Unlock()
	for _, t := range tunnels {
		t.fail(errors.New(reason))
	}
	for _, ch := range shots {
		ch <- proto.Screenshot{Error: reason}
	}

	s.notifyAll(lost, detailLost)
	if snap != nil {
		s.log.Info("node offline", "node", snap.Name, "reason", reason, "jobs_waiting", len(lost))
		s.saveNodeBG(ns)
		s.bus.Publish(core.TopicNode, *snap)
	}
	s.kick()
}
