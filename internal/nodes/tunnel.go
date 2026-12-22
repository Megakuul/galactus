package nodes

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// tunnelGrant is how many consumed bytes are collected before the node is
// granted them back. A quarter of the window keeps window messages rare and
// can never leave the node waiting: a sender that has used its whole window
// has at least three quarters of it still unread here.
const tunnelGrant = proto.TunnelInitialWindow / 4

// Dial opens a TCP connection to a port on a node, carried over the node's
// WebSocket. It returns once the node confirmed that the port accepted the
// connection, or with the node's error when it did not. jobID scopes the
// connection to that job's network namespace and must be an open job on the
// node; empty means the node's localhost.
func (s *Service) Dial(ctx context.Context, nodeID, jobID string, port int) (io.ReadWriteCloser, error) {
	if port < 1 || port > 65535 {
		return nil, invalidf("port %d", port)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c, err := s.connOf(nodeID, jobID)
	if err != nil {
		return nil, err
	}
	t := &tunnel{
		id: core.NewID(), c: c, limit: s.tunnelBufferBytes,
		sendWin: proto.TunnelInitialWindow,
		openCh:  make(chan struct{}),
	}
	t.cond = sync.NewCond(&t.mu)
	c.tmu.Lock()
	if c.gone != "" {
		c.tmu.Unlock()
		return nil, errors.New(c.gone)
	}
	c.tunnels[t.id] = t
	c.tmu.Unlock()
	s.ctr.tunnels.Add(1)
	c.ns.ctr.tunnels.Add(1)
	if err := c.send(proto.MsgTunnelOpen, t.id, proto.TunnelOpen{JobID: jobID, Port: port}); err != nil {
		c.forget(t)
		return nil, err
	}
	timer := time.NewTimer(s.tunnelOpenTimeout)
	defer timer.Stop()
	select {
	case <-t.openCh:
		t.mu.Lock()
		err := t.err
		opened := t.opened
		t.mu.Unlock()
		if !opened {
			// Refused, or the node went away. Nothing was ever open, so
			// there is nothing to tell the node.
			t.abandon(false)
			if err == nil || err == io.EOF {
				err = fmt.Errorf("node %q closed the tunnel before it was open", c.nodeName)
			}
			return nil, fmt.Errorf("port %d: %w", port, err)
		}
		return t, nil
	case <-ctx.Done():
		t.abandon(true)
		return nil, ctx.Err()
	case <-timer.C:
		t.abandon(true)
		return nil, fmt.Errorf("node %q did not answer the request to open port %d within %s", c.nodeName, port, s.tunnelOpenTimeout)
	}
}

// connOf returns the node's connection. With a job ID it also checks that
// the job is open on that node.
func (s *Service) connOf(idOrName, jobID string) (*conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ns := s.findLocked(idOrName)
	if ns == nil {
		return nil, fmt.Errorf("node %q: %w", idOrName, core.ErrNotFound)
	}
	if jobID != "" {
		if j := ns.jobs[jobID]; j == nil || !j.started {
			return nil, fmt.Errorf("job %q is not an open job on node %q: %w", jobID, ns.node.Name, core.ErrNotFound)
		}
	}
	if ns.conn == nil {
		return nil, fmt.Errorf("node %q is offline", ns.node.Name)
	}
	return ns.conn, nil
}

func (c *conn) forget(t *tunnel) {
	c.tmu.Lock()
	if c.tunnels[t.id] == t {
		delete(c.tunnels, t.id)
	}
	c.tmu.Unlock()
}

func (c *conn) tunnel(id string) *tunnel {
	c.tmu.Lock()
	defer c.tmu.Unlock()
	return c.tunnels[id]
}

// The on* methods run on the read loop and never block.

func (c *conn) onTunnelOpened(id string) {
	if t := c.tunnel(id); t != nil {
		t.markOpen()
	}
}

func (c *conn) onTunnelWindow(id string, n int) {
	if t := c.tunnel(id); t != nil && n > 0 {
		t.grant(n)
	}
}

func (c *conn) onTunnelData(id string, data []byte) {
	t := c.tunnel(id)
	if t == nil {
		return // closed locally; the close is on its way to the node
	}
	c.s.ctr.tunnelBytesIn.Add(uint64(len(data)))
	c.ns.ctr.tunnelBytesIn.Add(uint64(len(data)))
	if !t.push(data) {
		c.forget(t)
		c.sendAsync(proto.MsgTunnelClose, id, proto.TunnelClose{Error: "control plane: more data than the tunnel window allows"})
	}
}

func (c *conn) onTunnelClose(id string, tc proto.TunnelClose) {
	t := c.tunnel(id)
	if t == nil {
		return
	}
	c.forget(t)
	if tc.Error != "" {
		t.fail(fmt.Errorf("node %q: %s", c.nodeName, tc.Error))
	} else {
		t.fail(io.EOF)
	}
}

// tunnel is the control-plane end of one multiplexed TCP connection.
//
// Flow control is the protocol's: each side may send
// proto.TunnelInitialWindow bytes and then waits for tunnel.window. Write
// spends the window the node granted; Read grants the node what the local
// reader consumed. A node that keeps to its window can therefore never have
// more than one window buffered here, however slowly the reader reads, and
// the read loop never has to wait for a tunnel. limit is the safety net for a
// helper that does not keep to it: such a tunnel is closed.
type tunnel struct {
	id    string
	c     *conn
	limit int

	mu       sync.Mutex
	cond     *sync.Cond // readers wait for data, writers for window
	chunks   [][]byte
	size     int
	consumed int   // read locally and not yet granted back to the node
	sendWin  int   // bytes the node still lets us send
	err      error // why no more data will arrive; io.EOF for a clean close
	closed   bool  // Close was called
	opened   bool  // the node confirmed the connection

	openCh   chan struct{} // closed when opened or failed
	openOnce sync.Once

	wmu sync.Mutex // keeps one Write's chunks together
}

func (t *tunnel) markOpen() {
	t.mu.Lock()
	if t.err == nil {
		t.opened = true
	}
	t.mu.Unlock()
	t.openOnce.Do(func() { close(t.openCh) })
}

func (t *tunnel) grant(n int) {
	t.mu.Lock()
	// Bounded so a hostile peer cannot overflow the counter.
	t.sendWin = min(t.sendWin+n, 1<<30)
	t.cond.Broadcast()
	t.mu.Unlock()
}

// push appends inbound data. It reports false when the tunnel had to be
// failed because the node sent far beyond its window.
func (t *tunnel) push(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err != nil || t.closed {
		return true // already over; nothing to report twice
	}
	if t.size+len(data) > t.limit {
		t.err = errors.New("tunnel closed: the node sent more data than the tunnel window allows")
		t.chunks, t.size = nil, 0
		t.cond.Broadcast()
		return false
	}
	t.chunks = append(t.chunks, data)
	t.size += len(data)
	t.cond.Broadcast()
	return true
}

// fail ends the inbound side. Data already buffered can still be read.
func (t *tunnel) fail(err error) {
	t.mu.Lock()
	if t.err == nil {
		t.err = err
	}
	t.cond.Broadcast()
	t.mu.Unlock()
	t.openOnce.Do(func() { close(t.openCh) })
}

func (t *tunnel) Read(p []byte) (int, error) {
	t.mu.Lock()
	for {
		if t.closed {
			t.mu.Unlock()
			return 0, io.ErrClosedPipe
		}
		if len(t.chunks) > 0 {
			break
		}
		if t.err != nil {
			err := t.err
			t.mu.Unlock()
			return 0, err
		}
		if len(p) == 0 {
			t.mu.Unlock()
			return 0, nil
		}
		t.cond.Wait()
	}
	n := copy(p, t.chunks[0])
	if n == len(t.chunks[0]) {
		t.chunks[0] = nil
		t.chunks = t.chunks[1:]
	} else {
		t.chunks[0] = t.chunks[0][n:]
	}
	t.size -= n
	t.consumed += n
	give := 0
	// Once the node has closed there is nobody to grant to.
	if t.consumed >= tunnelGrant && t.err == nil {
		give, t.consumed = t.consumed, 0
	}
	t.mu.Unlock()
	if give > 0 {
		// If this cannot be written the connection is dying and the
		// tunnel with it.
		_ = t.c.send(proto.MsgTunnelWindow, t.id, proto.TunnelWindow{Bytes: give})
	}
	return n, nil
}

// Write sends within the window the node granted and waits for more when it
// is used up; a node whose port does not take the data stops granting, which
// is the backpressure. It returns early when the tunnel ends.
func (t *tunnel) Write(p []byte) (int, error) {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	written := 0
	for len(p) > 0 {
		t.mu.Lock()
		for t.sendWin == 0 && !t.closed && t.err == nil {
			t.cond.Wait()
		}
		closed, err := t.closed, t.err
		n := min(len(p), tunnelChunk, t.sendWin)
		if !closed && err == nil {
			t.sendWin -= n
		}
		t.mu.Unlock()
		if closed {
			return written, io.ErrClosedPipe
		}
		if err != nil {
			if err == io.EOF {
				err = io.ErrClosedPipe
			}
			return written, err
		}
		if err := t.c.send(proto.MsgTunnelData, t.id, proto.TunnelData{Data: p[:n]}); err != nil {
			return written, err
		}
		t.c.s.ctr.tunnelBytesOut.Add(uint64(n))
		t.c.ns.ctr.tunnelBytesOut.Add(uint64(n))
		written += n
		p = p[n:]
	}
	return written, nil
}

func (t *tunnel) Close() error {
	t.abandon(true)
	return nil
}

// abandon ends the tunnel from this side. tell says whether the node should
// hear about it; it never does when the node ended the tunnel itself.
func (t *tunnel) abandon(tell bool) {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	over := t.err != nil
	t.chunks, t.size = nil, 0
	t.cond.Broadcast()
	t.mu.Unlock()
	t.c.forget(t)
	if over || !tell {
		return
	}
	// Best effort: if this cannot be written the connection is dying and
	// the node drops its tunnels with it.
	_ = t.c.send(proto.MsgTunnelClose, t.id, proto.TunnelClose{})
}

// Screenshot asks a node for a PNG of its screen.
func (s *Service) Screenshot(ctx context.Context, nodeID string) ([]byte, error) {
	c, err := s.connOf(nodeID, "")
	if err != nil {
		return nil, err
	}
	// The request ID travels as Envelope.ID and the result echoes it, so
	// results cannot be mixed up between concurrent or abandoned requests.
	id := core.NewID()
	ch := make(chan proto.Screenshot, 1)
	c.tmu.Lock()
	if c.gone != "" {
		c.tmu.Unlock()
		return nil, errors.New(c.gone)
	}
	c.shots[id] = ch
	c.tmu.Unlock()
	defer func() {
		c.tmu.Lock()
		delete(c.shots, id)
		c.tmu.Unlock()
	}()

	if err := c.send(proto.MsgScreenshot, id, nil); err != nil {
		return nil, err
	}
	timer := time.NewTimer(s.screenshotTimeout)
	defer timer.Stop()
	select {
	case shot := <-ch:
		if shot.Error != "" {
			return nil, fmt.Errorf("screenshot on node %q failed: %s", c.nodeName, shot.Error)
		}
		if len(shot.PNG) == 0 {
			return nil, fmt.Errorf("node %q returned an empty screenshot", c.nodeName)
		}
		return shot.PNG, nil
	case <-timer.C:
		return nil, fmt.Errorf("node %q did not deliver a screenshot within %s", c.nodeName, s.screenshotTimeout)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// onScreenshot hands a result to the request whose ID it echoes. A result
// with an unknown or missing ID belongs to a request that was given up.
func (c *conn) onScreenshot(id string, shot proto.Screenshot) {
	c.tmu.Lock()
	ch := c.shots[id]
	delete(c.shots, id)
	c.tmu.Unlock()
	if ch != nil {
		ch <- shot
	}
}
