package deploy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func TestReissueCertificate(t *testing.T) {
	ctx := context.Background()
	w := newAddressWorld(t)
	const month = 30 * 24 * time.Hour
	ca := &authority{life: 3 * month}
	w.svc.obtain = ca.order
	w.up("proj1")
	web, _ := w.at("web")
	if err := w.svc.ReissueCertificate(ctx, web.ID, ""); !errors.Is(err, core.ErrInvalid) || web.Certificate != nil {
		t.Errorf("without a domain: %v, %+v", err, web.Certificate)
	}
	w.setDomain("apps.example")
	if web, _ := w.at("web"); web.Certificate == nil || web.Certificate.State != core.CertificateOrdering {
		t.Errorf("before the first look: %+v", web.Certificate)
	}
	if worker, _ := w.at("worker"); worker.Certificate != nil || !errors.Is(w.svc.ReissueCertificate(ctx, worker.ID, ""), core.ErrInvalid) {
		t.Error("a service that no address leads to has a certificate")
	}
	reissue := func() error {
		t.Helper()
		err := w.svc.ReissueCertificate(ctx, web.ID, "")
		w.svc.wg.Wait()
		return err
	}
	cert := func() core.AddressCertificate {
		v, _ := w.at("web")
		return *v.Certificate
	}

	// The name leads elsewhere: that can be tried as often as one likes.
	ca.set(&notReadyError{"it leads elsewhere"}, 0)
	for range refusalsPerHour + 2 {
		if err := reissue(); err != nil {
			t.Fatal(err)
		}
	}
	if c := cert(); c.State != core.CertificateWaiting || c.Error != "it leads elsewhere" || !c.NextTryAt.IsZero() {
		t.Errorf("%+v", c)
	}

	// The authority's pause holds the loop back but not the user, until the
	// authority would mind.
	ca.set(errors.New("refused"), 0)
	for i := range refusalsPerHour {
		if err := reissue(); err != nil {
			t.Fatalf("%d: %v", i, err)
		}
	}
	if c := cert(); c.State != core.CertificateFailed || c.NextTryAt.IsZero() {
		t.Errorf("%+v", c)
	}
	if err := reissue(); !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), "Try again in") {
		t.Errorf("not held back: %v", err)
	}
	w.svc.mu.Lock()
	w.svc.certTries["demo.apps.example"] = certTry{err: "refused", next: time.Now().Add(time.Hour)}
	w.svc.mu.Unlock()
	ca.set(nil, 3*month)
	if err := reissue(); err != nil {
		t.Fatal(err)
	}
	if c := cert(); c.State != core.CertificateValid || c.Error != "" || c.EndsAt.IsZero() {
		t.Errorf("%+v", c)
	}
	if !strings.Contains(w.proxy("a"), "\ndemo.apps.example {") {
		t.Error("the machines did not get it")
	}

	// A new one is not replaced; an older one is, and stays when that fails.
	if err := reissue(); !errors.Is(err, core.ErrConflict) {
		t.Errorf("a new one: %v", err)
	}
	ca.set(nil, 3*month-reissueAge-time.Hour)
	w.svc.mu.Lock()
	c := w.svc.certs["demo.apps.example"]
	c.starts = c.starts.Add(-reissueAge)
	w.svc.certs["demo.apps.example"] = c
	w.svc.mu.Unlock()
	n := ca.count()
	if err := reissue(); err != nil || ca.count() != n+1 {
		t.Errorf("an older one: %v, %d ordered", err, ca.count()-n)
	}
	ca.set(errors.New("no luck"), 0)
	if err := reissue(); err != nil {
		t.Fatal(err)
	}
	w.svc.renewCerts()
	if c := cert(); c.State != core.CertificateValid || c.Error != "no luck" || c.EndsAt.IsZero() {
		t.Errorf("the old one works, and the user should see why there is no new one: %+v", c)
	}
	w.svc.mu.Lock()
	try := w.svc.certTries["demo.apps.example"]
	try.next = time.Now().Add(-time.Second)
	w.svc.certTries["demo.apps.example"] = try
	w.svc.mu.Unlock()
	w.svc.renewCerts()
	if c := cert(); c.Error != "" {
		t.Errorf("shown for good: %+v", c)
	}

	// One order at a time.
	w.svc.claimCert("demo.apps.example")
	if err := reissue(); !errors.Is(err, core.ErrConflict) || cert().State != core.CertificateOrdering {
		t.Errorf("two at once: %v", err)
	}
}

func TestCheckDomain(t *testing.T) {
	ctx := context.Background()
	w := newAddressWorld(t)
	w.up("proj1")
	w.setDomain("apps.example")
	web, _ := w.at("web")
	const host = "demo.apps.example"
	zone := map[string]string{"a": "192.0.2.1", "b": "192.0.2.2"}
	w.svc.lookup = func(_ context.Context, name string) ([]netip.Addr, error) {
		if zone[name] == "" {
			return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
		}
		var out []netip.Addr
		for v := range strings.FieldsSeq(zone[name]) {
			out = append(out, netip.MustParseAddr(v))
		}
		return out, nil
	}
	var reach, served error
	w.svc.probeAddress = func(context.Context, string) error { return reach }
	w.svc.servedCert = func(context.Context, string) (*x509.Certificate, error) {
		if served != nil {
			return nil, served
		}
		return &x509.Certificate{NotAfter: time.Now().Add(time.Hour)}, nil
	}
	check := func(want string) core.DomainCheck {
		t.Helper()
		got, err := w.svc.CheckDomain(ctx, web.ID, host)
		if err != nil {
			t.Fatal(err)
		}
		var states []string
		for _, s := range got.Steps {
			states = append(states, string(s.State))
		}
		if s := strings.Join(states, " "); s != want {
			t.Errorf("%s, want %s: %+v", s, want, got.Steps)
		}
		return got
	}

	if got := check("failed skipped skipped"); got.Record != "*.apps.example" || len(got.Records) != 2 || strings.Contains(got.Steps[0].Detail, ":53") {
		t.Errorf("%+v", got)
	}
	zone[host] = "192.0.2.1 192.0.2.2"
	served = errors.New("no")
	check("ok ok waiting") // nobody has tried yet
	w.svc.mu.Lock()
	w.svc.certTries[host] = certTry{err: "refused", next: time.Now().Add(time.Hour)}
	w.svc.mu.Unlock()
	check("ok ok failed")
	reach = errors.New("it does not answer")
	check("ok failed failed")
	// A proxy is as good as a server when requests arrive.
	zone[host] = "203.0.113.9"
	if got := check("warning failed failed"); !got.Proxied {
		t.Errorf("%+v", got)
	}
	reach, served = nil, nil
	if got := check("ok ok ok"); !got.Proxied || got.Certificate == nil {
		t.Errorf("%+v", got)
	}
	zone[host] = "203.0.113.9 192.0.2.1"
	check("warning ok ok")
	// It only waited for the domain: the check has it ordered.
	w.svc.mu.Lock()
	w.svc.certTries[host] = certTry{err: "elsewhere", early: true}
	w.svc.mu.Unlock()
	select {
	case <-w.svc.certWake:
	default:
	}
	check("warning ok waiting")
	select {
	case <-w.svc.certWake:
	default:
		t.Error("nothing is ordered")
	}

	for _, d := range []string{"", "localhost", "other.apps.example", "169.254.169.254"} {
		if _, err := w.svc.CheckDomain(ctx, web.ID, d); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%q can be looked at: %v", d, err)
		}
	}
}

func TestServedCertificate(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	if c, err := dialCert(ctx, addr, "example.com", roots); err != nil || issuerOf(c) != "Acme Co" {
		t.Errorf("%v", err)
	}
	c, err := dialCert(ctx, addr, "other.test", roots)
	if c == nil || !strings.Contains(certProblem(err), "another name") {
		t.Errorf("%v", err)
	}
	if _, err = dialCert(ctx, addr, "example.com", x509.NewCertPool()); !strings.Contains(certProblem(err), "do not trust") {
		t.Errorf("%v", err)
	}
	none := httptest.NewUnstartedServer(http.NotFoundHandler())
	none.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) { return nil, errors.New("unknown name") }}
	none.StartTLS()
	defer none.Close()
	if _, err = dialCert(ctx, none.Listener.Addr().String(), "example.com", roots); !strings.Contains(certProblem(err), "no certificate for this name") {
		t.Errorf("%v", err)
	}
	none.Close()
	if _, err = dialCert(ctx, none.Listener.Addr().String(), "example.com", roots); !strings.Contains(certProblem(err), "refused") {
		t.Errorf("%v", err)
	}
}

func TestProxyThatRedirects(t *testing.T) {
	w := newAddressWorld(t)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		http.Redirect(rw, r, "https://"+r.Host+r.URL.Path, http.StatusMovedPermanently)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	var early *notReadyError
	if err := w.svc.checkHost(context.Background(), u.Host); !errors.As(err, &early) || !strings.Contains(err.Error(), "sends "+u.Host+" on to HTTPS") {
		t.Errorf("%v", err)
	}
	none := &net.DNSError{Err: "no such host", Name: "x.test", Server: "192.0.2.53:53", IsNotFound: true}
	if got := unreachable("x.test", none); got != "x.test has no DNS record" {
		t.Error(got)
	}
}
