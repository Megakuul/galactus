package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Revision 4: project settings.
func TestProjectSettings(t *testing.T) {
	e := newEnv(t).login()

	meta := wantStatus(t, e.do("GET", "/api/v1/meta", ""), 200)
	for _, want := range []string{`"ai_traces":["hidden","visible"]`, `"delivery":["push","pull_request"]`, `"audiences":[{"id":"balanced","name":"Balanced","description":"The default."},{"id":"agents"`} {
		if !strings.Contains(meta, want) {
			t.Errorf("meta lacks %s:\n%s", want, meta)
		}
	}

	body := wantStatus(t, e.do("PATCH", "/api/v1/projects/p1", `{"ai_traces":"visible","audience":"agents","auto_push":"off"}`), 200)
	if !strings.Contains(body, `"auto_push":"off"`) {
		t.Errorf("auto_push: %s", body)
	}
	if !strings.Contains(body, `"ai_traces":"visible"`) || !strings.Contains(body, `"audience":"agents"`) || !e.rec.has("Projects.Update p1 name=false") {
		t.Errorf("patch: %s\n%s", body, e.rec.all())
	}
	if body := wantStatus(t, e.do("PATCH", "/api/v1/projects/p1", `{"ai_traces":"loud"}`), 400); !strings.Contains(body, "ai_traces must be") {
		t.Errorf("message for the user missing: %s", body)
	}
	wantStatus(t, e.do("PATCH", "/api/v1/projects/nope", `{"name":"x"}`), 404)
	wantStatus(t, e.do("PATCH", "/api/v1/projects/p1", ``), 400)

	body = wantStatus(t, e.do("GET", "/api/v1/projects/p1/audience", ""), 200)
	if !strings.Contains(body, `"profile":{"id":"agents"`) || !strings.Contains(body, `"instructions":"Tests are the specification."`) {
		t.Errorf("audience: %s", body)
	}
	wantStatus(t, e.do("GET", "/api/v1/audiences/agents", ""), 200)
	wantStatus(t, e.do("GET", "/api/v1/audiences/nope", ""), 404)

	// An idea is started with the same choices as a session.
	wantStatus(t, e.do("POST", "/api/v1/ideas/i1/start", `{"project_id":"p1","agent":"codex","account_id":"a2","model":"gpt-5","effort":"high","title":"Mine"}`), 200)
	if !e.rec.has(`Sessions.Start options codex a2 gpt-5 high "Mine"`) {
		t.Errorf("calls:\n%s", e.rec.all())
	}
	wantStatus(t, e.do("POST", "/api/v1/ideas/i1/start", `{"project_id":"p1","agent":"bogus"}`), 400)
	wantStatus(t, e.do("POST", "/api/v1/ideas/i1/start", `{"project_id":"p1","model":"--flag"}`), 400)

	if pp := e.do("GET", "/", "").Header.Get("Permissions-Policy"); !strings.Contains(pp, "microphone=(self)") || !strings.Contains(pp, "camera=()") {
		t.Errorf("Permissions-Policy %q", pp)
	}
}

func TestSetRepository(t *testing.T) {
	e := newEnv(t).login()
	if got := wantStatus(t, e.do("PUT", "/api/v1/projects/p1/repository", `{"github_repo":"o/new"}`), 200); !strings.Contains(got, `"github_repo":"o/new"`) {
		t.Errorf("answer: %s", got)
	}
	wantStatus(t, e.do("PUT", "/api/v1/projects/p1/repository", `{"github_repo":"o/other"}`), 409)
	wantStatus(t, e.do("PUT", "/api/v1/projects/p1/repository", `{"github_repo":"o/fresh","create":true}`), 200)
	if !e.rec.has("Projects.CreateRepository p1 o/fresh") {
		t.Errorf("calls:\n%s", e.rec.all())
	}
	e.srv.deps.SetRepository, e.srv.deps.CreateRepository = nil, nil
	wantStatus(t, e.do("PUT", "/api/v1/projects/p1/repository", `{"github_repo":"o/new"}`), 501)
}

func TestGoBack(t *testing.T) {
	e := newEnv(t).login()
	if got := wantStatus(t, e.do("GET", "/api/v1/projects/p1/states?before=abc&limit=5", ""), 200); !strings.Contains(got, `"subject":"feat: one"`) {
		t.Errorf("answer: %s", got)
	}
	if got := wantStatus(t, e.do("GET", "/api/v1/projects/p1/states/abcdef0", ""), 200); !strings.Contains(got, `"count":3`) {
		t.Errorf("answer: %s", got)
	}
	wantStatus(t, e.do("POST", "/api/v1/projects/p1/go-back", `{"commit":"abcdef0","tip":"old"}`), 409)
	wantStatus(t, e.do("POST", "/api/v1/projects/p1/go-back", `{"commit":"abcdef0","tip":"t"}`), 200)
	for _, c := range []string{`Projects.CodeStates p1 "abc" 5`, "Projects.LookBack p1 abcdef0", "Projects.GoBack p1 abcdef0 t"} {
		if !e.rec.has(c) {
			t.Errorf("%s is missing in:\n%s", c, e.rec.all())
		}
	}
}

func TestMoveProject(t *testing.T) {
	e := newEnv(t).login()
	if got := wantStatus(t, e.do("GET", "/api/v1/projects/p1/export/look", ""), 200); !strings.Contains(got, `"ideas":2`) {
		t.Errorf("answer: %s", got)
	}
	r := e.do("GET", "/api/v1/projects/p1/export", "")
	if d := r.Header.Get("Content-Disposition"); !strings.Contains(d, "p.galactus.tar") {
		t.Errorf("disposition %q", d)
	}
	if got := wantStatus(t, r, 200); got != "content" {
		t.Errorf("file: %q", got)
	}
	wantStatus(t, e.do("POST", "/api/v1/projects/import", `{}`), 415) // what a form could send
	big := strings.Repeat("x", 2<<20)                                 // more than other requests may have
	got := wantStatus(t, e.do("POST", "/api/v1/projects/import?name=n&link=1&start=1", big, func(r *http.Request) { r.Header.Set("Content-Type", "application/octet-stream") }), 200)
	if !strings.Contains(got, `"id":"p-imported"`) || !strings.Contains(got, `"ideas":2`) {
		t.Errorf("answer: %s", got)
	}
	for _, c := range []string{"ExportLook p1 true", "exported p1", "ImportProject {Name:n Link:true Start:true Accounts:[]} xx"} {
		if !strings.Contains(e.rec.all(), c) {
			t.Errorf("%s is missing", c)
		}
	}
	e.srv.deps.ExportLook, e.srv.deps.ExportProject, e.srv.deps.ImportProject = nil, nil, nil
	wantStatus(t, e.do("GET", "/api/v1/projects/p1/export/look", ""), 501)
	wantStatus(t, e.do("GET", "/api/v1/projects/p1/export", ""), 501)
	wantStatus(t, e.do("POST", "/api/v1/projects/import", "x"), 501)
}

func TestProjectSettingsNotWired(t *testing.T) {
	e := newEnv(t, func(s *envSetup) {
		s.deps.UpdateProject, s.deps.Audiences, s.deps.AudienceInstructions, s.deps.Audience, s.deps.OpenPR, s.deps.Deliver, s.deps.Deliveries, s.deps.DeleteProject = nil, nil, nil, nil, nil, nil, nil, nil
	}).login()
	wantStatus(t, e.do("PATCH", "/api/v1/projects/p1", `{"name":"x"}`), 501)
	wantStatus(t, e.do("GET", "/api/v1/projects/p1/audience", ""), 501)
	wantStatus(t, e.do("GET", "/api/v1/audiences/agents", ""), 501)
	if meta := wantStatus(t, e.do("GET", "/api/v1/meta", ""), 200); !strings.Contains(meta, `"audiences":[]`) {
		t.Errorf("meta: %s", meta)
	}
	// Without the adapter pull requests still go through core.Projects.
	wantStatus(t, e.do("POST", "/api/v1/sessions/s-handoff/pr", `{"title":"T","body":"B"}`), 200)
	if !e.rec.has("Projects.OpenPR p1 s1 T B") {
		t.Errorf("calls:\n%s", e.rec.all())
	}
}

// A peer on a unix socket is local: net/http reports "@" for it.
func TestUnixPeerIsLocal(t *testing.T) {
	e := newEnv(t)
	host := fakePreviewID + ".preview.test"
	for _, addr := range []string{"@", "@galactus", "/run/galactus/http.sock"} {
		if got := tlsCheck(e, host, func(r *http.Request) { r.RemoteAddr = addr }); got != 200 {
			t.Errorf("RemoteAddr %q: %d", addr, got)
		}
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = addr
		if ip := e.srv.clientIP(r); ip != "127.0.0.1" {
			t.Errorf("clientIP for %q = %q", addr, ip)
		}
	}
	if got := tlsCheck(e, host, func(r *http.Request) { r.RemoteAddr = "203.0.113.9:1" }); got != 404 {
		t.Errorf("remote peer: %d", got)
	}
}
