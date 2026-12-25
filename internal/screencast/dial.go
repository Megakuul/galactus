package screencast

import (
	"errors"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
)

// memListener hands connections made in this process to an http.Server.
type memListener struct {
	conns chan net.Conn
	once  sync.Once
	done  chan struct{}
}

func newMemListener() *memListener {
	return &memListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *memListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *memListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *memListener) Addr() net.Addr { return memAddr{} }

type memAddr struct{}

func (memAddr) Network() string { return "screencast" }
func (memAddr) String() string  { return "screencast" }

// Dial returns a connection to the stream's HTTP handler that does not
// pass through the network: the other end is served inside this process.
// It is what the node helper hands the tunnel of a preview, in place of a
// connection to a localhost port. A stream that only exists this way
// cannot be reached by other programs on the node, which a localhost port
// could, by every job that shares the node's network.
//
// Requests must name localhost in their Host header, as the preview proxy
// does.
func (s *Server) Dial() (net.Conn, error) {
	s.dialOnce.Do(func() {
		s.mem = newMemListener()
		s.memSrv = &http.Server{Handler: s.Handler()}
		go s.memSrv.Serve(s.mem)
	})
	if s.mem == nil {
		return nil, errors.New("the stream is closed")
	}
	client, server := net.Pipe()
	select {
	case s.mem.conns <- server:
		return client, nil
	case <-s.mem.done:
	case <-s.ctx.Done():
	}
	client.Close()
	server.Close()
	return nil, errors.New("the stream is closed")
}

// toolDirs are searched after the PATH; see AddToolDirs.
var (
	toolMu   sync.RWMutex
	toolDirs []string
)

// AddToolDirs names directories with programs this package may use (sway,
// Xwayland, ffmpeg, xdotool) that are not on the PATH.
func AddToolDirs(dirs ...string) {
	toolMu.Lock()
	defer toolMu.Unlock()
	for _, d := range dirs {
		if !slices.Contains(toolDirs, d) {
			toolDirs = append(toolDirs, d)
		}
	}
}

// HasTool reports whether this package would find the program.
func HasTool(name string) bool {
	_, err := lookPath(name)
	return err == nil
}

func lookPath(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err == nil {
		return p, nil
	}
	toolMu.RLock()
	defer toolMu.RUnlock()
	for _, d := range toolDirs {
		if p, err := exec.LookPath(filepath.Join(d, name)); err == nil {
			return p, nil
		}
	}
	return "", err
}
