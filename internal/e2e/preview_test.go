package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// navigate requests a URL the way a browser tab does when the user follows a
// link: a top-level navigation, no fetch. from is the Sec-Fetch-Site value.
func (c *Client) navigate(rawURL, from string, extra map[string]string) (*http.Response, string) {
	c.s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), httpTimeout)
	defer cancel()
	hdr := map[string]string{
		"Sec-Fetch-Site": from, "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document",
		"Accept": "text/html,application/xhtml+xml",
	}
	for k, v := range extra {
		hdr[k] = v
	}
	res, err := c.request(ctx, "GET", rawURL, nil, hdr)
	if err != nil {
		c.s.t.Fatalf("GET %s: %v", rawURL, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

// fetch requests a URL the way a page's own script does.
func (c *Client) fetch(rawURL string, extra map[string]string) (*http.Response, string) {
	c.s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), httpTimeout)
	defer cancel()
	res, err := c.request(ctx, "GET", rawURL, nil, extra)
	if err != nil {
		c.s.t.Fatalf("GET %s: %v", rawURL, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

// Scenario 14: a dev server on a node, opened in the user's browser.
func TestPreviews(t *testing.T) {
	s := newStack(t, Opts{Preview: true, Sandbox: haveBwrap})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Web"})
	h := s.startHelper(c, "bench")
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)

	port := freePort(t)
	const marker = "preview-marker-4711"
	out := c.agentSh(se.ID, fmt.Sprintf(`
JOB=$(galactus run --detach --no-nix -e %s=httpd -e GALACTUS_E2E_PORT=%d -e GALACTUS_E2E_MARKER=%s -- %s)
echo run_rc=$?
echo job=$JOB
i=0; until galactus logs $JOB 2>/dev/null | grep -q listening; do i=$((i+1)); [ $i -gt 100 ] && break; sleep 0.1; done
galactus preview --job $JOB --port %d
echo preview_rc=$?
`, toolEnv, port, marker, testBinary, port))
	jobID := field(out, "job")
	if field(out, "run_rc") != "0" || field(out, "preview_rc") != "69" || jobID == "" {
		t.Fatalf("starting the dev server, and being refused a preview: %s", out)
	}
	// Sessions get no previews (D158). The gate and the proxy are those of
	// deployed projects too, and are tried with one made here.
	made, err := s.d.Previews.Create(context.Background(), core.Preview{ProjectID: p.ID, SessionID: se.ID, NodeID: h.NodeID, JobID: jobID, Port: port})
	if err != nil {
		t.Fatal(err)
	}
	purl := made.URL
	u, err := url.Parse(purl)
	if err != nil || u.Scheme != "http" || !strings.HasSuffix(u.Host, "."+s.cfg.PreviewDomain) {
		t.Fatalf("the preview has the address %q; want http://<id>.%s", purl, s.cfg.PreviewDomain)
	}
	id := strings.TrimSuffix(u.Host, "."+s.cfg.PreviewDomain)

	var previews []core.Preview
	c.call("GET", "/previews?session="+se.ID, nil, &previews)
	if len(previews) != 1 || previews[0].ID != id || previews[0].URL != purl || previews[0].Port != port ||
		previews[0].JobID != jobID || previews[0].NodeID != h.NodeID || previews[0].SessionID != se.ID || previews[0].ProjectID != p.ID {
		t.Fatalf("GET /previews: %s", mustJSON(previews))
	}

	// Without the handoff nobody gets the page: not a stranger, not the
	// logged-in user's browser going there directly, and not with the UI's
	// cookie attached by hand.
	stranger := s.newClient()
	if res, body := stranger.navigate(purl+"/", "none", nil); res.StatusCode != 302 || strings.Contains(body, marker) ||
		res.Header.Get("Location") != s.origin+"/api/v1/previews/"+id+"/open" {
		t.Errorf("a stranger navigating to the preview: status %d Location %q; want 302 to the UI's open URL", res.StatusCode, res.Header.Get("Location"))
	}
	if res, body := stranger.fetch(purl+"/", nil); res.StatusCode != 401 || strings.Contains(body, marker) {
		t.Errorf("a stranger fetching the preview: status %d, want 401", res.StatusCode)
	}
	if res, body := stranger.navigate(s.origin+"/api/v1/previews/"+id+"/open", "none", nil); res.StatusCode != 401 || res.Header.Get("Location") != "" {
		t.Errorf("a stranger opening the preview through the UI: status %d Location %q body %s; want 401", res.StatusCode, res.Header.Get("Location"), clip(body, 200))
	}
	if res, body := c.navigate(purl+"/", "none", nil); res.StatusCode != 302 || strings.Contains(body, marker) {
		t.Errorf("the user navigating to the preview before the handoff: status %d, want 302", res.StatusCode)
	}
	var uiCookie string
	uiURL, _ := url.Parse(s.origin)
	for _, ck := range c.hc.Jar.Cookies(uiURL) {
		uiCookie = ck.Name + "=" + ck.Value
	}
	if uiCookie == "" {
		t.Fatalf("no UI cookie in the jar")
	}
	if res, body := stranger.fetch(purl+"/", map[string]string{"Cookie": uiCookie}); res.StatusCode != 401 || strings.Contains(body, marker) {
		t.Errorf("the UI's login cookie opened the preview host directly: status %d", res.StatusCode)
	}

	// fetch() and frames cannot run the handoff, only a navigation can.
	if res, _ := c.fetch(s.origin+"/api/v1/previews/"+id+"/open", nil); res.StatusCode != 403 {
		t.Errorf("fetch() of the open URL: status %d, want 403", res.StatusCode)
	}

	// The handoff: UI link -> open -> preview host with a one-time token ->
	// cookie -> page.
	res, _ := c.navigate(s.origin+"/api/v1/previews/"+id+"/open", "same-origin", nil)
	loc := res.Header.Get("Location")
	if res.StatusCode != 302 || !strings.HasPrefix(loc, purl+"/__galactus/auth?t=") {
		t.Fatalf("open: status %d Location %q; want 302 to %s/__galactus/auth?t=...", res.StatusCode, loc, purl)
	}
	// The token is for a page navigation only; a fetch neither gets in nor
	// burns it.
	if res, _ := c.fetch(loc, nil); res.StatusCode != 403 {
		t.Errorf("fetch() of the token URL: status %d, want 403", res.StatusCode)
	}
	res, _ = c.navigate(loc, "cross-site", nil)
	if res.StatusCode != 303 || res.Header.Get("Location") != "/" {
		t.Fatalf("token exchange: status %d Location %q; want 303 to /", res.StatusCode, res.Header.Get("Location"))
	}
	var previewCookie *http.Cookie
	for _, ck := range res.Cookies() {
		if strings.Contains(ck.Name, "galactus_preview") {
			previewCookie = ck
		}
	}
	if previewCookie == nil || !previewCookie.HttpOnly || previewCookie.Domain != "" {
		t.Fatalf("cookies set by the token exchange: %v; want a host-only HttpOnly galactus_preview cookie", res.Cookies())
	}
	res, body := c.navigate(purl+"/", "none", nil)
	if res.StatusCode != 200 || !strings.Contains(body, marker) {
		t.Fatalf("the page through the preview host after the handoff: status %d body %s", res.StatusCode, clip(body, 300))
	}
	// The token was single use.
	if res, _ := s.newClient().navigate(loc, "cross-site", nil); res.StatusCode != 403 {
		t.Errorf("the one-time token worked a second time: status %d", res.StatusCode)
	}

	// What the previewed app sees: its own host name, and none of
	// Galactus's cookies even when a client sends them on purpose.
	res, body = c.fetch(purl+"/headers?x=1", map[string]string{
		"Sec-Fetch-Site": "same-origin",
		"Cookie":         previewCookie.Name + "=" + previewCookie.Value + "; " + uiCookie + "; appcookie=keep",
	})
	if res.StatusCode != 200 {
		t.Fatalf("GET /headers through the preview: status %d: %s", res.StatusCode, clip(body, 300))
	}
	var seen struct {
		Host    string              `json:"host"`
		Query   string              `json:"query"`
		Headers map[string][]string `json:"headers"`
	}
	if err := json.Unmarshal([]byte(body), &seen); err != nil {
		t.Fatalf("the app's echo: %v: %s", err, body)
	}
	cookies := strings.Join(seen.Headers["Cookie"], "; ")
	if strings.Contains(cookies, "galactus_session") || strings.Contains(cookies, "galactus_preview") ||
		strings.Contains(cookies, strings.SplitN(uiCookie, "=", 2)[1]) || strings.Contains(cookies, previewCookie.Value) {
		t.Errorf("Galactus cookies reached the previewed app: %q", cookies)
	}
	if !strings.Contains(cookies, "appcookie=keep") {
		t.Errorf("the app's own cookie did not reach it: %q", cookies)
	}
	if seen.Host != fmt.Sprintf("localhost:%d", port) || seen.Query != "x=1" {
		t.Errorf("the app saw Host %q query %q; want localhost:%d and x=1", seen.Host, seen.Query, port)
	}
	if got := strings.Join(seen.Headers["X-Forwarded-Host"], ","); got != u.Host {
		t.Errorf("X-Forwarded-Host %q, want %q", got, u.Host)
	}

	// Cookies the app sets cannot widen to the domain or imitate Galactus's.
	res, _ = c.fetch(purl+"/setcookie", map[string]string{"Sec-Fetch-Site": "same-origin"})
	for _, ck := range res.Cookies() {
		if ck.Domain != "" || strings.Contains(ck.Name, "galactus_") {
			t.Errorf("the previewed app could set cookie %q with domain %q", ck.Name, ck.Domain)
		}
	}
	if len(res.Cookies()) != 1 {
		t.Errorf("cookies from the app's /setcookie: %v, want only its own host-only cookie", res.Cookies())
	}

	// Another origin's script cannot use the user's access.
	if res, _ := c.fetch(purl+"/headers", map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "http://other." + s.cfg.PreviewDomain}); res.StatusCode != 403 {
		t.Errorf("a sibling origin's fetch to the preview with the user's cookie: status %d, want 403", res.StatusCode)
	}
	// The preview host never serves the UI or the API.
	if res, _ := c.fetch(purl+"/api/v1/projects", map[string]string{"Sec-Fetch-Site": "same-origin"}); res.StatusCode == 200 && strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		t.Errorf("the API answered under a preview host name")
	}

	// Logging out of Galactus ends the preview access.
	second := s.login()
	c.want(200, "POST", "/auth/logout", nil)
	if res, body := c.navigate(purl+"/", "none", nil); res.StatusCode == 200 || strings.Contains(body, marker) {
		t.Errorf("the preview cookie still works after the user logged out: status %d", res.StatusCode)
	}

	// When the job ends the preview goes away.
	second.want(200, "POST", "/jobs/"+jobID+"/cancel", nil)
	second.await("the preview to be removed with its job", jobTimeout, func() (bool, string) {
		var left []core.Preview
		second.call("GET", "/previews?session="+se.ID, nil, &left)
		return len(left) == 0, mustJSON(left)
	})
	second.await("the dev server process on the node to be gone", jobTimeout, func() (bool, string) {
		ps := h.jobProcesses()
		return len(ps) == 0, fmt.Sprint(ps)
	})
}

// Without a preview domain the feature is off and says so.
func TestPreviewsDisabled(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "NoWeb"})
	s.startHelper(c, "bench")
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)
	out := c.agentSh(se.ID, `galactus preview --node bench --port 8080 > p.out 2>&1; echo rc=$?; echo "msg=$(cat p.out | tr '\n' ' ')"; rm -f p.out`)
	if rc := field(out, "rc"); rc == "0" || rc == "" {
		t.Errorf("`galactus preview` without a preview domain exits %q: %s", rc, out)
	}
	if !strings.Contains(strings.ToLower(out), "preview") {
		t.Errorf("`galactus preview` without a preview domain does not explain itself: %s", out)
	}
	var meta struct {
		PreviewDomain string `json:"preview_domain"`
	}
	c.call("GET", "/meta", nil, &meta)
	if meta.PreviewDomain != "" {
		t.Errorf("meta.preview_domain %q on a server without previews", meta.PreviewDomain)
	}
}
