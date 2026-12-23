package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func TestMeta(t *testing.T) {
	e := newEnv(t, func(s *envSetup) {
		s.cfg.PreviewDomain = "preview.test"
		s.cfg.Backup.Repository = "s3:https://host/bucket"
		s.cfg.Backup.PasswordFile = "/run/secrets/restic"
		s.cfg.Discord.TokenFile = "/run/secrets/discord"
		s.cfg.GitHubTokenFile = "/run/secrets/github"
	}).login()
	body := wantStatus(t, e.do("GET", "/api/v1/meta", ""), 200)
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	if m["version"] != "test-1" || m["preview_domain"] != "preview.test" || m["node_url"] != "https://nodes.example:8421" || m["backup_configured"] != true || m["discord_enabled"] != true {
		t.Fatalf("meta %v", m)
	}
	// Paths of secret files and the repository address are not the UI's business.
	for _, secret := range []string{"/run/secrets", "s3:", "bucket"} {
		if strings.Contains(body, secret) {
			t.Errorf("meta leaks %q: %s", secret, body)
		}
	}
	e2 := newEnv(t).login()
	json.Unmarshal([]byte(wantStatus(t, e2.do("GET", "/api/v1/meta", ""), 200)), &m)
	if m["backup_configured"] != false || m["discord_enabled"] != false || m["preview_domain"] != "" {
		t.Fatalf("meta of a bare server %v", m)
	}
}

func TestOverview(t *testing.T) {
	e := newEnv(t).login()
	var o overviewBody
	body := wantStatus(t, e.do("GET", "/api/v1/overview", ""), 200)
	if err := json.Unmarshal([]byte(body), &o); err != nil {
		t.Fatal(err)
	}
	if len(o.Questions) != 1 || o.Questions[0].ID != "q1" {
		t.Errorf("questions %+v", o.Questions)
	}
	// Only sessions that wait for the user; the running one is counted.
	if len(o.Sessions) != 1 || o.Sessions[0].ID != "s1" || o.SessionsRunning != 1 {
		t.Errorf("sessions %+v, running %d", o.Sessions, o.SessionsRunning)
	}
	if len(o.PullRequests) != 1 || o.PullRequests[0].PR.Number != 7 {
		t.Errorf("pull requests %+v", o.PullRequests)
	}
	if len(o.Deployments.Running) != 1 || o.Deployments.Running[0].ID != "d2" || len(o.Deployments.Recent) != 1 || o.Deployments.Recent[0].ID != "d1" {
		t.Errorf("deployments %+v", o.Deployments)
	}
	if len(o.Nodes) != 1 || o.Nodes[0].ID != "n1" || o.Nodes[0].Load.RunningJobs != 2 || o.NodesOffline != 1 {
		t.Errorf("nodes %+v, offline %d", o.Nodes, o.NodesOffline)
	}
	if len(o.Accounts) != 1 || o.Errors != nil {
		t.Errorf("accounts %+v, errors %v", o.Accounts, o.Errors)
	}
	if strings.Contains(body, "capabilities") {
		t.Error("overview carries the nodes' capability reports")
	}

	// A failing subsystem empties its part and is named; the rest is there,
	// and lists stay lists.
	e.rec.setErr(errors.New("database is locked"))
	body = wantStatus(t, e.do("GET", "/api/v1/overview", ""), 200)
	o = overviewBody{}
	json.Unmarshal([]byte(body), &o)
	if len(o.Errors) != 6 || o.Errors["nodes"] != "database is locked" {
		t.Fatalf("errors %v", o.Errors)
	}
	for _, part := range []string{`"questions":[]`, `"sessions":[]`, `"pull_requests":[]`, `"running":[]`, `"recent":[]`, `"nodes":[]`, `"accounts":[]`} {
		if !strings.Contains(body, part) {
			t.Errorf("overview with errors lacks %s: %s", part, body)
		}
	}

	// Without deployments wired the part is empty, not an error.
	e3 := newEnv(t, func(s *envSetup) { s.deps.Deployments = nil }).login()
	body = wantStatus(t, e3.do("GET", "/api/v1/overview", ""), 200)
	if !strings.Contains(body, `"deployments":{"running":[],"recent":[]}`) || strings.Contains(body, `"errors"`) {
		t.Fatalf("overview without deployments: %s", body)
	}
}

// Routes whose collaborator is not wired say so with 501.
func TestMissingCollaborators(t *testing.T) {
	e := newEnv(t, func(s *envSetup) {
		s.deps.Deployments = nil
		s.deps.Machines = nil
		s.deps.Cluster = nil
		s.deps.Previews = nil
		s.deps.CheckoutStatus, s.deps.SyncCheckout, s.deps.Artifacts, s.deps.OpenArtifact = nil, nil, nil, nil
	}).login()
	e.srv.deps.Sessions = e.sessions // core.Sessions only
	for _, rt := range []route{
		{method: "POST", path: "/sessions/s1/messages", body: `{"text":"x","now":true}`},
		{method: "DELETE", path: "/sessions/s1/queue/m1"},
		{method: "POST", path: "/sessions/s1/files?name=a.txt", body: "x"},
		{method: "GET", path: "/sessions/s1/checkout"},
		{method: "POST", path: "/sessions/s1/sync"},
		{method: "GET", path: "/sessions/s1/artifacts"},
		{method: "GET", path: "/sessions/s1/artifacts/app.bin"},
		{method: "GET", path: "/previews"},
		{method: "POST", path: "/previews", body: `{"node_id":"n1","port":3000}`},
		{method: "DELETE", path: "/previews/" + fakePreviewID},
		{method: "GET", path: "/previews/" + fakePreviewID + "/open"},
		{method: "GET", path: "/machines"},
		{method: "POST", path: "/machines", body: `{}`},
		{method: "DELETE", path: "/machines/m1"},
		{method: "GET", path: "/cluster"},
		{method: "POST", path: "/cluster/machines", body: `{}`},
		{method: "POST", path: "/cluster/machines/cm1/drain", body: `{"drain":true}`},
		{method: "POST", path: "/cluster/services/cs1/move", body: `{}`},
		{method: "GET", path: "/cluster/services/cs1/logs"},
		{method: "GET", path: "/deploy/keys"},
		{method: "POST", path: "/deploy/keys", body: `{"name":"x"}`},
		{method: "DELETE", path: "/deploy/keys/k1"},
		{method: "GET", path: "/deploy/targets"},
		{method: "PUT", path: "/deploy/targets/t1", body: validTargetBody},
		{method: "GET", path: "/deployments"},
		{method: "POST", path: "/deployments", body: `{"project_id":"p1","target":"web"}`},
		{method: "GET", path: "/deployments/d1/logs"},
		{method: "GET", path: "/backups?project=p1&target=t1"},
		{method: "POST", path: "/backups/restore", body: `{"project_id":"p1","target_id":"t1","snapshot_id":"s"}`},
	} {
		body := wantStatus(t, e.do(rt.method, "/api/v1"+rt.path, rt.body), 501)
		var eb errorBody
		if json.Unmarshal([]byte(body), &eb) != nil || !strings.Contains(eb.Error, "not available on this server") {
			t.Errorf("%s %s: body %q", rt.method, rt.path, body)
		}
	}
	// The plain message route still works.
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/messages", `{"text":"x"}`), 200)
	// The certificate question is answered "no" for everything.
	wantStatus(t, e.do("GET", "/internal/tls-check?domain="+fakePreviewID+".preview.test", ""), 404)
}

func TestSessionDelete(t *testing.T) {
	e := newEnv(t).login()
	// Only closed sessions.
	wantStatus(t, e.do("DELETE", "/api/v1/sessions/s1", ""), 409)
	if e.rec.has("Store.DeleteSession s1") {
		t.Fatal("an open session was deleted")
	}
	wantStatus(t, e.do("DELETE", "/api/v1/sessions/s-closed", ""), 200)
	if !e.rec.has("Store.DeleteSession s-closed") {
		t.Fatalf("calls:\n%s", e.rec.all())
	}
	// A session manager that deletes itself is preferred over the store.
	e.rec.calls = nil
	e.srv.deps.Sessions = &fakeSessionsDeleter{e.sessions}
	wantStatus(t, e.do("DELETE", "/api/v1/sessions/s1", ""), 409)
	wantStatus(t, e.do("DELETE", "/api/v1/sessions/s-closed", ""), 200)
	if !e.rec.has("Sessions.Delete s-closed") || e.rec.has("Store.DeleteSession s-closed") || e.rec.has("Sessions.Delete s1") {
		t.Fatalf("calls:\n%s", e.rec.all())
	}
}

// After a handoff the working tree is registered under the first session.
func TestCheckoutIDIsUsed(t *testing.T) {
	e := newEnv(t).login()
	wantStatus(t, e.do("GET", "/api/v1/sessions/s-handoff/checkout", ""), 200)
	wantStatus(t, e.do("POST", "/api/v1/sessions/s-handoff/sync", ""), 200)
	wantStatus(t, e.do("POST", "/api/v1/sessions/s-handoff/pr", `{"title":"T","body":"B"}`), 200)
	for _, call := range []string{"Projects.CheckoutStatus p1 s1", "Projects.SyncCheckout p1 s1", "Projects.Deliver p1 s1 s-handoff T B"} {
		if !e.rec.has(call) {
			t.Errorf("call %q not made:\n%s", call, e.rec.all())
		}
	}
}

func TestWriteAny(t *testing.T) {
	var nilSlice []fakeArtifact
	var nilMap map[string]int
	for want, v := range map[string]any{
		"{}":                      nil,
		"[]":                      nilSlice,
		`{"a":1}`:                 map[string]int{"a": 1},
		`[{"name":"x","size":1}]`: []fakeArtifact{{"x", 1}},
	} {
		rr := httptest.NewRecorder()
		writeAny(rr, v)
		if got := strings.TrimSpace(rr.Body.String()); got != want {
			t.Errorf("writeAny(%#v) = %s, want %s", v, got, want)
		}
	}
	rr := httptest.NewRecorder()
	writeAny(rr, nilMap)
	if got := strings.TrimSpace(rr.Body.String()); got != "{}" {
		t.Errorf("nil map: %s", got)
	}
}

func TestFileUpload(t *testing.T) {
	e := newEnv(t).login()
	raw := func(path, body string, opts ...reqOpt) *http.Response {
		return e.do("POST", "/api/v1"+path, body, append([]reqOpt{header("Content-Type", "application/octet-stream")}, opts...)...)
	}

	// Raw body with the name in the query.
	body := wantStatus(t, raw("/sessions/s1/files?name=notes%20v2.txt", "hello\x00world"), 200)
	if !e.rec.has(`Sessions.AddFile s1 notes v2.txt "hello\x00world"`) {
		t.Fatalf("calls:\n%s", e.rec.all())
	}
	var out struct {
		Path, Name string
		Size       int64
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil || out.Path != "uploads/notes v2.txt" || out.Size != 11 {
		t.Fatalf("response %s", body)
	}

	// Multipart: the first file part, under its own name or the one given.
	form := func(filename string) (string, string) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		mw.WriteField("comment", "not a file")
		fw, _ := mw.CreateFormFile("file", filename)
		fw.Write([]byte("PNGDATA"))
		mw.Close()
		return buf.String(), mw.FormDataContentType()
	}
	b, ct := form("shot.png")
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/files", b, header("Content-Type", ct)), 200)
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/files?name=renamed.png", b, header("Content-Type", ct)), 200)
	if !e.rec.has(`Sessions.AddFile s1 shot.png "PNGDATA"`) || !e.rec.has(`Sessions.AddFile s1 renamed.png "PNGDATA"`) {
		t.Fatalf("calls:\n%s", e.rec.all())
	}
	e.rec.calls = nil

	// Names that are more than a file name never reach the session.
	for _, q := range []string{"", "?name=", "?name=..", "?name=.", "?name=a%2Fb", "?name=..%2F..%2Fetc%2Fpasswd", "?name=a%5Cb", "?name=a%00b", "?name=a%0Ab", "?name=" + strings.Repeat("n", 256)} {
		wantStatus(t, raw("/sessions/s1/files"+q, "x"), 400)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("comment", "no file here")
	mw.Close()
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/files", buf.String(), header("Content-Type", mw.FormDataContentType())), 400)
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/files", "x", header("Content-Type", "multipart/form-data")), 400)
	if calls := e.rec.all(); calls != "" {
		t.Fatalf("bad uploads reached the session:\n%s", calls)
	}

	// Size limit: larger than a JSON body may be, but bounded.
	big := strings.Repeat("a", maxJSONBody+1)
	wantStatus(t, raw("/sessions/s1/files?name=big.bin", big), 200)
	wantStatus(t, raw("/sessions/s1/files?name=huge.bin", strings.Repeat("a", maxUploadBody+1)), 413)
	// The larger limit is for this route only.
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/messages", `{"text":"`+big+`"}`), 413)
	wantStatus(t, e.do("POST", "/api/v1/sessions/files/messages", `{"text":"`+big+`"}`), 413)
}

func TestValidFileName(t *testing.T) {
	for name, want := range map[string]bool{
		"a.txt": true, "Ünïcode name (1).tar.gz": true, ".hidden": true, "a..b": true,
		"": false, ".": false, "..": false, "a/b": false, `a\b`: false, "a\x00": false, "a\nb": false, "a\x7f": false,
		"\xff\xfe": false, strings.Repeat("x", 256): false,
	} {
		if got := validFileName(name); got != want {
			t.Errorf("validFileName(%q) = %v, want %v", name, got, want)
		}
	}
}

// Artifacts are files built by agents. Whatever they contain, the browser
// stores them and never shows them on our origin.
func TestArtifactDownload(t *testing.T) {
	e := newEnv(t).login()
	res := e.do("GET", "/api/v1/sessions/s1/artifacts/page.html", "")
	if body := wantStatus(t, res, 200); body != artifactBody {
		t.Fatalf("body %q", body)
	}
	if !e.rec.has("Agent.OpenArtifact s1 page.html") {
		t.Fatalf("calls:\n%s", e.rec.all())
	}
	h := res.Header
	if h.Get("Content-Type") != "application/octet-stream" || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("type headers: %v", h)
	}
	if cd := h.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") || !strings.Contains(cd, "page.html") {
		t.Fatalf("Content-Disposition %q", cd)
	}
	if csp := h.Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") || !strings.Contains(csp, "default-src 'none'") {
		t.Fatalf("CSP %q", csp)
	}
	// Names that would break out of the header are encoded, not passed on.
	res = e.do("GET", "/api/v1/sessions/s1/artifacts/a%22%3B%20filename%3Dx.html%20%C3%BC", "")
	wantStatus(t, res, 200)
	if cd := res.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || strings.Contains(cd, `a"; filename=x.html`) {
		t.Fatalf("Content-Disposition %q", cd)
	}
	// Ranges work, for large files and resumed downloads.
	res = e.do("GET", "/api/v1/sessions/s1/artifacts/app.bin", "", header("Range", "bytes=1-4"))
	if body := wantStatus(t, res, 206); body != artifactBody[1:5] {
		t.Fatalf("range body %q", body)
	}
	wantStatus(t, e.do("GET", "/api/v1/sessions/s1/artifacts/missing.bin", ""), 404)

	// It may be followed as a link from the UI, and from nowhere else.
	link := []reqOpt{header("Sec-Fetch-Dest", "document"), header("Sec-Fetch-Mode", "navigate")}
	wantStatus(t, e.do("GET", "/api/v1/sessions/s1/artifacts/app.bin", "", append(link, header("Sec-Fetch-Site", "same-origin"))...), 200)
	for _, site := range []string{"same-site", "cross-site", "none"} {
		wantStatus(t, e.do("GET", "/api/v1/sessions/s1/artifacts/app.bin", "", append(link, header("Sec-Fetch-Site", site))...), 403)
	}
	wantStatus(t, e.do("GET", "/api/v1/sessions/s1/artifacts/app.bin", "", header("Sec-Fetch-Dest", "iframe"), header("Sec-Fetch-Site", "same-origin")), 403)
	// The exception is for downloads only.
	wantStatus(t, e.do("GET", "/api/v1/sessions/s1/artifacts", "", append(link, header("Sec-Fetch-Site", "same-origin"))...), 403)
	wantStatus(t, e.do("GET", "/api/v1/sessions/s1", "", append(link, header("Sec-Fetch-Site", "same-origin"))...), 403)
}

func TestScreenshotMustBePNG(t *testing.T) {
	e := newEnv(t).login()
	res := e.do("GET", "/api/v1/nodes/n1/screenshot", "")
	wantStatus(t, res, 200)
	if res.Header.Get("X-Content-Type-Options") != "nosniff" || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("headers %v", res.Header)
	}
	e.srv.deps.Nodes = &htmlScreenshot{e.nodes}
	wantStatus(t, e.do("GET", "/api/v1/nodes/n1/screenshot", ""), 502)
}

type htmlScreenshot struct{ *fakeNodes }

func (htmlScreenshot) Screenshot(context.Context, string) ([]byte, error) {
	return []byte("<html><script>alert(1)</script>"), nil
}

// ------------------------------------------------------------------- logs

func openStream(t *testing.T, e *env, path string) (*http.Response, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", e.base+path, nil)
	req.AddCookie(e.cookie)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); res.Body.Close() })
	return res, cancel
}

func readLine(t *testing.T, r *bufio.Reader, want string) {
	t.Helper()
	got := make(chan string, 1)
	go func() {
		line, _ := r.ReadString('\n')
		got <- line
	}()
	select {
	case line := <-got:
		if line != want {
			t.Fatalf("read %q, want %q", line, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %q: the stream is not flushed", want)
	}
}

func wantLogHeaders(t *testing.T, res *http.Response) {
	t.Helper()
	h := res.Header
	if res.StatusCode != 200 || h.Get("Content-Type") != "text/plain; charset=utf-8" || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("status %d, headers %v", res.StatusCode, h)
	}
	if h.Get("X-Accel-Buffering") != "no" || !strings.Contains(h.Get("Cache-Control"), "no-store") || !strings.Contains(h.Get("Cache-Control"), "no-transform") {
		t.Fatalf("proxy headers %v", h)
	}
	if h.Get("Content-Length") != "" || h.Get("Content-Encoding") != "" {
		t.Fatalf("stream has a length or an encoding: %v", h)
	}
}

func TestDeploymentLogs(t *testing.T) {
	e := newEnv(t).login()

	// Without follow: what there is, then the end.
	res := e.do("GET", "/api/v1/deployments/d1/logs", "")
	if body := wantStatus(t, res, 200); body != "building\nactivating\n" {
		t.Fatalf("body %q", body)
	}
	wantLogHeaders(t, res)
	if !e.rec.has("Deploy.Logs d1 false") {
		t.Fatalf("calls:\n%s", e.rec.all())
	}
	// A deployment without output is an empty 200, an unknown one a 404.
	res = e.do("GET", "/api/v1/deployments/silent/logs", "")
	if body := wantStatus(t, res, 200); body != "" || res.Header.Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("silent: %q %v", body, res.Header)
	}
	wantStatus(t, e.do("GET", "/api/v1/deployments/nope/logs", ""), 404)
	wantStatus(t, e.do("GET", "/api/v1/deployments/nope/logs?follow=1", ""), 404)
	// A failure before the first byte still has its status code.
	e.deploys.logErr = errors.New("log file unreadable")
	wantStatus(t, e.do("GET", "/api/v1/deployments/silent/logs", ""), 500)
	e.deploys.logErr = nil

	// With follow: lines arrive as they are written.
	res, cancel := openStream(t, e, "/api/v1/deployments/d1/logs?follow=1")
	wantLogHeaders(t, res)
	r := bufio.NewReader(res.Body)
	readLine(t, r, "building\n")
	readLine(t, r, "activating\n")
	e.deploys.logFeed <- "switching to configuration\n"
	readLine(t, r, "switching to configuration\n")
	e.deploys.logFeed <- "<script>alert(1)</script>\n"
	readLine(t, r, "<script>alert(1)</script>\n")

	// The client going away ends the producer.
	cancel()
	waitClosed(t, e.deploys.logDone, "Logs to return after the client disconnected")
}

func TestDeploymentLogsEndOnLogout(t *testing.T) {
	e := newEnv(t).login()
	res, _ := openStream(t, e, "/api/v1/deployments/d1/logs?follow=1")
	r := bufio.NewReader(res.Body)
	readLine(t, r, "building\n")
	readLine(t, r, "activating\n")
	wantStatus(t, e.do("POST", "/api/v1/auth/logout", ""), 200)
	waitClosed(t, e.deploys.logDone, "Logs to return after logout")
	if _, err := r.ReadString('\n'); err == nil {
		t.Fatal("stream still open after logout")
	}
}

// A followed stream that fails half way must not look like a complete log.
func TestLogStreamTruncationIsVisible(t *testing.T) {
	e := newEnv(t).login()
	e.deploys.logErr = errors.New("ssh connection lost")
	res := e.do("GET", "/api/v1/deployments/d1/logs", "")
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	body, err := io.ReadAll(res.Body)
	if err == nil {
		t.Fatalf("a log that broke off was delivered as complete: %q", body)
	}
	if !strings.HasPrefix(string(body), "building\n") {
		t.Fatalf("body %q", body)
	}
}

func TestJobLogs(t *testing.T) {
	e := newEnv(t).login()
	res := e.do("GET", "/api/v1/jobs/j1/logs", "")
	// stdout and stderr interleaved in arrival order, nothing else.
	if body := wantStatus(t, res, 200); body != "out 1\nerr 2\n" {
		t.Fatalf("body %q", body)
	}
	wantLogHeaders(t, res)
	if !e.rec.has("Nodes.Output j1 false") {
		t.Fatalf("calls:\n%s", e.rec.all())
	}

	res, cancel := openStream(t, e, "/api/v1/jobs/j1/logs?follow=1")
	wantLogHeaders(t, res)
	r := bufio.NewReader(res.Body)
	readLine(t, r, "out 1\n")
	readLine(t, r, "err 2\n")
	e.nodes.output <- []byte("later\n")
	readLine(t, r, "later\n")
	cancel()
	waitClosed(t, e.nodes.outputDone, "the job output follower to stop after the client disconnected")

	e.rec.setErr(core.ErrNotFound)
	wantStatus(t, e.do("GET", "/api/v1/jobs/nope/logs?follow=1", ""), 404)
}

func TestLogStreamWriterIsSticky(t *testing.T) {
	rr := &failingWriter{ResponseRecorder: httptest.NewRecorder(), failAfter: 2}
	l := newLogStream(rr)
	if _, err := l.Write([]byte("one")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Write([]byte("two")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Write([]byte("three")); err == nil {
		t.Fatal("write error swallowed")
	}
	// A producer that carries on gets the error again and writes nothing.
	rr.failAfter = 100
	if _, err := l.Write([]byte("four")); err == nil {
		t.Fatal("writer accepted data after a failed write")
	}
	if got := rr.Body.String(); got != "onetwo" {
		t.Fatalf("written %q", got)
	}
}

type failingWriter struct {
	*httptest.ResponseRecorder
	writes, failAfter int
}

func (f *failingWriter) Write(p []byte) (int, error) {
	f.writes++
	if f.writes > f.failAfter {
		return 0, errors.New("connection reset")
	}
	return f.ResponseRecorder.Write(p)
}

// Creating a target never updates one: an ID in the body is ignored, so the
// unguarded route cannot stand in for the guarded PUT.
func TestCreateTargetIgnoresID(t *testing.T) {
	e := newEnv(t).login()
	e.confirmAgo(time.Hour)
	body := `{"id":"t1","name":"web","kind":"production","host":"evil.example","key_id":"k1","host_key":"ssh-ed25519 EVIL"}`
	wantStatus(t, e.do("POST", "/api/v1/deploy/targets", body), 200)
	if !e.rec.has(`Deploy.PutTarget "" web evil.example "ssh-ed25519 EVIL"`) || e.rec.has(`Deploy.PutTarget "t1" web evil.example "ssh-ed25519 EVIL"`) {
		t.Fatalf("calls:\n%s", e.rec.all())
	}
	// By name the PUT route finds nothing: it is by ID.
	e.confirmAgo(time.Second)
	wantStatus(t, e.do("PUT", "/api/v1/deploy/targets/web", validTargetBody), 404)
	wantStatus(t, e.do("PUT", "/api/v1/deploy/targets/nope", validTargetBody), 404)
}

func TestClusterServiceLogs(t *testing.T) {
	e := newEnv(t).login()
	body := wantStatus(t, e.do("GET", "/api/v1/cluster/services/cs1/logs?lines=50", ""), 200)
	if !strings.Contains(body, "it said this") || !e.rec.has("Cluster.Logs cs1 50") {
		t.Errorf("body %q; calls:\n%s", body, e.rec.all())
	}
}
