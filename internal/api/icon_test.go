package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

const iconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 8 8"><circle cx="4" cy="4" r="3"/></svg>`

// withProjectIcons wires a fake in which p1 has an SVG icon, p-html claims a
// type that is not an image and every other project has none.
func withProjectIcons(calls *atomic.Int32) envOpt {
	return func(s *envSetup) {
		s.deps.ProjectIcon = func(_ context.Context, id string) (ProjectIcon, error) {
			calls.Add(1)
			switch id {
			case "p1":
				return ProjectIcon{Data: []byte(iconSVG), ContentType: "image/svg+xml", ETag: `"abc123"`}, nil
			case "p-html":
				return ProjectIcon{Data: []byte("<html><script>alert(1)</script>"), ContentType: "text/html", ETag: `"evil"`}, nil
			case "p-broken":
				return ProjectIcon{}, fmt.Errorf("git fell over")
			}
			return ProjectIcon{}, fmt.Errorf("%w: the project has no icon", core.ErrNotFound)
		}
	}
}

func TestProjectIcon(t *testing.T) {
	var calls atomic.Int32
	e := newEnv(t, withProjectIcons(&calls)).login()

	res := e.do("GET", "/api/v1/projects/p1/icon", "")
	if body := wantStatus(t, res, 200); body != iconSVG {
		t.Errorf("body %q", body)
	}
	for k, want := range map[string]string{
		"Content-Type":            "image/svg+xml",
		"Content-Security-Policy": "default-src 'none'; style-src 'unsafe-inline'; sandbox",
		"X-Content-Type-Options":  "nosniff",
		"Content-Disposition":     "inline",
		"Cache-Control":           "private, max-age=300",
		"ETag":                    `"abc123"`,
		"X-Frame-Options":         "DENY",
	} {
		if got := res.Header.Get(k); got != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}

	// Revalidation.
	for _, inm := range []string{`"abc123"`, `W/"abc123"`, `"other", "abc123"`, `*`} {
		res := e.do("GET", "/api/v1/projects/p1/icon", "", header("If-None-Match", inm))
		if body := wantStatus(t, res, 304); body != "" || res.Header.Get("ETag") != `"abc123"` || res.Header.Get("Cache-Control") != "private, max-age=300" {
			t.Errorf("If-None-Match %s: body %q, headers %v", inm, body, res.Header)
		}
	}
	wantStatus(t, e.do("GET", "/api/v1/projects/p1/icon", "", header("If-None-Match", `"stale"`)), 200)

	// No icon, and a type that is not an image: nothing is served, and the
	// answer is not cacheable.
	for _, id := range []string{"p2", "p-html"} {
		res := e.do("GET", "/api/v1/projects/"+id+"/icon", "")
		body := wantStatus(t, res, 404)
		if res.Header.Get("Content-Type") != "application/json" || res.Header.Get("Cache-Control") != "no-store" || strings.Contains(body, "<script") {
			t.Errorf("%s: %q, headers %v", id, body, res.Header)
		}
	}
	wantStatus(t, e.do("GET", "/api/v1/projects/p-broken/icon", ""), 500)

	// Like every API path it answers the UI's fetch only: not an <img>, not
	// a navigation, not another site, not without a login.
	for name, opts := range map[string][]reqOpt{
		"image":      {header("Sec-Fetch-Site", "same-origin"), header("Sec-Fetch-Dest", "image")},
		"document":   {header("Sec-Fetch-Site", "same-origin"), header("Sec-Fetch-Dest", "document"), header("Sec-Fetch-Mode", "navigate")},
		"address":    {header("Sec-Fetch-Site", "none"), header("Sec-Fetch-Dest", "document")},
		"cross-site": {header("Sec-Fetch-Site", "cross-site")},
	} {
		if res := e.do("GET", "/api/v1/projects/p1/icon", "", opts...); res.StatusCode != 403 {
			t.Errorf("%s: status %d, want 403", name, res.StatusCode)
		}
	}
	wantStatus(t, e.do("GET", "/api/v1/projects/p1/icon", "", noCookie()), 401)
	wantStatus(t, e.do("POST", "/api/v1/projects/p1/icon", ""), 405)
}

func TestProjectsCarryIconVersion(t *testing.T) {
	var calls atomic.Int32
	e := newEnv(t, withProjectIcons(&calls)).login()

	var list []map[string]any
	res := e.do("GET", "/api/v1/projects", "")
	if err := json.Unmarshal([]byte(wantStatus(t, res, 200)), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0]["id"] != "p1" || list[0]["icon"] != "abc123" || list[0]["name"] != "Proj p1" {
		t.Errorf("list %v", list)
	}
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("the project list became cacheable: %q", res.Header.Get("Cache-Control"))
	}

	// A single project, a new one and a changed one carry it too; without an
	// icon, with one that fails or with a bogus type the field is empty.
	for _, c := range []struct{ method, path, body, want string }{
		{"GET", "/projects/p1", "", "abc123"},
		{"GET", "/projects/p2", "", ""},
		{"GET", "/projects/p-html", "", ""},
		{"GET", "/projects/p-broken", "", ""},
		{"POST", "/projects", `{"name":"New"}`, ""},
		{"PATCH", "/projects/p1", `{"name":"x"}`, "abc123"},
	} {
		var p map[string]any
		if err := json.Unmarshal([]byte(wantStatus(t, e.do(c.method, "/api/v1"+c.path, c.body), 200)), &p); err != nil {
			t.Fatal(err)
		}
		if got, ok := p["icon"].(string); !ok || got != c.want || p["id"] == "" {
			t.Errorf("%s %s: icon %v, want %q (%v)", c.method, c.path, p["icon"], c.want, p)
		}
	}
}

func TestProjectIconNotWired(t *testing.T) {
	e := newEnv(t).login()
	wantStatus(t, e.do("GET", "/api/v1/projects/p1/icon", ""), 501)
	if body := wantStatus(t, e.do("GET", "/api/v1/projects", ""), 200); !strings.Contains(body, `"icon":""`) {
		t.Errorf("list: %s", body)
	}
}

func TestETagMatches(t *testing.T) {
	for _, c := range []struct {
		header string
		want   bool
	}{
		{"", false}, {`"a"`, true}, {`W/"a"`, true}, {`"b"`, false}, {`"b" , "a"`, true}, {"*", true}, {"a", false},
	} {
		if got := etagMatches(c.header, `"a"`); got != c.want {
			t.Errorf("etagMatches(%q) = %v", c.header, got)
		}
	}
}

// The live stream carries the icon; while it is being looked for the event
// comes without the field.
func TestProjectEventCarriesIcon(t *testing.T) {
	var calls atomic.Int32
	e := newEnv(t, withProjectIcons(&calls), func(s *envSetup) {
		known := s.deps.ProjectIcon
		s.deps.ProjectIcon = func(ctx context.Context, id string) (ProjectIcon, error) {
			if id == "p-slow" {
				<-ctx.Done()
				return ProjectIcon{}, ctx.Err()
			}
			return known(ctx, id)
		}
	}).login()
	res, _ := openSSE(t, e, "?topics=project")
	events, comments := readSSE(res.Body)
	recv(t, comments, "opening comment")
	for id, want := range map[string]any{"p1": "abc123", "p2": "", "p-slow": nil} {
		e.bus.Publish(core.TopicProject, core.Project{ID: id})
		var p map[string]any
		if err := json.Unmarshal([]byte(recv(t, events, "project").data), &p); err != nil {
			t.Fatal(err)
		}
		if p["id"] != id || p["icon"] != want {
			t.Errorf("%s: icon %v, want %v", id, p["icon"], want)
		}
	}
}
