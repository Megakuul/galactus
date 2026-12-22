package agentapi

import (
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
)

// Bounds on what one session's socket can hold of galactusd. The agent is
// untrusted: without them a script in its sandbox could keep a thousand
// half-sent requests open, each a file descriptor and a goroutine here.
const (
	// maxSessionConns caps the open connections of one session, streams
	// (run, exec, fetch) included; maxStreams bounds those on their own.
	maxSessionConns = 64
	// readHeaderTimeout is how long a request may take to send its header.
	// The galactus CLI sends it in one write.
	readHeaderTimeout = 10 * time.Second
	// idleTimeout closes a kept-alive connection nobody uses.
	idleTimeout = 60 * time.Second
)

// limitListener refuses connections beyond max: they get a short answer and
// are closed, so the ones already open keep working.
type limitListener struct {
	net.Listener
	max  int32
	open atomic.Int32
}

func (l *limitListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if l.open.Add(1) <= l.max {
			return &limitConn{Conn: c, l: l}, nil
		}
		l.open.Add(-1)
		go refuse(c, l.max)
	}
}

func refuse(c net.Conn, max int32) {
	defer c.Close()
	body, _ := json.Marshal(wire.Error{Code: wire.CodeUnavailable, Message: fmt.Sprintf(
		"this session already has %d connections to the control plane open, the most it may have; wait for running galactus commands to end", max)})
	_ = c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, _ = fmt.Fprintf(c, "HTTP/1.1 503 Service Unavailable\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
}

// limitConn gives its slot back when it is closed, by the HTTP server or,
// for a hijacked stream, by its handler.
type limitConn struct {
	net.Conn
	l    *limitListener
	once sync.Once
}

func (c *limitConn) Close() error {
	c.once.Do(func() { c.l.open.Add(-1) })
	return c.Conn.Close()
}
