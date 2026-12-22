package nodes

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func TestEnrolHappyPath(t *testing.T) {
	r := newRig(t, nil)
	key, csr := newCSR(t)
	tok := r.token()

	// Only the hash of the token may be stored.
	for k, v := range r.store.kv[nsEnrol] {
		if strings.Contains(k, tok) || strings.Contains(string(v), tok) {
			t.Fatal("token stored in the clear")
		}
	}

	resp, body := r.postEnrol(proto.EnrolRequest{Token: tok, Name: "workstation", CSR: csr})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	var er proto.EnrolResponse
	if err := json.Unmarshal(body, &er); err != nil {
		t.Fatal(err)
	}
	if er.CA != string(r.svc.CACertPEM()) {
		t.Fatal("response does not carry the CA")
	}
	block, _ := pem.Decode([]byte(er.Cert))
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if cert.Subject.CommonName != er.NodeID {
		t.Fatalf("certificate CN %q, want node ID %q", cert.Subject.CommonName, er.NodeID)
	}
	if !cert.PublicKey.(*ecdsa.PublicKey).Equal(&key.PublicKey) {
		t.Fatal("certificate is not for the CSR's key")
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(er.CA))
	if _, err := cert.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Fatalf("certificate does not verify as a client certificate: %v", err)
	}
	// A node certificate must not be usable to impersonate the control plane.
	if _, err := cert.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err == nil {
		t.Fatal("node certificate verifies as a server certificate")
	}

	n, err := r.svc.Get(context.Background(), "workstation")
	if err != nil || n.ID != er.NodeID || n.Online || n.EnrolledAt.IsZero() {
		t.Fatalf("Get by name: %+v, %v", n, err)
	}
	if _, err := r.svc.Get(context.Background(), er.NodeID); err != nil {
		t.Fatalf("Get by ID: %v", err)
	}
	if _, err := r.store.GetNode(context.Background(), er.NodeID); err != nil {
		t.Fatalf("node not persisted: %v", err)
	}
	if _, err := r.svc.Get(context.Background(), "nope"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("Get unknown: %v", err)
	}
}

func secretOf(token string) string {
	secret, _, _ := strings.Cut(token, ".")
	return secret
}

// caFingerprint computes the fingerprint the way proto.EnrolRequest defines
// it, independently of the code under test.
func caFingerprint(t *testing.T, caPEM []byte) string {
	t.Helper()
	block, _ := pem.Decode(caPEM)
	if block == nil {
		t.Fatal("CA is not PEM")
	}
	sum := sha256.Sum256(block.Bytes)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestEnrolRejections(t *testing.T) {
	r := newRig(t, func(s *Service) { s.limiter = newRateLimiter(1000, time.Minute) })
	_, csr := newCSR(t)
	r.enrol("taken")

	rsaSmall := func() string {
		// A syntactically valid CSR whose signature does not match.
		b, _ := pem.Decode([]byte(csr))
		der := append([]byte(nil), b.Bytes...)
		der[len(der)-1] ^= 0xff
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
	}()

	fp := caFingerprint(t, r.svc.CACertPEM())
	expired, err := r.svc.NewEnrolToken(context.Background(), time.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)

	cases := []struct {
		name string
		body any
		want int
		text string
	}{
		{"malformed json", `{"token":`, http.StatusBadRequest, "invalid enrolment request"},
		{"no token", proto.EnrolRequest{Name: "a", CSR: csr}, http.StatusUnauthorized, "invalid, expired or already used"},
		{"wrong token", proto.EnrolRequest{Token: "guess." + fp, Name: "a", CSR: csr}, http.StatusUnauthorized, "invalid, expired or already used"},
		{"token without fingerprint", proto.EnrolRequest{Token: secretOf(r.token()), Name: "a", CSR: csr}, http.StatusUnauthorized, "incomplete: it must be sent whole"},
		{"token with empty fingerprint", proto.EnrolRequest{Token: secretOf(r.token()) + ".", Name: "a", CSR: csr}, http.StatusUnauthorized, "incomplete"},
		{"token for another CA", proto.EnrolRequest{Token: secretOf(r.token()) + "." + strings.Repeat("A", 43), Name: "a", CSR: csr}, http.StatusUnauthorized, "not issued by this control plane"},
		{"expired token", proto.EnrolRequest{Token: expired, Name: "a", CSR: csr}, http.StatusUnauthorized, "invalid, expired or already used"},
		{"empty name", proto.EnrolRequest{Token: "T", Name: "", CSR: csr}, http.StatusBadRequest, "node name"},
		{"bad name", proto.EnrolRequest{Token: "T", Name: "../etc", CSR: csr}, http.StatusBadRequest, "node name"},
		{"long name", proto.EnrolRequest{Token: "T", Name: strings.Repeat("a", 64), CSR: csr}, http.StatusBadRequest, "node name"},
		{"duplicate name", proto.EnrolRequest{Token: "T", Name: "Taken", CSR: csr}, http.StatusConflict, "already enrolled"},
		{"csr not pem", proto.EnrolRequest{Token: "T", Name: "a", CSR: "hello"}, http.StatusBadRequest, "csr"},
		{"csr wrong block", proto.EnrolRequest{Token: "T", Name: "a", CSR: string(r.svc.CACertPEM())}, http.StatusBadRequest, "csr"},
		{"csr bad signature", proto.EnrolRequest{Token: "T", Name: "a", CSR: rsaSmall}, http.StatusBadRequest, "csr"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.body
			var tok string
			if req, ok := body.(proto.EnrolRequest); ok && req.Token == "T" {
				tok = r.token()
				req.Token = tok
				body = req
			}
			before := len(r.store.nodes)
			resp, out := r.postEnrol(body)
			if resp.StatusCode != tc.want || !strings.Contains(string(out), tc.text) {
				t.Fatalf("got %d %q, want %d containing %q", resp.StatusCode, out, tc.want, tc.text)
			}
			if len(r.store.nodes) != before {
				t.Fatal("a rejected enrolment created a node")
			}
			if tok != "" {
				// A request rejected for its content must not burn the token.
				resp, out := r.postEnrol(proto.EnrolRequest{Token: tok, Name: "ok-" + core.NewID(), CSR: csr})
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("token was consumed by the rejected request: %d %s", resp.StatusCode, out)
				}
			}
		})
	}

	t.Run("token is single use", func(t *testing.T) {
		tok := r.token()
		if resp, out := r.postEnrol(proto.EnrolRequest{Token: tok, Name: "first", CSR: csr}); resp.StatusCode != http.StatusOK {
			t.Fatalf("%d %s", resp.StatusCode, out)
		}
		if resp, _ := r.postEnrol(proto.EnrolRequest{Token: tok, Name: "second", CSR: csr}); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("reused token: status %d", resp.StatusCode)
		}
	})

	t.Run("wrong method", func(t *testing.T) {
		resp, err := r.client(nil).Get(r.url(proto.PathEnrol))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("GET enrol: %d", resp.StatusCode)
		}
	})

	t.Run("non-positive ttl", func(t *testing.T) {
		if _, err := r.svc.NewEnrolToken(context.Background(), 0); err == nil {
			t.Fatal("ttl 0 accepted")
		}
	})
}

func TestEnrolRateLimit(t *testing.T) {
	r := newRig(t, nil)
	_, csr := newCSR(t)
	good := r.token()
	for i := 0; i < enrolAttemptsPerWindow; i++ {
		if resp, _ := r.postEnrol(proto.EnrolRequest{Token: "guess", Name: "a", CSR: csr}); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i, resp.StatusCode)
		}
	}
	// Even a valid token is refused once the client is over the limit.
	resp, _ := r.postEnrol(proto.EnrolRequest{Token: good, Name: "a", CSR: csr})
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("got %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if len(r.store.nodes) != 0 {
		t.Fatal("rate-limited request enrolled a node")
	}
}

func TestRateLimiter(t *testing.T) {
	l := newRateLimiter(2, time.Minute)
	now := time.Now()
	if !l.allow("a", now) || !l.allow("a", now) || l.allow("a", now) {
		t.Fatal("limit of 2 not enforced")
	}
	if !l.allow("b", now) {
		t.Fatal("keys are not independent")
	}
	if !l.allow("a", now.Add(time.Minute)) {
		t.Fatal("window did not reset")
	}
	if clientKey("[2001:db8:1:2:3:4:5:6]:99") != clientKey("[2001:db8:1:2::1]:1") {
		t.Fatal("IPv6 addresses of one /64 must share a key")
	}
	if clientKey("192.0.2.1:5") == clientKey("192.0.2.2:5") {
		t.Fatal("IPv4 addresses must not share a key")
	}
}

func TestCAPersistsAcrossRestart(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	r.svc.Close()

	// Same store, new process: the CA and the node's certificate stay valid.
	r2 := newRigOn(t, r.store, nil)
	if string(r2.svc.CACertPEM()) != string(r.svc.CACertPEM()) {
		t.Fatal("a second start created a new CA")
	}
	n.r = r2
	n.connect(testCaps())
	if n.welcome.NodeID != n.id {
		t.Fatalf("welcome for %q, want %q", n.welcome.NodeID, n.id)
	}
}

func TestNewRejectsNodeURLWithoutHost(t *testing.T) {
	cfg := config.Default()
	cfg.NodeURL = "not a url"
	if _, err := New(cfg, newMemStore(), &recBus{}); err == nil {
		t.Fatal("New accepted a node_url without host")
	}
}

func TestClientCertificateEnforced(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")

	for _, path := range []string{proto.PathConnect, proto.PathWorkspaces + "ws-x/manifest", proto.PathWorkspaces + "ws-x/blob/" + strings.Repeat("a", 64)} {
		resp, err := r.client(nil).Get(r.url(path))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s without certificate: %d", path, resp.StatusCode)
		}
	}

	// A certificate from some other CA, even with a real node ID in it, is
	// rejected by the handshake.
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: n.id},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	forged := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	hc := r.client(nil)
	// Force the client to present it; by default Go withholds a certificate
	// that no CA named by the server issued.
	hc.Transport.(*http.Transport).TLSClientConfig.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		return &forged, nil
	}
	if resp, err := hc.Get(r.url(proto.PathConnect)); err == nil {
		resp.Body.Close()
		t.Fatalf("self-signed certificate was accepted: %d", resp.StatusCode)
	}

	// The real one works.
	n.connect(testCaps())
}

func TestRevocation(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	other := r.enrol("other")
	n.connect(testCaps())
	other.connect(testCaps())

	h := r.run(core.JobRequest{ProjectID: "p", SessionID: "s", Dir: "/w", Argv: []string{"x"}, Needs: core.JobNeeds{Node: "laptop"}})
	spec := n.expectStart()

	if err := r.svc.Remove(context.Background(), n.id); err != nil {
		t.Fatal(err)
	}
	// The live connection is cut and its job fails.
	n.expectClosed()
	exit := waitExit(t, h)
	if !strings.Contains(exit.Error, "removed") {
		t.Fatalf("exit error %q does not say the node was removed", exit.Error)
	}
	if got := r.store.job(spec.JobID).State; got != core.JobFailed {
		t.Fatalf("job state %q", got)
	}

	// The certificate stops working at once: for the WebSocket ...
	if ws, err := n.dial(); err == nil {
		ws.CloseNow()
		t.Fatal("revoked certificate could still connect")
	}
	// ... and for plain requests.
	if resp, err := r.client(&n.cert).Get(r.url(proto.PathWorkspaces + spec.WorkspaceID + "/manifest")); err == nil {
		resp.Body.Close()
		t.Fatalf("revoked certificate could still make requests: %d", resp.StatusCode)
	}

	if _, err := r.svc.Get(context.Background(), n.id); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("removed node still listed: %v", err)
	}
	if _, err := r.store.GetNode(context.Background(), n.id); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("removed node still in the store")
	}
	if err := r.svc.Remove(context.Background(), n.id); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("second Remove: %v", err)
	}
	// Other nodes are unaffected.
	if got, _ := r.svc.Get(context.Background(), other.id); !got.Online {
		t.Fatal("removing one node disturbed another")
	}

	// Revocation survives a restart, and the name is free again.
	r.svc.Close()
	r2 := newRigOn(t, r.store, nil)
	n.r = r2
	if ws, err := n.dial(); err == nil {
		ws.CloseNow()
		t.Fatal("revoked certificate works after restart")
	}
	r2.enrol("laptop")
}

// A certificate issued for a node is bound to its serial: an older
// certificate for the same node ID does not authenticate.
func TestSerialMismatchRejected(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	r.svc.mu.Lock()
	r.svc.nodes[n.id].serial = "deadbeef"
	r.svc.mu.Unlock()
	if ws, err := n.dial(); err == nil {
		ws.CloseNow()
		t.Fatal("certificate with a superseded serial was accepted")
	}
}
