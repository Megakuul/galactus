package clusteragent

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func testCert(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	k, _ := x509.MarshalPKCS8PrivateKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})) + string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: k}))
}

// Only who has the certificate of the cluster with its key is let in.
func TestPeerTLS(t *testing.T) {
	cert := testCert(t)
	conf, err := peerTLS(cert)
	if err != nil {
		t.Fatal(err)
	}
	l, err := listenPeers("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "in") })}
	go func() { _ = srv.Serve(tls.NewListener(l, conf)) }()
	defer srv.Close()
	ask := func(conf *tls.Config) error {
		c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: conf}}
		req, _ := http.NewRequestWithContext(context.Background(), "GET", "https://"+l.Addr().String(), nil)
		res, err := c.Do(req)
		if err == nil {
			_, err = io.ReadAll(res.Body)
			res.Body.Close()
		}
		return err
	}
	if err := ask(conf); err != nil {
		t.Errorf("a member: %v", err)
	}
	if err := ask(&tls.Config{InsecureSkipVerify: true}); err == nil {
		t.Error("in without a certificate")
	}
	other, _ := peerTLS(testCert(t))
	if err := ask(other); err == nil {
		t.Error("in with another certificate")
	}
	other.VerifyConnection = nil
	if err := ask(other); err == nil {
		t.Error("in with another certificate, whatever the server has")
	}
	if _, err := peerTLS("nonsense"); err == nil {
		t.Error("nonsense")
	}
}

// served are peers that all end up at h, over the connection of real agents.
func served(t *testing.T, h http.Handler) *overHTTPS {
	t.Helper()
	cert := testCert(t)
	conf, err := peerTLS(cert)
	if err != nil {
		t.Fatal(err)
	}
	l, err := listenPeers("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := peerServer(h)
	go func() { _ = srv.Serve(tls.NewListener(l, conf)) }()
	t.Cleanup(func() { srv.Close() })
	peers := &overHTTPS{}
	if err := peers.use(cert); err != nil {
		t.Fatal(err)
	}
	tr := peers.http.Transport.(*http.Transport)
	dial := tr.DialContext
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dial(ctx, network, l.Addr().String())
	}
	return peers
}

func wired(t *testing.T, to *simNode) Peers { return served(t, to.Handler()) }

// A copy takes as long as it takes: one side may read for longer than a machine
// may be silent before it has something to send, and the other one writes for
// as long before it answers.
func TestLongCopy(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for longer than idle")
	}
	t.Parallel()
	long := idle + 5*time.Second
	peers := served(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("%s: after %d bytes: %v", r.URL, len(b), err)
		}
		if r.URL.Query().Get("service") == "slow" || r.URL.Path == "/index" {
			time.Sleep(long)
		}
		_, _ = io.WriteString(w, `{"id":"all"}`)
	}))
	var wg sync.WaitGroup
	defer wg.Wait()
	m := Machine{Addr: "127.0.0.1"}
	wg.Go(func() { // all the time
		if err := peers.Send(t.Context(), m, "a", "steady", 1, &slowly{left: long, every: 100 * time.Millisecond}); err != nil {
			t.Errorf("steady: %v", err)
		}
	})
	wg.Go(func() { // nothing for long, then all
		if err := peers.Send(t.Context(), m, "a", "late", 1, &slowly{left: long, every: long}); err != nil {
			t.Errorf("late: %v", err)
		}
	})
	wg.Go(func() {
		if err := peers.Send(t.Context(), m, "a", "slow", 1, strings.NewReader("all of it")); err != nil {
			t.Errorf("slow: %v", err)
		}
	})
	wg.Go(func() {
		var ix index
		if err := peers.Call(t.Context(), m, "index", ballot{}, &ix); err != nil || ix.ID != "all" {
			t.Errorf("index: %+v %v", ix, err)
		}
	})
}

// slowly has a few bytes every so often.
type slowly struct{ left, every time.Duration }

func (s *slowly) Read(b []byte) (int, error) {
	if s.left <= 0 {
		return 0, io.EOF
	}
	time.Sleep(s.every)
	s.left -= s.every
	return copy(b, "data"), nil
}
