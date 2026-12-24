package deploy

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// tunnels carry the requests to deployed services from the control plane to
// their machines, over one SSH connection per machine. They do not use the
// ssh program like everything else: it would be one process per connection of
// every browser. The login is the same, and so is the pinned host key.
type tunnels struct {
	mu      sync.Mutex
	clients map[string]*ssh.Client   // by machine ID
	opening map[string]chan struct{} // closed when the attempt has ended
	closed  bool
}

const (
	tunnelTimeout   = 15 * time.Second
	tunnelKeepalive = 15 * time.Second
)

func (t *tunnels) dial(ctx context.Context, m clusterMachine, keyPath, addr string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, tunnelTimeout)
	defer cancel()
	for again := true; ; again = false {
		c, fresh, err := t.client(ctx, m, keyPath)
		if err != nil {
			return nil, err
		}
		conn, err := c.DialContext(ctx, "tcp", addr)
		if err == nil {
			return conn, nil
		}
		// The machine answered: the service is what does not.
		if _, refused := err.(*ssh.OpenChannelError); refused || ctx.Err() != nil {
			return nil, err
		}
		t.drop(m.ID, c)
		if fresh || !again {
			return nil, fmt.Errorf("%w: %v", errConn, err)
		}
	}
}

// client returns the connection to m, a fresh one if there was none.
func (t *tunnels) client(ctx context.Context, m clusterMachine, keyPath string) (c *ssh.Client, fresh bool, err error) {
	for {
		t.mu.Lock()
		if t.closed {
			t.mu.Unlock()
			return nil, false, net.ErrClosed
		}
		if c := t.clients[m.ID]; c != nil {
			t.mu.Unlock()
			return c, false, nil
		}
		wait := t.opening[m.ID]
		if wait == nil {
			break // holding mu
		}
		t.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
	if t.opening == nil {
		t.opening, t.clients = map[string]chan struct{}{}, map[string]*ssh.Client{}
	}
	done := make(chan struct{})
	t.opening[m.ID] = done
	t.mu.Unlock()

	c, err = openTunnel(ctx, m, keyPath)

	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.opening, m.ID)
	close(done)
	if err != nil {
		return nil, false, err
	}
	if t.closed {
		c.Close()
		return nil, false, net.ErrClosed
	}
	t.clients[m.ID] = c
	go t.watch(m.ID, c)
	return c, true, nil
}

func openTunnel(ctx context.Context, m clusterMachine, keyPath string) (*ssh.Client, error) {
	pem, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("the key of %s: %w", m.Name, err)
	}
	signer, err := ssh.ParsePrivateKey(pem)
	if err != nil {
		return nil, fmt.Errorf("the key of %s: %w", m.Name, err)
	}
	_, pinned, err := normalizeHostKey(m.HostKey)
	if err != nil {
		return nil, fmt.Errorf("machine %s: %w", m.Name, err)
	}
	cfg := &ssh.ClientConfig{
		User: "root",
		Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			if string(k.Marshal()) != string(pinned.Marshal()) {
				return hostKeyChangedError(m, ssh.FingerprintSHA256(k))
			}
			return nil
		},
	}
	if a := hostKeyAlgorithms(pinned); a != "" {
		cfg.HostKeyAlgorithms = strings.Split(a, ",")
	}
	port := m.Port
	if port == 0 {
		port = 22
	}
	target := net.JoinHostPort(m.Host, strconv.Itoa(port))
	var d net.Dialer
	tcp, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errConn, err)
	}
	// The handshake knows no context.
	stop := context.AfterFunc(ctx, func() { tcp.Close() })
	conn, chans, reqs, err := ssh.NewClientConn(tcp, target, cfg)
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		tcp.Close()
		return nil, fmt.Errorf("login to %s: %w", m.Name, err)
	}
	return ssh.NewClient(conn, chans, reqs), nil
}

// watch drops c when it ends or its machine has stopped answering.
func (t *tunnels) watch(id string, c *ssh.Client) {
	gone := make(chan struct{})
	go func() {
		_ = c.Wait()
		close(gone)
	}()
	defer t.drop(id, c)
	for {
		select {
		case <-gone:
			return
		case <-time.After(tunnelKeepalive):
		}
		answered := make(chan error, 1)
		go func() {
			_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
			answered <- err
		}()
		select {
		case err := <-answered:
			if err != nil {
				return
			}
		case <-time.After(2 * tunnelKeepalive):
			return
		}
	}
}

// drop closes the connection to a machine: c, or with nil whichever there is.
func (t *tunnels) drop(id string, c *ssh.Client) {
	t.mu.Lock()
	cur := t.clients[id]
	if c == nil {
		c = cur
	}
	if cur == c {
		delete(t.clients, id)
	}
	t.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

func (t *tunnels) closeAll() {
	t.mu.Lock()
	t.closed = true
	cs := t.clients
	t.clients = nil
	t.mu.Unlock()
	for _, c := range cs {
		c.Close()
	}
}
