package deploy

import (
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"

	"github.com/megakuul/galactus/internal/core"
)

// The certificates for addresses under the domain of a cluster, and for the
// domains that services declare. Such a domain can point to all machines, so
// the certificate authority's check can reach any of them, and each needs the
// certificate. That is why no machine orders one: the control plane does,
// every machine passes the check on to it (front.plain), and it hands the
// certificate to all of them (clusterSync).
// One certificate per address, however many machines there are, also keeps
// within what the authority allows for a domain per week.
//
// A certificate is renewed when a third of its life is left, so the machines
// go on for weeks while the control plane is away.
//
// For a domain that a service declares there is a second way, which was the
// only one: without a valid certificate from here, the machine that is asked
// for the domain orders one itself (proxyConfig). That stays in use until
// there is one, and is there again should it run out.

const (
	// certsAtOnce is how many are ordered at the same time, certTime how long
	// one may take.
	certsAtOnce = 4
	certTime    = 3 * time.Minute
)

// certRetry are the pauses after an order that failed: the authority allows
// five failures per name and hour. The last one is repeated.
var certRetry = []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, 3 * time.Hour}

// hostCert is a certificate with its key.
type hostCert struct {
	pem    []byte
	file   string // its name on the machines; another certificate has another
	issuer string
	starts time.Time
	ends   time.Time
}

func (c hostCert) valid(now time.Time) bool { return now.Before(c.ends) }

func (c hostCert) due(now time.Time) bool {
	return !now.Before(c.ends.Add(-c.ends.Sub(c.starts) / 3))
}

// certTry is how the last attempt went.
type certTry struct {
	err   string
	early bool // nothing was ordered (notReadyError)
	fails int
	next  time.Time
	// refused is when the authority was asked in vain, oldest first.
	refused []time.Time
}

func (t certTry) refusedSince(from time.Time) []time.Time {
	i := slices.IndexFunc(t.refused, func(at time.Time) bool { return at.After(from) })
	if i < 0 {
		return nil
	}
	return t.refused[i:]
}

// notReadyError: the name does not lead to the cluster, so nothing was
// ordered, and asking again costs nothing.
type notReadyError struct{ msg string }

func (e *notReadyError) Error() string { return e.msg }

func (s *Service) certsDir() string { return filepath.Join(s.dir, "certs") }

func (s *Service) certPath(host string) string { return filepath.Join(s.certsDir(), host+".pem") }

func parseCert(host string, b []byte) (hostCert, error) {
	pair, err := tls.X509KeyPair(b, b)
	if err != nil {
		return hostCert{}, err
	}
	if err := pair.Leaf.VerifyHostname(host); err != nil {
		return hostCert{}, err
	}
	sum := sha256.Sum256(b)
	return hostCert{pem: b, file: host + "-" + hex.EncodeToString(sum[:8]) + ".pem", issuer: issuerOf(pair.Leaf), starts: pair.Leaf.NotBefore, ends: pair.Leaf.NotAfter}, nil
}

func (s *Service) loadCerts() error {
	files, err := filepath.Glob(s.certPath("*"))
	if err != nil {
		return err
	}
	for _, path := range files {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		host := strings.TrimSuffix(filepath.Base(path), ".pem")
		if c, err := parseCert(host, b); err == nil {
			s.certs[host] = c
		} else {
			slog.Warn("deploy: a certificate cannot be used and is ordered again", "host", host, "err", err)
		}
	}
	return nil
}

// writePrivate replaces a file that only galactusd may read.
func writePrivate(path string, b []byte) error {
	tmp := path + ".new"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// maxOwnHost is the longest domain that still makes a file name with what
// parseCert adds.
const maxOwnHost = 200

// keepsCert: the control plane orders certificates for this domain of a
// service. The machines have to be able to ask it.
func (s *Service) keepsCert(domain string) bool {
	u, err := url.Parse(s.cfg.PublicURL)
	return err == nil && u.Host != "" && len(domain) <= maxOwnHost
}

// dropCerts forgets the certificates of an address that is gone for good.
// Domains that svcs declare can begin with the same name.
func (s *Service) dropCerts(name string, svcs []clusterService) error {
	s.mu.Lock()
	var hosts []string
	for host := range s.certs {
		own := slices.ContainsFunc(svcs, func(v clusterService) bool { return slices.Contains(v.Spec.Domains, host) })
		if n, _, _ := strings.Cut(host, "."); n == name && !own {
			hosts = append(hosts, host)
			delete(s.certs, host)
		}
	}
	s.mu.Unlock()
	var errs []error
	for _, host := range hosts {
		errs = append(errs, os.Remove(s.certPath(host)))
	}
	return errors.Join(errs...)
}

func (s *Service) wakeCerts() {
	select {
	case s.certWake <- struct{}{}:
	default:
	}
}

func (s *Service) startCerts() {
	if s.tm.certTick <= 0 {
		return
	}
	s.background(func() {
		for {
			s.renewCerts()
			select {
			case <-s.ctx.Done():
				return
			case <-s.certWake:
			case <-time.After(s.tm.certTick):
			}
		}
	})
}

// renewCerts gets the certificates that are missing or due, and hands them to
// the machines.
func (s *Service) renewCerts() {
	ms, svcs, err := s.clusterRecords(s.ctx, "")
	if err != nil {
		return
	}
	served := map[string]bool{}
	for _, m := range ms {
		served[m.ClusterID] = true
	}
	now := s.now()
	due := map[string]string{} // host -> cluster
	wanted := map[string]bool{}
	s.mu.Lock()
	want := func(host, clusterID string) {
		if !served[clusterID] {
			return
		}
		wanted[host] = true
		if s.certs[host].due(now) && !now.Before(s.certTries[host].next) {
			due[host] = clusterID
		}
	}
	for _, a := range s.addresses {
		if d := s.domains[a.ClusterID]; d != "" {
			want(a.Name+"."+d, a.ClusterID)
		}
	}
	for _, v := range svcs {
		for _, d := range v.Spec.Domains {
			if s.keepsCert(d) {
				want(d, v.ClusterID)
			}
		}
	}
	for host, try := range s.certTries {
		// An order by hand that failed while the old certificate still works.
		over := !s.certs[host].due(now) && !now.Before(try.next)
		if !wanted[host] || over {
			delete(s.certTries, host)
		}
	}
	var old []string
	for host, c := range s.certs {
		// One that is not used now is kept while it is valid: the name may
		// come back, and the authority counts how many it gave out.
		if !wanted[host] && !c.valid(now) {
			old = append(old, host)
			delete(s.certs, host)
		}
	}
	s.mu.Unlock()
	for _, host := range old {
		_ = os.Remove(s.certPath(host))
	}

	changed := map[string]bool{}
	said := false
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, certsAtOnce)
	for host, clusterID := range due {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if !s.claimCert(host) {
				return
			}
			got, news := s.renewCert(host)
			s.releaseCert(host)
			mu.Lock()
			defer mu.Unlock()
			if got {
				changed[clusterID] = true
			}
			said = said || news
		})
	}
	wg.Wait()
	if s.ctx.Err() != nil {
		return
	}
	for id := range changed {
		s.syncCluster(id)
	}
	if said {
		s.publishClusters()
	}
}

// renewCert reports whether there is a new certificate, and whether there is
// anything new to tell. The caller has claimed the host.
func (s *Service) renewCert(host string) (got, news bool) {
	ctx, cancel := context.WithTimeout(s.ctx, certTime)
	defer cancel()
	b, err := s.obtain(ctx, host)
	var c hostCert
	if err == nil {
		c, err = parseCert(host, b)
	}
	if err == nil {
		err = writePrivate(s.certPath(host), b)
	}
	if s.ctx.Err() != nil {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.certTries[host]
	if err == nil {
		s.certs[host] = c
		delete(s.certTries, host)
		slog.Info("deploy: got a certificate", "host", host, "until", c.ends)
		return true, true
	}
	try := certTry{err: err.Error(), fails: was.fails, refused: was.refusedSince(s.now().Add(-time.Hour))}
	var early *notReadyError
	if try.early = errors.As(err, &early); !try.early {
		try.refused = append(slices.Clone(try.refused), s.now())
		try.next = s.now().Add(certRetry[min(try.fails, len(certRetry)-1)])
		try.fails++
	}
	s.certTries[host] = try
	if try.err != was.err {
		slog.Warn("deploy: no certificate", "host", host, "err", err)
	}
	return false, try.err != was.err
}

// syncCluster has the machines of a cluster take what is recorded now.
func (s *Service) syncCluster(id string) {
	unlock, err := s.lockCluster(s.ctx, id)
	if err != nil {
		return
	}
	defer unlock()
	if ms, svcs, err := s.clusterRecords(s.ctx, id); err == nil && len(ms) > 0 {
		s.syncMachines(s.ctx, ms, svcs, nil)
	}
}

// -------------------------------------------------------------------- ACME

const challengePath = "/.well-known/acme-challenge/"

type acmeState struct {
	mu     sync.Mutex
	client *acme.Client      // nil until the account is registered
	tokens map[string]string // what to answer the authority, by token
}

// ACMEResponse is the answer to a check of the certificate authority.
func (s *Service) ACMEResponse(token string) (string, bool) {
	s.acme.mu.Lock()
	defer s.acme.mu.Unlock()
	v, ok := s.acme.tokens[token]
	return v, ok
}

// answer has the machines answer token with v until the returned function is
// called.
func (s *Service) answer(token, v string) (done func()) {
	s.acme.mu.Lock()
	defer s.acme.mu.Unlock()
	if s.acme.tokens == nil {
		s.acme.tokens = map[string]string{}
	}
	s.acme.tokens[token] = v
	return func() {
		s.acme.mu.Lock()
		defer s.acme.mu.Unlock()
		delete(s.acme.tokens, token)
	}
}

func (s *Service) accountKey() (crypto.Signer, error) {
	path := filepath.Join(s.certsDir(), "account.key")
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		if b, err = keyPEM(key); err != nil {
			return nil, err
		}
		return key, writePrivate(path, b)
	}
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, fmt.Errorf("%s is not a key", path)
	}
	return x509.ParseECPrivateKey(block.Bytes)
}

func keyPEM(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalECPrivateKey(key)
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), err
}

func (s *Service) acmeClient(ctx context.Context) (*acme.Client, error) {
	s.acme.mu.Lock()
	defer s.acme.mu.Unlock()
	if s.acme.client != nil {
		return s.acme.client, nil
	}
	key, err := s.accountKey()
	if err != nil {
		return nil, err
	}
	c := &acme.Client{Key: key, DirectoryURL: cmp.Or(s.cfg.ACMEDirectory, acme.LetsEncryptURL), UserAgent: "galactus"}
	if _, err := c.Register(ctx, &acme.Account{}, acme.AcceptTOS); err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
		return nil, fmt.Errorf("the certificate authority gives no account: %w", err)
	}
	s.acme.client = c
	return c, nil
}

// checkHost asks host what the certificate authority will ask it. A name that
// does not lead to the cluster yet would only use up the failures allowed.
func (s *Service) checkHost(ctx context.Context, host string) error {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return err
	}
	token := "galactus-" + hex.EncodeToString(b[:])
	defer s.answer(token, token)()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+challengePath+token, nil)
	if err != nil {
		return err
	}
	res, err := noRedirects().Do(req)
	record := host
	if _, address := s.AppAt(host); address {
		_, domain, _ := strings.Cut(host, ".")
		record = "*." + domain
	}
	const point = "Point %s to every server of the cluster"
	if err != nil {
		return &notReadyError{fmt.Sprintf("%s. "+point+", and open their port 80", unreachable(host, err), record)}
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
	switch {
	case res.StatusCode == http.StatusOK && string(body) == token:
		return nil
	case res.StatusCode == http.StatusBadGateway:
		return &notReadyError{fmt.Sprintf("the server that answers for %s cannot reach %s", host, s.cfg.PublicURL)}
	}
	if to := res.Header.Get("Location"); res.StatusCode/100 == 3 && strings.HasPrefix(to, "https://"+host+"/") {
		// The servers send nobody on who asks for this path.
		return &notReadyError{fmt.Sprintf("something in front of the cluster, such as a proxy, sends %s on to HTTPS before there is a certificate. Except http://%s%s* from that redirect, or let the name lead to the servers directly", host, host, challengePath)}
	}
	return &notReadyError{fmt.Sprintf("%s leads to something else than this cluster (status %d). "+point, host, res.StatusCode, record)}
}

// lastCause leaves out the address and token that were asked for.
func lastCause(err error) error {
	for next := errors.Unwrap(err); next != nil; next = errors.Unwrap(next) {
		err = next
	}
	return err
}

// orderCert gets a certificate for host from the certificate authority.
func (s *Service) orderCert(ctx context.Context, host string) ([]byte, error) {
	if err := s.checkHost(ctx, host); err != nil {
		return nil, err
	}
	c, err := s.acmeClient(ctx)
	if err != nil {
		return nil, err
	}
	order, err := c.AuthorizeOrder(ctx, acme.DomainIDs(host))
	if err != nil {
		return nil, fmt.Errorf("the certificate authority refused the order for %s: %w", host, err)
	}
	for _, u := range order.AuthzURLs {
		if err := s.authorizeHost(ctx, c, u); err != nil {
			return nil, fmt.Errorf("the certificate authority could not check %s: %w", host, err)
		}
	}
	where := order.URI // the authority need not repeat it in later answers
	if order, err = c.WaitOrder(ctx, where); err != nil {
		return nil, fmt.Errorf("the order for %s: %w", host, err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: []string{host}}, key)
	if err != nil {
		return nil, err
	}
	chain, _, err := c.CreateOrderCert(ctx, order.FinalizeURL, csr, true)
	if err != nil {
		// The library waits for the certificate at an address that not every
		// authority sends with this answer.
		if done, werr := c.WaitOrder(ctx, where); werr == nil && done.Status == acme.StatusValid {
			chain, err = c.FetchCert(ctx, done.CertURL, true)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("the certificate authority gave no certificate for %s: %w", host, err)
	}
	var out bytes.Buffer
	for _, der := range chain {
		_ = pem.Encode(&out, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	}
	k, err := keyPEM(key)
	return append(out.Bytes(), k...), err
}

func (s *Service) authorizeHost(ctx context.Context, c *acme.Client, url string) error {
	z, err := c.GetAuthorization(ctx, url)
	if err != nil || z.Status == acme.StatusValid {
		return err
	}
	for _, ch := range z.Challenges {
		if ch.Type != "http-01" {
			continue
		}
		v, err := c.HTTP01ChallengeResponse(ch.Token)
		if err != nil {
			return err
		}
		defer s.answer(ch.Token, v)()
		if _, err := c.Accept(ctx, ch); err != nil {
			return err
		}
		_, err = c.WaitAuthorization(ctx, z.URI)
		return err
	}
	return errors.New("it offers no check over HTTP")
}

var _ interface {
	App(name string) (core.DeployedApp, bool)
	AppAt(host string) (string, bool)
	ACMEResponse(token string) (string, bool)
} = (*Service)(nil)
