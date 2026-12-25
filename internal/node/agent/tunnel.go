package agent

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// tunnel is one TCP connection to a port on the node, relayed over the
// WebSocket.
//
// Flow control is by credit (proto.MsgTunnelWindow): each side may send
// proto.TunnelInitialWindow bytes and then only what the other has granted.
// The helper grants what it has written to the local service, so at most one
// window of data ever waits here per tunnel, and a slow service slows its
// own tunnel instead of the connection everything else shares.
//
// The protocol has no way to close one direction only: tunnel.close ends
// the tunnel. So when the local service ends its side (EOF), the tunnel is
// closed after its data has been sent, even if the service would still have
// read; and a tunnel.close without an error from the control plane is acted
// on after the data received before it has been written to the service.
type tunnel struct {
	id string

	mu      sync.Mutex
	cond    *sync.Cond
	conn    io.ReadWriteCloser
	in      [][]byte // received, not yet written to the service
	inBytes int
	credit  int  // bytes the helper may still send
	finish  bool // the control plane closed: write what is queued, then close
	closed  bool
	// announced: tunnel.opened was or is being sent, so a tunnel.close has
	// to travel behind it; openedQueued is closed once it is on its way.
	announced    bool
	openedQueued chan struct{}
	// cancelDial stops a connection attempt that is still in progress.
	cancelDial context.CancelFunc
}

func (t *tunnel) close() {
	t.mu.Lock()
	if !t.closed {
		t.closed = true
		if t.cancelDial != nil {
			t.cancelDial()
		}
		if t.conn != nil {
			t.conn.Close()
		}
	}
	t.mu.Unlock()
	t.cond.Broadcast()
}

func (s *session) tunnel(id string) *tunnel {
	s.tmu.Lock()
	defer s.tmu.Unlock()
	return s.tunnels[id]
}

// drop forgets a tunnel and, when it was still known, closes it; tell also
// reports the end to the control plane.
func (s *session) drop(t *tunnel, reason string, tell bool) {
	s.tmu.Lock()
	known := s.tunnels[t.id] == t
	if known {
		delete(s.tunnels, t.id)
	}
	s.tmu.Unlock()
	t.close()
	if !known || !tell {
		return
	}
	t.mu.Lock()
	announced := t.announced
	t.mu.Unlock()
	if !announced {
		// The open was refused, or ended before it was confirmed: the
		// close with its error is the whole answer.
		s.reply(proto.MsgTunnelClose, t.id, proto.TunnelClose{Error: reason})
		return
	}
	// tunnel.opened always comes before a tunnel.close: the close takes
	// the same queue, behind it. Not from this goroutine, which may be the
	// reader and must not wait for the writer.
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		select {
		case <-t.openedQueued:
			s.send(proto.MsgTunnelClose, t.id, proto.TunnelClose{Error: reason})
		case <-s.ctx.Done():
		}
	}()
}

func (s *session) closeTunnels() {
	s.tmu.Lock()
	all := s.tunnels
	s.tunnels = map[string]*tunnel{}
	s.tmu.Unlock()
	for _, t := range all {
		t.close()
	}
}

func (s *session) tunnelOpen(e proto.Envelope) {
	var open proto.TunnelOpen
	if err := json.Unmarshal(e.Payload, &open); err != nil || e.ID == "" {
		s.reply(proto.MsgTunnelClose, e.ID, proto.TunnelClose{Error: "malformed tunnel request"})
		return
	}
	// Registered before dialling, so data that follows the open
	// immediately is queued, not lost.
	// A tunnel.close while the dial is still running cancels it.
	dctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	t := &tunnel{id: e.ID, credit: proto.TunnelInitialWindow, openedQueued: make(chan struct{}), cancelDial: cancel}
	t.cond = sync.NewCond(&t.mu)
	s.tmu.Lock()
	_, dup := s.tunnels[e.ID]
	if !dup {
		s.tunnels[e.ID] = t
	}
	s.tmu.Unlock()
	if dup {
		cancel()
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		var c io.ReadWriteCloser
		var err error
		if open.Port == proto.ScreenPort && s.a.cfg.ScreenDial != nil {
			c, err = s.a.cfg.ScreenDial(open.JobID)
		} else {
			c, err = s.a.cfg.Runner.Dial(dctx, open.JobID, open.Port)
		}
		cancel()
		if err != nil {
			s.drop(t, err.Error(), true)
			return
		}
		t.mu.Lock()
		if t.closed {
			t.mu.Unlock()
			c.Close() // closed by the control plane while dialling
			return
		}
		t.conn, t.announced = c, true
		t.mu.Unlock()
		// Through the same queue as the data that follows, so it cannot be
		// overtaken by it.
		ok := s.send(proto.MsgTunnelOpened, t.id, nil)
		close(t.openedQueued)
		if !ok {
			return
		}
		s.wg.Add(1)
		go s.tunnelToService(t)
		s.tunnelFromService(t)
	}()
}

// tunnelToService writes what the control plane sent to the local service
// and grants the credit back.
func (s *session) tunnelToService(t *tunnel) {
	defer s.wg.Done()
	for {
		t.mu.Lock()
		for len(t.in) == 0 && !t.finish && !t.closed {
			t.cond.Wait()
		}
		if t.closed {
			t.mu.Unlock()
			return
		}
		batch, n, finish := t.in, t.inBytes, t.finish
		t.in, t.inBytes = nil, 0
		conn := t.conn
		t.mu.Unlock()
		for _, b := range batch {
			if _, err := conn.Write(b); err != nil {
				s.drop(t, err.Error(), true)
				return
			}
		}
		if n > 0 {
			s.reply(proto.MsgTunnelWindow, t.id, proto.TunnelWindow{Bytes: n})
		}
		if finish && n == 0 {
			s.drop(t, "", false)
			return
		}
	}
}

// tunnelFromService relays what the local service sends, within the credit
// the control plane has granted.
func (s *session) tunnelFromService(t *tunnel) {
	buf := make([]byte, 64<<10)
	for {
		t.mu.Lock()
		for t.credit == 0 && !t.closed {
			t.cond.Wait()
		}
		max, closed, conn := t.credit, t.closed, t.conn
		t.mu.Unlock()
		if closed {
			return
		}
		if max > len(buf) {
			max = len(buf)
		}
		n, err := conn.Read(buf[:max])
		if n > 0 {
			t.mu.Lock()
			t.credit -= n
			t.mu.Unlock()
			if !s.send(proto.MsgTunnelData, t.id, proto.TunnelData{Data: buf[:n]}) {
				return
			}
		}
		if err != nil {
			reason := ""
			t.mu.Lock()
			if err != io.EOF && !t.closed {
				reason = err.Error()
			}
			t.mu.Unlock()
			// The close travels the same way as the data before it.
			s.tmu.Lock()
			known := s.tunnels[t.id] == t
			delete(s.tunnels, t.id)
			s.tmu.Unlock()
			t.close()
			if known {
				s.send(proto.MsgTunnelClose, t.id, proto.TunnelClose{Error: reason})
			}
			return
		}
	}
}

func (s *session) tunnelData(id string, data []byte) {
	t := s.tunnel(id)
	if t == nil || len(data) == 0 {
		return
	}
	t.mu.Lock()
	if t.inBytes+len(data) > proto.TunnelInitialWindow {
		t.mu.Unlock()
		s.drop(t, "flow control: more data than the tunnel's window allows was sent", true)
		return
	}
	t.in = append(t.in, data)
	t.inBytes += len(data)
	t.mu.Unlock()
	t.cond.Broadcast()
}

func (s *session) tunnelWindow(id string, n int) {
	t := s.tunnel(id)
	if t == nil || n <= 0 {
		return
	}
	t.mu.Lock()
	t.credit += n
	t.mu.Unlock()
	t.cond.Broadcast()
}

func (s *session) tunnelClosed(id, reason string) {
	t := s.tunnel(id)
	if t == nil {
		return
	}
	t.mu.Lock()
	dialled := t.conn != nil
	if reason == "" && dialled {
		t.finish = true
	}
	t.mu.Unlock()
	if reason != "" || !dialled {
		s.drop(t, "", false)
		return
	}
	t.cond.Broadcast()
}
