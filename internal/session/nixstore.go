package session

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/sandbox"
)

// One Nix store per project, shared by its sessions (decision D85). Without
// it every session that runs nix gets a private store of gigabytes, because
// it has no access to the host's daemon (finding M2: builds there run outside
// the session's limits and fetch with the host's network).
//
// Sessions see the store read-only. To add to it, nix talks to a socket of
// its session, on which galactusd runs a nix daemon of its own for every
// connection, as the unprivileged user it is, in a sandbox like the
// session's: the same limits on CPU and memory, the session's own proxy as
// the only network, and nothing of the host but this one store to write to.
// The daemon does not trust its client, so a session can add what it builds
// from a derivation, what a signature or its content vouches for, and
// nothing else; it cannot change what another session uses. Builds run in
// Nix's own sandbox without exception.
//
// The store is not shared between projects: the sources of a flake are copied
// into it, and everything in it can be read by everybody who sees it.

const (
	// maxNixDaemons bounds the daemons of one session at a time, each of
	// which may use what a session may use.
	maxNixDaemons = 4
	// nixDaemonExit is how long one may take to end after its client.
	nixDaemonExit = 5 * time.Second

	nixDaemonConfig = `trusted-users =
build-users-group =
sandbox = true
sandbox-fallback = false
min-free = 0
experimental-features = nix-command flakes daemon-trust-override
`
)

type nixStore struct {
	r        *run
	socket   string
	daemon   string // the program
	listener net.Listener
	slots    chan struct{}

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]*sandbox.Process
	wg     sync.WaitGroup
}

// newNixStore opens the session's way to its project's store. Nil without an
// error where there is none: nix is not installed, there is no sandbox, or
// the owner gave sessions the host's daemon.
func (r *run) newNixStore() (*nixStore, error) {
	m := r.m
	if !m.sb.Enabled() || m.sb.NixDaemon() {
		return nil, nil
	}
	n := &nixStore{r: r, slots: make(chan struct{}, maxNixDaemons), conns: map[net.Conn]*sandbox.Process{}}
	for _, dir := range filepath.SplitList(m.sb.Path()) {
		if p := filepath.Join(dir, "nix-daemon"); n.daemon == "" && isExecutable(p) {
			n.daemon = p
		}
	}
	n.socket = filepath.Join(r.base, "nx.sock")
	if n.daemon == "" || len(n.socket) > 100 { // see newEgress
		return nil, nil
	}
	if err := n.makeDirs(); err != nil {
		return nil, err
	}
	_ = os.Remove(n.socket)
	var err error
	if n.listener, err = net.Listen("unix", n.socket); err != nil {
		return nil, err
	}
	n.wg.Add(1)
	go n.serve()
	return n, nil
}

func isExecutable(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0
}

// dirs are where the store and the daemon's home are: with the caches the
// session uses. The store is <root>/nix/store.
func (n *nixStore) dirs() (root, home string) {
	dir := filepath.Join(n.r.cacheDir(), "nix")
	return filepath.Join(dir, "root"), filepath.Join(dir, "home")
}

// makeDirs makes what is mounted; the cleanup may have taken it away since.
func (n *nixStore) makeDirs() error {
	if err := n.r.m.disks.Mkdir(n.r.cacheDir()); err != nil {
		return err
	}
	root, home := n.dirs()
	for _, d := range []string{filepath.Join(root, "nix", "store"), home} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// extend adds the store to what a process of the session sees.
func (n *nixStore) extend(spec *sandbox.Spec) {
	if n == nil || n.makeDirs() != nil {
		return
	}
	root, _ := n.dirs()
	spec.RO = append(spec.RO, root, n.socket)
	spec.Env = append(spec.Env, "NIX_REMOTE=unix://"+n.socket+"?root="+root)
}

func (n *nixStore) serve() {
	defer n.wg.Done()
	for {
		c, err := n.listener.Accept()
		if err != nil {
			return
		}
		n.mu.Lock()
		if n.closed {
			n.mu.Unlock()
			c.Close()
			return
		}
		n.conns[c] = nil
		n.wg.Add(1)
		n.mu.Unlock()
		go func() {
			defer n.wg.Done()
			defer func() {
				c.Close()
				n.mu.Lock()
				delete(n.conns, c)
				n.mu.Unlock()
			}()
			select {
			case n.slots <- struct{}{}:
			case <-n.r.stopped:
				return
			}
			defer func() { <-n.slots }()
			if err := n.handle(c); err != nil {
				n.r.m.log.Warn("session: the nix daemon of a session", "session", n.r.id, "err", err)
			}
		}()
	}
}

func (n *nixStore) spec() sandbox.Spec {
	root, home := n.dirs()
	return sandbox.Spec{
		Name:    n.r.id,
		Argv:    []string{n.daemon, "--stdio", "--force-untrusted", "--store", "local?root=" + root},
		Env:     append(n.r.m.baseEnv(false), "NIX_CONFIG="+nixDaemonConfig),
		WorkDir: root,
		Home:    home,
		Egress:  n.r.egress.spec(),
	}
}

func (n *nixStore) handle(c net.Conn) error {
	if err := n.makeDirs(); err != nil {
		return err
	}
	p, err := n.r.startProcess(n.spec())
	if err != nil {
		return err
	}
	n.mu.Lock()
	n.conns[c] = p
	closed := n.closed
	n.mu.Unlock()
	if closed {
		p.Kill()
	}
	var said strings.Builder
	errDone := make(chan struct{})
	go func() {
		defer close(errDone)
		_, _ = io.Copy(&said, io.LimitReader(p.Stderr(), 4<<10))
		_, _ = io.Copy(io.Discard, p.Stderr())
	}()
	go func() {
		// The client is done, or gone: the daemon ends with its input.
		_, _ = io.Copy(p.Stdin(), c)
		p.Stdin().Close()
		select {
		case <-p.Done():
		case <-time.After(nixDaemonExit):
			p.Kill()
		}
	}()
	_, _ = io.Copy(c, p.Stdout())
	c.Close()
	exit, _ := p.Wait()
	<-errDone
	if exit.Code > 0 {
		return errors.New(exit.String() + ": " + strings.TrimSpace(said.String()))
	}
	return nil
}

func (n *nixStore) close() {
	if n == nil {
		return
	}
	n.mu.Lock()
	n.closed = true
	n.listener.Close()
	for c, p := range n.conns {
		c.Close()
		if p != nil {
			p.Kill()
		}
	}
	n.mu.Unlock()
	n.wg.Wait()
	os.Remove(n.socket)
}
