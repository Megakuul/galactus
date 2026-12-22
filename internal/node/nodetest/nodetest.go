// Package nodetest is an in-process control plane for testing the helper:
// a real TLS listener with its own CA, one-time-token enrolment, mutual TLS
// on the node endpoints, the WebSocket, and workspace downloads served with
// wsync. It implements the node-facing half of internal/proto and nothing
// else.
package nodetest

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
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/proto"
	"github.com/megakuul/galactus/internal/wsync"
)

type ControlPlane struct {
	t      testing.TB
	Srv    *httptest.Server
	caCert *x509.Certificate
	caKey  *ecdsa.PrivateKey
	CAPEM  []byte

	mu        sync.Mutex
	tokens    map[string]bool
	names     map[string]bool
	manifests map[string]proto.Manifest
	syncJobs  []string // the ?job= of every manifest request
	blobHits  int
	enrols    int // enrolment requests that arrived, whatever the answer

	Src    string // workspace sources: src/<workspaceID>
	Limits proto.Limits
	Refuse atomic.Bool
	// TooMany makes enrolment answer 429, like a rate limiter would.
	TooMany atomic.Bool
	conns   chan *Conn
	noCerts atomic.Int32
}

type Conn struct {
	WS    *websocket.Conn
	Hello proto.Hello
	in    chan proto.Envelope
	wmu   sync.Mutex
	// lastSeq is the highest JobOutput.Seq seen per job on this connection.
	lastSeq map[string]uint64
}

// Options vary how the fake control plane presents itself.
type Options struct {
	// IPs are more addresses the server's certificate is valid for.
	IPs []net.IP
	// HideCA leaves the CA certificate out of the TLS handshake, as a
	// server configured with only its own certificate would.
	HideCA bool
}

func New(t testing.TB) *ControlPlane { return NewWith(t, Options{}) }

func NewWith(t testing.TB, o Options) *ControlPlane {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake galactus CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	srvKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "control plane"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IPAddresses: append([]net.IP{net.ParseIP("127.0.0.1")}, o.IPs...), DNSNames: []string{"localhost"},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	cp := &ControlPlane{
		t: t, caCert: caCert, caKey: caKey,
		CAPEM:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		tokens: map[string]bool{}, names: map[string]bool{}, manifests: map[string]proto.Manifest{},
		Src: t.TempDir(), conns: make(chan *Conn, 16),
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+proto.PathEnrol, cp.handleEnrol)
	mux.HandleFunc("GET "+proto.PathConnect, cp.handleConnect)
	mux.HandleFunc("GET "+proto.PathWorkspaces+"{id}/manifest", cp.handleManifest)
	mux.HandleFunc("GET "+proto.PathWorkspaces+"{id}/blob/{sha}", cp.handleBlob)
	cp.Srv = httptest.NewUnstartedServer(mux)
	// The CA certificate is part of the handshake: a helper that knows the
	// CA only by the fingerprint in its token needs to be shown it.
	chain := [][]byte{srvDER, caDER}
	if o.HideCA {
		chain = chain[:1]
	}
	cp.Srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{{Certificate: chain, PrivateKey: srvKey}},
		ClientAuth:   tls.VerifyClientCertIfGiven,
		ClientCAs:    pool,
	}
	cp.Srv.StartTLS()
	t.Cleanup(cp.Srv.Close)
	return cp
}

// CAFingerprint is the CA's SHA-256 in the two forms used: inside tokens
// (unpadded base64url) and for people ("sha256:<hex>").
func (cp *ControlPlane) CAFingerprint() (token, human string) {
	sum := sha256.Sum256(cp.caCert.Raw)
	return base64.RawURLEncoding.EncodeToString(sum[:]), "sha256:" + hex.EncodeToString(sum[:])
}

// NewToken issues a one-time enrolment token in the protocol's form,
// "<secret>.<fp>".
func (cp *ControlPlane) NewToken() string {
	b := make([]byte, 16)
	rand.Read(b)
	fp, _ := cp.CAFingerprint()
	tok := base64.RawURLEncoding.EncodeToString(b) + "." + fp
	cp.AddToken(tok)
	return tok
}

// AddToken makes an arbitrary string valid as a one-time enrolment token.
func (cp *ControlPlane) AddToken(token string) {
	cp.mu.Lock()
	cp.tokens[token] = true
	cp.mu.Unlock()
}

// TokenValid reports whether a token is still unspent.
func (cp *ControlPlane) TokenValid(token string) bool {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.tokens[token]
}

func (cp *ControlPlane) authed(w http.ResponseWriter, r *http.Request) bool {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
		cp.noCerts.Add(1)
		http.Error(w, "client certificate required", http.StatusUnauthorized)
		return false
	}
	return true
}

// handleEnrol answers errors the way proto.EnrolRequest documents: a plain
// text body with status 400, 401, 409 or 429.
func (cp *ControlPlane) handleEnrol(w http.ResponseWriter, r *http.Request) {
	cp.mu.Lock()
	cp.enrols++
	cp.mu.Unlock()
	if cp.TooMany.Load() {
		http.Error(w, "too many enrolment attempts, try again in a minute", http.StatusTooManyRequests)
		return
	}
	var req proto.EnrolRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "malformed enrolment request: "+err.Error(), http.StatusBadRequest)
		return
	}
	block, _ := pem.Decode([]byte(req.CSR))
	if block == nil {
		http.Error(w, "the request holds no certificate signing request", http.StatusBadRequest)
		return
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil || csr.CheckSignature() != nil {
		http.Error(w, "the certificate signing request is invalid", http.StatusBadRequest)
		return
	}
	// A token is "<secret>.<fp>". One without the fingerprint was copied
	// incompletely, one with another CA's was issued elsewhere; neither
	// attempt spends anything.
	fp, _ := cp.CAFingerprint()
	switch i := strings.LastIndexByte(req.Token, '.'); {
	case i < 0:
		http.Error(w, "incomplete: the token must be copied whole, including the part after the dot", http.StatusUnauthorized)
		return
	case req.Token[i+1:] != fp:
		http.Error(w, "not issued by this control plane", http.StatusUnauthorized)
		return
	}
	cp.mu.Lock()
	ok := cp.tokens[req.Token]
	taken := cp.names[req.Name]
	if ok && !taken {
		delete(cp.tokens, req.Token)
		cp.names[req.Name] = true
	}
	cp.mu.Unlock()
	if !ok {
		http.Error(w, "this enrolment token is unknown, expired or already used", http.StatusUnauthorized)
		return
	}
	if taken {
		http.Error(w, "a node named \""+req.Name+"\" is already enrolled; choose another name with --name", http.StatusConflict)
		return
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "node-1"},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, cp.caCert, csr.PublicKey, cp.caKey)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(proto.EnrolResponse{
		NodeID: "node-1",
		Cert:   string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		CA:     string(cp.CAPEM),
	})
}

func (cp *ControlPlane) handleConnect(w http.ResponseWriter, r *http.Request) {
	if !cp.authed(w, r) {
		return
	}
	if cp.Refuse.Load() {
		http.Error(w, "down for maintenance", http.StatusServiceUnavailable)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ws.SetReadLimit(64 << 20)
	c := &Conn{WS: ws, in: make(chan proto.Envelope, 4096), lastSeq: map[string]uint64{}}
	ctx := context.Background()
	_, b, err := ws.Read(ctx)
	if err != nil {
		return
	}
	var e proto.Envelope
	if json.Unmarshal(b, &e) != nil || e.Type != proto.MsgHello || json.Unmarshal(e.Payload, &c.Hello) != nil {
		ws.Close(websocket.StatusPolicyViolation, "expected hello")
		return
	}
	c.Send(proto.MsgWelcome, "", proto.Welcome{NodeID: "node-1", Limits: cp.Limits})
	cp.conns <- c
	for {
		// Reading is also what answers the helper's pings, which it uses
		// as proof of delivery.
		_, b, err := ws.Read(ctx)
		if err != nil {
			close(c.in)
			return
		}
		var e proto.Envelope
		if err := json.Unmarshal(b, &e); err != nil {
			cp.t.Errorf("malformed envelope from node: %v", err)
			continue
		}
		c.in <- e
	}
}

func (cp *ControlPlane) manifest(id string) (proto.Manifest, error) {
	m, err := wsync.BuildManifest(context.Background(), filepath.Join(cp.Src, id), id)
	if err == nil {
		cp.mu.Lock()
		cp.manifests[id] = m
		cp.mu.Unlock()
	}
	return m, err
}

func (cp *ControlPlane) handleManifest(w http.ResponseWriter, r *http.Request) {
	if !cp.authed(w, r) {
		return
	}
	// proto.PathWorkspaces: the job parameter is required.
	job := r.URL.Query().Get("job")
	if job == "" {
		http.Error(w, "the job parameter is required", http.StatusBadRequest)
		return
	}
	cp.mu.Lock()
	cp.syncJobs = append(cp.syncJobs, job)
	cp.mu.Unlock()
	m, err := cp.manifest(r.PathValue("id"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	json.NewEncoder(w).Encode(m)
}

// SyncJobs lists the job IDs manifests were requested for, in order.
func (cp *ControlPlane) SyncJobs() []string {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return append([]string(nil), cp.syncJobs...)
}

func (cp *ControlPlane) handleBlob(w http.ResponseWriter, r *http.Request) {
	if !cp.authed(w, r) {
		return
	}
	id := r.PathValue("id")
	cp.mu.Lock()
	m := cp.manifests[id]
	cp.blobHits++
	cp.mu.Unlock()
	rc, err := wsync.OpenBlob(filepath.Join(cp.Src, id), m, r.PathValue("sha"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	defer rc.Close()
	io.Copy(w, rc)
}

func (c *Conn) Send(t proto.MsgType, id string, payload any) {
	e := proto.Envelope{Type: t, ID: id}
	if payload != nil {
		e.Payload, _ = json.Marshal(payload)
	}
	b, _ := json.Marshal(e)
	c.wmu.Lock()
	defer c.wmu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c.WS.Write(ctx, websocket.MessageText, b)
}

// Recv returns the next message from the node; ok is false when the
// connection ended or d passed.
func (c *Conn) Recv(d time.Duration) (e proto.Envelope, ok bool) {
	select {
	case e, ok = <-c.in:
		return e, ok
	case <-time.After(d):
		return e, false
	}
}

// next returns the next message accepted by want, skipping others.
func (c *Conn) Next(t testing.TB, d time.Duration, what string, want func(proto.Envelope) bool) proto.Envelope {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case e, ok := <-c.in:
			if !ok {
				t.Fatalf("connection closed while waiting for %s", what)
			}
			if want(e) {
				return e
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

type JobResult struct {
	Phases []proto.JobPhase
	// Details are the details of phase changes, Notices those of updates
	// marked JobStateUpdate.Notice.
	Details, Notices []string
	Stdout, Stderr   string
	// Seqs are the sequence numbers of the chunks that were accepted;
	// Duplicates counts chunks dropped because their Seq had been seen.
	Seqs       []uint64
	Duplicates int
	Exit       proto.JobExit
}

// Accept applies the receiver's rule for JobOutput.Seq: a chunk whose Seq
// is not greater than the last one seen for the job is a resend.
func (c *Conn) Accept(id string, o proto.JobOutput) bool {
	if o.Seq <= c.lastSeq[id] {
		return false
	}
	c.lastSeq[id] = o.Seq
	return true
}

// Resume makes this connection continue where an earlier one stopped
// reading a job, as a control plane re-attaching the job does.
func (c *Conn) Resume(id string, lastSeq uint64) { c.lastSeq[id] = lastSeq }

// Job collects everything a job sends up to and including its exit.
func (c *Conn) Job(t testing.TB, id string, d time.Duration) JobResult {
	t.Helper()
	var r JobResult
	deadline := time.After(d)
	for {
		select {
		case e, ok := <-c.in:
			if !ok {
				t.Fatalf("connection closed while job %s was running (stdout %q)", id, r.Stdout)
			}
			if e.ID != id {
				continue
			}
			switch e.Type {
			case proto.MsgJobState:
				var u proto.JobStateUpdate
				json.Unmarshal(e.Payload, &u)
				if u.Notice {
					r.Notices = append(r.Notices, u.Detail)
					continue
				}
				if len(r.Phases) == 0 || r.Phases[len(r.Phases)-1] != u.Phase {
					r.Phases = append(r.Phases, u.Phase)
				}
				if u.Detail != "" {
					r.Details = append(r.Details, u.Detail)
				}
			case proto.MsgJobOutput:
				var o proto.JobOutput
				json.Unmarshal(e.Payload, &o)
				if !c.Accept(id, o) {
					r.Duplicates++
					continue
				}
				r.Seqs = append(r.Seqs, o.Seq)
				if o.Stream == "stderr" {
					r.Stderr += string(o.Data)
				} else {
					r.Stdout += string(o.Data)
				}
			case proto.MsgJobExit:
				json.Unmarshal(e.Payload, &r.Exit)
				return r
			}
		case <-deadline:
			t.Fatalf("job %s did not exit within %v: phases %v, %d bytes of stdout, stderr %q", id, d, r.Phases, len(r.Stdout), r.Stderr)
		}
	}
}

func (cp *ControlPlane) Conn(t testing.TB, d time.Duration) *Conn {
	t.Helper()
	select {
	case c := <-cp.conns:
		return c
	case <-time.After(d):
		t.Fatal("the node did not connect")
		return nil
	}
}

// BlobHits is how many blobs nodes have downloaded so far.
func (cp *ControlPlane) BlobHits() int {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.blobHits
}

// Drop cuts the connection without a closing handshake, like a network
// failure would.
func (c *Conn) Drop() { c.WS.CloseNow() }

// EnrolRequests is how many enrolment requests have reached the control
// plane, whatever it answered: a helper that refuses a server must not
// have sent one.
func (cp *ControlPlane) EnrolRequests() int {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.enrols
}
