// Package identity holds what makes a helper a particular node: its key, the
// client certificate the control plane signed for it at enrolment, and the
// CA it trusts the control plane by.
package identity

import (
	"bytes"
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
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

const (
	keyFile  = "node.key"
	certFile = "node.crt"
	caFile   = "ca.crt"
	metaFile = "node.json"
)

// Identity is an enrolled node.
type Identity struct {
	URL    string `json:"url"` // base URL of the control plane's node endpoint
	NodeID string `json:"node_id"`
	Name   string `json:"name"`
	// CAFingerprint identifies the control plane's CA this node pins.
	CAFingerprint string `json:"ca_fingerprint,omitempty"`

	dir string
}

// DefaultStateDir is where the helper keeps its identity and workspaces:
// $XDG_STATE_HOME/galactus-node, or the platform's equivalent.
func DefaultStateDir() (string, error) {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" && filepath.IsAbs(d) {
		return filepath.Join(d, "galactus-node"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot find a home directory for the state dir (use --state-dir): %w", err)
	}
	switch runtime.GOOS {
	case "windows":
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "galactus-node"), nil
		}
		return filepath.Join(home, "AppData", "Local", "galactus-node"), nil
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "galactus-node"), nil
	}
	return filepath.Join(home, ".local", "state", "galactus-node"), nil
}

// NormalizeURL checks the node URL given at enrolment and strips what the
// protocol paths will add.
func NormalizeURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "https":
	case "wss":
		u.Scheme = "https"
	default:
		return "", fmt.Errorf("the node URL must be https://, got %q", raw)
	}
	if u.Host == "" {
		return "", fmt.Errorf("the node URL %q has no host", raw)
	}
	u.RawQuery, u.Fragment = "", ""
	p := strings.TrimRight(u.Path, "/")
	// Accept the URL with or without the protocol prefix.
	for _, suffix := range []string{strings.TrimRight(proto.PathEnrol, "/"), strings.TrimRight(proto.PathConnect, "/"), "/node/v1", "/node"} {
		p = strings.TrimSuffix(p, suffix)
	}
	u.Path = p
	return u.String(), nil
}

// EnrolOptions are the inputs of a first-time enrolment.
type EnrolOptions struct {
	URL string
	// Token is the one-time token from the control panel, "<secret>.<fp>"
	// (proto.EnrolRequest): fp names the control plane's CA.
	Token    string
	Name     string
	StateDir string
	// CAPEM, if set, holds CA certificates the user vouches for (--ca-file).
	CAPEM []byte
	// CAFingerprint, if set, is the SHA-256 of the control plane's CA as
	// given by the user (--ca-fingerprint), for a token that carries none.
	CAFingerprint string
}

// RefusedError is the control plane's answer to an enrolment it did not
// accept. Body is its plain-text explanation, meant for the user as it is.
type RefusedError struct {
	Status int
	Body   string
}

func (e *RefusedError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("the control plane refused the enrolment (HTTP %d)", e.Status)
	}
	return e.Body
}

// tokenFingerprint extracts the CA fingerprint from a token of the form
// "<secret>.<fp>", fp being the unpadded base64url SHA-256 of the CA.
func tokenFingerprint(token string) ([sha256.Size]byte, bool) {
	var fp [sha256.Size]byte
	i := strings.LastIndexByte(token, '.')
	if i <= 0 {
		return fp, false
	}
	b, err := base64.RawURLEncoding.DecodeString(token[i+1:])
	if err != nil || len(b) != sha256.Size {
		return fp, false
	}
	copy(fp[:], b)
	return fp, true
}

// Enrol generates a key, has the control plane sign a client certificate
// for it in exchange for the one-time token, and stores the result with
// owner-only permissions. The key never leaves the machine.
//
// The token is worth a node identity, so nothing is sent before the server
// has proven who it is: its certificate must chain to the CA whose
// fingerprint the token carries (or the user gave). There is no trust on
// first use and no reliance on the system's certificate store: a token
// without a fingerprint is refused unless the user names the CA.
func Enrol(ctx context.Context, o EnrolOptions) (*Identity, error) {
	base, err := NormalizeURL(o.URL)
	if err != nil {
		return nil, err
	}
	if o.Token == "" {
		return nil, errors.New("an enrolment token is required")
	}
	if o.Name == "" {
		o.Name, _ = os.Hostname()
	}
	if o.Name == "" {
		return nil, errors.New("a node name is required")
	}
	u, _ := url.Parse(base)

	want, pinned := tokenFingerprint(o.Token)
	if o.CAFingerprint != "" {
		given, err := parseFingerprint(o.CAFingerprint)
		if err != nil {
			return nil, err
		}
		if pinned && given != want {
			return nil, fmt.Errorf("the CA fingerprint given (%s) is not the one in the token (%s): the token is for a different control plane", fpString(given), fpString(want))
		}
		want, pinned = given, true
	}
	var given []*x509.Certificate
	for rest := o.CAPEM; len(rest) > 0; {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("CA file: %w", err)
		}
		given = append(given, c)
	}
	if o.CAPEM != nil && len(given) == 0 {
		return nil, errors.New("the CA file holds no certificate")
	}
	if !pinned && len(given) == 0 {
		return nil, errors.New("this token carries no CA fingerprint, so nothing says which control plane may have it; " +
			"copy the whole token (\"<secret>.<fingerprint>\") from the control panel, or name the CA with --ca-fingerprint or --ca-file")
	}
	verify := func(cs tls.ConnectionState) error {
		if pinned {
			return verifyPinned(cs.PeerCertificates, given, want, u.Hostname())
		}
		return verifyChain(cs.PeerCertificates, given, u.Hostname())
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject:            pkix.Name{CommonName: o.Name},
		SignatureAlgorithm: x509.ECDSAWithSHA256,
	}, key)
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(proto.EnrolRequest{
		Token: o.Token,
		Name:  o.Name,
		CSR:   string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER})),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+proto.PathEnrol, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			// The standard verification is replaced, not skipped:
			// VerifyConnection runs during the handshake, before any
			// request byte is written, and fails it.
			InsecureSkipVerify: true,
			VerifyConnection:   verify,
		},
		DisableKeepAlives: true,
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("enrolment request (the token was not sent unless the connection was verified): %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, &RefusedError{Status: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	var er proto.EnrolResponse
	if err := json.Unmarshal(data, &er); err != nil {
		return nil, fmt.Errorf("enrolment response: %w", err)
	}
	// Check what came back before trusting it with the node's identity.
	cert, err := parseCert(er.Cert)
	if err != nil {
		return nil, fmt.Errorf("enrolment response: certificate: %w", err)
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || !pub.Equal(&key.PublicKey) {
		return nil, errors.New("enrolment response: the certificate is not for the key this node generated")
	}
	if er.NodeID == "" {
		return nil, errors.New("enrolment response: no node id")
	}
	caCert, err := parseCert(er.CA)
	if err != nil {
		return nil, fmt.Errorf("enrolment response: CA: %w", err)
	}
	if pinned && sha256.Sum256(caCert.Raw) != want {
		return nil, fmt.Errorf("enrolment response: the CA to pin (%s) is not the one the token names (%s)", Fingerprint(caCert), fpString(want))
	}
	// What is pinned from now on: the control plane's CA, and with
	// --ca-file also the authorities the user vouched for, since one of
	// them is what the server's certificate was verified against.
	pin := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caCert.Raw})
	if !pinned {
		for _, c := range given {
			if !c.Equal(caCert) {
				pin = append(pin, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
			}
		}
	}

	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(o.StateDir, 0o700); err != nil {
		return nil, err
	}
	id := &Identity{URL: base, NodeID: er.NodeID, Name: o.Name, CAFingerprint: Fingerprint(caCert), dir: o.StateDir}
	meta, _ := json.MarshalIndent(id, "", "  ")
	files := []struct {
		name string
		data []byte
	}{
		{keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})},
		{certFile, []byte(er.Cert)},
		{caFile, pin},
		{metaFile, meta},
	}
	for _, f := range files {
		if err := writePrivate(filepath.Join(o.StateDir, f.name), f.data); err != nil {
			return nil, err
		}
	}
	return id, nil
}

// writePrivate writes a file readable by the owner only, atomically, so a
// crash cannot leave half an identity behind.
func writePrivate(path string, data []byte) error {
	tmp := path + ".tmp"
	os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	// An existing file may have looser permissions than the new one.
	if err := os.Chmod(tmp, 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func parseCert(pemText string) (*x509.Certificate, error) {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("not a PEM certificate")
	}
	return x509.ParseCertificate(block.Bytes)
}

// ErrNotEnrolled is returned by Load when the state directory holds no identity.
var ErrNotEnrolled = errors.New("this node is not enrolled; run `galactus-node enrol --url <node URL> --token <token>` first")

// Load reads the identity from the state directory.
func Load(stateDir string) (*Identity, error) {
	b, err := os.ReadFile(filepath.Join(stateDir, metaFile))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotEnrolled
		}
		return nil, err
	}
	id := &Identity{dir: stateDir}
	if err := json.Unmarshal(b, id); err != nil {
		return nil, fmt.Errorf("%s: %w", metaFile, err)
	}
	if id.URL == "" {
		return nil, fmt.Errorf("%s has no URL", metaFile)
	}
	return id, nil
}

// Certificate returns the parsed client certificate.
func (id *Identity) Certificate() (*x509.Certificate, error) {
	b, err := os.ReadFile(filepath.Join(id.dir, certFile))
	if err != nil {
		return nil, err
	}
	return parseCert(string(b))
}

// TLSConfig returns the client configuration for talking to the control
// plane: the node's certificate, and as the only trust anchors what was
// pinned at enrolment. The system's certificate store plays no part, so no
// other authority can stand in for the control plane.
func (id *Identity) TLSConfig() (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(filepath.Join(id.dir, certFile), filepath.Join(id.dir, keyFile))
	if err != nil {
		return nil, fmt.Errorf("node certificate: %w", err)
	}
	ca, err := os.ReadFile(filepath.Join(id.dir, caFile))
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, fmt.Errorf("%s holds no certificate", caFile)
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: pool, MinVersion: tls.VersionTLS12}, nil
}

// Fingerprint is the SHA-256 of a certificate in the form users compare:
// "sha256:<hex>".
func Fingerprint(cert *x509.Certificate) string {
	return fpString(sha256.Sum256(cert.Raw))
}

func fpString(fp [sha256.Size]byte) string { return "sha256:" + hex.EncodeToString(fp[:]) }

// TokenFingerprint is the form a CA's fingerprint has inside an enrolment
// token: the unpadded base64url SHA-256 of the certificate.
func TokenFingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// parseFingerprint reads a SHA-256 fingerprint as hex ("sha256:ab12...",
// colons allowed) or as the base64url form tokens carry.
func parseFingerprint(s string) (fp [sha256.Size]byte, err error) {
	t := strings.TrimSpace(s)
	if b, derr := base64.RawURLEncoding.DecodeString(t); derr == nil && len(b) == sha256.Size && len(t) == 43 {
		copy(fp[:], b)
		return fp, nil
	}
	h := strings.ReplaceAll(strings.TrimPrefix(strings.ToLower(t), "sha256:"), ":", "")
	b, derr := hex.DecodeString(h)
	if derr != nil || len(b) != sha256.Size {
		return fp, fmt.Errorf("%q is not a SHA-256 certificate fingerprint", s)
	}
	copy(fp[:], b)
	return fp, nil
}

// verifyPinned checks the chain a server presented against a CA known only
// by its fingerprint: a certificate with that fingerprint must be among the
// ones presented (or given by the user), and the server's certificate must
// chain to it for the host being contacted.
func verifyPinned(chain, given []*x509.Certificate, want [sha256.Size]byte, host string) error {
	if len(chain) == 0 {
		return errors.New("the control plane presented no certificate")
	}
	roots, inter := x509.NewCertPool(), x509.NewCertPool()
	found := false
	for _, c := range append(append([]*x509.Certificate{}, chain...), given...) {
		if sha256.Sum256(c.Raw) == want {
			roots.AddCert(c)
			found = true
		} else {
			inter.AddCert(c)
		}
	}
	if !found {
		return fmt.Errorf("the server at %s did not present the CA certificate the token names (%s): it is not the control plane the token is for, or it does not send its CA certificate in the TLS handshake", host, fpString(want))
	}
	if _, err := chain[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, DNSName: host}); err != nil {
		return fmt.Errorf("the server's certificate does not chain to the CA the token names (%s): %w", fpString(want), err)
	}
	return nil
}

// verifyChain checks a presented chain against the authorities the user
// gave, and nothing else.
func verifyChain(chain, given []*x509.Certificate, host string) error {
	if len(chain) == 0 {
		return errors.New("the control plane presented no certificate")
	}
	roots, inter := x509.NewCertPool(), x509.NewCertPool()
	for _, c := range given {
		roots.AddCert(c)
	}
	for _, c := range chain[1:] {
		inter.AddCert(c)
	}
	_, err := chain[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, DNSName: host})
	return err
}
