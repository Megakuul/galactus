package nodes

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// tunnelNode makes a fake node behave like the helper for tunnels: it dials
// the requested local port, confirms with tunnel.opened, pipes bytes both
// ways and keeps to the protocol's flow control in both directions.
type tunnelNode struct {
	n     *fakeNode
	mu    sync.Mutex
	cond  *sync.Cond
	tuns  map[string]*fakeTunnel
	opens []proto.TunnelOpen
	// received counts the bytes of tunnel.data per tunnel ID.
	received map[string]int
	// closed records tunnel.close messages from the control plane.
	closed chan string

	// Misbehaviour switches, set before connecting.
	ignoreWindow bool // send without regard to the control plane's window
	noGrant      bool // never grant the control plane more window
	silentOpen   bool // never answer tunnel.open
}

type fakeTunnel struct {
	conn    net.Conn
	sendWin int
	in      [][]byte // from the control plane, waiting to be written to conn
	gone    bool
}

func newTunnelNode(n *fakeNode) *tunnelNode {
	tn := &tunnelNode{n: n, tuns: map[string]*fakeTunnel{}, received: map[string]int{}, closed: make(chan string, 64)}
	tn.cond = sync.NewCond(&tn.mu)
	n.auto = tn.handle
	return tn
}

func (tn *tunnelNode) grant(id string, n int) {
	tn.n.send(proto.MsgTunnelWindow, id, proto.TunnelWindow{Bytes: n})
}

func (tn *tunnelNode) receivedBytes(id string) int {
	tn.mu.Lock()
	defer tn.mu.Unlock()
	return tn.received[id]
}

func (tn *tunnelNode) handle(env proto.Envelope) bool {
	id := env.ID
	switch env.Type {
	case proto.MsgTunnelOpen:
		var open proto.TunnelOpen
		json.Unmarshal(env.Payload, &open)
		tn.mu.Lock()
		tn.opens = append(tn.opens, open)
		tn.mu.Unlock()
		if tn.silentOpen {
			return true
		}
		c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", open.Port))
		if err != nil {
			go tn.n.send(proto.MsgTunnelClose, id, proto.TunnelClose{Error: "connection refused"})
			return true
		}
		ft := &fakeTunnel{conn: c, sendWin: proto.TunnelInitialWindow}
		tn.mu.Lock()
		tn.tuns[id] = ft
		tn.mu.Unlock()
		// The confirmation goes out before anything the port sends.
		go func() {
			tn.n.send(proto.MsgTunnelOpened, id, nil)
			tn.fromPort(id, ft)
		}()
		go tn.toPort(id, ft)
	case proto.MsgTunnelData:
		var d proto.TunnelData
		json.Unmarshal(env.Payload, &d)
		tn.mu.Lock()
		tn.received[id] += len(d.Data)
		if ft := tn.tuns[id]; ft != nil {
			ft.in = append(ft.in, d.Data)
			tn.cond.Broadcast()
		}
		tn.mu.Unlock()
	case proto.MsgTunnelWindow:
		var w proto.TunnelWindow
		json.Unmarshal(env.Payload, &w)
		tn.mu.Lock()
		if ft := tn.tuns[id]; ft != nil {
			ft.sendWin += w.Bytes
			tn.cond.Broadcast()
		}
		tn.mu.Unlock()
	case proto.MsgTunnelClose:
		tn.mu.Lock()
		ft := tn.tuns[id]
		delete(tn.tuns, id)
		if ft != nil {
			ft.gone = true
			tn.cond.Broadcast()
		}
		tn.mu.Unlock()
		if ft != nil {
			ft.conn.Close()
		}
		tn.closed <- id
	default:
		return false
	}
	return true
}

// fromPort forwards what the local port sends, waiting for window.
func (tn *tunnelNode) fromPort(id string, ft *fakeTunnel) {
	buf := make([]byte, 16<<10)
	for {
		k, err := ft.conn.Read(buf)
		data := buf[:k]
		for len(data) > 0 {
			tn.mu.Lock()
			for ft.sendWin == 0 && !ft.gone && !tn.ignoreWindow {
				tn.cond.Wait()
			}
			if ft.gone {
				tn.mu.Unlock()
				return
			}
			n := len(data)
			if !tn.ignoreWindow {
				n = min(n, ft.sendWin)
				ft.sendWin -= n
			}
			tn.mu.Unlock()
			tn.n.send(proto.MsgTunnelData, id, proto.TunnelData{Data: append([]byte(nil), data[:n]...)})
			data = data[n:]
		}
		if err != nil {
			tn.mu.Lock()
			_, open := tn.tuns[id]
			delete(tn.tuns, id)
			ft.gone = true
			tn.cond.Broadcast()
			tn.mu.Unlock()
			if open {
				tn.n.send(proto.MsgTunnelClose, id, proto.TunnelClose{})
			}
			return
		}
	}
}

// toPort writes what the control plane sent to the local port and grants the
// window back once the port has taken it.
func (tn *tunnelNode) toPort(id string, ft *fakeTunnel) {
	for {
		tn.mu.Lock()
		for len(ft.in) == 0 && !ft.gone {
			tn.cond.Wait()
		}
		if ft.gone {
			tn.mu.Unlock()
			return
		}
		data := ft.in[0]
		ft.in = ft.in[1:]
		tn.mu.Unlock()
		if _, err := ft.conn.Write(data); err != nil {
			return
		}
		if !tn.noGrant {
			tn.grant(id, len(data))
		}
	}
}

func TestTunnelEcho(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	tn := newTunnelNode(n)
	n.connect(testCaps())
	port := echoServer(t)

	// The tunnel is scoped to an open job of this node.
	h := r.run(basicReq())
	spec := n.expectStart()
	conn, err := r.svc.Dial(context.Background(), n.id, spec.JobID, port)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo: %q %v", buf, err)
	}
	tn.mu.Lock()
	open := tn.opens[0]
	tn.mu.Unlock()
	if open.JobID != spec.JobID || open.Port != port {
		t.Fatalf("tunnel.open = %+v", open)
	}

	// A payload many windows large, written while reading: it must arrive
	// complete and in order, in both directions.
	payload := make([]byte, 6<<20)
	rand.Read(payload)
	werr := make(chan error, 1)
	go func() {
		_, err := conn.Write(payload)
		werr <- err
	}()
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatal(err)
	}
	if err := <-werr; err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("large payload was corrupted")
	}

	// Closing tells the node, and the handle is dead afterwards.
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-tn.closed:
	case <-time.After(wait):
		t.Fatal("node was not told about the close")
	}
	if _, err := conn.Write([]byte("x")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Write after Close: %v", err)
	}
	if _, err := conn.Read(buf); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Read after Close: %v", err)
	}
	conn.Close()
	n.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, h)
}

func TestTunnelsAreIndependent(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	newTunnelNode(n)
	n.connect(testCaps())
	port := echoServer(t)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := r.svc.Dial(context.Background(), "laptop", "", port)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			msg := bytes.Repeat([]byte{byte('a' + i)}, 100_000)
			go conn.Write(msg)
			got := make([]byte, len(msg))
			if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, msg) {
				t.Errorf("tunnel %d: mixed up or broken (%v)", i, err)
			}
		}()
	}
	wg.Wait()
}

func TestTunnelOpenRefusalAndErrors(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	other := r.enrol("other")
	tn := newTunnelNode(n)
	n.connect(testCaps())
	other.connect(testCaps())

	// Nothing listens: Dial itself fails with the node's reason.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	conn, err := r.svc.Dial(context.Background(), n.id, "", dead)
	if err == nil || conn != nil || !strings.Contains(err.Error(), "connection refused") || !strings.Contains(err.Error(), `node "laptop"`) {
		t.Fatalf("Dial to a closed port: %v", err)
	}
	// Nothing was open, so the node is not sent a close, and nothing is
	// left registered.
	select {
	case id := <-tn.closed:
		t.Fatalf("refused tunnel %s was closed towards the node", id)
	case <-time.After(50 * time.Millisecond):
	}
	r.svc.mu.Lock()
	c := r.svc.nodes[n.id].conn
	r.svc.mu.Unlock()
	c.tmu.Lock()
	left := len(c.tunnels)
	c.tmu.Unlock()
	if left != 0 {
		t.Fatalf("%d tunnels left registered after a refused open", left)
	}

	// The remote end closing cleanly is EOF after the data it sent.
	srv, _ := net.Listen("tcp", "127.0.0.1:0")
	defer srv.Close()
	go func() {
		c, err := srv.Accept()
		if err != nil {
			return
		}
		c.Write([]byte("bye"))
		c.Close()
	}()
	conn, err = r.svc.Dial(context.Background(), n.id, "", srv.Addr().(*net.TCPAddr).Port)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(conn); err != nil || string(data) != "bye" {
		t.Fatalf("ReadAll: %q %v", data, err)
	}
	conn.Close()

	if _, err := r.svc.Dial(context.Background(), n.id, "", 0); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("port 0: %v", err)
	}
	if _, err := r.svc.Dial(context.Background(), "nope", "", 80); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown node: %v", err)
	}

	// A job ID must name an open job on that very node.
	port := echoServer(t)
	if _, err := r.svc.Dial(context.Background(), n.id, "no-such-job", port); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown job: %v", err)
	}
	req := basicReq()
	req.Needs.Node = "laptop"
	h := r.run(req)
	spec := n.expectStart()
	if _, err := r.svc.Dial(context.Background(), other.id, spec.JobID, port); !errors.Is(err, core.ErrNotFound) || !strings.Contains(err.Error(), `on node "other"`) {
		t.Fatalf("job of another node: %v", err)
	}
	conn, err = r.svc.Dial(context.Background(), n.id, spec.JobID, port)
	if err != nil {
		t.Fatalf("open job: %v", err)
	}
	conn.Close()
	n.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, h)
	if _, err := r.svc.Dial(context.Background(), n.id, spec.JobID, port); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("ended job: %v", err)
	}
}

func TestTunnelOpenTimeout(t *testing.T) {
	r := newRig(t, func(s *Service) { s.tunnelOpenTimeout = 100 * time.Millisecond })
	n := r.enrol("laptop")
	tn := newTunnelNode(n)
	tn.silentOpen = true
	n.connect(testCaps())

	// The caller's deadline bounds the wait for the acknowledgement ...
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := r.svc.Dial(ctx, n.id, "", 80); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Dial with a deadline: %v", err)
	}
	// ... and the node is told to forget the attempt.
	select {
	case <-tn.closed:
	case <-time.After(wait):
		t.Fatal("abandoned open was not closed towards the node")
	}
	// Without a deadline the service's own limit applies.
	if _, err := r.svc.Dial(context.Background(), n.id, "", 80); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("Dial without a deadline: %v", err)
	}
}

func TestTunnelEndsWithNode(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	newTunnelNode(n)
	n.connect(testCaps())
	conn, err := r.svc.Dial(context.Background(), n.id, "", echoServer(t))
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() {
		_, err := conn.Read(make([]byte, 1))
		read <- err
	}()
	n.ws.CloseNow()
	select {
	case err := <-read:
		if err == nil || !strings.Contains(err.Error(), "disconnected") {
			t.Fatalf("Read: %v", err)
		}
	case <-time.After(wait):
		t.Fatal("Read hung after the node disconnected")
	}
	if _, err := conn.Write([]byte("x")); err == nil {
		t.Fatal("Write after disconnect succeeded")
	}
	eventually(t, func() bool {
		got, _ := r.svc.Get(context.Background(), n.id)
		return !got.Online
	})
	if _, err := r.svc.Dial(context.Background(), n.id, "", 80); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("Dial to offline node: %v", err)
	}
}

// patterned fills p so that every position is recognisable.
func patterned(n int) []byte {
	p := make([]byte, n)
	for i := range p {
		p[i] = byte(i*7 + i>>11)
	}
	return p
}

// A reader that is slow, or not reading at all, holds the node back through
// the window instead of being cut off: nothing is lost, at most one window is
// buffered, and the rest of the connection is unaffected.
func TestTunnelSlowReader(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	tn := newTunnelNode(n)
	n.connect(testCaps())

	payload := patterned(5 << 20)
	src, _ := net.Listen("tcp", "127.0.0.1:0")
	defer src.Close()
	go func() {
		c, err := src.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		c.Write(payload)
	}()
	conn, err := r.svc.Dial(context.Background(), n.id, "", src.Addr().(*net.TCPAddr).Port)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	tun := conn.(*tunnel)
	buffered := func() int {
		tun.mu.Lock()
		defer tun.mu.Unlock()
		return tun.size
	}

	// Nobody reads: exactly one window arrives and then the node waits.
	eventually(t, func() bool { return buffered() == proto.TunnelInitialWindow })
	time.Sleep(100 * time.Millisecond)
	if got := buffered(); got != proto.TunnelInitialWindow {
		t.Fatalf("%d bytes buffered with a stalled reader, want the window of %d", got, proto.TunnelInitialWindow)
	}

	// Meanwhile the connection carries everything else.
	h := r.run(basicReq())
	spec := n.expectStart()
	n.out(spec.JobID, 1, "still alive")
	n.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	if msgs := drain(t, h); len(msgs) != 2 || string(msgs[0].Output.Data) != "still alive" {
		t.Fatalf("job next to a stalled tunnel: %+v", msgs)
	}
	echo, err := r.svc.Dial(context.Background(), n.id, "", echoServer(t))
	if err != nil {
		t.Fatal(err)
	}
	echo.Write([]byte("ok"))
	two := make([]byte, 2)
	if _, err := io.ReadFull(echo, two); err != nil || string(two) != "ok" {
		t.Fatalf("second tunnel next to a stalled one: %q %v", two, err)
	}
	echo.Close()

	// A slow reader gets everything, and the buffer never exceeds the window.
	var got []byte
	buf := make([]byte, 24<<10)
	peak := 0
	for i := 0; ; i++ {
		peak = max(peak, buffered())
		k, err := conn.Read(buf)
		got = append(got, buf[:k]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("Read after %d bytes: %v", len(got), err)
		}
		if i%16 == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("slow reader got %d bytes, want %d, or the content differs", len(got), len(payload))
	}
	if peak > proto.TunnelInitialWindow {
		t.Fatalf("buffer peaked at %d bytes, above the window", peak)
	}
	// Only the echo tunnel above was closed towards the node.
	for {
		select {
		case id := <-tn.closed:
			if id == tun.id {
				t.Fatal("the control plane closed the tunnel of a slow reader")
			}
			continue
		default:
		}
		break
	}
}

// Write spends only the window the node granted.
func TestTunnelWriterRespectsWindow(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	tn := newTunnelNode(n)
	tn.noGrant = true
	n.connect(testCaps())

	conn, err := r.svc.Dial(context.Background(), n.id, "", echoServer(t))
	if err != nil {
		t.Fatal(err)
	}
	id := conn.(*tunnel).id
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		k, err := conn.Write(make([]byte, 3<<20))
		done <- result{k, err}
	}()

	eventually(t, func() bool { return tn.receivedBytes(id) == proto.TunnelInitialWindow })
	time.Sleep(100 * time.Millisecond)
	if got := tn.receivedBytes(id); got != proto.TunnelInitialWindow {
		t.Fatalf("node received %d bytes without granting, want exactly the initial window", got)
	}
	select {
	case res := <-done:
		t.Fatalf("Write returned with the window used up: %+v", res)
	default:
	}

	// A grant lets exactly that much more through.
	tn.grant(id, 300_000)
	eventually(t, func() bool { return tn.receivedBytes(id) == proto.TunnelInitialWindow+300_000 })
	time.Sleep(50 * time.Millisecond)
	if got := tn.receivedBytes(id); got != proto.TunnelInitialWindow+300_000 {
		t.Fatalf("node received %d bytes after a grant of 300000", got)
	}

	// A writer waiting for window is released by Close.
	conn.Close()
	select {
	case res := <-done:
		if !errors.Is(res.err, io.ErrClosedPipe) || res.n != proto.TunnelInitialWindow+300_000 {
			t.Fatalf("Write after Close: %+v", res)
		}
	case <-time.After(wait):
		t.Fatal("Write stayed blocked after Close")
	}
}

// The safety net: a node that ignores its window is cut off at the hard cap
// instead of filling memory, and only that tunnel suffers.
func TestTunnelWindowViolation(t *testing.T) {
	r := newRig(t, func(s *Service) { s.tunnelBufferBytes = 2 * proto.TunnelInitialWindow })
	n := r.enrol("laptop")
	tn := newTunnelNode(n)
	tn.ignoreWindow = true
	n.connect(testCaps())

	flood, _ := net.Listen("tcp", "127.0.0.1:0")
	defer flood.Close()
	go func() {
		c, err := flood.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		chunk := make([]byte, 32<<10)
		for {
			if _, err := c.Write(chunk); err != nil {
				return
			}
		}
	}()
	stuck, err := r.svc.Dial(context.Background(), n.id, "", flood.Addr().(*net.TCPAddr).Port)
	if err != nil {
		t.Fatal(err)
	}
	defer stuck.Close()
	select {
	case <-tn.closed:
	case <-time.After(wait):
		t.Fatal("overflowing tunnel was not closed towards the node")
	}
	if _, err := io.ReadAll(stuck); err == nil || !strings.Contains(err.Error(), "more data than the tunnel window allows") {
		t.Fatalf("Read on overflowed tunnel: %v", err)
	}

	// The connection is still fully usable.
	h := r.run(basicReq())
	spec := n.expectStart()
	n.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, h)
}

func TestScreenshot(t *testing.T) {
	r := newRig(t, func(s *Service) { s.screenshotTimeout = 150 * time.Millisecond })
	n := r.enrol("laptop")
	png := []byte("\x89PNG fake")
	var mode string
	var mu sync.Mutex
	var ids []string
	n.auto = func(env proto.Envelope) bool {
		if env.Type != proto.MsgScreenshot {
			return false
		}
		mu.Lock()
		m := mode
		ids = append(ids, env.ID)
		mu.Unlock()
		switch m {
		case "ok":
			go n.send(proto.MsgScreenshotResult, env.ID, proto.Screenshot{PNG: png})
		case "no-id":
			go n.send(proto.MsgScreenshotResult, "", proto.Screenshot{PNG: png})
		case "error":
			go n.send(proto.MsgScreenshotResult, env.ID, proto.Screenshot{Error: "no display"})
		}
		return true
	}
	set := func(m string) { mu.Lock(); mode = m; mu.Unlock() }
	n.connect(testCaps())

	set("ok")
	got, err := r.svc.Screenshot(context.Background(), n.id)
	if err != nil || !bytes.Equal(got, png) {
		t.Fatalf("ok: %q %v", got, err)
	}
	set("error")
	if _, err := r.svc.Screenshot(context.Background(), "laptop"); err == nil || !strings.Contains(err.Error(), "no display") {
		t.Fatalf("node error: %v", err)
	}
	// A result that does not echo the request ID answers nothing.
	set("no-id")
	if _, err := r.svc.Screenshot(context.Background(), n.id); err == nil || !strings.Contains(err.Error(), "did not deliver") {
		t.Fatalf("result without request ID: %v", err)
	}
	set("silent")
	start := time.Now()
	if _, err := r.svc.Screenshot(context.Background(), n.id); err == nil || !strings.Contains(err.Error(), "did not deliver") {
		t.Fatalf("timeout: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("timeout took too long")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.svc.Screenshot(ctx, n.id); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx: %v", err)
	}
	if _, err := r.svc.Screenshot(context.Background(), "nope"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown node: %v", err)
	}
	// A late answer to an abandoned request must not confuse the next one.
	mu.Lock()
	abandoned := ids[2] // the request answered without an ID
	mu.Unlock()
	set("ok")
	n.send(proto.MsgScreenshotResult, abandoned, proto.Screenshot{Error: "late answer to an old request"})
	if got, err := r.svc.Screenshot(context.Background(), n.id); err != nil || !bytes.Equal(got, png) {
		t.Fatalf("after timeout: %q %v", got, err)
	}
	// Every request has its own ID.
	mu.Lock()
	defer mu.Unlock()
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			t.Fatalf("request IDs not unique: %q", ids)
		}
		seen[id] = true
	}
}
