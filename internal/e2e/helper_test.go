package e2e

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Helper is a real galactus-node subprocess with a state directory of its
// own. Jobs run natively (--mode native): the suite is about the pieces
// working together, and containers would make it depend on podman.
type Helper struct {
	s        *Stack
	Name     string
	StateDir string
	NodeID   string
	// URL is what the helper dials: the control plane's node URL, or a
	// proxy in front of it.
	URL  string
	args []string

	mu   sync.Mutex
	cmd  *exec.Cmd
	done chan struct{}
	log  *logBuffer
}

func (h *Helper) Log() string { return h.log.String() }

// enrolHelper creates an enrolment token through the HTTP API and enrols a
// helper with it, as the user does by pasting the command the UI shows. via
// replaces the node URL (a proxy), runArgs are added to `galactus-node run`.
func (s *Stack) enrolHelper(c *Client, name, via string, runArgs ...string) *Helper {
	s.t.Helper()
	var tok struct {
		Token   string `json:"token"`
		Command string `json:"command"`
	}
	c.call("POST", "/nodes/enrol-token", map[string]int{"ttl_minutes": 5}, &tok)
	if tok.Token == "" {
		s.t.Fatalf("enrol-token returned no token")
	}
	if !strings.Contains(tok.Command, tok.Token) || !strings.Contains(tok.Command, s.cfg.NodeURL) {
		s.t.Errorf("the enrol command shown to the user does not carry the token and the node URL %s: %q", s.cfg.NodeURL, tok.Command)
	}
	h := &Helper{s: s, Name: name, StateDir: filepath.Join(s.dir, "node-"+name), URL: s.cfg.NodeURL, log: &logBuffer{}}
	if via != "" {
		h.URL = via
	}
	h.args = append([]string{"run", "--state-dir", h.StateDir, "--mode", "native"}, runArgs...)
	ctx, cancel := context.WithTimeout(context.Background(), nodeTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, nodeBin, "enrol", "--state-dir", h.StateDir, "--url", h.URL, "--token", tok.Token, "--name", name).CombinedOutput()
	if err != nil {
		s.t.Fatalf("galactus-node enrol: %v\n%s", err, out)
	}
	h.log.Write(out)
	s.mu.Lock()
	s.helpers = append(s.helpers, h)
	s.mu.Unlock()
	return h
}

// startHelper enrols a helper, starts it and waits until the control plane
// shows it online.
func (s *Stack) startHelper(c *Client, name string, runArgs ...string) *Helper {
	s.t.Helper()
	h := s.enrolHelper(c, name, "", runArgs...)
	h.Start()
	h.waitOnline(c)
	return h
}

func (h *Helper) Start() {
	h.s.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cmd != nil {
		h.s.t.Fatalf("helper %s is already running", h.Name)
	}
	cmd := exec.Command(nodeBin, h.args...)
	cmd.Stdout, cmd.Stderr = h.log, h.log
	cmd.Dir = h.StateDir
	// A group of its own: the suite must be able to find and end whatever
	// the helper leaves behind, and a Ctrl-C at the terminal must not reach
	// it before the test's own cleanup does.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		h.s.t.Fatalf("galactus-node run: %v", err)
	}
	h.cmd, h.done = cmd, make(chan struct{})
	go func(done chan struct{}) { cmd.Wait(); close(done) }(h.done)
}

// Stop ends the helper with SIGTERM, as systemd does, and falls back to
// SIGKILL. It reports whether the helper exited by itself.
func (h *Helper) Stop() bool {
	h.mu.Lock()
	cmd, done := h.cmd, h.done
	h.cmd = nil
	h.mu.Unlock()
	if cmd == nil {
		return true
	}
	cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-done:
		return true
	case <-time.After(30 * time.Second):
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
		return false
	}
}

// Kill ends the helper without giving it a chance to clean up.
func (h *Helper) Kill() {
	h.mu.Lock()
	cmd, done := h.cmd, h.done
	h.cmd = nil
	h.mu.Unlock()
	if cmd != nil {
		cmd.Process.Kill()
		<-done
	}
}

func (h *Helper) pid() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cmd == nil {
		return 0
	}
	return h.cmd.Process.Pid
}

// status runs `galactus-node status` for this helper's state directory.
func (h *Helper) status() string {
	h.s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, nodeBin, "status", "--state-dir", h.StateDir, "--mode", "native").CombinedOutput()
	if err != nil {
		h.s.t.Fatalf("galactus-node status: %v\n%s", err, out)
	}
	return string(out)
}

func (c *Client) node(name string) (core.Node, bool) {
	var nodes []core.Node
	if st, _ := c.try("GET", "/nodes", nil, &nodes); st != 200 {
		return core.Node{}, false
	}
	for _, n := range nodes {
		if n.Name == name {
			return n, true
		}
	}
	return core.Node{}, false
}

func (h *Helper) waitOnline(c *Client) core.Node {
	h.s.t.Helper()
	var n core.Node
	c.await("node "+h.Name+" to be online", nodeTimeout, func() (bool, string) {
		var ok bool
		n, ok = c.node(h.Name)
		if !ok {
			return false, "not listed"
		}
		return n.Online, fmt.Sprintf("online=%v last_seen=%s", n.Online, n.LastSeen)
	})
	h.NodeID = n.ID
	return n
}

func (h *Helper) waitOffline(c *Client) {
	h.s.t.Helper()
	c.await("node "+h.Name+" to be offline", nodeTimeout, func() (bool, string) {
		n, ok := c.node(h.Name)
		return ok && !n.Online, fmt.Sprintf("listed=%v online=%v", ok, n.Online)
	})
}

// children lists the processes started by the helper that are still alive
// (jobs), found by their working directory under the helper's state dir.
func (h *Helper) jobProcesses() []procInfo {
	var out []procInfo
	hp := h.pid()
	for _, p := range suiteProcesses() {
		if p.pid != hp && (strings.HasPrefix(p.cwd, h.StateDir) || strings.Contains(p.cmdline, h.StateDir)) {
			out = append(out, p)
		}
	}
	return out
}

func killProcess(pid int) { syscall.Kill(pid, syscall.SIGKILL) }

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if err := syscall.Kill(pid, 0); err != nil {
		return false
	}
	// A zombie still answers signal 0.
	st, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	return err == nil && !strings.Contains(string(st), ") Z ")
}

// ------------------------------------------------------------------ proxy

// tcpProxy forwards TCP connections to a target and can cut them all, which
// is what a network that goes away looks like to both ends (unlike stopping
// a process, which leaves its connections open).
type tcpProxy struct {
	ln     net.Listener
	target string

	mu      sync.Mutex
	conns   map[net.Conn]struct{}
	blocked bool
	total   int
}

func newTCPProxy(t testing.TB, target string) *tcpProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &tcpProxy{ln: ln, target: target, conns: map[net.Conn]struct{}{}}
	go p.accept()
	t.Cleanup(func() { ln.Close(); p.cut() })
	return p
}

func (p *tcpProxy) addr() string { return p.ln.Addr().String() }

func (p *tcpProxy) accept() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		blocked := p.blocked
		p.mu.Unlock()
		if blocked {
			c.Close()
			continue
		}
		up, err := net.DialTimeout("tcp", p.target, 5*time.Second)
		if err != nil {
			c.Close()
			continue
		}
		p.mu.Lock()
		p.conns[c], p.conns[up] = struct{}{}, struct{}{}
		p.total++
		p.mu.Unlock()
		pipe := func(dst, src net.Conn) {
			io.Copy(dst, src)
			dst.Close()
			src.Close()
			p.mu.Lock()
			delete(p.conns, dst)
			delete(p.conns, src)
			p.mu.Unlock()
		}
		go pipe(up, c)
		go pipe(c, up)
	}
}

// cut closes every connection through the proxy.
func (p *tcpProxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for c := range p.conns {
		c.Close()
	}
	p.conns = map[net.Conn]struct{}{}
}

// block refuses new connections (and cuts the open ones) until unblock.
func (p *tcpProxy) block() {
	p.mu.Lock()
	p.blocked = true
	p.mu.Unlock()
	p.cut()
}

func (p *tcpProxy) unblock() {
	p.mu.Lock()
	p.blocked = false
	p.mu.Unlock()
}

func (p *tcpProxy) connections() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.total
}
