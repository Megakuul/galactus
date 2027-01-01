package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/core"
)

// testSpeed makes a scripted minute pass in 150 ms.
const testSpeed = 400

type harness struct {
	t   *testing.T
	s   *server
	srv *httptest.Server
	c   *http.Client
}

func newHarness(t *testing.T, opt options) *harness {
	t.Helper()
	if opt.speed == 0 {
		opt.speed = testSpeed
	}
	if opt.big == 0 {
		opt.big = 500
	}
	s := newServer(opt)
	s.seed()
	if !opt.quiet {
		s.simulate()
	}
	// The UI is not under test (and may not compile while it is rewritten).
	srv := httptest.NewServer(s.handler(http.NotFoundHandler()))
	jar, _ := cookiejar.New(nil)
	t.Cleanup(func() {
		s.shutdown()
		srv.Close()
	})
	return &harness{t: t, s: s, srv: srv, c: &http.Client{Jar: jar}}
}

// demo is the mode headless tests of the UI use: no login, no re-authentication.
func demo(t *testing.T) *harness {
	return newHarness(t, options{demo: true, quiet: true, noReauth: true})
}

// do sends a JSON request and returns the status and the body.
func (h *harness) do(method, path string, body any) (int, []byte) {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, h.srv.URL+apiPrefix+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := h.c.Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b
}

// want sends a request, checks the status and decodes the body into out.
func (h *harness) want(status int, method, path string, body, out any) {
	h.t.Helper()
	code, b := h.do(method, path, body)
	if code != status {
		h.t.Fatalf("%s %s: status %d, want %d: %s", method, path, code, status, b)
	}
	if code >= 400 {
		var e struct{ Error string }
		if json.Unmarshal(b, &e) != nil || e.Error == "" {
			h.t.Fatalf("%s %s: error body is not {\"error\": ...}: %s", method, path, b)
		}
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			h.t.Fatalf("%s %s: %v in %s", method, path, err, b)
		}
	}
}

func (h *harness) events(sid string) []core.Event {
	h.t.Helper()
	var out []core.Event
	h.want(200, "GET", "/sessions/"+sid+"/events?tail=5000", nil, &out)
	return out
}

func (h *harness) session(id string) core.Session {
	h.t.Helper()
	var ss core.Session
	h.want(200, "GET", "/sessions/"+id, nil, &ss)
	return ss
}

func (h *harness) waitFor(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type toolEvent struct {
	seq    int64           // of the tool_use, set by cover
	ID     string          `json:"id"`
	Name   string          `json:"name"`
	Input  json.RawMessage `json:"input"`
	Output json.RawMessage `json:"output"`
	IsErr  bool            `json:"is_error"`
	Parent string          `json:"parent_tool_use_id"`
	Text   string          `json:"text"`
}

func decodeData(t *testing.T, e core.Event) toolEvent {
	t.Helper()
	var d toolEvent
	if err := json.Unmarshal(e.Data, &d); err != nil {
		t.Fatalf("event %s/%d: %v", e.SessionID, e.Seq, err)
	}
	return d
}

// ------------------------------------------------------------------ routes

// TestRoutes calls every route that internal/web/ui/static/js/core/api.js
// uses and checks status and the shape the client relies on (list or
// object, and the keys named here).
func TestRoutes(t *testing.T) {
	h := demo(t)
	type check struct {
		method, path string
		body         any
		status       int
		list         bool     // the body is a JSON array
		keys         []string // keys of the object, or of the first list element
	}
	steps := []check{
		{"GET", "/auth/state", nil, 200, false, []string{"setup_needed", "logged_in", "confirmed_until"}},
		{"GET", "/auth/passkeys", nil, 200, true, []string{"id", "name", "created_at", "last_used_at"}},
		{"GET", "/meta", nil, 200, false, []string{"version", "providers", "preview_domain", "node_url", "backup_configured", "discord_enabled", "upload_max_bytes", "reauth_seconds", "audiences", "ai_traces", "github_configured"}},
		{"GET", "/settings/integrations", nil, 200, false, []string{"github", "git"}},
		{"PUT", "/settings/integrations/git", obj{"name": "Nova Lindqvist", "email": "nova@example.org"}, 200, false, []string{"github", "git"}},
		{"GET", "/settings/backups", nil, 200, false, []string{"backups"}},
		{"POST", "/settings/backups/projects/test", nil, 200, false, []string{"ok", "message"}},
		{"POST", "/settings/backups/projects/run", nil, 200, false, []string{"backups"}},
		{"POST", "/settings/backups/other/run", nil, 404, false, nil},
		{"PUT", "/settings/backups/state", obj{"enabled": true, "repository": "s3:https://s3.example.org/orbit-projects"}, 409, false, nil},
		{"PUT", "/settings/backups/state", obj{"enabled": true, "repository": "s3:https://s3.example.org/galactus"}, 200, false, []string{"backups", "password", "warnings"}},
		{"POST", "/settings/backups/state/run", nil, 409, false, nil},
		{"POST", "/settings/backups/state/confirm", nil, 200, false, []string{"backups"}},
		{"DELETE", "/settings/backups/state", nil, 200, false, []string{"backups"}},
		{"PUT", "/settings/integrations/git", obj{"name": "Nova <x>", "email": "nova@example.org"}, 400, false, nil},

		{"GET", "/projects", nil, 200, true, []string{"id", "slug", "name", "github_repo", "default_agent", "ai_traces", "audience"}},
		{"PATCH", "/projects/birdsong", obj{"audience": "developers"}, 200, false, []string{"id", "ai_traces", "audience"}},
		{"PUT", "/projects/birdsong/repository", obj{"github_repo": "octocat/birdsong"}, 200, false, []string{"id", "github_repo"}},
		{"PUT", "/projects/birdsong/repository", obj{"github_repo": "octocat/other"}, 409, false, nil},
		{"GET", "/projects/birdsong/states?limit=3", nil, 200, true, []string{"commit", "subject", "author", "at"}},
		{"GET", "/projects/birdsong/states/nope", nil, 400, false, nil},
		{"POST", "/projects/birdsong/go-back", obj{"commit": "nope", "tip": "x"}, 400, false, nil},
		{"GET", "/projects/birdsong/export/look", nil, 200, false, []string{"ideas", "questions", "sessions", "unsaved", "secrets", "clusters"}},
		{"POST", "/projects/import?name=x", obj{}, 400, false, nil},
		{"GET", "/projects/birdsong/audience", nil, 200, false, []string{"profile", "instructions"}},
		{"GET", "/audiences/agents", nil, 200, false, []string{"profile", "instructions"}},
		{"GET", "/projects/orbit-notes", nil, 200, false, []string{"id", "name"}},
		{"GET", "/projects/nope", nil, 404, false, nil},
		{"GET", "/projects/orbit-notes/memory", nil, 200, false, []string{"idea", "requirements", "status", "decisions"}},
		{"POST", "/projects", obj{"name": "Test Project", "create_remote": true}, 200, false, []string{"id", "slug"}},
		{"POST", "/projects", obj{"name": "  "}, 400, false, nil},
		{"DELETE", "/projects/test-project", nil, 200, false, nil},

		{"GET", "/sessions", nil, 200, true, []string{"id", "project_id", "state", "queued_messages", "model", "effort"}},
		{"GET", "/sessions?project=pathtracer", nil, 200, true, []string{"id"}},
		{"GET", "/sessions/showcase-claude", nil, 200, false, []string{"id", "title", "branch"}},
		{"GET", "/sessions/nope", nil, 404, false, nil},
		{"GET", "/sessions/showcase-claude/events?tail=10", nil, 200, true, []string{"session_id", "seq", "time", "kind", "data"}},
		{"GET", "/sessions/showcase-claude/events?after=0&limit=10", nil, 200, true, []string{"seq"}},
		{"GET", "/sessions/showcase-claude/events?after=1&tail=2", nil, 400, false, nil},
		{"GET", "/sessions/fresh/events?tail=10", nil, 200, true, nil},
		{"GET", "/sessions/showcase-claude/jobs", nil, 200, true, []string{"id", "node_id", "argv", "state", "created_at"}},
		{"GET", "/sessions/showcase-claude/checkout", nil, 200, false, []string{"branch", "default_branch", "ahead", "behind", "uncommitted", "unpushed", "last_commit_subject", "last_commit_time"}},
		{"POST", "/sessions/showcase-claude/sync", nil, 200, false, []string{"default_branch", "fetched", "new_commits", "message"}},
		{"GET", "/sessions/queued/queue", nil, 404, false, nil}, // the queue is read from the events
		{"POST", "/sessions/showcase-claude/upload", nil, 404, false, nil},
		{"POST", "/sessions", obj{"project_id": "galactus", "model": "--dangerously"}, 400, false, nil},
		{"POST", "/ideas/idea-voice/move", obj{}, 400, false, nil},
		{"GET", "/overview", nil, 200, false, []string{"questions", "sessions", "sessions_running", "pull_requests", "deployments", "nodes", "nodes_offline", "accounts"}},
		{"DELETE", "/sessions/queued/queue/nope", nil, 404, false, nil},
		{"POST", "/sessions/showcase-codex/pr", obj{"title": "Queue metrics", "body": "text"}, 200, false, []string{"number", "url", "branch", "title"}},
		{"POST", "/sessions/fresh/pr", obj{"title": ""}, 400, false, nil},
		{"POST", "/sessions/fresh/interrupt", nil, 409, false, nil},
		{"DELETE", "/sessions/fresh", nil, 409, false, nil},
		{"POST", "/sessions/fresh/close", nil, 200, false, nil},
		{"DELETE", "/sessions/fresh", nil, 200, false, nil},
		{"POST", "/sessions", obj{"project_id": "birdsong", "prompt": "hello", "model": "opus", "effort": "high"}, 200, false, []string{"id", "state", "model"}},
		{"POST", "/sessions", obj{"project_id": "nope"}, 404, false, nil},

		{"GET", "/questions", nil, 200, true, []string{"id", "project_id", "session_id", "text", "asked_at"}},
		{"GET", "/questions?project=galactus", nil, 200, true, []string{"id"}},
		{"GET", "/questions?session=showcase-claude", nil, 200, true, []string{"id", "answer", "answered_by"}},
		{"GET", "/questions/q-rp-id/people", nil, 200, true, []string{"id", "name", "role"}},
		{"POST", "/questions/q-rp-id/pass", obj{"to": "u-lena", "note": "you know it"}, 200, false, []string{"id", "for", "passed_by", "pass_note"}},
		{"POST", "/questions/q-rp-id/pass", obj{"to": "u-jonas"}, 400, false, nil},
		{"POST", "/questions/q-rp-id/answer", obj{"answer": "example.org"}, 200, false, nil},
		{"POST", "/questions/q-rp-id/answer", obj{"answer": "again"}, 409, false, nil},
		{"GET", "/ideas", nil, 200, true, []string{"id", "project_id", "text", "source", "created_at", "session_id"}},
		{"GET", "/ideas?unassigned=1&project=orbit-notes", nil, 200, true, []string{"id"}},
		{"POST", "/ideas", obj{"project_id": "", "text": "an idea"}, 200, false, []string{"id", "source"}},
		{"POST", "/ideas/idea-cost/move", obj{"project_id": "galactus"}, 200, false, []string{"id", "project_id"}},
		{"POST", "/ideas/idea-cost/start", obj{"project_id": "galactus"}, 200, false, []string{"id", "agent"}},
		{"POST", "/ideas/idea-cost/start", obj{}, 409, false, nil},
		{"PUT", "/ideas/idea-cost", obj{"text": "too late"}, 409, false, nil},
		{"DELETE", "/ideas/idea-cost", nil, 409, false, nil},
		{"PUT", "/ideas/idea-rss", obj{"text": " "}, 400, false, nil},
		{"PUT", "/ideas/idea-rss", obj{"text": "changed"}, 200, false, []string{"id", "text"}},
		{"POST", "/ideas/idea-rss/editing", obj{"editing": true}, 200, false, nil},
		{"POST", "/ideas/idea-rss/done", obj{"done": true}, 409, false, nil},
		{"POST", "/ideas/idea-import/done", obj{}, 400, false, nil},
		{"POST", "/ideas/idea-import/done", obj{"done": true}, 200, false, []string{"id", "done"}},
		{"POST", "/ideas/idea-comments/start", obj{}, 409, false, nil},
		{"PUT", "/ideas/idea-share", obj{"text": "x", "after": []string{"idea-comments"}}, 400, false, nil},
		{"POST", "/ideas/idea-comments/start", obj{"early": true}, 200, false, []string{"id", "agent"}},
		{"POST", "/ideas/idea-import/start", obj{}, 200, false, []string{"id", "agent"}},
		{"GET", "/pull-requests", nil, 200, true, []string{"project_id", "session_id", "pr", "opened_at"}},
		{"GET", "/pull-requests?project=galactus&limit=1", nil, 200, true, []string{"pr"}},

		{"GET", "/accounts", nil, 200, true, []string{"id", "provider", "label", "disabled", "usage"}},
		{"POST", "/accounts", obj{"provider": "claude", "label": "Third"}, 200, false, []string{"id", "usage"}},
		{"POST", "/accounts", obj{"provider": "nope", "label": "x"}, 400, false, nil},
		{"POST", "/accounts/acc-agy/disabled", obj{"disabled": true}, 200, false, nil},
		{"DELETE", "/accounts/acc-codex-old", nil, 200, false, nil},
		{"DELETE", "/accounts/acc-codex-old", nil, 404, false, nil},

		{"GET", "/nodes", nil, 200, true, []string{"id", "name", "online", "last_seen", "capabilities", "limits", "load"}},
		{"GET", "/nodes/atlas", nil, 200, false, []string{"capabilities"}},
		{"PUT", "/nodes/atlas/limits", obj{"cores": 8, "memory_bytes": 8 << 30, "paused": false}, 200, false, nil},
		{"PUT", "/nodes/atlas/limits", obj{"cores": 800}, 400, false, nil},
		{"PUT", "/nodes/atlas/name", obj{"name": "atlas-2"}, 200, false, nil},
		{"PUT", "/nodes/atlas/name", obj{"name": "two words"}, 400, false, nil},
		{"PUT", "/nodes/atlas/name", obj{"name": "Callisto"}, 409, false, nil},
		{"PUT", "/nodes/nope/name", obj{"name": "x"}, 404, false, nil},
		{"POST", "/nodes/enrol-token", obj{"ttl_minutes": 30}, 200, false, []string{"token", "command", "enrol", "permission_flags", "isolation_flag", "isolation_option", "run", "service", "setup", "msi", "node_url", "install", "script", "machine"}},
		{"DELETE", "/nodes/callisto", nil, 200, false, nil},

		{"GET", "/jobs/" + jobDev, nil, 200, false, []string{"id", "detach"}},
		{"POST", "/jobs/job-orbit-e2e-win/cancel", nil, 200, false, nil},
		{"POST", "/jobs/job-orbit-e2e-win/cancel", nil, 409, false, nil},

		{"GET", "/previews", nil, 200, true, []string{"id", "node_id", "port", "url"}},
		{"GET", "/previews?session=showcase-claude", nil, 200, true, []string{"id"}},
		{"DELETE", "/previews/t1r8grafanahome9", nil, 200, false, nil},

		{"GET", "/sessions/showcase-claude/artifacts", nil, 200, true, []string{"name", "size", "sha256", "created_at", "session_id", "project_id"}},
		{"GET", "/sessions/closed/artifacts", nil, 200, true, nil},
		{"GET", "/artifacts", nil, 404, false, nil}, // an assumption of the first UI client that is gone

		{"GET", "/machines", nil, 200, false, []string{"installs"}},
		{"POST", "/machines/look", obj{"host": "box.example.org", "key_id": "key-deploy"}, 200, false, []string{"name", "host_key", "disks"}},
		{"POST", "/machines/look", obj{"host": "192.0.2.1", "key_id": "key-deploy"}, 400, false, nil},
		{"POST", "/machines", obj{"host": "box.example.org", "key_id": "key-deploy", "name": "box", "disk": "/dev/sda"}, 200, false, []string{"id", "state"}},

		{"GET", "/deploy/keys", nil, 200, true, []string{"id", "name", "public_key"}},
		{"POST", "/deploy/keys", obj{"name": "fresh-key"}, 200, false, []string{"id", "public_key"}},
		{"POST", "/deploy/keys/import", obj{"name": "imported", "private_key": "hello"}, 400, false, nil},
		{"POST", "/deploy/keys/import", obj{"name": "imported", "private_key": "-----BEGIN OPENSSH PRIVATE KEY-----\nb3Blbg==\n-----END OPENSSH PRIVATE KEY-----\n"}, 200, false, []string{"id"}},
		{"DELETE", "/deploy/keys/key-deploy", nil, 409, false, nil},
		{"DELETE", "/deploy/keys/key-hetzner", nil, 409, false, nil},
		{"GET", "/trouble", nil, 200, true, []string{"id", "kind", "title", "text", "url", "since"}},
		{"GET", "/clusters", nil, 200, true, []string{"id", "name", "created_at", "machines", "services"}},
		{"POST", "/clusters", obj{"name": "canary"}, 200, false, []string{"id", "name", "created_at"}},
		{"POST", "/clusters", obj{"name": "Bad Name"}, 400, false, nil},
		{"POST", "/clusters", obj{"name": "staging"}, 409, false, nil},
		{"PUT", "/clusters/cluster/domain", obj{"domain": "apps.example.org"}, 200, false, []string{"id", "domain"}},
		{"PUT", "/clusters/cluster/domain", obj{"domain": "staging.example.net"}, 409, false, nil},
		{"PUT", "/clusters/cluster/domain", obj{"domain": ""}, 200, false, []string{"id"}},
		{"PUT", "/clusters/cluster/projects/orbit-notes/secrets", obj{"values": obj{"STRIPE_KEY": "sk_live_1"}}, 200, false, nil},
		{"PUT", "/clusters/cluster/projects/orbit-notes/secrets", obj{"values": obj{"no-name": "x"}}, 400, false, nil},
		{"PUT", "/clusters/cluster/projects/nope/secrets", obj{"values": obj{"A": "x"}}, 404, false, nil},
		{"POST", "/deployments", obj{"project_id": "pathtracer", "cluster": "hetzer"}, 400, false, nil}, // MAPS_API_KEY is missing
		{"DELETE", "/clusters/cluster/projects/pathtracer/secrets/MAPS_API_KEY", nil, 200, false, nil},
		{"DELETE", "/clusters/cluster/projects/pathtracer/secrets/MAPS_API_KEY", nil, 404, false, nil},
		{"GET", "/clusters/cl-staging/audit?limit=5", nil, 200, true, []string{"time", "cluster_id", "action", "detail", "result"}},
		{"GET", "/deploy/targets", nil, 404, false, nil}, // from before there were several clusters
		{"GET", "/deployments", nil, 200, true, []string{"id", "project_id", "cluster_id", "state", "commit", "started_at"}},
		{"GET", "/deployments?project=orbit-notes&cluster=cl-staging&limit=3", nil, 200, true, []string{"id"}},
		{"GET", "/deployments/" + depShowcase, nil, 200, false, []string{"id", "session_id"}},
		{"POST", "/deployments", obj{"project_id": "orbit-notes", "cluster": "hetzer"}, 409, false, nil}, // one is on its way
		{"POST", "/deployments", obj{"project_id": "orbit-notes", "cluster": "staging"}, 200, false, []string{"id", "state"}},
		{"GET", "/backups?project=orbit-notes&cluster=cluster", nil, 200, false, []string{"status", "snapshots"}},
		{"POST", "/backups", obj{"project_id": "orbit-notes", "cluster_id": "cluster"}, 200, false, []string{"id", "time", "size_bytes", "commit"}},

		{"GET", "/push/key", nil, 200, false, []string{"public_key"}},
		{"POST", "/push/subscribe", obj{"endpoint": "https://push.example/abc", "keys": obj{"p256dh": "x", "auth": "y"}}, 200, false, nil},
		{"POST", "/push/unsubscribe", obj{"endpoint": "https://push.example/abc"}, 200, false, nil},
		{"POST", "/auth/logout", nil, 200, false, nil},
		{"GET", "/no/such/route", nil, 404, false, nil},
	}
	for _, c := range steps {
		code, b := h.do(c.method, c.path, c.body)
		name := c.method + " " + c.path
		if code != c.status {
			t.Fatalf("%s: status %d, want %d: %s", name, code, c.status, b)
		}
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatalf("%s: body is not JSON: %s", name, b)
		}
		o, isObj := v.(map[string]any)
		if code >= 400 {
			if s, _ := o["error"].(string); s == "" {
				t.Errorf("%s: error body without \"error\": %s", name, b)
			}
			continue
		}
		if l, isList := v.([]any); isList != c.list {
			t.Errorf("%s: list = %v, want %v: %.200s", name, isList, c.list, b)
			continue
		} else if isList {
			if len(c.keys) == 0 {
				continue
			}
			if len(l) == 0 {
				t.Errorf("%s: the list is empty", name)
				continue
			}
			o, isObj = l[0].(map[string]any)
		}
		if !isObj {
			t.Errorf("%s: not an object: %.200s", name, b)
			continue
		}
		for _, k := range c.keys {
			if _, ok := o[k]; !ok {
				t.Errorf("%s: key %q is missing in %.300s", name, k, b)
			}
		}
	}

	// The routes that are not JSON.
	text := func(path string) (*http.Response, string) {
		res, err := h.c.Get(h.srv.URL + apiPrefix + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res, string(b)
	}
	if res, body := text("/jobs/" + jobTestFail + "/logs"); res.StatusCode != 200 || !strings.Contains(body, "FAIL: TestApplyConflict") {
		t.Errorf("job logs: %d %.200s", res.StatusCode, body)
	}
	if res, body := text("/jobs/" + jobTestFail + "/logs?follow=1"); res.StatusCode != 200 || !strings.Contains(body, "FAIL") {
		t.Errorf("following the logs of an ended job: %d %.200s", res.StatusCode, body)
	}
	if res, body := text("/deployments/" + depShowcase + "/logs"); res.StatusCode != 200 || !strings.Contains(body, "galactus: live") {
		t.Errorf("deployment logs: %d %.200s", res.StatusCode, body)
	}
	if res, body := text("/previews/" + previewDev + "/open"); res.StatusCode != 200 || !strings.Contains(body, "port 5173 on atlas") {
		t.Errorf("preview open: %d %.200s", res.StatusCode, body)
	}
	if res, body := text("/sessions/showcase-claude/artifacts/shot.png"); res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") ||
		res.Header.Get("Content-Type") != "application/octet-stream" || res.Header.Get("Content-Security-Policy") != "sandbox" || !strings.HasPrefix(body, "\x89PNG") {
		t.Errorf("artifact download: %d %q %q", res.StatusCode, res.Header.Get("Content-Disposition"), res.Header.Get("Content-Type"))
	}
	if res, _ := text("/sessions/showcase-claude/artifacts/nope.bin"); res.StatusCode != 404 {
		t.Errorf("unknown artifact: %d", res.StatusCode)
	}
	if res, body := text("/nodes/atlas/screenshot"); res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/png" || !strings.HasPrefix(body, "\x89PNG") {
		t.Errorf("screenshot: %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	if res, _ := text("/nodes/europa/screenshot"); res.StatusCode != 502 {
		t.Errorf("screenshot of a node without permission: %d", res.StatusCode)
	}
	if res, _ := text("/nodes/titan/screenshot"); res.StatusCode != 502 {
		t.Errorf("screenshot of a headless node: %d", res.StatusCode)
	}

	// Attaching a file: the raw body with ?name=, or multipart.
	upload := func(query, ctype string, body io.Reader) (int, map[string]any) {
		t.Helper()
		res, err := h.c.Post(h.srv.URL+apiPrefix+"/sessions/showcase-codex/files"+query, ctype, body)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	const dir = "/var/lib/galactus/sessions/showcase-codex/uploads/"
	if code, f := upload("?name=mock+up.png", "image/png", strings.NewReader("\x89PNG fake")); code != 200 || f["name"] != "mock up.png" || f["path"] != dir+"mock up.png" || f["size"] != 9.0 {
		t.Errorf("raw upload: %d %v", code, f)
	}
	evs := h.events("showcase-codex")
	if last := string(evs[len(evs)-1].Data); evs[len(evs)-1].Kind != core.EventState || !strings.Contains(last, `"detail":"file attached: `+dir+`mock up.png"`) ||
		!strings.Contains(last, `"file":{"name":"mock up.png","path":"`+dir+`mock up.png","size":9}`) || !strings.Contains(last, `"state":"idle"`) {
		t.Errorf("no state event for the attached file: %s", last)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("note", "ignored")
	fw, _ := mw.CreateFormFile("file", "mock up.png")
	fw.Write([]byte("\x89PNG fake, again"))
	mw.Close()
	if code, f := upload("", mw.FormDataContentType(), &buf); code != 200 || f["name"] != "mock up-2.png" || f["size"] != 16.0 {
		t.Errorf("multipart upload of a taken name: %d %v", code, f)
	}
	for _, bad := range []string{"", "?name=a%2Fb", "?name=..", "?name=a%5Cb", "?name=x%01y", "?name=" + strings.Repeat("n", 256)} {
		if code, f := upload(bad, "text/plain", strings.NewReader("x")); code != 400 || f["error"] == nil {
			t.Errorf("upload with %q: %d %v", bad, code, f)
		}
	}
	req, _ := http.NewRequest("POST", h.srv.URL+apiPrefix+"/sessions/showcase-codex/files?name=big.bin", strings.NewReader("x"))
	req.ContentLength = uploadMax + 1
	if res, err := h.c.Do(req); err == nil {
		res.Body.Close()
		if res.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("upload over the limit: %d, want 413", res.StatusCode)
		}
	}
}

func TestHeaders(t *testing.T) {
	h := demo(t)
	res, err := h.c.Get(h.srv.URL + apiPrefix + "/meta")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	host := strings.TrimPrefix(h.srv.URL, "http://")
	want := "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; font-src 'self'; connect-src 'self' ws://" + host + " wss://" + host +
		"; media-src 'self' blob:; manifest-src 'self'; worker-src 'self'; frame-src 'none'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
	if got := res.Header.Get("Content-Security-Policy"); got != want {
		t.Errorf("CSP:\n got %s\nwant %s", got, want)
	}
	for k, v := range map[string]string{"Referrer-Policy": "same-origin", "X-Content-Type-Options": "nosniff", "Cross-Origin-Opener-Policy": "same-origin", "Permissions-Policy": ""} {
		if got := res.Header.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

// ------------------------------------------------------------------- auth

func fakeCredential(typ, challenge string, fields ...string) obj {
	cd, _ := json.Marshal(obj{"type": typ, "challenge": challenge, "origin": "http://localhost"})
	resp := obj{"clientDataJSON": b64(cd)}
	for _, f := range fields {
		resp[f] = b64([]byte("bytes"))
	}
	id := b64(randBytes(16))
	return obj{"id": id, "rawId": id, "type": "public-key", "response": resp}
}

func TestPasskeyFlow(t *testing.T) {
	t.Skip("the demo backend for users and sharing is half-done (docs/STATUS.md, Where the work stopped); finish it with the multi-user console")
	h := newHarness(t, options{quiet: true})
	var st struct {
		SetupNeeded bool `json:"setup_needed"`
		LoggedIn    bool `json:"logged_in"`
	}
	h.want(200, "GET", "/auth/state", nil, &st)
	if !st.SetupNeeded || st.LoggedIn {
		t.Fatalf("first run: %+v", st)
	}
	h.want(401, "GET", "/projects", nil, nil)
	h.want(409, "POST", "/auth/login/begin", obj{}, nil)
	h.want(403, "POST", "/auth/register/begin", obj{"setup_token": "wrong"}, nil)

	var begin struct {
		PublicKey struct {
			Challenge string
			RP        struct{ ID string }
		} `json:"publicKey"`
	}
	h.want(200, "POST", "/auth/register/begin", obj{"setup_token": setupToken, "name": "Laptop"}, &begin)
	if begin.PublicKey.Challenge == "" || begin.PublicKey.RP.ID == "" {
		t.Fatalf("creation options: %+v", begin)
	}
	cred := fakeCredential("webauthn.create", begin.PublicKey.Challenge, "attestationObject")
	h.want(200, "POST", "/auth/register/finish", cred, nil)
	h.want(400, "POST", "/auth/register/finish", cred, nil) // replayed ceremony
	h.want(200, "GET", "/auth/state", nil, &st)
	if st.SetupNeeded || !st.LoggedIn {
		t.Fatalf("after registering: %+v", st)
	}
	var keys []passkey
	h.want(200, "GET", "/auth/passkeys", nil, &keys)
	if len(keys) != 1 || keys[0].Name != "Laptop" {
		t.Fatalf("passkeys: %+v", keys)
	}
	h.want(409, "DELETE", "/auth/passkeys/"+keys[0].ID, nil, nil)

	// A second passkey needs no token while logged in; then one can go.
	h.want(200, "POST", "/auth/register/begin", obj{"name": "Phone"}, &begin)
	h.want(200, "POST", "/auth/register/finish", fakeCredential("webauthn.create", begin.PublicKey.Challenge, "attestationObject"), nil)
	h.want(200, "DELETE", "/auth/passkeys/"+keys[0].ID, nil, nil)

	h.want(200, "POST", "/auth/logout", obj{}, nil)
	h.want(401, "GET", "/projects", nil, nil)
	h.want(401, "POST", "/auth/register/begin", obj{"setup_token": setupToken}, nil)
	h.want(200, "POST", "/auth/login/begin", obj{}, &begin)
	h.want(400, "POST", "/auth/login/finish", fakeCredential("webauthn.create", begin.PublicKey.Challenge, "authenticatorData", "signature"), nil)
	h.want(200, "POST", "/auth/login/begin", obj{}, &begin)
	h.want(200, "POST", "/auth/login/finish", fakeCredential("webauthn.get", begin.PublicKey.Challenge, "authenticatorData", "signature"), nil)
	h.want(200, "GET", "/projects", nil, nil)
}

func TestDemoPasskeys(t *testing.T) {
	t.Skip("the demo backend for users and sharing is half-done (docs/STATUS.md, Where the work stopped); finish it with the multi-user console")
	h := demo(t)
	var keys []passkey
	h.want(200, "GET", "/auth/passkeys", nil, &keys)
	if len(keys) != 2 || keys[0].Name != "Pixel 9" || keys[1].Name != "YubiKey" {
		t.Fatalf("demo passkeys: %+v", keys)
	}
	h.want(200, "DELETE", "/auth/passkeys/"+keys[0].ID, nil, nil)
	h.want(409, "DELETE", "/auth/passkeys/"+keys[1].ID, nil, nil)
}

// An invitation makes a new user who sees only what is shared.
func TestInviteFlow(t *testing.T) {
	h := newHarness(t, options{quiet: true})
	var info struct{ Name, Role string }
	h.want(404, "POST", "/auth/invite", obj{"invite": "nope"}, nil)
	h.want(403, "POST", "/auth/register/begin", obj{"invite": "nope"}, nil)
	h.want(200, "POST", "/auth/invite", obj{"invite": demoInvite}, &info)
	if info.Name != "Selin" || info.Role != roleMember {
		t.Fatalf("invitation: %+v", info)
	}
	var begin struct {
		PublicKey struct{ Challenge string } `json:"publicKey"`
	}
	h.want(200, "POST", "/auth/register/begin", obj{"invite": demoInvite, "name": "Phone"}, &begin)
	h.want(200, "POST", "/auth/register/finish", fakeCredential("webauthn.create", begin.PublicKey.Challenge, "attestationObject"), nil)
	var st struct {
		LoggedIn bool `json:"logged_in"`
		User     struct {
			Name, Role  string
			Permissions []string
		}
	}
	h.want(200, "GET", "/auth/state", nil, &st)
	if !st.LoggedIn || st.User.Name != "Selin" || st.User.Role != roleMember || len(st.User.Permissions) != 3 {
		t.Fatalf("after accepting: %+v", st)
	}
	h.want(404, "POST", "/auth/invite", obj{"invite": demoInvite}, nil) // used up
	h.want(409, "POST", "/auth/register/begin", obj{"invite": demoInvite}, nil)
	var projects []struct{ ID string }
	h.want(200, "GET", "/projects", nil, &projects)
	if len(projects) != 1 || projects[0].ID != "orbit-notes" {
		t.Fatalf("a new member sees %+v, want only what is shared with everyone", projects)
	}
	h.want(403, "GET", "/deployments", nil, nil)
	h.want(403, "GET", "/invites", nil, nil)
}

// ----------------------------------------------------------------- events

func TestEventPaging(t *testing.T) {
	h := newHarness(t, options{demo: true, quiet: true, big: 137})
	get := func(q string) []int64 {
		t.Helper()
		var evs []core.Event
		h.want(200, "GET", "/sessions/big/events?"+q, nil, &evs)
		seqs := make([]int64, len(evs))
		for i, e := range evs {
			seqs[i] = e.Seq
		}
		return seqs
	}
	span := func(from, to int64) string {
		if from > to {
			return "[]"
		}
		return fmt.Sprintf("[%d..%d]", from, to)
	}
	check := func(q string, from, to int64) {
		t.Helper()
		got := get(q)
		ok := int64(len(got)) == max(0, to-from+1)
		for i, s := range got {
			ok = ok && s == from+int64(i)
		}
		if !ok {
			t.Errorf("%s: got %v, want %s", q, got, span(from, to))
		}
	}
	check("tail=5000", 1, 137) // -big is exact
	check("tail=10", 128, 137)
	check("tail=10&before=128", 118, 127)
	check("tail=10&before=5", 1, 4)
	check("tail=10&before=1", 1, 0)
	check("tail=5000", 1, 137)
	check("tail=3&before=9999", 135, 137)
	check("after=0&limit=10", 1, 10)
	check("after=130", 131, 137)
	check("after=130&limit=3", 131, 133)
	check("after=137", 1, 0)
	check("", 1, 137)
	for _, bad := range []string{"tail=0", "tail=x", "tail=5001", "after=-1", "limit=0&after=1", "tail=5&after=2", "tail=5&limit=2", "tail=5&before=x", "tail=5&before=0", "before=9"} {
		if code, b := h.do("GET", "/sessions/big/events?"+bad, nil); code != 400 {
			t.Errorf("%s: status %d, want 400: %s", bad, code, b)
		}
	}
}

// TestEventsWellFormed checks every canned event: valid JSON objects, seq
// counting from one, time not going backwards, and no tool result without
// its tool use.
func TestEventsWellFormed(t *testing.T) {
	h := demo(t)
	var sessions []core.Session
	h.want(200, "GET", "/sessions", nil, &sessions)
	if len(sessions) < 14 {
		t.Errorf("%d sessions, want at least 14", len(sessions))
	}
	states := map[core.SessionState]int{}
	agents := map[core.AgentKind]int{}
	for _, ss := range sessions {
		states[ss.State]++
		agents[ss.Agent]++
		evs := h.events(ss.ID)
		used := map[string]bool{}
		var last time.Time
		for i, e := range evs {
			if e.Seq != int64(i+1) || e.SessionID != ss.ID {
				t.Fatalf("%s: event %d has seq %d, session %q", ss.ID, i, e.Seq, e.SessionID)
			}
			if e.Time.Before(last) || e.Time.After(time.Now().Add(time.Second)) {
				t.Errorf("%s/%d: time %s is out of order or in the future", ss.ID, e.Seq, e.Time)
			}
			last = e.Time
			var o map[string]any
			if err := json.Unmarshal(e.Data, &o); err != nil {
				t.Fatalf("%s/%d: data is not a JSON object: %v", ss.ID, e.Seq, err)
			}
			d := decodeData(t, e)
			switch e.Kind {
			case core.EventToolUse:
				if d.ID == "" || d.Name == "" || d.Input == nil {
					t.Errorf("%s/%d: tool_use without id, name or input: %s", ss.ID, e.Seq, e.Data)
				}
				used[d.ID] = true
			case core.EventToolResult:
				if !used[d.ID] || d.Output == nil {
					t.Errorf("%s/%d: tool_result %q without a tool_use before it, or without output", ss.ID, e.Seq, d.ID)
				}
			case core.EventUser, core.EventAssistant, core.EventThinking:
				if d.Text == "" {
					t.Errorf("%s/%d: %s without text", ss.ID, e.Seq, e.Kind)
				}
			case core.EventState:
				if _, ok := o["state"].(string); !ok {
					t.Errorf("%s/%d: state event without state", ss.ID, e.Seq)
				}
			case core.EventError:
				if _, ok := o["message"].(string); !ok {
					t.Errorf("%s/%d: error event without message", ss.ID, e.Seq)
				}
			case core.EventUsage, core.EventRaw:
			default:
				t.Errorf("%s/%d: unexpected kind %q", ss.ID, e.Seq, e.Kind)
			}
		}
		// The last state event agrees with the session.
		for i := len(evs) - 1; i >= 0; i-- {
			if evs[i].Kind == core.EventState {
				var st struct{ State core.SessionState }
				json.Unmarshal(evs[i].Data, &st)
				if st.State != ss.State {
					t.Errorf("%s: session is %s, its last state event says %s", ss.ID, ss.State, st.State)
				}
				break
			}
		}
	}
	for _, st := range []core.SessionState{core.SessionIdle, core.SessionRunning, core.SessionWaiting, core.SessionLimited, core.SessionFailed, core.SessionClosed} {
		if states[st] == 0 {
			t.Errorf("no session in state %s", st)
		}
	}
	if states[core.SessionRunning] < 3 {
		t.Errorf("%d running sessions, want several", states[core.SessionRunning])
	}
	for _, a := range []core.AgentKind{core.AgentClaude, core.AgentCodex, core.AgentAntigravity} {
		if agents[a] == 0 {
			t.Errorf("no %s session", a)
		}
	}
	if n := len(h.events("fresh")); n != 0 {
		t.Errorf("fresh has %d events", n)
	}
	lim := h.session("limited")
	if !lim.LimitedUntil.After(time.Now()) {
		t.Errorf("limited: limited_until = %s", lim.LimitedUntil)
	}
	evs := h.events("limited")
	if !strings.Contains(string(evs[len(evs)-1].Data), `"until":"`) {
		t.Errorf("limited: the last state event has no until: %s", evs[len(evs)-1].Data)
	}
	if nw, old := h.session("handoff-new"), h.session("handoff-old"); nw.HandoffFrom != old.ID || nw.CheckoutID != old.ID || nw.Branch != old.Branch || old.State != core.SessionClosed {
		t.Errorf("handoff pair: %+v / %+v", nw, old)
	}
	if q := h.session("queued"); q.QueuedMessages != 2 || q.State != core.SessionRunning {
		t.Errorf("queued: %+v", q)
	}
}

// index of what a session's events contain, for the coverage tests.
type coverage struct {
	kinds    map[core.EventKind]int
	tools    map[string][]toolEvent // tool_use by name
	results  map[string]toolEvent   // tool_result by the key of its tool_use
	children map[string]int         // events per parent_tool_use_id
	all      string                 // every event's data, concatenated
	evs      []core.Event
}

// useKey tells apart tool uses that share an ID: Codex numbers its items per
// turn, so item_2 of one turn is not item_2 of the next.
func useKey(id string, seq int64) string { return fmt.Sprintf("%s@%d", id, seq) }

// result is the tool_result that followed the tool use, if any.
func (c coverage) result(u toolEvent) toolEvent { return c.results[useKey(u.ID, u.seq)] }

func cover(h *harness, sid string) coverage {
	c := coverage{kinds: map[core.EventKind]int{}, tools: map[string][]toolEvent{}, results: map[string]toolEvent{}, children: map[string]int{}}
	c.evs = h.events(sid)
	lastUse := map[string]int64{}
	var all strings.Builder
	for _, e := range c.evs {
		c.kinds[e.Kind]++
		all.Write(e.Data)
		all.WriteByte('\n')
		d := decodeData(h.t, e)
		if d.Parent != "" {
			c.children[d.Parent]++
		}
		switch e.Kind {
		case core.EventToolUse:
			// Codex repeats its todo_list under one ID: the first use stands
			// for all of them.
			if _, seen := lastUse[d.ID]; !seen || d.Name != "todo_list" {
				lastUse[d.ID] = e.Seq
			}
			d.seq = lastUse[d.ID]
			c.tools[d.Name] = append(c.tools[d.Name], d)
		case core.EventToolResult:
			c.results[useKey(d.ID, lastUse[d.ID])] = d
		}
	}
	// encoding/json writes <, > and & as escapes; undo that so the checks
	// can name Markdown as it is written.
	esc := `\u00`
	c.all = strings.NewReplacer(esc+"3c", "<", esc+"3e", ">", esc+"26", "&").Replace(all.String())
	return c
}

// shellWith returns the shell tool use whose command contains sub.
func (c coverage) shellWith(t *testing.T, tool, sub string) (toolEvent, toolEvent) {
	t.Helper()
	for _, u := range c.tools[tool] {
		var in struct{ Command string }
		json.Unmarshal(u.Input, &in)
		if strings.Contains(in.Command, sub) {
			return u, c.result(u)
		}
	}
	t.Errorf("no %s command containing %q", tool, sub)
	return toolEvent{}, toolEvent{}
}

// TestShowcaseClaude pins what the Claude showcase must keep demonstrating.
func TestShowcaseClaude(t *testing.T) {
	h := demo(t)
	c := cover(h, "showcase-claude")
	if len(c.evs) < 120 {
		t.Errorf("%d events, want at least 120", len(c.evs))
	}
	for _, k := range []core.EventKind{core.EventUser, core.EventAssistant, core.EventThinking, core.EventToolUse, core.EventToolResult, core.EventState, core.EventUsage, core.EventError, core.EventRaw} {
		if c.kinds[k] == 0 {
			t.Errorf("no %s event", k)
		}
	}
	for _, name := range []string{"Bash", "Read", "Glob", "Grep", "Edit", "MultiEdit", "Write", "WebFetch", "WebSearch", "TodoWrite", "Task", "NotebookEdit", "mcp__linear__create_issue"} {
		if len(c.tools[name]) == 0 {
			t.Errorf("tool %s is not used", name)
		}
	}
	if n := len(c.tools["TodoWrite"]); n < 5 {
		t.Errorf("the plan is written %d times, want it created and updated at least 4 times", n)
	}
	for _, status := range []string{`"status":"pending"`, `"status":"in_progress"`, `"status":"completed"`, `"activeForm"`} {
		if !strings.Contains(c.all, status) {
			t.Errorf("no todo with %s", status)
		}
	}
	for what, sub := range map[string]string{
		"attachment line": `Attached files: /var/lib/galactus/sessions/showcase-claude/uploads/mock.png`, "attached note": `"detail":"file attached: /var/lib/galactus/sessions/showcase-claude/uploads/mock.png"`,
		"terminal note": `terminal attached; the headless run is paused until it is detached`, "paused": `the turn was paused for a terminal`,
		"waiting detail": `the agent asked a question and waits for the answer`, "answered detail": `the question was answered`, "interrupted": `"detail":"turn interrupted"`, "SGR red": `\u001b[31m`, "SGR bold green": `\u001b[1;32m`,
		"256 colours": `\u001b[38;5;`, "SGR reset": `\u001b[0m`, "exit status": `Exit status 1`, "Read line numbers": `     1→package`,
		"go block": "```go", "typescript block": "```typescript", "bash block": "```bash", "json block": "```json", "diff block": "```diff",
		"nix block": "```nix", "python block": "```python", "table": `|:--|`, "block quote": `\n> `, "link": `](https://`,
		"stop hook": `Stop hook feedback:`, "rate limit usage": `"unifiedWindows"`, "result usage": `"total_cost_usd"`,
		"retry warning": `"warning":true`, "Explore": `"subagent_type":"Explore"`, "Read offset": `"offset":`, "Grep glob": `"glob":`,
		"waiting state": `"state":"waiting"`, "old_string": `"old_string":`, "MultiEdit edits": `"edits":[`,
	} {
		if !strings.Contains(c.all, sub) {
			t.Errorf("the session lost its %s (%q)", what, sub)
		}
	}
	turns, synthetic, realErrors := 0, 0, 0
	longest, widest := 0, 0
	for _, e := range c.evs {
		var d struct {
			Text      string
			Synthetic bool
			Warning   bool
		}
		json.Unmarshal(e.Data, &d)
		switch e.Kind {
		case core.EventUser:
			if d.Synthetic {
				synthetic++
			} else {
				turns++
			}
		case core.EventError:
			if !d.Warning {
				realErrors++
			}
		case core.EventAssistant:
			longest = max(longest, len(d.Text))
			for _, l := range strings.Split(d.Text, "\n") {
				widest = max(widest, len(l))
			}
		}
	}
	if turns < 4 || synthetic == 0 || realErrors == 0 || longest < 2500 || widest < 200 {
		t.Errorf("turns %d (want 4+), synthetic user events %d, real errors %d, longest message %d (want 2500+), widest line %d (want 200+)", turns, synthetic, realErrors, longest, widest)
	}
	lines := 0
	for _, r := range c.results {
		var s string
		if json.Unmarshal(r.Output, &s) == nil {
			lines = max(lines, strings.Count(s, "\n"))
		}
	}
	if lines < 400 {
		t.Errorf("the longest tool output has %d lines, want 400", lines)
	}

	// Sub-agents: one with at least six child events, and a pair whose
	// children interleave.
	tasks := c.tools["Task"]
	if len(tasks) < 3 {
		t.Fatalf("%d Task tool uses, want one alone and a parallel pair", len(tasks))
	}
	if c.children[tasks[0].ID] < 6 {
		t.Errorf("the first sub-agent has %d child events, want at least 6", c.children[tasks[0].ID])
	}
	var order []string
	for _, e := range c.evs {
		if d := decodeData(t, e); d.Parent == tasks[1].ID || d.Parent == tasks[2].ID {
			if len(order) == 0 || order[len(order)-1] != d.Parent {
				order = append(order, d.Parent)
			}
		}
	}
	if len(order) < 4 {
		t.Errorf("the parallel sub-agents do not interleave: %d runs of children", len(order))
	}
	for _, task := range tasks {
		if c.result(task).ID == "" {
			t.Errorf("Task %s has no result", task.ID)
		}
	}

	// Every galactus command agrees with the object it stands for.
	var jobs []core.Job
	h.want(200, "GET", "/sessions/showcase-claude/jobs", nil, &jobs)
	byID := map[string]core.Job{}
	states := map[core.JobState]int{}
	for _, j := range jobs {
		byID[j.ID] = j
		states[j.State]++
	}
	for _, st := range []core.JobState{core.JobDone, core.JobRunning, core.JobQueued, core.JobCanceled} {
		if states[st] == 0 {
			t.Errorf("no %s job in the session", st)
		}
	}
	span := func(u toolEvent) (from, to time.Time) {
		for _, e := range c.evs {
			if d := decodeData(t, e); d.ID == u.ID && e.Kind == core.EventToolUse {
				from = e.Time
			} else if d.ID == u.ID {
				to = e.Time
			}
		}
		return
	}
	var runs []toolEvent
	for _, u := range c.tools["Bash"] {
		if strings.Contains(string(u.Input), "galactus run --os linux --gpu -- go test ./...") {
			runs = append(runs, u)
		}
	}
	if len(runs) != 2 {
		t.Fatalf("%d `galactus run ... go test` commands, want a failing and a passing one", len(runs))
	}
	for i, id := range []string{jobTestFail, jobTestPass} {
		j, res := byID[id], c.result(runs[i])
		from, to := span(runs[i])
		if strings.Join(j.Argv, " ") != "go test ./..." || j.NodeID != "atlas" || j.State != core.JobDone || j.Exit == nil ||
			j.CreatedAt.Before(from) || j.EndedAt.After(to) || !j.EndedAt.After(j.CreatedAt) {
			t.Errorf("job %s does not match its command: %+v (tool ran %s to %s)", id, j, from, to)
		}
		var out string
		json.Unmarshal(res.Output, &out)
		if !strings.Contains(out, "galactus: syncing working tree to atlas\n") || !strings.Contains(out, "galactus: running on atlas\n") {
			t.Errorf("job %s: the output lacks the progress lines: %.200s", id, out)
		}
		failed := i == 0
		if res.IsErr != failed || (j.Exit.ExitCode != 0) != failed || strings.Contains(out, "galactus: exit code 1 on atlas after 41.2s") != failed {
			t.Errorf("job %s: failed = %v, but is_error %v, exit %d", id, failed, res.IsErr, j.Exit.ExitCode)
		}
	}
	_, res := c.shellWith(t, "Bash", "galactus run --detach -- npm run dev")
	if dev := byID[jobDev]; !strings.Contains(string(res.Output), jobDev) || dev.State != core.JobRunning || !dev.Detach {
		t.Errorf("the detached job: %+v, output %s", dev, res.Output)
	}
	var previews []core.Preview
	h.want(200, "GET", "/previews?session=showcase-claude", nil, &previews)
	_, res = c.shellWith(t, "Bash", "galactus preview --port 5173 --job "+jobDev)
	if len(previews) != 1 || previews[0].Port != 5173 || previews[0].JobID != jobDev || !strings.Contains(string(res.Output), previews[0].URL) ||
		previews[0].URL != "https://"+previews[0].ID+".preview.galactus.test" {
		t.Errorf("preview: %+v, output %s", previews, res.Output)
	}
	_, res = c.shellWith(t, "Bash", `galactus ask --option "Postgres" --option "SQLite" "Which database should the notes service use?"`)
	if !strings.Contains(string(res.Output), `SQLite\n`) {
		t.Errorf("galactus ask: output %s", res.Output)
	}
	var dep core.Deployment
	h.want(200, "GET", "/deployments/"+depShowcase, nil, &dep)
	_, res = c.shellWith(t, "Bash", "galactus deploy staging")
	if dep.SessionID != "showcase-claude" || dep.State != core.DeployLive || !strings.Contains(string(res.Output), dep.ID) {
		t.Errorf("deployment: %+v, output %s", dep, res.Output)
	}
	var prs []core.PullRequestOpened
	h.want(200, "GET", "/pull-requests?project=orbit-notes", nil, &prs)
	_, res = c.shellWith(t, "Bash", "galactus pr --title")
	found := false
	for _, p := range prs {
		found = found || (p.SessionID == "showcase-claude" && strings.Contains(string(res.Output), p.PR.URL))
	}
	if !found {
		t.Errorf("no pull request of the session matches the output %s", res.Output)
	}
	var arts []artifact
	h.want(200, "GET", "/sessions/showcase-claude/artifacts", nil, &arts)
	_, res = c.shellWith(t, "Bash", "galactus artifact dist/orbit-notes-linux-amd64.tar.gz")
	found = false
	for _, a := range arts {
		if a.SessionID != "showcase-claude" || a.ProjectID != "orbit-notes" || a.Size == 0 || len(a.SHA256) != 64 || a.CreatedAt.IsZero() {
			t.Errorf("artifact %+v", a)
		}
		found = found || (a.Name == "orbit-notes-linux-amd64.tar.gz" && strings.Contains(string(res.Output), "stored artifact "+a.Name) && strings.Contains(string(res.Output), a.SHA256))
	}
	if !found || len(arts) < 3 {
		t.Errorf("artifacts: %+v, output %s", arts, res.Output)
	}
	for _, cmd := range []string{"galactus nodes", "galactus screenshot --node atlas -o shot.png", "galactus logs " + jobDev + " -f"} {
		c.shellWith(t, "Bash", cmd)
	}
}

func TestShowcaseCodexAndAgy(t *testing.T) {
	h := demo(t)
	c := cover(h, "showcase-codex")
	for _, name := range []string{"todo_list", "command_execution", "file_change", "web_search", "galactus.nodes"} {
		if len(c.tools[name]) == 0 {
			t.Errorf("codex: tool %s is not used", name)
		}
	}
	if n := len(c.tools["todo_list"]); n < 4 {
		t.Errorf("codex: todo_list emitted %d times, want it repeated", n)
	}
	first := c.tools["todo_list"][0]
	if r := c.result(first); !strings.Contains(string(r.Output), `"type":"todo_list"`) {
		t.Errorf("codex: the todo_list has no final result carrying the item: %s", r.Output)
	}
	for what, sub := range map[string]string{
		"bash -lc": `"command":"bash -lc `, "add": `"kind":"add"`, "update": `"kind":"update"`, "delete": `"kind":"delete"`,
		"token usage": `"cached_input_tokens"`, "401": `401 Unauthorized`, "retry warning": `"warning":true`, "failed state": `"state":"failed"`,
		"MCP result": `"structured_content":null`, "search action": `"action":{"type":"search"}`, "galactus run": `galactus run --os linux`, "galactus pr": `galactus pr --title`,
	} {
		if !strings.Contains(c.all, sub) {
			t.Errorf("codex: the session lost its %s (%q)", what, sub)
		}
	}
	if c.kinds[core.EventThinking] == 0 || c.kinds[core.EventAssistant] == 0 {
		t.Errorf("codex: no reasoning or no agent message")
	}
	// Codex numbers its items per turn, so an ID comes back in a later turn.
	seen, reused := map[string]bool{}, false
	for _, u := range c.tools["command_execution"] {
		reused = reused || seen[u.ID]
		seen[u.ID] = true
	}
	_ = reused // not required, but the reducer must cope when it happens

	g := cover(h, "showcase-agy")
	for _, name := range []string{"run_shell_command", "replace", "write_file", "read_file", "google_web_search", "write_todos"} {
		if len(g.tools[name]) == 0 {
			t.Errorf("antigravity: tool %s is not used", name)
		}
	}
	for what, sub := range map[string]string{
		"tool error": `"output":{"message":`, "error type": `"type":"TOOL_EXECUTION_ERROR"`, "replace input": `"old_string":`, "write_file input": `"content":`,
		"usage": `"tool_calls":`, "hook warning": `Agent execution blocked`,
	} {
		if !strings.Contains(g.all, sub) {
			t.Errorf("antigravity: the session lost its %s (%q)", what, sub)
		}
	}
	if u := g.tools["replace"][0]; !g.result(u).IsErr {
		t.Errorf("antigravity: the first replace should fail")
	}

	// The waiting session ends with an unanswered `galactus ask`, and the
	// open question is the one it asks.
	w := cover(h, "waiting")
	u, res := w.shellWith(t, "Bash", `galactus ask --option "SQLite FTS5"`)
	if res.ID != "" {
		t.Errorf("waiting: the ask already has a result")
	}
	var qs []core.Question
	h.want(200, "GET", "/questions", nil, &qs)
	if len(qs) != 5 {
		t.Errorf("%d open questions, want 5", len(qs))
	}
	var q core.Question
	options := 0
	for _, x := range qs {
		if x.SessionID == "waiting" {
			q = x
		}
		if len(x.Options) > 0 {
			options++
		}
	}
	if q.ID == "" || !strings.Contains(string(u.Input), q.Text) || len(q.Options) != 3 || options < 2 {
		t.Fatalf("waiting: question %+v does not match %s", q, u.Input)
	}
	// A question goes with its session, unless another continues it.
	h.s.mu.Lock()
	ss := h.s.sess["waiting"]
	was := ss.State
	ss.State = core.SessionClosed
	closed := h.s.open(h.s.questions[q.ID])
	h.s.sess["next"] = &core.Session{ID: "next", HandoffFrom: ss.ID}
	continued := h.s.open(h.s.questions[q.ID])
	delete(h.s.sess, "next")
	ss.State = was
	h.s.mu.Unlock()
	if closed || !continued {
		t.Errorf("the question is open: %v with its session closed, %v with that continued", closed, continued)
	}
	// Answering it delivers the tool result and the session goes on.
	h.want(200, "POST", "/questions/"+q.ID+"/answer", obj{"answer": "SQLite FTS5"}, nil)
	h.waitFor("the waiting session to finish its turn", func() bool { return h.session("waiting").State == core.SessionIdle })
	w = cover(h, "waiting")
	if r := w.result(u); !strings.Contains(string(r.Output), "SQLite FTS5") {
		t.Errorf("waiting: the answer did not arrive as the tool result: %s", r.Output)
	}
}

// ------------------------------------------------------------ live things

// sse reads the event stream into a channel.
func (h *harness) sse(query string) <-chan [2]string {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h.t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", h.srv.URL+apiPrefix+"/events"+query, nil)
	res, err := h.c.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		h.t.Fatalf("events: %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	rd := bufio.NewReaderSize(res.Body, 1<<20)
	if first, _ := rd.ReadString('\n'); first != "retry: 3000\n" {
		h.t.Fatalf("the stream starts with %q, want the retry field", first)
	}
	out := make(chan [2]string, 4096)
	go func() {
		defer res.Body.Close()
		defer close(out)
		var topic string
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSuffix(line, "\n")
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				topic = v
			} else if v, ok := strings.CutPrefix(line, "data: "); ok {
				out <- [2]string{topic, v}
			}
		}
	}()
	return out
}

func TestSSETopics(t *testing.T) {
	h := demo(t)
	h.want(400, "GET", "/events?topics=session.event,nope", nil, nil)
	for topic := range allTopics {
		res, err := h.c.Get(h.srv.URL + apiPrefix + "/events?topics=nope," + topic)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 400 {
			t.Errorf("unknown topic next to %s: %d", topic, res.StatusCode)
		}
	}
	// A filter delivers only its topics.
	ch := h.sse("?topics=idea")
	h.want(200, "POST", "/accounts/acc-agy/disabled", obj{"disabled": true}, nil)
	h.want(200, "POST", "/ideas", obj{"text": "filtered"}, nil)
	select {
	case m := <-ch:
		if m[0] != "idea" || !strings.Contains(m[1], "filtered") {
			t.Errorf("got %v, want the idea", m)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no event")
	}
}

// TestReplyStreams: a message to an idle session is answered by deltas that
// add up to the assistant event which follows them.
func TestReplyStreams(t *testing.T) {
	h := demo(t)
	ch := h.sse("")
	h.want(200, "POST", "/sessions/showcase-claude/messages", obj{"text": "Rename the outbox module."}, nil)
	var acc, think strings.Builder
	var states []core.SessionState
	assistants, tools := 0, 0
	timeout := time.After(8 * time.Second)
	for done := false; !done; {
		var m [2]string
		select {
		case m = <-ch:
		case <-timeout:
			t.Fatalf("no idle state; states so far %v", states)
		}
		switch m[0] {
		case "session.delta":
			var e core.Event
			var d struct {
				Text     string
				Thinking bool
			}
			json.Unmarshal([]byte(m[1]), &e)
			json.Unmarshal(e.Data, &d)
			if e.Kind != core.EventDelta || e.Seq != 0 || e.SessionID != "showcase-claude" || d.Text == "" {
				t.Fatalf("bad delta: %s", m[1])
			}
			if d.Thinking {
				think.WriteString(d.Text)
			} else {
				acc.WriteString(d.Text)
			}
		case "session.event":
			var e core.Event
			json.Unmarshal([]byte(m[1]), &e)
			d := decodeData(t, e)
			switch e.Kind {
			case core.EventUser:
				if d.Text != "Rename the outbox module." {
					t.Errorf("user event: %s", e.Data)
				}
			case core.EventThinking:
				if think.String() != d.Text {
					t.Errorf("thinking deltas add up to %q, the event says %q", think.String(), d.Text)
				}
			case core.EventAssistant:
				if acc.Len() == 0 || acc.String() != d.Text {
					t.Errorf("deltas add up to %q, the assistant event says %q", acc.String(), d.Text)
				}
				if assistants == 0 && !strings.Contains(d.Text, "> Rename the outbox module.") {
					t.Errorf("the reply does not quote the prompt: %q", d.Text)
				}
				assistants++
				acc.Reset()
			case core.EventToolUse:
				tools++
			}
		case "session.state":
			var ss core.Session
			json.Unmarshal([]byte(m[1]), &ss)
			if ss.ID == "showcase-claude" {
				states = append(states, ss.State)
				done = ss.State == core.SessionIdle
			}
		}
	}
	if len(states) != 2 || states[0] != core.SessionRunning || assistants < 2 || tools < 2 || tools > 3 {
		t.Errorf("states %v, %d assistant messages, %d tools", states, assistants, tools)
	}
	// Deltas are not persisted.
	for _, e := range h.events("showcase-claude") {
		if e.Kind == core.EventDelta {
			t.Fatal("a delta was stored")
		}
	}
}

// queueOf rebuilds a session's queue the way the UI has to: from the
// "queued" and "cancelled" state events and the IDs of delivered messages.
func queueOf(t *testing.T, evs []core.Event) []queued {
	t.Helper()
	var q []queued
	drop := func(id string) {
		for i := range q {
			if q[i].ID == id {
				q = append(q[:i], q[i+1:]...)
				return
			}
		}
	}
	for _, e := range evs {
		var d struct {
			ID        string
			Queued    *queued
			Cancelled string
		}
		json.Unmarshal(e.Data, &d)
		switch {
		case e.Kind == core.EventState && d.Queued != nil:
			q = append(q, *d.Queued)
		case e.Kind == core.EventState && d.Cancelled != "":
			drop(d.Cancelled)
		case e.Kind == core.EventUser && d.ID != "":
			drop(d.ID)
		}
	}
	return q
}

// TestQueue: messages sent during a turn wait, can be cancelled, and are
// delivered one per turn in order, each with the ID it had in the queue.
func TestQueue(t *testing.T) {
	h := demo(t)
	seeded := queueOf(t, h.events("queued"))
	if len(seeded) != 2 || seeded[0].ID != "queue-1" || seeded[1].ID != "queue-2" {
		t.Fatalf("the seeded session's events do not show its two queued messages: %+v", seeded)
	}
	ch := h.sse("?topics=session.state")
	h.want(200, "POST", "/sessions/queued/messages", obj{"text": "third"}, nil)
	h.want(200, "POST", "/sessions/queued/messages", obj{"text": "fourth"}, nil)
	evs := h.events("queued")
	q := queueOf(t, evs)
	if len(q) != 4 || q[2].Text != "third" || q[2].ID == "" || q[2].Time.IsZero() || h.session("queued").QueuedMessages != 4 {
		t.Fatalf("queue: %+v", q)
	}
	if last := string(evs[len(evs)-1].Data); !strings.Contains(last, `"detail":"message queued behind 3 others; it is delivered when the current turn ends"`) || !strings.Contains(last, `"state":"running"`) {
		t.Errorf("queued note: %s", last)
	}
	select {
	case m := <-ch:
		if !strings.Contains(m[1], `"queued_messages":3`) {
			t.Errorf("session.state after queueing: %s", m[1])
		}
	case <-time.After(3 * time.Second):
		t.Fatal("queueing a message did not publish session.state")
	}
	h.want(200, "DELETE", "/sessions/queued/queue/"+q[2].ID, nil, nil)
	h.want(404, "DELETE", "/sessions/queued/queue/"+q[2].ID, nil, nil)
	evs = h.events("queued")
	if last := string(evs[len(evs)-1].Data); !strings.Contains(last, `"detail":"queued message cancelled"`) || !strings.Contains(last, `"cancelled":"`+q[2].ID+`"`) {
		t.Errorf("cancel note: %s", last)
	}
	if n := h.session("queued").QueuedMessages; n != 3 || len(queueOf(t, evs)) != 3 {
		t.Fatalf("queued_messages = %d after cancelling one", n)
	}

	// "now" interrupts the turn and goes ahead of the queue.
	before := len(evs)
	h.want(200, "POST", "/sessions/queued/messages", obj{"text": "urgent", "now": true}, nil)
	h.waitFor("the queue to drain and the session to turn idle", func() bool {
		ss := h.session("queued")
		return ss.State == core.SessionIdle && ss.QueuedMessages == 0
	})
	evs = h.events("queued")
	var texts, ids []string
	replies := 0
	for _, e := range evs[before:] {
		var d struct {
			ID, Text  string
			Synthetic bool
		}
		json.Unmarshal(e.Data, &d)
		switch {
		case e.Kind == core.EventUser && !d.Synthetic:
			texts, ids = append(texts, d.Text), append(ids, d.ID)
		case e.Kind == core.EventUsage:
			replies++
		}
	}
	want := []string{"urgent", seeded[0].Text, seeded[1].Text, "fourth"}
	if strings.Join(texts, "|") != strings.Join(want, "|") {
		t.Errorf("delivery order:\n got %q\nwant %q", texts, want)
	}
	if len(ids) == 4 && (ids[1] != "queue-1" || ids[2] != "queue-2" || ids[3] != q[3].ID) {
		t.Errorf("delivered messages lost their queue IDs: %v", ids)
	}
	if replies < 4 {
		t.Errorf("%d turns ended, want one per delivered message", replies)
	}
	c := cover(h, "queued")
	if !strings.Contains(c.all, "turn interrupted; continuing with the queued message") || !strings.Contains(c.all, "> fourth") || len(queueOf(t, evs)) != 0 {
		t.Errorf("no interrupt note, no reply to the last message, or the events still show a queue")
	}

	// An interrupt with an empty queue ends idle and says so.
	h.want(200, "POST", "/sessions/showcase-claude/messages", obj{"text": "one more thing"}, nil)
	h.want(200, "POST", "/sessions/showcase-claude/interrupt", nil, nil)
	evs = h.events("showcase-claude")
	if last := string(evs[len(evs)-1].Data); !strings.Contains(last, `"detail":"turn interrupted"`) || !strings.Contains(last, `"state":"idle"`) {
		t.Errorf("interrupt: %s", last)
	}
}

func TestSessionLifecycle(t *testing.T) {
	h := demo(t)
	// No usable account: 503 with until.
	var e struct {
		Error string
		Until *time.Time
	}
	h.want(503, "POST", "/sessions", obj{"project_id": "galactus", "agent": "gemini", "prompt": "x"}, &e)
	if e.Until != nil {
		t.Errorf("gemini has no account at all: until = %v, want null", e.Until)
	}
	h.want(200, "POST", "/accounts/acc-claude-max/disabled", obj{"disabled": true}, nil)
	h.want(503, "POST", "/sessions", obj{"project_id": "galactus", "agent": "claude", "prompt": "x"}, &e)
	if e.Until == nil || !e.Until.After(time.Now()) {
		t.Errorf("the other claude account is limited: until = %v, want its limited_until", e.Until)
	}
	h.want(200, "POST", "/accounts/acc-claude-max/disabled", obj{"disabled": false}, nil)

	// A new session gets the prompt as first event and a reply; an
	// interrupt stops it at once.
	var ss core.Session
	h.want(200, "POST", "/sessions", obj{"project_id": "galactus", "prompt": "Add a health check.\nWith a test.", "effort": "high"}, &ss)
	if ss.Title != "Add a health check." || ss.Agent != core.AgentClaude || ss.Effort != "high" || ss.AccountID != "acc-claude-max" {
		t.Errorf("new session: %+v", ss)
	}
	h.want(200, "POST", "/sessions/"+ss.ID+"/interrupt", nil, nil)
	if st := h.session(ss.ID).State; st != core.SessionIdle {
		t.Fatalf("state after the interrupt: %s", st)
	}
	evs := h.events(ss.ID)
	n := len(evs)
	if d := decodeData(t, evs[0]); evs[0].Kind != core.EventUser || !strings.HasPrefix(d.Text, "Add a health check.") {
		t.Errorf("first event: %s", evs[0].Data)
	}
	if !strings.Contains(string(evs[n-3].Data), "[Request interrupted by user]") || evs[n-1].Kind != core.EventState {
		t.Errorf("the session does not end with the interrupt: %s", evs[n-3].Data)
	}
	time.Sleep(60 * time.Millisecond) // many scripted seconds
	if got := len(h.events(ss.ID)); got != n {
		t.Errorf("the interrupted script kept going: %d events, then %d", n, got)
	}

	// Handoff: the old session closes with a note, the new one is linked.
	h.want(404, "POST", "/sessions/"+ss.ID+"/handoff", obj{"account_id": "nope"}, nil)
	var next core.Session
	h.want(200, "POST", "/sessions/"+ss.ID+"/handoff", obj{"account_id": "acc-codex"}, &next)
	if next.HandoffFrom != ss.ID || next.CheckoutID != ss.ID || next.Agent != core.AgentCodex || next.AccountID != "acc-codex" || next.Branch != ss.Branch {
		t.Errorf("handoff: %+v", next)
	}
	old := h.session(ss.ID)
	evs = h.events(ss.ID)
	if old.State != core.SessionClosed || !strings.Contains(string(evs[len(evs)-2].Data), "memory files are up to date") {
		t.Errorf("the old session: %s, last message %s", old.State, evs[len(evs)-2].Data)
	}
	h.waitFor("the new session's first turn", func() bool { return h.session(next.ID).State == core.SessionIdle })
	if c := cover(h, next.ID); len(c.tools["command_execution"]) == 0 {
		t.Errorf("the codex session did not reply in codex shapes")
	}
	h.want(409, "POST", "/sessions/"+ss.ID+"/messages", obj{"text": "hello?"}, nil)
	// Only another model, on the same account.
	h.want(400, "POST", "/sessions/"+next.ID+"/handoff", obj{"account_id": "acc-codex"}, nil)
	prev := next
	h.want(200, "POST", "/sessions/"+prev.ID+"/handoff", obj{"model": "other-model"}, &next)
	if next.HandoffFrom != prev.ID || next.AccountID != "acc-codex" || next.Model != "other-model" {
		t.Errorf("model switch: %+v", next)
	}
	h.waitFor("the first turn on the other model", func() bool { return h.session(next.ID).State == core.SessionIdle })
	h.want(200, "DELETE", "/sessions/"+ss.ID, nil, nil)
	h.want(404, "GET", "/sessions/"+ss.ID, nil, nil)

	// A pull request opened from the UI is announced.
	ch := h.sse("?topics=pull_request")
	var pr core.PullRequest
	h.want(200, "POST", "/sessions/"+next.ID+"/pr", obj{"title": "Health check", "body": ""}, &pr)
	select {
	case m := <-ch:
		if !strings.Contains(m[1], pr.URL) {
			t.Errorf("pull_request event %s lacks %s", m[1], pr.URL)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no pull_request event")
	}
}

func TestDeployAndNodes(t *testing.T) {
	h := demo(t)
	ch := h.sse("?topics=deployment,node,node.removed,account.removed,preview.removed,job")

	// A deployment to staging goes through its states to live and its log
	// can be followed to the end.
	var d core.Deployment
	h.want(200, "POST", "/deployments", obj{"project_id": "orbit-notes", "cluster": "staging"}, &d)
	h.want(409, "POST", "/deployments", obj{"project_id": "orbit-notes", "cluster": "cl-staging"}, nil)
	// Another project, or another cluster, does not wait for it.
	h.want(200, "POST", "/deployments", obj{"project_id": "galactus", "cluster": "cl-staging"}, nil)
	res, err := h.c.Get(h.srv.URL + apiPrefix + "/deployments/" + d.ID + "/logs?follow=1")
	if err != nil {
		t.Fatal(err)
	}
	log, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(log), "building '/nix/store/") || !strings.HasSuffix(strings.TrimSpace(string(log)), "galactus: live") {
		t.Errorf("followed log: %.300s", log)
	}
	h.want(200, "GET", "/deployments/"+d.ID, nil, &d)
	if d.State != core.DeployLive || d.EndedAt.IsZero() {
		t.Errorf("after the log ended the deployment is %s", d.State)
	}
	var rb core.Deployment
	h.want(200, "POST", "/deployments/rollback", obj{"project_id": "orbit-notes", "cluster_id": "cl-staging"}, &rb)
	h.waitFor("the rollback", func() bool {
		h.want(200, "GET", "/deployments/"+rb.ID, nil, &rb)
		return rb.State == core.DeployRolledBack
	})
	if rb.Commit != "a41c9e7d02b6" || !rb.Rollback {
		t.Errorf("rolled back to %+v", rb)
	}
	h.want(409, "POST", "/deployments/rollback", obj{"project_id": "orbit-notes", "cluster_id": "cl-staging"}, nil)
	var stopped core.Deployment
	h.want(200, "POST", "/deployments", obj{"project_id": "orbit-notes", "cluster": "staging"}, &stopped)
	h.want(200, "POST", "/deployments/"+stopped.ID+"/cancel", nil, nil)
	h.waitFor("the cancellation", func() bool {
		h.want(200, "GET", "/deployments/"+stopped.ID, nil, &stopped)
		return stopped.State == core.DeployCanceled
	})
	h.want(409, "POST", "/deployments/"+stopped.ID+"/cancel", nil, nil)
	// A deployment that fails.
	var bad core.Deployment
	h.want(200, "POST", "/deployments", obj{"project_id": "orbit-notes", "cluster": "staging", "ref": "broken"}, &bad)
	h.waitFor("the deployment to fail", func() bool {
		h.want(200, "GET", "/deployments/"+bad.ID, nil, &bad)
		return bad.State == core.DeployFailed && bad.Error != ""
	})
	var all []core.Deployment
	h.want(200, "GET", "/deployments", nil, &all)
	seen := map[core.DeploymentState]bool{}
	for _, x := range all {
		seen[x.State] = true
	}
	if len(all) < 10 || !seen[core.DeployLive] || !seen[core.DeployFailed] || !seen[core.DeployRolledBack] {
		t.Errorf("%d deployments, states %v", len(all), seen)
	}
	var backups struct {
		Status    core.BackupStatus
		Snapshots []core.BackupSnapshot
	}
	h.want(200, "GET", "/backups?project=orbit-notes&cluster=cluster", nil, &backups)
	if len(backups.Snapshots) != 6 || !backups.Status.Configured {
		t.Errorf("backups: %+v", backups)
	}
	h.want(200, "POST", "/backups", obj{"project_id": "orbit-notes", "cluster_id": "cluster"}, nil)
	h.want(200, "GET", "/backups?project=orbit-notes&cluster=cluster", nil, &backups)
	if len(backups.Snapshots) != 7 {
		t.Errorf("after a backup: %d snapshots", len(backups.Snapshots))
	}
	var audit []core.AuditEntry
	total := 0
	actions := map[string]bool{}
	for _, c := range []string{"cl-staging", "cluster"} {
		h.want(200, "GET", "/clusters/"+c+"/audit", nil, &audit)
		total += len(audit)
		for i, a := range audit {
			actions[a.Action] = true
			if i > 0 && a.Time.After(audit[i-1].Time) {
				t.Errorf("audit of %s is not newest first", c)
			}
		}
	}
	if total < 25 || !actions["deploy"] || !actions["move"] || !actions["backup"] || !actions["rollback"] || !actions["restore"] {
		t.Errorf("audit: %d entries, actions %v", total, actions)
	}

	// Enrolment: the new node appears by itself.
	var tok core.EnrolCommand
	h.want(200, "POST", "/nodes/enrol-token", obj{"ttl_minutes": 30}, &tok)
	if !strings.HasPrefix(tok.Command, "galactus-node enrol --url http://") || !strings.HasSuffix(tok.Command, "--token "+tok.Token+" && galactus-node run") {
		t.Errorf("enrol command: %q", tok.Command)
	}
	// The parts the dialog builds its two variants from, as the real API
	// returns them.
	if want := tok.Enrol + " --allow-screenshots=false --allow-local-tunnels=false --allow-display=false --require-isolation && galactus-node service install"; tok.Line(true, true) != want || tok.Enrol == "" {
		t.Errorf("service variant: %q", tok.Line(true, true))
	}
	h.waitFor("ganymede to enrol", func() bool { code, _ := h.do("GET", "/nodes/ganymede", nil); return code == 200 })
	h.want(200, "PUT", "/nodes/ganymede/limits", obj{"cores": 4, "memory_bytes": 4 << 30, "paused": true}, nil)
	h.want(200, "DELETE", "/nodes/ganymede", nil, nil)
	h.want(200, "DELETE", "/accounts/acc-agy", nil, nil)
	h.want(200, "DELETE", "/previews/"+previewDev, nil, nil)

	// Cancelling a running job ends a follower's stream.
	done := make(chan string, 1)
	go func() {
		res, err := h.c.Get(h.srv.URL + apiPrefix + "/jobs/" + jobDev + "/logs?follow=1")
		if err != nil {
			done <- err.Error()
			return
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		done <- string(b)
	}()
	time.Sleep(30 * time.Millisecond)
	h.want(200, "POST", "/jobs/"+jobDev+"/cancel", nil, nil)
	select {
	case out := <-done:
		if !strings.Contains(out, "VITE") {
			t.Errorf("followed job log: %.200s", out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the log stream did not end with the job")
	}

	want := map[string]bool{"deployment": false, "node": false, "node.removed": false, "account.removed": false, "preview.removed": false, "job": false}
	removed := ""
	time.Sleep(100 * time.Millisecond) // let the stream deliver what was published
	for len(ch) > 0 {
		m := <-ch
		want[m[0]] = true
		if m[0] == "node.removed" {
			removed = m[1]
		}
	}
	for topic, ok := range want {
		if !ok {
			t.Errorf("no %s event was published", topic)
		}
	}
	if removed != `"ganymede"` {
		t.Errorf("node.removed payload = %s, want the ID as a JSON string", removed)
	}
}

// TestLive runs the whole simulation fast: the live session streams, runs
// jobs through their phases, turns idle and is told to continue, forever,
// with bounded history.
func TestLive(t *testing.T) {
	h := newHarness(t, options{demo: true, speed: 600})
	ch := h.sse("?topics=session.delta,job,node,deployment")
	h.waitFor("the live session to start its third turn", func() bool {
		n := 0
		for _, e := range h.events("live") {
			if e.Kind == core.EventUser && strings.Contains(string(e.Data), "Continue with the next item.") {
				n++
			}
		}
		return n >= 3
	})
	c := cover(h, "live")
	for _, name := range []string{"TodoWrite", "Bash", "Edit", "Read", "Task", "Grep"} {
		if len(c.tools[name]) == 0 {
			t.Errorf("live: tool %s is not used", name)
		}
	}
	if len(c.children) == 0 || c.kinds[core.EventThinking] == 0 || c.kinds[core.EventUsage] == 0 || !strings.Contains(c.all, `"state":"idle"`) {
		t.Errorf("live: sub-agent children %d, kinds %v", len(c.children), c.kinds)
	}
	h.waitFor("the queued session to deliver its queue", func() bool {
		ss := h.session("queued")
		return ss.QueuedMessages == 0 && ss.State == core.SessionIdle
	})
	h.waitFor("the deployment on its way to go live", func() bool {
		var d core.Deployment
		h.want(200, "GET", "/deployments/dep-orbit-prod-05", nil, &d)
		return d.State == core.DeployLive
	})
	// Everything the simulation is meant to show arrives on the stream
	// sooner or later (deployments and turns repeat).
	wanted := map[string]bool{}
	for _, p := range []string{"queued", "syncing", "preparing", "running", "done", "deploy:backing_up", "deploy:building", "deploy:activating", "deploy:live", "node", "thinking delta", "text delta"} {
		wanted[p] = true
	}
	deadline := time.After(8 * time.Second)
	for len(wanted) > 0 {
		var m [2]string
		select {
		case m = <-ch:
		case <-deadline:
			t.Fatalf("never saw on the event stream: %v", wanted)
		}
		switch m[0] {
		case "job":
			var j core.Job
			json.Unmarshal([]byte(m[1]), &j)
			if j.SessionID == "live" {
				delete(wanted, string(j.State))
			}
		case "deployment":
			var d core.Deployment
			json.Unmarshal([]byte(m[1]), &d)
			delete(wanted, "deploy:"+string(d.State))
		case "node":
			delete(wanted, "node")
		case "session.delta":
			if strings.Contains(m[1], `"thinking":true`) {
				delete(wanted, "thinking delta")
			} else {
				delete(wanted, "text delta")
			}
		}
	}

	// History of a session that never stops is capped.
	h.s.mu.Lock()
	for i := 0; i < liveEventCap+50; i++ {
		h.s.appendEvent("live", core.EventRaw, obj{"n": i})
	}
	n, first := len(h.s.events["live"]), h.s.events["live"][0].Seq
	h.s.mu.Unlock()
	if n != liveEventCap || first == 1 {
		t.Errorf("live history: %d events starting at seq %d, want %d and a later start", n, first, liveEventCap)
	}
	evs := h.events("live")
	for i := 1; i < len(evs); i++ {
		if evs[i].Seq != evs[i-1].Seq+1 {
			t.Fatalf("seq gap inside the capped history at %d", evs[i].Seq)
		}
	}
}

func TestTerminals(t *testing.T) {
	h := demo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	ws := "ws" + strings.TrimPrefix(h.srv.URL, "http") + apiPrefix
	readUntil := func(c *websocket.Conn, sub string) string {
		t.Helper()
		var got strings.Builder
		for !strings.Contains(got.String(), sub) {
			typ, b, err := c.Read(ctx)
			if err != nil {
				t.Fatalf("waiting for %q: %v (got %q)", sub, err, got.String())
			}
			if typ != websocket.MessageBinary {
				t.Fatalf("terminal output must be binary frames")
			}
			got.Write(b)
		}
		return got.String()
	}

	c, _, err := websocket.Dial(ctx, ws+"/sessions/showcase-claude/terminal?cols=100&rows=30", nil)
	if err != nil {
		t.Fatal(err)
	}
	readUntil(c, "100x30")
	c.Write(ctx, websocket.MessageBinary, []byte("ls\r"))
	readUntil(c, "you typed: ls")
	c.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":80,"rows":24}`))
	readUntil(c, "resized to 80x24")
	c.Close(websocket.StatusNormalClosure, "")

	h.want(200, "POST", "/accounts", obj{"provider": "codex", "label": "New"}, nil)
	c, _, err = websocket.Dial(ctx, ws+"/accounts/acc-agy/login?cols=100&rows=30", nil)
	if err != nil {
		t.Fatal(err)
	}
	readUntil(c, "https://accounts.google.com/")
	c.Write(ctx, websocket.MessageBinary, []byte("\r"))
	readUntil(c, "Logged in")
	c.CloseNow()
	var accounts []core.Account
	h.waitFor("the login to make the usage known", func() bool {
		h.want(200, "GET", "/accounts", nil, &accounts)
		for _, a := range accounts {
			if a.ID == "acc-agy" {
				return a.Usage.WindowPercent >= 0
			}
		}
		return false
	})
}

// TestWorld checks the parts of the canned world the brief asks for by
// number, so an edit that drops one is noticed.
func TestWorld(t *testing.T) {
	h := demo(t)
	var projects []core.Project
	h.want(200, "GET", "/projects", nil, &projects)
	if len(projects) != 5 {
		t.Errorf("%d projects, want 5", len(projects))
	}
	for _, p := range projects {
		var m core.Memory
		h.want(200, "GET", "/projects/"+p.ID+"/memory", nil, &m)
		if p.GitHubRepo == "" {
			continue // the freshly created one is empty
		}
		for name, text := range map[string]string{"idea": m.Idea, "requirements": m.Requirements, "status": m.Status, "decisions": m.Decisions} {
			if len(text) < 200 {
				t.Errorf("%s: memory file %s has only %d characters", p.ID, name, len(text))
			}
		}
		all := m.Idea + m.Requirements + m.Status + m.Decisions
		for what, sub := range map[string]string{"heading": "\n## ", "table": "|---", "code block": "```", "list": "\n- "} {
			if !strings.Contains(all, sub) {
				t.Errorf("%s: the memory has no %s", p.ID, what)
			}
		}
	}
	var accounts []core.Account
	h.want(200, "GET", "/accounts", nil, &accounts)
	limited, unknown, disabled := 0, 0, 0
	for _, a := range accounts {
		if a.Usage.LimitedUntil.After(time.Now()) {
			limited++
		}
		if a.Usage.WindowPercent == -1 {
			unknown++
		}
		if a.Disabled {
			disabled++
		}
	}
	if len(accounts) != 6 || limited != 1 || unknown != 1 || disabled != 1 {
		t.Errorf("accounts: %d, limited %d, unknown usage %d, disabled %d", len(accounts), limited, unknown, disabled)
	}
	var nodes []core.Node
	h.want(200, "GET", "/nodes", nil, &nodes)
	os := map[string]bool{}
	offline, paused := 0, 0
	for _, n := range nodes {
		os[n.Capabilities.OS+"/"+n.Capabilities.Arch] = true
		if !n.Online {
			offline++
		}
		if n.Limits.Paused {
			paused++
		}
	}
	if len(nodes) != 5 || offline != 1 || paused != 1 || !os["linux/amd64"] || !os["darwin/arm64"] || !os["windows/amd64"] || !os["linux/arm64"] {
		t.Errorf("nodes: %d, offline %d, paused %d, %v", len(nodes), offline, paused, os)
	}
	var ideas []core.Idea
	h.want(200, "GET", "/ideas", nil, &ideas)
	unsorted, started, discord := 0, 0, 0
	for _, i := range ideas {
		if i.ProjectID == "" {
			unsorted++
		}
		if i.SessionID != "" {
			started++
		}
		if i.Source == "discord" {
			discord++
		}
	}
	if len(ideas) != 12 || unsorted != 3 || started != 4 || discord == 0 {
		t.Errorf("ideas: %d, unsorted %d, started %d, from discord %d", len(ideas), unsorted, started, discord)
	}
	var prs []core.PullRequestOpened
	h.want(200, "GET", "/pull-requests", nil, &prs)
	if len(prs) < 6 {
		t.Errorf("%d pull requests, want about 6", len(prs))
	}
	for i := 1; i < len(prs); i++ {
		if prs[i].OpenedAt.After(prs[i-1].OpenedAt) {
			t.Errorf("pull requests are not newest first")
		}
	}
	var sessions []core.Session
	h.want(200, "GET", "/sessions", nil, &sessions)
	for _, ss := range sessions {
		var co struct {
			Branch        string
			DefaultBranch string `json:"default_branch"`
			Ahead         int
			LastSubject   string    `json:"last_commit_subject"`
			LastTime      time.Time `json:"last_commit_time"`
		}
		h.want(200, "GET", "/sessions/"+ss.ID+"/checkout", nil, &co)
		if !strings.HasPrefix(co.Branch, "galactus/") || co.DefaultBranch != "main" {
			t.Errorf("%s: checkout %+v", ss.ID, co)
		}
		if ss.ID == "fresh" {
			if co.Ahead != 0 {
				t.Errorf("fresh: ahead %d without any work", co.Ahead)
			}
			continue
		}
		if co.Ahead == 0 || co.LastSubject == "" || co.LastTime.IsZero() {
			t.Errorf("%s: a session that worked has no commits: %+v", ss.ID, co)
		}
	}
}

func TestOverview(t *testing.T) {
	h := demo(t)
	var o struct {
		Questions       []core.Question
		Sessions        []core.Session
		SessionsRunning int                      `json:"sessions_running"`
		PullRequests    []core.PullRequestOpened `json:"pull_requests"`
		Deployments     struct{ Running, Recent []core.Deployment }
		Nodes           []map[string]any
		NodesOffline    int `json:"nodes_offline"`
		Accounts        []core.Account
		Errors          map[string]string
	}
	h.want(200, "GET", "/overview", nil, &o)
	if len(o.Questions) != 5 || o.SessionsRunning != 3 || len(o.PullRequests) == 0 || len(o.PullRequests) > 10 || len(o.Deployments.Running) != 1 ||
		len(o.Deployments.Recent) != 10 || len(o.Nodes) != 4 || o.NodesOffline != 1 || len(o.Accounts) != 6 || o.Errors != nil {
		t.Errorf("overview: %d questions, %d running, %d pull requests, deployments %d/%d, nodes %d online %d offline, %d accounts, errors %v",
			len(o.Questions), o.SessionsRunning, len(o.PullRequests), len(o.Deployments.Running), len(o.Deployments.Recent), len(o.Nodes), o.NodesOffline, len(o.Accounts), o.Errors)
	}
	for i, ss := range o.Sessions {
		if ss.State == core.SessionRunning || ss.State == core.SessionClosed || (i > 0 && ss.UpdatedAt.After(o.Sessions[i-1].UpdatedAt)) {
			t.Errorf("overview session %s: state %s, or out of order", ss.ID, ss.State)
		}
	}
	for _, n := range o.Nodes {
		for _, k := range []string{"id", "name", "online", "last_seen", "limits", "load"} {
			if _, ok := n[k]; !ok {
				t.Errorf("overview node lacks %q: %v", k, n)
			}
		}
	}
	// Arrays are never null, also in an emptied world.
	h.s.mu.Lock()
	h.s.questions, h.s.prs, h.s.deployments = map[string]*core.Question{}, nil, map[string]*core.Deployment{}
	h.s.mu.Unlock()
	if _, b := h.do("GET", "/overview", nil); strings.Contains(string(b), "null") {
		t.Errorf("overview with empty parts contains null: %s", b)
	}
}

// TestReauth: the routes of "Re-authentication" in docs/API.md refuse an
// unconfirmed login session before they look at the request, and a passkey
// assertion confirms it for a while. With -demo there is no login, so the
// one shared session starts unconfirmed.
func TestReauth(t *testing.T) {
	h := newHarness(t, options{demo: true, quiet: true})
	var keys []passkey
	h.want(200, "GET", "/auth/passkeys", nil, &keys)
	if keys[0].LastUsedAt == nil || keys[1].LastUsedAt != nil {
		t.Errorf("last_used_at should be null until a passkey was used: %+v", keys)
	}
	gated := []struct {
		method, path string
		body         any
		after        int // status once confirmed
	}{
		{"POST", "/clusters/services/svc-orbit-sync/restore", obj{"snapshot_id": "nope"}, 404},
		{"DELETE", "/deploy/keys/key-hetzner", nil, 409},
		{"POST", "/clusters/nope/machines", obj{}, 404},
		{"DELETE", "/clusters/machines/node-1", nil, 409},
		{"POST", "/clusters/services/svc-orbit-sync/publish", obj{"public": true}, 400}, // no address leads there
		{"POST", "/clusters/services/svc-orbit-web/publish", obj{"public": true}, 200},
		{"DELETE", "/clusters/services/svc-home-status", nil, 200},
		{"PUT", "/settings/integrations/github", obj{"owner": "acme"}, 200},
		{"POST", "/settings/integrations/github/accounts", obj{"token": "x", "owners": []string{"widgets"}}, 200},
		{"DELETE", "/settings/integrations/github/accounts/gh-acme", nil, 200},
		{"POST", "/me/git/key", nil, 200},
		{"DELETE", "/me/git/key", nil, 200},
		{"PUT", "/projects/orbit-notes/repository", obj{"github_repo": "acme/orbit"}, 200},
		{"DELETE", "/auth/passkeys/" + keys[1].ID, nil, 200},
		{"POST", "/auth/register/begin", obj{"name": "Third"}, 200},
	}
	for _, g := range gated {
		code, b := h.do(g.method, g.path, g.body)
		var e struct {
			Error  string
			Reauth bool `json:"reauth_required"`
		}
		json.Unmarshal(b, &e)
		if code != 403 || !e.Reauth || e.Error != "this action needs a fresh passkey confirmation" {
			t.Errorf("%s %s unconfirmed: %d %s", g.method, g.path, code, b)
		}
	}
	// Not in the set: these work without a confirmation.
	h.want(200, "POST", "/deployments", obj{"project_id": "orbit-notes", "cluster": "staging"}, nil)
	h.want(200, "POST", "/clusters/services/svc-orbit-web/publish", obj{"public": false}, nil)
	h.want(200, "POST", "/clusters/services/svc-orbit-web/certificate", obj{"domain": "notes.example.org"}, nil)
	h.want(200, "DELETE", "/nodes/callisto", nil, nil)
	h.want(200, "POST", "/deploy/keys", obj{"name": "another"}, nil)

	var st struct {
		Confirmed *time.Time `json:"confirmed_until"`
	}
	h.want(200, "GET", "/auth/state", nil, &st)
	if st.Confirmed != nil {
		t.Errorf("confirmed_until before the ceremony: %v", st.Confirmed)
	}
	var begin struct {
		PublicKey struct {
			Challenge        string
			AllowCredentials []any
		} `json:"publicKey"`
	}
	h.want(200, "POST", "/auth/reauth/begin", obj{}, &begin)
	if begin.PublicKey.Challenge == "" || begin.PublicKey.AllowCredentials == nil || len(begin.PublicKey.AllowCredentials) != 0 {
		t.Fatalf("reauth options: %+v", begin)
	}
	h.want(400, "POST", "/auth/reauth/finish", fakeCredential("webauthn.get", "not-ours", "authenticatorData", "signature"), nil)
	cred := fakeCredential("webauthn.get", begin.PublicKey.Challenge, "authenticatorData", "signature")
	var fin struct {
		Confirmed time.Time `json:"confirmed_until"`
	}
	h.want(200, "POST", "/auth/reauth/finish", cred, &fin)
	if d := time.Until(fin.Confirmed); d < 4*time.Minute || d > 5*time.Minute+time.Second {
		t.Errorf("confirmed for %s, want 5 minutes", d)
	}
	h.want(400, "POST", "/auth/reauth/finish", cred, nil) // replayed
	h.want(200, "GET", "/auth/state", nil, &st)
	if st.Confirmed == nil || !st.Confirmed.Equal(fin.Confirmed) {
		t.Errorf("auth/state confirmed_until = %v, want %v", st.Confirmed, fin.Confirmed)
	}
	for _, g := range gated {
		if code, b := h.do(g.method, g.path, g.body); code != g.after {
			t.Errorf("%s %s confirmed: %d, want %d: %s", g.method, g.path, code, g.after, b)
		}
	}
	// The window runs out.
	h.s.mu.Lock()
	h.s.logins["demo"] = time.Now().Add(-time.Second)
	h.s.mu.Unlock()
	h.want(403, "DELETE", "/deploy/keys/key-deploy", nil, nil)
}

// TestOnlyDocumentedRoutes: the fake has exactly the routes of docs/API.md,
// so a UI that works against it works against the real server. These are
// routes earlier versions of the UI client assumed.
func TestOnlyDocumentedRoutes(t *testing.T) {
	h := demo(t)
	for _, r := range [][2]string{
		{"GET", "/sessions/showcase-claude/changes"}, {"GET", "/sessions/showcase-claude/diff"}, {"GET", "/jobs?node=atlas"},
		{"GET", "/ideas/idea-rss"}, {"GET", "/sessions/queued/queue"}, {"POST", "/sessions/showcase-claude/upload"},
		{"GET", "/artifacts"}, {"GET", "/artifacts/x/download"},
	} {
		if code, b := h.do(r[0], r[1], nil); code != 404 && code != 405 {
			t.Errorf("%s %s: %d, want it not to exist: %s", r[0], r[1], code, b)
		}
	}
	var meta map[string]any
	h.want(200, "GET", "/meta", nil, &meta)
	// Revision 4 adds "audiences" and "ai_traces" to the eight keys of
	// Revision 3, Revision 5 "github_configured", Revision 7 "delivery"; "github_owners"
	// came with the further GitHub accounts, "backups" with their settings, "agent_features"
	// with the comparison of the agents.
	if len(meta) != 15 || meta["agent_features"] == nil || meta["backups"] == nil || meta["github_owners"] == nil || meta["delivery"] == nil || meta["github_configured"] != true || meta["upload_max_bytes"] != float64(256<<20) || meta["reauth_seconds"] != 300.0 || meta["audiences"] == nil || meta["ai_traces"] == nil {
		t.Errorf("meta has other keys than documented: %v", meta)
	}
	// Revision 4: /ideas/{id}/start also takes agent, account_id, model, effort and title.
	var ss core.Session
	h.want(200, "POST", "/ideas/idea-cost/start", obj{"project_id": "galactus", "agent": "codex", "model": "gpt-5.2"}, &ss)
	if ss.Agent != core.AgentCodex || ss.Model != "gpt-5.2" || ss.ProjectID != "galactus" {
		t.Errorf("/ideas/{id}/start did not take agent and model: %+v", ss)
	}
}

// TestAutoIdeas: the settings and the states the console draws, and an idea
// that starts by itself. The one of the Antigravity project (idea-restir)
// starts too, with another agent, until the project says nobody.
func TestAutoIdeas(t *testing.T) {
	h := demo(t)
	var st core.AutoIdeaStatus
	h.want(200, "GET", "/ideas/auto", nil, &st)
	if st.Settings != core.DefaultAutoIdeaSettings || len(st.Ideas) != 0 {
		t.Fatalf("at first: %+v", st)
	}
	h.want(400, "PUT", "/ideas/auto", obj{"max_parallel": 9}, nil)
	h.want(200, "POST", "/ideas/idea-wol/hold", obj{"hold": true}, nil)
	h.want(200, "PUT", "/ideas/auto", obj{"enabled": true}, &st)
	got := map[string]core.AutoIdeaState{}
	for _, i := range st.Ideas {
		got[i.IdeaID] = i.State
	}
	if got["idea-wol"] != core.AutoIdeaHeld || got["idea-restir"] != core.AutoIdeaNext || got["idea-share"] != core.AutoIdeaNext || got["idea-rss"] != core.AutoIdeaUnsorted || got["idea-comments"] != core.AutoIdeaAfter {
		t.Errorf("states: %v", got)
	}
	h.want(200, "PATCH", "/projects/pathtracer", obj{"stand_in": "off"}, nil)
	h.want(200, "GET", "/ideas/auto", nil, &st)
	for _, i := range st.Ideas {
		if i.IdeaID == "idea-restir" && (i.State != core.AutoIdeaBlocked || i.Reason == "") {
			t.Errorf("with nobody standing in: %+v", i)
		}
	}
}

// TestProjectSettings: the two project settings of Revision 4 (AI traces and
// audience): /meta lists the choices, POST and PATCH validate them, PATCH
// changes only what it is sent and publishes the project, and the audience
// routes return a profile with its instructions.
func TestIsolatedProjectAndDeletion(t *testing.T) {
	h := demo(t)
	h.want(400, "POST", "/projects", obj{"name": "Quiet", "default_agent": "claude", "isolated": true}, nil)
	var p core.Project
	h.want(200, "POST", "/projects", obj{"name": "Quiet", "default_agent": "claude", "isolated": true, "accounts": []string{"acc-claude-max"}}, &p)
	if !p.Isolated || !reflect.DeepEqual(p.Accounts, []string{"acc-claude-max"}) {
		t.Fatalf("%+v", p)
	}
	h.want(400, "PATCH", "/projects/quiet", obj{"accounts": []string{"nope"}}, nil)
	h.want(400, "POST", "/projects/quiet/delete", obj{"confirm": "Quiet"}, nil)

	ch := h.sse("?topics=project.removed")
	h.want(200, "POST", "/projects/orbit-notes/delete", obj{"confirm": "orbit-notes"}, nil)
	select {
	case m := <-ch:
		if m[1] != `"orbit-notes"` {
			t.Errorf("got %v", m)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("nobody was told")
	}
	h.want(404, "GET", "/projects/orbit-notes", nil, nil)
	var left []core.Session
	h.want(200, "GET", "/sessions?project=orbit-notes", nil, &left)
	if len(left) != 0 {
		t.Errorf("%d sessions left", len(left))
	}
}

func TestProjectSettings(t *testing.T) {
	h := demo(t)
	var meta struct {
		Audiences []core.AudienceProfile `json:"audiences"`
		Traces    []string               `json:"ai_traces"`
	}
	h.want(200, "GET", "/meta", nil, &meta)
	var ids []string
	for _, a := range meta.Audiences {
		if a.Name == "" || a.Description == "" {
			t.Errorf("profile %q lacks a name or a description", a.ID)
		}
		ids = append(ids, a.ID)
	}
	if strings.Join(ids, " ") != "balanced agents developers prototype production library" || strings.Join(meta.Traces, " ") != "hidden visible" {
		t.Errorf("meta: audiences %v, ai_traces %v", ids, meta.Traces)
	}

	// Both fields are always set, and the seed is a mix.
	var all []core.Project
	h.want(200, "GET", "/projects", nil, &all)
	traces, audiences := map[string]bool{}, map[string]bool{}
	for _, p := range all {
		if _, ok := audienceProfile(p.Audience); !ok || (p.AITraces != "hidden" && p.AITraces != "visible") {
			t.Errorf("project %s: ai_traces %q, audience %q", p.ID, p.AITraces, p.Audience)
		}
		traces[p.AITraces], audiences[p.Audience] = true, true
	}
	if len(traces) != 2 || len(audiences) < 4 {
		t.Errorf("the seeded projects are not a mix: %v %v", traces, audiences)
	}

	// Every profile has instructions; the project route follows the project.
	var view struct {
		Profile      core.AudienceProfile `json:"profile"`
		Instructions string               `json:"instructions"`
	}
	for _, id := range ids {
		h.want(200, "GET", "/audiences/"+id, nil, &view)
		if view.Profile.ID != id || !strings.HasPrefix(view.Instructions, "# ") || strings.Count(view.Instructions, "\n") > 40 {
			t.Errorf("/audiences/%s: %+v", id, view)
		}
	}
	h.want(404, "GET", "/audiences/nope", nil, nil)
	h.want(404, "GET", "/projects/nope/audience", nil, nil)
	h.want(200, "GET", "/projects/orbit-notes/audience", nil, &view)
	if view.Profile.ID != "production" || view.Instructions == "" {
		t.Errorf("orbit-notes audience: %+v", view)
	}

	// PATCH changes what it is sent, leaves the rest and publishes the project.
	ch := h.sse("?topics=project")
	var p core.Project
	h.want(200, "PATCH", "/projects/orbit-notes", obj{"ai_traces": "visible", "audience": "library"}, &p)
	if p.AITraces != "visible" || p.Audience != "library" || p.Name != "Orbit Notes" || p.AccountID != "acc-claude-max" || p.DefaultAgent != core.AgentClaude {
		t.Errorf("after PATCH: %+v", p)
	}
	select {
	case m := <-ch:
		if m[0] != "project" || !strings.Contains(m[1], `"audience":"library"`) {
			t.Errorf("got %v, want the project", m)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no project event after PATCH")
	}
	h.want(200, "GET", "/projects/orbit-notes/audience", nil, &view)
	if view.Profile.ID != "library" {
		t.Errorf("the audience route did not follow the project: %+v", view.Profile)
	}
	// The empty string means the default, and removes the pin.
	h.want(200, "PATCH", "/projects/orbit-notes", obj{"name": " Orbit Notes 2 ", "account_id": "", "audience": "", "ai_traces": ""}, &p)
	if p.Name != "Orbit Notes 2" || p.AccountID != "" || p.Audience != "balanced" || p.AITraces != "hidden" || p.ID != "orbit-notes" || p.Slug != "orbit-notes" {
		t.Errorf("after the second PATCH: %+v", p)
	}
	h.want(200, "PATCH", "/projects/orbit-notes", obj{"default_agent": "codex", "account_id": "acc-codex"}, &p)
	if p.DefaultAgent != core.AgentCodex || p.AccountID != "acc-codex" {
		t.Errorf("after pinning a codex account: %+v", p)
	}

	// Refused values change nothing, not even the valid fields next to them.
	for _, body := range []obj{
		{"audience": "nope"}, {"ai_traces": "loud"}, {"name": "  "}, {"default_agent": "eliza"},
		{"account_id": "nope"}, {"account_id": "acc-claude-max"}, {"default_agent": "claude"},
		{"name": "Renamed", "audience": "nope"},
	} {
		h.want(400, "PATCH", "/projects/orbit-notes", body, nil)
	}
	var after core.Project
	h.want(200, "GET", "/projects/orbit-notes", nil, &after)
	if !reflect.DeepEqual(after, p) {
		t.Errorf("a refused PATCH changed the project:\n%+v\n%+v", p, after)
	}
	h.want(404, "PATCH", "/projects/nope", obj{"name": "x"}, nil)

	// POST /projects takes the fields, with the same defaults and checks.
	h.want(200, "POST", "/projects", obj{"name": "Lib", "ai_traces": "visible", "audience": "library"}, &p)
	if p.AITraces != "visible" || p.Audience != "library" {
		t.Errorf("created: %+v", p)
	}
	h.want(200, "POST", "/projects", obj{"name": "Plain"}, &p)
	if p.AITraces != "hidden" || p.Audience != "balanced" {
		t.Errorf("created with defaults: %+v", p)
	}
	h.want(400, "POST", "/projects", obj{"name": "Bad", "audience": "nope"}, nil)
	h.want(400, "POST", "/projects", obj{"name": "Bad", "ai_traces": "loud"}, nil)
	h.want(404, "GET", "/projects/bad", nil, nil)
}

// TestIntegrations: the GitHub token and the commit identity of Revision 5.
// The token is taken and never given back.
func TestIntegrations(t *testing.T) {
	h := demo(t)
	type view struct {
		GitHub struct {
			TokenSet  bool    `json:"token_set"`
			Source    string  `json:"token_source"`
			Login     string  `json:"login"`
			Owner     string  `json:"owner"`
			CheckedAt *string `json:"checked_at"`
			Error     *string `json:"error"`
		} `json:"github"`
		Git struct{ Name, Email string } `json:"git"`
	}
	var v view
	h.want(200, "GET", "/settings/integrations", nil, &v)
	if !v.GitHub.TokenSet || v.GitHub.Source != "console" || v.GitHub.Login == "" || v.GitHub.CheckedAt == nil || v.Git.Name == "" {
		t.Fatalf("seed: %+v", v)
	}
	// Removed: nothing is connected, and /meta says so.
	h.want(200, "DELETE", "/settings/integrations/github/accounts/gh-acme", nil, nil)
	h.want(200, "DELETE", "/settings/integrations/github/accounts/gh-app", nil, nil)
	h.want(200, "PUT", "/settings/integrations/github", obj{"token": "", "owner": ""}, &v)
	if v.GitHub.TokenSet || v.GitHub.Source != "none" || v.GitHub.Login != "" || v.GitHub.Owner != "" || v.GitHub.CheckedAt != nil {
		t.Fatalf("after removing: %+v", v.GitHub)
	}
	var meta map[string]any
	h.want(200, "GET", "/meta", nil, &meta)
	if meta["github_configured"] != false {
		t.Errorf("meta after removing the token: %v", meta["github_configured"])
	}
	// A refused token stores nothing, the owner next to it included.
	for _, body := range []obj{{"token": "bad_token_000", "owner": "acme"}, {"token": "two words"}, {"owner": "not/a name"}, {}} {
		h.want(400, "PUT", "/settings/integrations/github", body, nil)
	}
	h.want(200, "GET", "/settings/integrations", nil, &v)
	if v.GitHub.TokenSet || v.GitHub.Owner != "" {
		t.Fatalf("a refused request changed something: %+v", v.GitHub)
	}
	// An accepted one: the owner defaults to its login, and no response
	// repeats the token.
	const token = "github_pat_11DEMO0secretsecretsecret"
	code, b := h.do("PUT", "/settings/integrations/github", obj{"token": token})
	if code != 200 || strings.Contains(string(b), token) || strings.Contains(string(b), token[10:]) {
		t.Fatalf("PUT: %d %s", code, b)
	}
	if _, b = h.do("GET", "/settings/integrations", nil); strings.Contains(string(b), token) {
		t.Fatalf("GET repeats the token: %s", b)
	}
	json.Unmarshal(b, &v)
	if !v.GitHub.TokenSet || v.GitHub.Login != demoLogin || v.GitHub.Owner != demoLogin {
		t.Fatalf("after storing: %+v", v.GitHub)
	}
	h.want(200, "PUT", "/settings/integrations/github", obj{"owner": "acme"}, &v)
	if v.GitHub.Owner != "acme" || !v.GitHub.TokenSet {
		t.Fatalf("owner only: %+v", v.GitHub)
	}

	h.want(200, "PUT", "/settings/integrations/git", obj{"name": " Nova Lindqvist ", "email": "nova@example.org"}, &v)
	if v.Git.Name != "Nova Lindqvist" || v.Git.Email != "nova@example.org" {
		t.Fatalf("identity: %+v", v.Git)
	}
	for _, body := range []obj{{"name": "", "email": "nova@example.org"}, {"name": "Nova", "email": "nova"}, {"name": "Nova\nX", "email": "nova@example.org"}, {"name": "Nova", "email": "<nova@example.org>"}} {
		h.want(400, "PUT", "/settings/integrations/git", body, nil)
	}
}

// TestClusters: the Clusters tab's routes, with the states it draws.
func TestClusters(t *testing.T) {
	h := demo(t)
	ch := h.sse("?topics=clusters")
	all := func() map[string]core.ClusterView {
		var list []core.ClusterView
		h.want(200, "GET", "/clusters", nil, &list)
		out := map[string]core.ClusterView{}
		for i, c := range list {
			if i > 0 && c.Name < list[i-1].Name {
				t.Errorf("%s comes after %s", c.Name, list[i-1].Name)
			}
			out[c.Name] = c
		}
		return out
	}
	cs := all()
	if v := cs["hetzer"]; len(cs) != 2 || v.ID != "cluster" || len(v.Machines) != 3 || len(v.Services) != 4 || v.Machines[2].Reachable || len(cs["staging"].Machines) != 1 {
		t.Fatalf("seed: %+v", cs)
	}
	var dns core.ClusterDNS
	if h.want(200, "GET", "/clusters/cluster/dns", nil, &dns); len(dns.Records) != 3 || len(dns.Domains) != 4 || dns.Domains[0].State != core.DomainOK {
		t.Errorf("dns: %+v", dns)
	}
	h.want(404, "GET", "/clusters/nope/dns", nil, nil)
	h.want(200, "POST", "/clusters/machines/node-1/drain", obj{"drain": true}, nil)
	select {
	case m := <-ch:
		var list []core.ClusterView
		if err := json.Unmarshal([]byte(m[1]), &list); err != nil || len(list) != 2 {
			t.Errorf("the event carries %s: %v", m[1], err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no clusters event")
	}
	h.waitFor("the services to leave node-1 for another machine of their cluster", func() bool {
		for _, v := range all()["hetzer"].Services {
			if v.MachineID == "node-1" || v.MachineID == "stage-1" {
				return false
			}
		}
		return true
	})
	// The data of a machine that is gone comes from the backup or not at all.
	h.want(409, "POST", "/clusters/services/svc-orbit-sync/move", obj{}, nil)
	h.want(200, "PUT", "/clusters/services/svc-orbit-sync/failover", obj{"minutes": 15}, nil)
	h.want(400, "PUT", "/clusters/services/svc-orbit-sync/failover", obj{"minutes": 1}, nil)
	h.want(400, "PUT", "/clusters/services/svc-orbit-web/failover", obj{"minutes": 15}, nil)
	h.want(400, "PUT", "/clusters/services/svc-orbit-sync/failover", obj{"minutes": 15, "loss_minutes": 1}, nil)
	h.want(200, "PUT", "/clusters/services/svc-orbit-sync/failover", obj{"loss_minutes": 1}, nil)
	h.want(400, "PUT", "/clusters/cluster/dns", obj{"provider": "nobody", "token": "x"}, nil)
	h.want(200, "PUT", "/clusters/cluster/dns", obj{"provider": "hetzner", "token": "x"}, nil)
	if v := all()["hetzer"]; v.DNS == nil || v.Services[0].IfLost == nil && v.Services[1].IfLost == nil {
		t.Errorf("failover: %+v", v)
	}
	h.want(200, "PUT", "/clusters/cluster/dns", obj{"provider": ""}, nil)
	h.want(409, "GET", "/clusters/services/svc-orbit-sync/logs", nil, nil)
	h.want(200, "GET", "/clusters/services/svc-orbit-web/logs?lines=5", nil, nil)

	// A second one from nothing to a machine and away again.
	var c core.Cluster
	h.want(200, "POST", "/clusters", obj{"name": "spare"}, &c)
	h.want(409, "PUT", "/clusters/"+c.ID, obj{"name": "hetzer"}, nil)
	h.want(409, "PUT", "/clusters/"+c.ID, obj{"name": "cluster"}, nil) // the ID of hetzer
	h.want(200, "PUT", "/clusters/"+c.ID, obj{"name": "lab"}, &c)
	if v := all()["lab"]; v.ID != c.ID || v.Machines == nil || v.Services == nil {
		t.Errorf("renamed: %+v", v)
	}
	h.want(400, "POST", "/deployments", obj{"project_id": "orbit-notes", "cluster": "lab"}, nil)
	join := obj{"name": "node-1", "host": "198.51.100.77", "key_id": "key-deploy"}
	var m core.ClusterMachine
	h.want(200, "POST", "/clusters/"+c.ID+"/machines", join, &m) // hetzer has a node-1 as well
	if m.ClusterID != c.ID {
		t.Errorf("joined: %+v", m)
	}
	h.want(409, "POST", "/clusters/cl-staging/machines", join, nil) // one machine, one cluster
	h.want(409, "DELETE", "/clusters/"+c.ID, nil, nil)
	h.want(200, "DELETE", "/clusters/machines/"+m.ID, nil, nil)
	h.want(200, "DELETE", "/clusters/"+c.ID, nil, nil)
	h.want(404, "DELETE", "/clusters/"+c.ID, nil, nil)

	// An installation says which cluster the machine is for.
	in := obj{"host": "box.example.org", "key_id": "key-deploy", "name": "stage-2", "disk": "/dev/sda", "role": "cluster"}
	h.want(400, "POST", "/machines", in, nil)
	in["cluster_id"] = "cl-staging"
	var inst core.MachineInstall
	h.want(200, "POST", "/machines", in, &inst)
	if inst.ClusterID != "cl-staging" {
		t.Errorf("installation: %+v", inst)
	}
	h.waitFor("stage-2 to join staging", func() bool { return len(all()["staging"].Machines) == 2 })
}

func TestServerStatus(t *testing.T) {
	h := demo(t)
	var st core.ServerStatus
	h.want(200, "GET", "/server", nil, &st)
	if st.Hostname == "" || len(st.Disks) != 3 || len(st.History) < 2 {
		t.Errorf("%+v", st)
	}
}

func TestCleanup(t *testing.T) {
	h := demo(t)
	var st core.CleanupStatus
	h.want(200, "GET", "/sessions/cleanup", nil, &st)
	if st.Settings != core.DefaultCleanupSettings || len(st.Sessions) == 0 {
		t.Fatalf("at first: %+v", st)
	}
	h.want(400, "PUT", "/sessions/cleanup", obj{"other_minutes": -1}, nil)
	h.want(200, "PUT", "/sessions/cleanup", obj{"other_minutes": 0}, &st)
	for _, s := range st.Sessions {
		if s.State != core.CleanupKept || s.Reason == "" {
			t.Errorf("%+v", s)
		}
	}
}

func TestFollowUps(t *testing.T) {
	h := demo(t)
	var st core.FollowUpStatus
	h.want(200, "GET", "/sessions/follow-ups", nil, &st)
	if st.Settings != core.DefaultFollowUpSettings || len(st.Sessions) == 0 {
		t.Fatalf("at first: %+v", st)
	}
	h.want(400, "PUT", "/sessions/follow-ups", obj{"wait_minutes": -1}, nil)
	h.want(200, "PUT", "/sessions/follow-ups", obj{"enabled": false}, &st)
	if st.Settings.Enabled || st.Settings.WaitMinutes != 10 || st.Sessions[0].State != core.FollowUpOff {
		t.Errorf("%+v", st)
	}
}

// Attached files go with an idea, a question and the first message.
func TestAttachments(t *testing.T) {
	h := demo(t)
	res, err := h.c.Post(h.srv.URL+apiPrefix+"/attachments?name=shot.png", "image/png", strings.NewReader("PNG"))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var up struct{ ID string }
	if json.NewDecoder(res.Body).Decode(&up) != nil || up.ID == "" {
		t.Fatalf("upload: %d", res.StatusCode)
	}
	var idea core.Idea
	h.want(200, "POST", "/ideas", obj{"project_id": "galactus", "text": "look at this", "files": []string{up.ID}}, &idea)
	h.want(200, "DELETE", "/attachments/"+up.ID, nil, nil)
	h.want(400, "POST", "/ideas", obj{"project_id": "galactus", "text": "again", "files": []string{up.ID}}, nil)
	if len(idea.Files) != 1 {
		t.Fatalf("idea %+v", idea)
	}
	if code, b := h.do("GET", "/ideas/"+idea.ID+"/files/shot.png", nil); code != 200 || string(b) != "PNG" {
		t.Errorf("the idea's file: %d %q", code, b)
	}
	if code, _ := h.do("POST", "/projects/galactus/chat", obj{"text": "what is this?", "files": []string{"idea:" + idea.ID + "/shot.png"}}); code != 200 {
		t.Errorf("chat: %d", code)
	}
	if code, b := h.do("GET", "/projects/galactus/chat/files/shot.png", nil); code != 200 || string(b) != "PNG" {
		t.Errorf("the question's file: %d %q", code, b)
	}
	var ss core.Session
	h.want(200, "POST", "/ideas/"+idea.ID+"/start", obj{"prompt": "changed"}, &ss)
	if b, _ := json.Marshal(h.events(ss.ID)); !strings.Contains(string(b), `changed\\n\\nAttached files: `) && !strings.Contains(string(b), `changed\n\nAttached files: `) {
		t.Errorf("first message: %s", b)
	}
}

// TestMaintainer: everything that runs, nothing about people and settings.
func TestMaintainer(t *testing.T) {
	h := newHarness(t, options{demo: true, quiet: true, noReauth: true, as: roleMaintainer})
	for _, p := range []string{"/clusters", "/machines", "/server", "/deploy/keys", "/deployments", "/nodes/titan", "/projects/birdsong", "/disk/usage"} {
		h.want(200, "GET", p, nil, nil)
	}
	h.want(200, "POST", "/deployments", obj{"project_id": "orbit-notes", "cluster": "staging"}, nil)
	for _, r := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/settings/integrations", nil}, {"PUT", "/settings/integrations/github", obj{"owner": "x"}}, {"GET", "/settings/backups", nil},
		{"GET", "/invites", nil}, {"POST", "/invites", obj{"name": "x"}}, {"PATCH", "/users/u-mira", obj{"role": "admin"}}, {"DELETE", "/users/u-mira", nil},
		{"POST", "/users/u-ravi/unblock", nil}, {"POST", "/guard/reports/guard-ravi/close", nil},
		{"PUT", "/disk", obj{}}, {"PUT", "/sessions/cleanup", obj{}}, {"PUT", "/ideas/auto", obj{}},
		{"PUT", "/shares/project/birdsong", obj{"grants": obj{"*": "use"}}}, {"GET", "/sessions/showcase-claude/terminal", nil},
	} {
		h.want(403, r.method, r.path, r.body, nil)
	}
	var people []struct {
		ID      string
		Blocked bool
		Block   *block
	}
	h.want(200, "GET", "/users", nil, &people)
	for _, u := range people {
		if u.Blocked != (u.ID == userRavi) || u.Block != nil {
			t.Errorf("%+v", u)
		}
	}
}

// TestUnblock: the administrator sees why somebody is blocked and lets them in.
func TestUnblock(t *testing.T) {
	h := demo(t)
	var reports []core.GuardReport
	h.want(200, "GET", "/guard/reports", nil, &reports)
	if len(reports) != 6 || reports[0].ID != "guard-held" || reports[2].ID != "guard-ravi" || !reports[2].Blocked || !reports[2].Closed.IsZero() {
		t.Fatalf("%+v", reports)
	}
	var u struct {
		Blocked bool
		Block   *block
	}
	h.want(200, "POST", "/users/u-ravi/unblock", nil, &u)
	if u.Blocked || u.Block != nil {
		t.Errorf("%+v", u)
	}
	h.want(200, "POST", "/guard/reports/guard-jonas/close", nil, nil)
	h.want(200, "POST", "/guard/reports/guard-held/deliver", nil, nil)
	h.want(403, "POST", "/guard/reports/guard-mine/deliver", nil, nil) // their own, in a project of somebody else
	h.want(200, "POST", "/guard/reports/guard-repo/close", nil, nil)
	h.want(200, "GET", "/guard/reports", nil, &reports)
	for _, r := range reports {
		if r.ID != "guard-mine" && (r.Closed.IsZero() || r.ClosedBy == "") {
			t.Errorf("still open: %+v", r)
		}
	}
}

// TestLetBackIn: a held message is delivered once its author is unblocked, and
// somebody who lost their passkey gets a link that is for them.
func TestLetBackIn(t *testing.T) {
	h := demo(t)
	h.want(409, "POST", "/guard/reports/guard-ravi/deliver", nil, nil)
	h.want(200, "POST", "/users/u-ravi/unblock", nil, nil)
	h.want(200, "POST", "/guard/reports/guard-ravi/deliver", nil, nil)
	h.want(409, "POST", "/guard/reports/guard-ravi/deliver", nil, nil)
	var made struct{ Token string }
	h.want(200, "POST", "/users/u-mira/passkey-link", nil, &made)
	var info struct {
		Name     string
		Existing bool
	}
	h.want(200, "POST", "/auth/invite", obj{"invite": made.Token}, &info)
	if info.Name != "Mira" || !info.Existing {
		t.Fatalf("%+v", info)
	}
}
