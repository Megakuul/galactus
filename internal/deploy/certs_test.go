package deploy

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// authority hands out certificates and counts them.
type authority struct {
	mu   sync.Mutex
	err  error
	life time.Duration // how long they are valid from now, of 90 days
	got  []string
}

func (a *authority) order(_ context.Context, host string) ([]byte, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err != nil {
		return nil, a.err
	}
	a.got = append(a.got, host)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	end := time.Now().Add(a.life)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(int64(len(a.got))), DNSNames: []string{host}, NotBefore: end.Add(-90 * 24 * time.Hour), NotAfter: end}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, key.Public(), key)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	pem.Encode(&out, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	k, err := keyPEM(key)
	return append(out.Bytes(), k...), err
}

func (a *authority) set(err error, life time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.err, a.life = err, life
}

func (a *authority) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.got)
}

func (w *clusterWorld) proxy(host string) (conf string) {
	w.set(func(c *fakeCluster) { conf = c.specs[host].Proxy })
	return conf
}

func (w *clusterWorld) setDomain(d string) {
	w.t.Helper()
	if _, err := w.svc.SetClusterDomain(context.Background(), w.id, d); err != nil {
		w.t.Fatal(err)
	}
	w.svc.wg.Wait()
}

func TestClusterDomain(t *testing.T) {
	ctx := context.Background()
	w := newAddressWorld(t)
	const month = 30 * 24 * time.Hour
	ca := &authority{life: 3 * month}
	w.svc.obtain = ca.order
	w.up("proj1")
	if strings.Contains(w.proxy("a"), "galactus.example") {
		t.Errorf("a cluster without a domain asks the control plane:\n%s", w.proxy("a"))
	}

	// The machines can answer the authority at once. The old address is not
	// given to anybody any more, but leads nowhere else until there is a
	// certificate.
	w.setDomain(" *.Apps.example. ")
	for _, m := range []string{"a", "b"} {
		if p := w.proxy(m); !strings.Contains(p, "http://*.apps.example {") || strings.Contains(p, "\ndemo.apps.example {") {
			t.Errorf("%s:\n%s", m, p)
		}
	}
	ca.set(&notReadyError{"it leads elsewhere"}, 0)
	w.svc.renewCerts()
	web, _ := w.at("web")
	if web.URL != "https://demo.apps.example" || web.AddressError != "it leads elsewhere" {
		t.Errorf("%q, %q", web.URL, web.AddressError)
	}
	if a, _ := w.svc.App("demo"); a.Origin != "" {
		t.Errorf("moved without a certificate: %+v", a)
	}

	ca.set(nil, 3*month)
	w.svc.renewCerts()
	web, on := w.at("web")
	if web.URL != "https://demo.apps.example" || web.AddressError != "" {
		t.Errorf("%q, %q", web.URL, web.AddressError)
	}
	if a, _ := w.svc.App("demo"); a.Origin != web.URL {
		t.Errorf("%+v", a)
	}
	for host, want := range map[string]bool{"demo.apps.example": true, "x.apps.example": false, "demo.preview.example": false, "demo": false, "a.demo.apps.example": false} {
		if _, ok := w.svc.AppAt(host); ok != want {
			t.Errorf("AppAt(%s): %t", host, ok)
		}
	}
	addr := serviceAddr(web, w.view().Machines)
	for _, m := range []string{"a", "b"} { // whichever has it
		p := w.proxy(m)
		_, site, _ := strings.Cut(p, "\ndemo.apps.example {")
		if !strings.Contains(site, "forward_auth https://galactus.example {") || !strings.Contains(site, "reverse_proxy "+addr+" {") {
			t.Errorf("%s (web is on %s):\n%s", m, on, p)
		}
		w.set(func(c *fakeCluster) {
			for name, b := range c.specs[m].Certs {
				if !strings.Contains(site, "certs/"+name) || !strings.Contains(b, "PRIVATE KEY") {
					t.Errorf("certificate %s", name)
				}
			}
			if len(c.specs[m].Certs) != 1 {
				t.Errorf("%d certificates", len(c.specs[m].Certs))
			}
		})
	}
	// Kept over a restart, and by nobody else.
	if fi, err := os.Stat(w.svc.certPath("demo.apps.example")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", fi, err)
	}
	w.svc.Close()
	w.start()
	w.svc.obtain = ca.order
	w.svc.renewCerts()
	if d := w.up("proj1"); d.URL != "https://demo.apps.example" || ca.count() != 1 {
		t.Errorf("after a restart at %q, %d ordered", d.URL, ca.count())
	}

	// Open to everyone: the machines let requests in, and stop to.
	web, _ = w.at("web")
	if err := w.svc.PublishService(ctx, web.ID, true); err != nil {
		t.Fatal(err)
	}
	if p := w.proxy("b"); strings.Contains(p, "forward_auth") || !strings.Contains(p, "respond /__galactus/* 404") {
		t.Errorf("not open:\n%s", p)
	}
	w.set(func(c *fakeCluster) { c.down["b"] = true })
	if err := w.svc.PublishService(ctx, web.ID, false); !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), "b could not be told") {
		t.Errorf("closed although a machine does not know: %v", err)
	}
	if !strings.Contains(w.proxy("a"), "forward_auth") {
		t.Error("not closed where it could be")
	}
	w.set(func(c *fakeCluster) { delete(c.down, "b") })

	// A new name waits for its certificate.
	if d := w.deploy(core.DeployRequest{Address: "shop"}); d.URL != "https://shop.apps.example" || !strings.Contains(w.log(d.ID), "opens as soon as the certificate") {
		t.Errorf("%q\n%s", d.URL, w.log(d.ID))
	}
	w.svc.renewCerts()
	if web, _ := w.at("web"); web.URL != "https://shop.apps.example" {
		t.Errorf("at %q", web.URL)
	}

	// Renewed in time, and only then.
	n := ca.count()
	w.svc.renewCerts()
	if ca.count() != n {
		t.Error("ordered again without need")
	}
	w.svc.mu.Lock()
	c := w.svc.certs["shop.apps.example"]
	c.starts, c.ends = c.starts.Add(-61*24*time.Hour), c.ends.Add(-61*24*time.Hour)
	w.svc.certs["shop.apps.example"] = c
	w.svc.mu.Unlock()
	w.svc.renewCerts()
	if ca.count() != n+1 {
		t.Error("not renewed")
	}

	// A failure of the authority is not repeated at once.
	if d := w.deploy(core.DeployRequest{Address: "other"}); d.State != core.DeployLive {
		t.Fatal(d.Error)
	}
	ca.set(errors.New("too many"), 0)
	w.svc.renewCerts()
	ca.set(nil, 3*month)
	n = ca.count()
	w.svc.renewCerts()
	if web, _ := w.at("web"); ca.count() != n || web.AddressError != "too many" {
		t.Errorf("%d more, %q", ca.count()-n, web.AddressError)
	}

	// Without the domain everything is as it was.
	w.setDomain("")
	if web, _ := w.at("web"); web.URL != "https://other.preview.example" || web.AddressError != "" || strings.Contains(w.proxy("a"), "apps.example") {
		t.Errorf("%+v\n%s", web, w.proxy("a"))
	}
}

func TestClusterDomainRefused(t *testing.T) {
	ctx := context.Background()
	w := newAddressWorld(t)
	set := func(id, d string) error { _, err := w.svc.SetClusterDomain(ctx, id, d); return err }
	for _, bad := range []string{"apps", "a b.example", "192.0.2.1", "https://apps.example", "galactus.example", "x.galactus.example", "example", "preview.example", "x.preview.example"} {
		if err := set(w.id, bad); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	if err := set("nope", "apps.example"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("no cluster: %v", err)
	}
	second := w.create("second")
	if err := set(second, "apps.example"); err != nil {
		t.Fatal(err)
	}
	if err := set(w.id, "apps.example"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("the domain of another cluster: %v", err)
	}
	// Free again with its cluster.
	if err := w.svc.DeleteCluster(ctx, second); err != nil {
		t.Fatal(err)
	}
	// A domain a service declares would be the same site twice, which the
	// proxies refuse.
	decl := `{"version":1,"cluster":{"services":{"web":{"domains":["www.apps.example"]}}}}`
	w.commit(map[string]string{DeclarationFile: decl}, "domain")
	w.up("proj1")
	if err := set(w.id, "apps.example"); !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), "www.apps.example") {
		t.Errorf("a name in use: %v", err)
	}
	if err := set(w.id, "www.apps.example"); err != nil {
		t.Errorf("only names below it are taken: %v", err)
	}
	w.svc.wg.Wait()
	w.commit(map[string]string{DeclarationFile: strings.ReplaceAll(decl, "www.", "x.www.")}, "below")
	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: "main"}); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "addresses of projects") {
		t.Errorf("deployed: %v", err)
	}
}

func TestClusterDomainWithoutPreviewDomain(t *testing.T) {
	w := newAddressWorld(t)
	w.svc.Close()
	w.cfg.PreviewDomain = ""
	w.start()
	w.setDomain("apps.example")
	if d := w.up("proj1"); d.State != core.DeployLive || d.URL != "https://demo.apps.example" {
		t.Errorf("%s at %q: %s", d.State, d.URL, d.Error)
	}
}

// A domain of the user's own: a machine's certificate until there is one for
// all of them, and again when that has run out.
func TestOwnDomainCertificate(t *testing.T) {
	ctx := context.Background()
	w := newAddressWorld(t)
	const month = 30 * 24 * time.Hour
	const host = "demo.example.org"
	ca := &authority{life: 3 * month}
	ca.set(&notReadyError{"it leads elsewhere"}, 0)
	w.svc.obtain = ca.order
	if d := w.deploy(core.DeployRequest{Domains: []string{host}}); d.State != core.DeployLive {
		t.Fatal(w.log(d.ID))
	}
	own := func(when string) {
		t.Helper()
		for _, m := range []string{"a", "b"} {
			p := w.proxy(m)
			_, site, _ := strings.Cut(p, "\n"+host+" {")
			if !strings.HasPrefix(site, "\n\ttls {\n\t\ton_demand\n\t}\n") || !strings.Contains(p, "domain="+host) {
				t.Errorf("%s: %s orders none itself:\n%s", when, m, p)
			}
			// The authority's question for the control plane is passed on all the same.
			if _, plain, ok := strings.Cut(p, "\nhttp://"+host+" {"); !ok || !strings.Contains(plain, "reverse_proxy https://galactus.example {") {
				t.Errorf("%s: %s does not pass the check on:\n%s", when, m, p)
			}
		}
	}
	own("before")
	w.svc.renewCerts()
	own("while it leads elsewhere")
	web, _ := w.at("web")
	if c := web.DomainCertificates; len(c) != 1 || c[0].Domain != host || c[0].State != core.CertificateWaiting || web.AddressError != "" {
		t.Errorf("%+v", web)
	}

	ca.set(nil, 3*month)
	w.svc.renewCerts()
	for _, m := range []string{"a", "b"} {
		p := w.proxy(m)
		_, site, _ := strings.Cut(p, "\n"+host+" {")
		w.set(func(c *fakeCluster) {
			if len(c.specs[m].Certs) != 1 {
				t.Errorf("%s has %d certificates", m, len(c.specs[m].Certs))
			}
			for name := range c.specs[m].Certs {
				if !strings.Contains(site, "/certs/"+name) {
					t.Errorf("%s does not use it:\n%s", m, p)
				}
			}
		})
		if strings.Contains(p, "domain="+host) || strings.Contains(p, "\t\ton_demand\n") || strings.Contains(p, "forward_auth") || !strings.Contains(p, "\nhttp://"+host+" {") {
			t.Errorf("%s:\n%s", m, p)
		}
	}
	web, _ = w.at("web")
	if c := web.DomainCertificates; len(c) != 1 || c[0].State != core.CertificateValid || c[0].EndsAt.IsZero() {
		t.Errorf("%+v", c)
	}
	n := ca.count()
	w.svc.renewCerts()
	if ca.count() != n {
		t.Error("ordered again without need")
	}

	// By hand, within what the authority allows.
	if err := w.svc.ReissueCertificate(ctx, web.ID, host); !errors.Is(err, core.ErrConflict) {
		t.Errorf("a new one: %v", err)
	}
	if err := w.svc.ReissueCertificate(ctx, web.ID, "other.example.org"); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("a domain it does not have: %v", err)
	}
	age := func(by time.Duration) {
		w.svc.mu.Lock()
		defer w.svc.mu.Unlock()
		c := w.svc.certs[host]
		c.starts, c.ends = c.starts.Add(-by), c.ends.Add(-by)
		w.svc.certs[host] = c
	}
	age(2 * reissueAge)
	if err := w.svc.ReissueCertificate(ctx, web.ID, host); err != nil {
		t.Fatal(err)
	}
	w.svc.wg.Wait()
	if ca.count() != n+1 {
		t.Errorf("%d ordered by hand", ca.count()-n)
	}

	// The project of an address that begins the same goes; the domain stays.
	w.commit(map[string]string{DeclarationFile: publicDecl}, "again")
	if err := w.svc.dropCerts("demo", w.view().Services); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(w.svc.certPath(host)); err != nil {
		t.Error(err)
	}

	// It could not be renewed for so long that it ran out.
	ca.set(errors.New("refused"), 0)
	age(4 * month)
	w.svc.renewCerts()
	w.svc.syncCluster(w.id)
	own("run out")

	// Without an address of its own the control plane cannot be asked.
	w.svc.Close()
	w.cfg.PublicURL = ""
	w.start()
	w.svc.obtain = ca.order
	w.svc.syncCluster(w.id)
	w.svc.renewCerts()
	if p := w.proxy("a"); strings.Contains(p, "/acme/") || !strings.Contains(p, "\t\ton_demand\n") {
		t.Errorf("without public_url:\n%s", p)
	}
	if web, _ := w.at("web"); len(web.DomainCertificates) != 0 {
		t.Errorf("%+v", web.DomainCertificates)
	}
}
