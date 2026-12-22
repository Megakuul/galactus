package nodes

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

const (
	// KV namespaces owned by this package.
	nsCA     = "nodes.ca"
	nsSerial = "nodes.serial" // node ID -> serial (hex) of its only valid certificate
	nsEnrol  = "nodes.enrol"  // sha256(token secret) hex -> enrolToken JSON

	caKey = "ca" // one value holding certificate and key, so they cannot get out of step

	caValidity = 30 * 365 * 24 * time.Hour
	// Node certificates are long-lived on purpose: revocation is done by
	// deleting the node, and the protocol has no renewal message.
	nodeCertValidity   = 10 * 365 * 24 * time.Hour
	serverCertValidity = 90 * 24 * time.Hour
	serverCertRenew    = 30 * 24 * time.Hour
)

// authority is the private CA that signs the node listener's server
// certificate and every node's client certificate.
type authority struct {
	cert    *x509.Certificate
	key     *ecdsa.PrivateKey
	certPEM []byte
	fp      string // unpadded base64url SHA-256 of the certificate DER, see proto.EnrolRequest
	pool    *x509.CertPool
	host    string
	now     func() time.Time

	mu     sync.Mutex
	server *tls.Certificate
}

func loadAuthority(ctx context.Context, store core.Store, nodeURL string, now func() time.Time) (*authority, error) {
	u, err := url.Parse(nodeURL)
	if err != nil {
		return nil, fmt.Errorf("nodes: node_url %q: %w", nodeURL, err)
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("nodes: node_url %q has no host; the server certificate needs one", nodeURL)
	}
	a := &authority{host: host, now: now}

	blob, err := store.KVGet(ctx, nsCA, caKey)
	switch {
	case errors.Is(err, core.ErrNotFound):
		if blob, err = newCA(now()); err != nil {
			return nil, fmt.Errorf("nodes: create CA: %w", err)
		}
		if err := store.KVPut(ctx, nsCA, caKey, blob); err != nil {
			return nil, fmt.Errorf("nodes: persist CA: %w", err)
		}
	case err != nil:
		return nil, fmt.Errorf("nodes: load CA: %w", err)
	}
	// A stored but unreadable CA is fatal rather than silently replaced:
	// a new CA would cut off every enrolled node.
	if err := a.parse(blob); err != nil {
		return nil, fmt.Errorf("nodes: stored CA is unusable: %w", err)
	}
	if _, err := a.serverCert(); err != nil {
		return nil, fmt.Errorf("nodes: server certificate: %w", err)
	}
	return a, nil
}

func newCA(now time.Time) ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "Galactus node CA", Organization: []string{"Galactus"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(caValidity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	out := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	out = append(out, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})...)
	return out, nil
}

func (a *authority) parse(blob []byte) error {
	for {
		var b *pem.Block
		b, blob = pem.Decode(blob)
		if b == nil {
			break
		}
		switch b.Type {
		case "CERTIFICATE":
			c, err := x509.ParseCertificate(b.Bytes)
			if err != nil {
				return err
			}
			a.cert = c
			a.certPEM = pem.EncodeToMemory(b)
		case "PRIVATE KEY":
			k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
			if err != nil {
				return err
			}
			ek, ok := k.(*ecdsa.PrivateKey)
			if !ok {
				return fmt.Errorf("CA key is %T, want ECDSA", k)
			}
			a.key = ek
		}
	}
	if a.cert == nil || a.key == nil {
		return errors.New("certificate or key missing")
	}
	if !a.key.PublicKey.Equal(a.cert.PublicKey) {
		return errors.New("key does not belong to certificate")
	}
	sum := sha256.Sum256(a.cert.Raw)
	a.fp = base64.RawURLEncoding.EncodeToString(sum[:])
	a.pool = x509.NewCertPool()
	a.pool.AddCert(a.cert)
	return nil
}

func newSerial() (*big.Int, error) {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, err
	}
	return n.Add(n, big.NewInt(1)), nil
}

// serverCert returns the listener certificate, issuing a fresh one when the
// current one is close to expiry so a long-running daemon never serves an
// expired certificate.
func (a *authority) serverCert() (*tls.Certificate, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if a.server != nil && a.server.Leaf != nil && now.Add(serverCertRenew).Before(a.server.Leaf.NotAfter) {
		return a.server, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: a.host, Organization: []string{"Galactus"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(serverCertValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if ip := net.ParseIP(a.host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{a.host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.cert, &key.PublicKey, a.key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	a.server = &tls.Certificate{Certificate: [][]byte{der, a.cert.Raw}, PrivateKey: key, Leaf: leaf}
	return a.server, nil
}

// fingerprint is what enrol tokens carry so helpers can recognise this CA.
func (a *authority) fingerprint() string { return a.fp }

// signNode turns a node's CSR into a client certificate bound to nodeID.
// Nothing from the CSR's subject or extensions is copied: the node only
// contributes its public key.
func (a *authority) signNode(csrPEM, nodeID string) (certPEM []byte, serial string, err error) {
	block, _ := pem.Decode([]byte(csrPEM))
	if block == nil || block.Type != "CERTIFICATE REQUEST" {
		return nil, "", errors.New("csr is not a PEM certificate request")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return nil, "", fmt.Errorf("csr: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, "", fmt.Errorf("csr signature: %w", err)
	}
	if err := checkPublicKey(csr.PublicKey); err != nil {
		return nil, "", err
	}
	sn, err := newSerial()
	if err != nil {
		return nil, "", err
	}
	now := a.now()
	tmpl := &x509.Certificate{
		SerialNumber:          sn,
		Subject:               pkix.Name{CommonName: nodeID, Organization: []string{"Galactus node"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(nodeCertValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.cert, csr.PublicKey, a.key)
	if err != nil {
		return nil, "", err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), sn.Text(16), nil
}

func checkPublicKey(pub crypto.PublicKey) error {
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		if k.Curve.Params().BitSize < 256 {
			return errors.New("csr: ECDSA key is too small, use P-256 or larger")
		}
	case ed25519.PublicKey:
	case *rsa.PublicKey:
		if k.N.BitLen() < 2048 {
			return errors.New("csr: RSA key is too small, use 2048 bits or more")
		}
	default:
		return fmt.Errorf("csr: unsupported key type %T", pub)
	}
	return nil
}

// TLSConfig is the configuration of the dedicated node listener. A client
// certificate is optional at this layer because enrolment happens before the
// node has one; every other route requires it (see authenticate). A
// certificate that is presented must be valid and not revoked, otherwise the
// handshake fails.
func (s *Service) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		// HTTP/1.1 only: the WebSocket upgrade needs a hijackable connection.
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return s.ca.serverCert()
		},
		ClientAuth: tls.VerifyClientCertIfGiven,
		ClientCAs:  s.ca.pool,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return nil
			}
			_, err := s.checkCert(cs.PeerCertificates[0])
			return err
		},
	}
}

// CACertPEM returns the CA certificate nodes pin.
func (s *Service) CACertPEM() []byte { return append([]byte(nil), s.ca.certPEM...) }

var errRevoked = errors.New("node certificate is revoked or unknown")

// checkCert maps a verified client certificate to an enrolled node. The
// registry is consulted on every connection and request, so removing a node
// takes effect at once.
func (s *Service) checkCert(cert *x509.Certificate) (string, error) {
	id := cert.Subject.CommonName
	s.mu.Lock()
	defer s.mu.Unlock()
	ns := s.nodes[id]
	if ns == nil || ns.serial == "" || ns.serial != cert.SerialNumber.Text(16) {
		return "", errRevoked
	}
	return id, nil
}
