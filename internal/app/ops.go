package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// healthz answers GET /healthz in front of next. It needs no login and says
// nothing but "ok" (200) or "not ok" (503): it is for a load balancer or a
// monitor, and anyone on the internet can ask.
//
// Only the exact path is taken. Everything else, including
// /internal/tls-check, reaches next with the request untouched.
func (a *App) healthz(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !a.healthy(r.Context()) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("not ok\n"))
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
}

// healthy reports whether the daemon is serving and its database answers.
func (a *App) healthy(ctx context.Context) bool {
	if !a.ready.Load() || a.closing.Load() {
		return false
	}
	ctx, done := context.WithTimeout(ctx, 2*time.Second)
	defer done()
	// A read of a key that never exists: it goes through the same read pool
	// as every API request and costs one index lookup.
	_, err := a.Store.KVGet(ctx, "app", "healthz")
	return err == nil || errors.Is(err, core.ErrNotFound)
}

var (
	notifyOnce   sync.Once
	notifySocket string
)

// sdNotify sends one state line to systemd's notification socket
// (sd_notify(3)): a datagram to the unix socket named in $NOTIFY_SOCKET.
// Without that variable (not started by systemd, or the unit is not
// Type=notify) it does nothing.
func sdNotify(state string) error {
	takeNotifySocket()
	return notifyTo(notifySocket, state)
}

// takeNotifySocket takes the socket out of the environment, before the first
// child is started: whoever holds the name can tell systemd things about this
// service, and systemd-run does when it fails (ERRNO=).
func takeNotifySocket() {
	notifyOnce.Do(func() {
		notifySocket = os.Getenv("NOTIFY_SOCKET")
		_ = os.Unsetenv("NOTIFY_SOCKET")
	})
}

func notifyTo(socket, state string) error {
	if socket == "" {
		return nil
	}
	// A leading '@' means the abstract namespace; net translates it.
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.Write([]byte(state))
	return err
}

// AwaitInstalls keeps a stop that was asked for from cutting off the
// installations of machines that would end with galactusd: it blocks until
// that is over or ctx ends, while everything goes on as before. Where
// installations survive a restart it returns at once. So it does when the
// server itself goes down, and when systemd cannot be asked for more time:
// it would then kill the sessions instead of letting them end.
func (a *App) AwaitInstalls(ctx context.Context) {
	if notifySocket == "" || serverStops(ctx) {
		return
	}
	said := false
	a.Deployments.AwaitInstalls(ctx, func(what string) {
		if !said {
			said = true
			a.log.Info("asked to stop; waiting for " + what)
		}
		if err := sdNotify("EXTEND_TIMEOUT_USEC=60000000\nSTATUS=Waiting to stop until " + what + " is over"); err != nil {
			a.log.Warn("systemd was not asked for more time", "error", err)
		}
	})
}

// serverStops reports whether the operating system is shutting down.
func serverStops(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	// It exits with 1 for every state but "running".
	out, _ := exec.CommandContext(ctx, "systemctl", "is-system-running").Output()
	return strings.TrimSpace(string(out)) == "stopping"
}

// untilClose answers 503 once Close has begun. The services behind next are
// closed one after the other while the listener still drains, and their
// handlers must not be entered after their Close.
func (a *App) untilClose(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.closing.Load() {
			w.Header().Set("Connection", "close")
			// Nothing was done, so the UI sends the request again (api.js).
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"Galactus is restarting","restarting":true}`+"\n")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// unixSocketPath reports whether a listen address names a unix socket
// ("unix:/run/galactus/web.sock") and returns its path.
func unixSocketPath(listen string) (string, bool) {
	return strings.CutPrefix(listen, "unix:")
}

// listenUnix listens on a unix socket that the reverse proxy's group may
// connect to. A socket file left by a galactusd that did not shut down
// cleanly is replaced; one that still has a listener, or a path that is
// something else than a socket, is an error.
func listenUnix(path string) (net.Listener, error) {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket; refusing to replace it", path)
		}
		if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
			c.Close()
			return nil, fmt.Errorf("%s is in use: another galactusd is listening on it", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("removing the stale socket: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	// 0660 whatever the umask: the owner is galactusd, the group is how the
	// reverse proxy gets in, and nobody else may talk to the UI unproxied.
	if err := os.Chmod(path, 0o660); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}
