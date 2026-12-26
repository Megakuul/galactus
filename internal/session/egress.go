package session

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/sandbox"
)

// egress is the filtering proxy of one session (or one login): a unix
// socket in the session's directory that is the sandbox's only way out.
type egress struct {
	socket   string
	listener net.Listener
	tmp      string // directory to remove with the socket, if any
}

func (e *egress) close() {
	e.listener.Close()
	os.Remove(e.socket)
	if e.tmp != "" {
		os.RemoveAll(e.tmp)
	}
}

func (e *egress) spec() *sandbox.Egress {
	if e == nil {
		return nil
	}
	return &sandbox.Egress{ProxySocket: e.socket}
}

// newEgress starts the proxy for a session whose files live in base. In
// every mode it connects to public addresses only. With the allowlist it
// also wants the host name to be on it: the common list (GitHub,
// registries, nix caches), the hosts the session's CLI needs, and
// GALACTUS_SANDBOX_EGRESS_ALLOW.
func (m *Manager) newEgress(base string, adapter agent.Adapter, denied func(host string)) (*egress, error) {
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, err
	}
	own := m.ownDeny(m.egressResolve)
	p := &sandbox.Proxy{
		OnDeny: denied,
		// Read now, not once at start: addresses come and go.
		Deny:     sandbox.LocalAddrs(),
		DenyMore: own,
		Resolve:  m.egressResolve,
		DialAddr: m.egressDialAddr,
	}
	if m.egressMode == egressAllowlist {
		hosts := append([]string(nil), sandbox.DefaultEgressHosts...)
		if eh, ok := adapter.(agent.EgressHosts); ok {
			hosts = append(hosts, eh.EgressHosts()...)
		}
		p.Allow = sandbox.Allowlist(append(hosts, m.egressExtra...))
	}
	socket := filepath.Join(base, "px.sock")
	tmp := ""
	if len(socket) > 100 {
		// The address of a unix socket holds 108 bytes. A data directory
		// with a long path gets its sockets in a private temporary one.
		dir, err := os.MkdirTemp("", "gx-")
		if err != nil {
			return nil, err
		}
		tmp, socket = dir, filepath.Join(dir, "px.sock")
	}
	_ = os.Remove(socket)
	l, err := net.Listen("unix", socket)
	if err != nil {
		if tmp != "" {
			os.RemoveAll(tmp)
		}
		return nil, fmt.Errorf("listen on %s: %w", socket, err)
	}
	go func() { _ = p.Serve(l) }()
	return &egress{socket: socket, listener: l, tmp: tmp}, nil
}

var deniedMu sync.Mutex

func (m *Manager) egressReason() string {
	if m.egressMode == egressAllowlist {
		return "not on the egress allowlist, not a public address, or the port of mail servers"
	}
	return "not a public address: loopback, private networks and the control plane itself are closed to sessions, and so is port 25"
}

// egressDenied tells the user, once per host, that the allowlist stopped the
// agent from reaching something, so a failing download is not a mystery.
func (r *run) egressDenied(host string) {
	deniedMu.Lock()
	if r.deniedHosts == nil {
		r.deniedHosts = map[string]bool{}
	}
	seen := r.deniedHosts[host]
	r.deniedHosts[host] = true
	n := len(r.deniedHosts)
	deniedMu.Unlock()
	if seen || n > 200 {
		return
	}
	r.emit(core.EventError, map[string]any{
		"message":       fmt.Sprintf("network: a connection to %s was refused by the session's proxy (%s; reported once per host)", host, r.m.egressReason()),
		"warning":       true,
		"egress_denied": host,
	})
}
