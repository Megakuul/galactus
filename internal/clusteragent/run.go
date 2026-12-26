package clusteragent

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/dnsapi"
)

// idle is how long nothing may be heard from the other machine of a connection.
const idle = 30 * time.Second

// peerTLS lets only those in, on both sides, who have the certificate of the
// cluster with its key: the services on the machines reach the port as well.
func peerTLS(pemText string) (*tls.Config, error) {
	pair, err := tls.X509KeyPair([]byte(pemText), []byte(pemText))
	if err != nil {
		return nil, fmt.Errorf("the certificate of the cluster: %w", err)
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}, ClientAuth: tls.RequireAnyClientCert,
		// It is compared as a whole instead; TLS proves that the other has the key.
		InsecureSkipVerify:     true,
		SessionTicketsDisabled: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || !bytes.Equal(cs.PeerCertificates[0].Raw, pair.Certificate[0]) {
				return errors.New("not an agent of this cluster")
			}
			return nil
		},
	}, nil
}

// alive ends a connection when the other machine is gone. How long a copy takes
// is no measure for that: while one side reads through a big file, or writes to
// a slow disk, nothing is said for minutes. An agent that hangs shows in its
// beats, and then startCopies gives the copy up.
var alive = net.KeepAliveConfig{Enable: true, Idle: idle / 2, Interval: idle / 6, Count: 3}

// overHTTPS is Peers over HTTPS in the private network.
type overHTTPS struct {
	mu   sync.Mutex
	cert string
	http *http.Client
}

func (w *overHTTPS) use(cert string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if cert == w.cert {
		return nil
	}
	conf, err := peerTLS(cert)
	if err != nil {
		return err
	}
	w.cert = cert
	w.http = &http.Client{Transport: &http.Transport{TLSClientConfig: conf, IdleConnTimeout: idle, MaxIdleConnsPerHost: 2,
		DialContext: (&net.Dialer{Timeout: 3 * time.Second, KeepAliveConfig: alive}).DialContext}}
	return nil
}

func (w *overHTTPS) do(ctx context.Context, m Machine, path string, body io.Reader, out any) error {
	w.mu.Lock()
	c := w.http
	w.mu.Unlock()
	if c == nil {
		return errors.New("not set up")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+net.JoinHostPort(m.Addr, strconv.Itoa(Port))+path, body)
	if err != nil {
		return err
	}
	res, err := c.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the address, which says nothing to the user
		}
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1000))
		return errors.New(string(bytes.TrimSpace(b)))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

func (w *overHTTPS) Call(ctx context.Context, m Machine, what string, in, out any) error {
	if what != "index" { // which reads all of a copy
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, 4*time.Second, errors.New("no answer in time"))
		defer cancel()
	}
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return w.do(ctx, m, "/"+what, bytes.NewReader(b), out)
}

func (w *overHTTPS) Send(ctx context.Context, m Machine, from, id string, epoch int64, body io.Reader) error {
	q := url.Values{"from": {from}, "service": {id}, "epoch": {strconv.FormatInt(epoch, 10)}}
	return w.do(ctx, m, "/copy?"+q.Encode(), body, nil)
}

// answer serves f as JSON.
func answer[In, Out any](f func(In) (Out, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in In
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<20)).Decode(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		out, err := f(in)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	}
}

// Handler is what other agents ask, below the TLS that says they may.
func (n *Node) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/beat", answer(func(b beat) (beatReply, error) { return n.onBeat(b), nil }))
	mux.HandleFunc("/vote", answer(func(b ballot) (ballotReply, error) { return n.onVote(b), nil }))
	mux.HandleFunc("/index", answer(func(b ballot) (index, error) { return n.indexOf(b.By, b.ID, b.Epoch) }))
	mux.HandleFunc("/copy", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		epoch, _ := strconv.ParseInt(q.Get("epoch"), 10, 64)
		if err := n.receive(q.Get("from"), q.Get("service"), epoch, r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
		}
	})
	return mux
}

// Socket is where the control plane, logged in as root, talks to the agent.
func Socket() string { return filepath.Join(DefaultDirs().Run, "sock") }

// Run is the agent. It returns when ctx ends.
func Run(ctx context.Context, version string, log *slog.Logger) error {
	peers := &overHTTPS{}
	n, err := New(DefaultDirs(), systemd{}, peers, DefaultTiming(), boottime, time.Now, log)
	if err != nil {
		return err
	}
	n.Version = version

	_ = os.Remove(Socket())
	local, err := net.Listen("unix", Socket())
	if err != nil {
		return err
	}
	if err := os.Chmod(Socket(), 0o600); err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/tell", answer(n.Tell))
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: idle}
	go func() { _ = srv.Serve(local) }()
	defer srv.Close()

	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	loop := func(every time.Duration, f func()) {
		wg.Go(func() {
			for {
				f()
				select {
				case <-ctx.Done():
					return
				case <-time.After(every):
				}
			}
		})
	}
	var in *http.Server
	inFor := ""
	beating := func() {
		n.mu.Lock()
		cert, me := n.cfg.Cert, n.cfg.Me
		m, _ := n.machine(me)
		n.mu.Unlock()
		if me == "" {
			return
		}
		if err := peers.use(cert); err != nil {
			log.Error("talking to the other servers", "err", err)
		} else if want := m.Addr + cert; want != inFor {
			// The address is there once the private network is up.
			if in != nil {
				_ = in.Close()
				in, inFor = nil, ""
			}
			if l, err := listenPeers(net.JoinHostPort(m.Addr, strconv.Itoa(Port))); err != nil {
				log.Error("listening for the other servers", "err", err)
			} else if conf, err := peerTLS(cert); err != nil {
				_ = l.Close()
			} else {
				in, inFor = peerServer(n.Handler()), want
				go func(s *http.Server) { _ = s.Serve(tls.NewListener(l, conf)) }(in)
			}
		}
		n.Tick(ctx)
		notify("WATCHDOG=1")
	}
	notify("READY=1")
	loop(n.tm.Beat, beating)
	loop(2*time.Second, func() { n.startCopies(ctx) })
	loop(20*time.Second, func() {
		n.DNS(ctx, func(p, t string) (*dnsapi.Client, error) { return dnsapi.New(p, t, "") })
	})
	// Until there is a configuration, nothing beats.
	loop(20*time.Second, func() {
		n.mu.Lock()
		idle := n.cfg.Me == ""
		n.mu.Unlock()
		if idle {
			notify("WATCHDOG=1")
		}
	})
	<-ctx.Done()
	return nil
}

func peerServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: idle, IdleTimeout: 2 * idle, ErrorLog: slog.NewLogLogger(slog.DiscardHandler, slog.LevelDebug)}
}

func listenPeers(addr string) (net.Listener, error) {
	return (&net.ListenConfig{KeepAliveConfig: alive}).Listen(context.Background(), "tcp", addr)
}

// notify tells systemd how things are.
func notify(state string) {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return
	}
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		return
	}
	defer c.Close()
	_, _ = c.Write([]byte(state))
}

// Say passes what the control plane says on to the agent of this machine: a Tell
// from in, the Status to out.
func Say(ctx context.Context, in io.Reader, out io.Writer) error {
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", Socket())
	}}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://agent/tell", in)
	if err != nil {
		return err
	}
	res, err := c.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1000))
		return errors.New(string(bytes.TrimSpace(b)))
	}
	_, err = io.Copy(out, res.Body)
	return err
}
