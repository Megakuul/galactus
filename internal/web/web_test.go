package web

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"regexp"
	"strings"
	"testing"
)

func get(t *testing.T, target string, hdr ...string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, req)
	return rec.Result()
}

func body(t *testing.T, r *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestIndexAndFallback(t *testing.T) {
	for _, p := range []string{"/", "/projects", "/sessions/abc123", "/sessions/abc/terminal", "/nodes", "/login", "/deep/unknown/route"} {
		r := get(t, p)
		if r.StatusCode != 200 {
			t.Fatalf("%s: status %d", p, r.StatusCode)
		}
		if ct := r.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Errorf("%s: content type %q", p, ct)
		}
		if cc := r.Header.Get("Cache-Control"); cc != "no-cache" {
			t.Errorf("%s: cache control %q", p, cc)
		}
		b := body(t, r)
		if !strings.Contains(b, `<script type="module" src="/static/`+Version()+`/js/app.js">`) {
			t.Errorf("%s: index does not reference the versioned app.js", p)
		}
		if strings.Contains(b, placeholder) {
			t.Errorf("%s: placeholder left in index", p)
		}
	}
}

func TestNotFound(t *testing.T) {
	for _, p := range []string{
		"/static/" + Version() + "/js/missing.js",
		"/static/" + Version() + "/",
		"/static/x",
		"/robots.txt",
		"/static/" + Version() + "/../web.go",
	} {
		if r := get(t, p); r.StatusCode != 404 {
			t.Errorf("%s: status %d, want 404", p, r.StatusCode)
		}
	}
	for _, p := range []string{"/api/v1/nope", "/api", "/preview/n/80/"} {
		r := get(t, p)
		if r.StatusCode != 404 || !strings.Contains(r.Header.Get("Content-Type"), "json") {
			t.Errorf("%s: status %d type %q, want JSON 404", p, r.StatusCode, r.Header.Get("Content-Type"))
		}
		var e map[string]string
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil || e["error"] == "" {
			t.Errorf("%s: body is not an API error: %v", p, err)
		}
	}
}

func TestMethodNotAllowed(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") == "" {
		t.Fatalf("POST /: %d allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
	req = httptest.NewRequest(http.MethodHead, "/", nil)
	rec = httptest.NewRecorder()
	Handler().ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.Len() != 0 {
		t.Fatalf("HEAD /: %d with %d body bytes", rec.Code, rec.Body.Len())
	}
}

func TestStaticContentTypesAndCaching(t *testing.T) {
	v := "/static/" + Version()
	cases := map[string]string{
		v + "/js/app.js":                                  "text/javascript; charset=utf-8",
		v + "/js/lib/markdown.js":                         "text/javascript; charset=utf-8",
		v + "/icons/sprite.svg":                           "image/svg+xml",
		v + "/vendor/fonts/inter-latin-wght-normal.woff2": "font/woff2",
		v + "/css/kit.css":                                "text/css; charset=utf-8",
		v + "/photos/moss.webp":                           "image/webp",
		v + "/icons/icon-192.png":                         "image/png",
		v + "/vendor/xterm/xterm.mjs":                     "text/javascript; charset=utf-8",
		v + "/vendor/xterm/addon-fit.mjs":                 "text/javascript; charset=utf-8",
		v + "/vendor/xterm/xterm.css":                     "text/css; charset=utf-8",
	}
	for p, want := range cases {
		r := get(t, p)
		if r.StatusCode != 200 {
			t.Fatalf("%s: status %d", p, r.StatusCode)
		}
		if got := r.Header.Get("Content-Type"); got != want {
			t.Errorf("%s: content type %q, want %q", p, got, want)
		}
		if got := r.Header.Get("Cache-Control"); got != cacheImmutable {
			t.Errorf("%s: cache control %q", p, got)
		}
		if r.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: no nosniff", p)
		}
	}

	// An old version's URL still works but is not cached for long.
	r := get(t, "/static/000000000000/js/app.js")
	if r.StatusCode != 200 || r.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("old version: %d %q", r.StatusCode, r.Header.Get("Cache-Control"))
	}

	for p, want := range map[string]string{
		"/sw.js":                "text/javascript; charset=utf-8",
		"/manifest.webmanifest": "application/manifest+json",
		"/favicon.ico":          "image/x-icon",
	} {
		r := get(t, p)
		if r.StatusCode != 200 || r.Header.Get("Content-Type") != want || r.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %d %q %q", p, r.StatusCode, r.Header.Get("Content-Type"), r.Header.Get("Cache-Control"))
		}
	}
}

func TestServiceWorkerAndManifestFilled(t *testing.T) {
	sw := body(t, get(t, "/sw.js"))
	if strings.Contains(sw, placeholder) || strings.Contains(sw, shellPlaceholder) {
		t.Fatal("sw.js still has placeholders")
	}
	m := regexp.MustCompile(`const SHELL = (\[.*?\]);`).FindStringSubmatch(sw)
	if m == nil {
		t.Fatal("no SHELL list in sw.js")
	}
	var shell []string
	if err := json.Unmarshal([]byte(m[1]), &shell); err != nil {
		t.Fatal(err)
	}
	if len(shell) < 10 || shell[0] != "/" {
		t.Fatalf("shell list too short or without /: %v", shell)
	}
	for _, u := range shell {
		r := get(t, u)
		if r.StatusCode != 200 {
			t.Errorf("shell entry %s: %d", u, r.StatusCode)
		}
		if strings.Contains(u, "/vendor/xterm/") {
			t.Errorf("vendor file %s precached; it should load on demand", u)
		}
	}

	var man struct {
		StartURL string `json:"start_url"`
		Display  string `json:"display"`
		Icons    []struct {
			Src, Sizes, Purpose string
		} `json:"icons"`
	}
	if err := json.Unmarshal([]byte(body(t, get(t, "/manifest.webmanifest"))), &man); err != nil {
		t.Fatalf("manifest is not JSON: %v", err)
	}
	if man.StartURL != "/" || man.Display != "standalone" || len(man.Icons) < 3 {
		t.Fatalf("manifest: %+v", man)
	}
	maskable := false
	for _, ic := range man.Icons {
		if r := get(t, ic.Src); r.StatusCode != 200 {
			t.Errorf("icon %s: %d", ic.Src, r.StatusCode)
		}
		maskable = maskable || ic.Purpose == "maskable"
	}
	if !maskable {
		t.Error("no maskable icon")
	}
}

func TestGzipAndETag(t *testing.T) {
	p := "/static/" + Version() + "/js/views/session/screen.js"
	plain := get(t, p)
	raw := body(t, plain)
	zr := get(t, p, "Accept-Encoding", "br, gzip;q=0.8")
	if zr.Header.Get("Content-Encoding") != "gzip" || !strings.Contains(zr.Header.Get("Vary"), "Accept-Encoding") {
		t.Fatalf("no gzip: %v", zr.Header)
	}
	gz, err := gzip.NewReader(zr.Body)
	if err != nil {
		t.Fatal(err)
	}
	unz, _ := io.ReadAll(gz)
	if string(unz) != raw {
		t.Fatal("gzip body differs from plain body")
	}
	if plain.Header.Get("ETag") == zr.Header.Get("ETag") {
		t.Error("gzip and plain responses share an ETag")
	}
	if r := get(t, p, "Accept-Encoding", "gzip;q=0"); r.Header.Get("Content-Encoding") != "" {
		t.Error("gzip sent despite q=0")
	}
	if r := get(t, p, "If-None-Match", plain.Header.Get("ETag")); r.StatusCode != http.StatusNotModified {
		t.Errorf("If-None-Match: %d", r.StatusCode)
	}
	if r := get(t, "/", "If-None-Match", get(t, "/").Header.Get("ETag")); r.StatusCode != http.StatusNotModified {
		t.Errorf("index revalidation: %d", r.StatusCode)
	}
}

// The server's Content-Security-Policy allows only same-origin scripts,
// styles, images and connections, with no inline code and no eval. These
// checks catch violations before a browser does.
func TestCSPCompliance(t *testing.T) {
	sub, _ := fs.Sub(uiFS, "ui")
	inlineScript := regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script>`)
	handlerAttr := regexp.MustCompile(`(?i)<[a-z][^>]*\son[a-z]+\s*=`)
	styleAttr := regexp.MustCompile(`(?i)<[a-z][^>]*\sstyle\s*=`)
	jsURL := regexp.MustCompile(`(?i)javascript:`)
	// Resource loads: src/href attributes, CSS url() and @import, JS imports,
	// fetch/EventSource/WebSocket/Worker targets.
	external := []*regexp.Regexp{
		regexp.MustCompile(`(?i)\s(?:src|href|action)\s*=\s*["']?(?:https?:)?//`),
		regexp.MustCompile(`(?i)url\(\s*["']?(?:https?:)?//`),
		regexp.MustCompile(`(?i)@import\s+(?:url\()?\s*["']?(?:https?:)?//`),
		regexp.MustCompile(`(?:\bfrom\s*|\bimport\s*\(\s*|\bimport\s+)["'](?:https?:)?//`),
		regexp.MustCompile(`(?:fetch|EventSource|WebSocket|Worker|importScripts)\s*\(\s*["'\x60](?:https?:|wss?:)?//`),
	}
	evalLike := regexp.MustCompile(`\beval\s*\(|new\s+Function\s*\(|setTimeout\s*\(\s*["'\x60]|setInterval\s*\(\s*["'\x60]`)
	innerHTML := regexp.MustCompile(`\.(?:innerHTML|outerHTML)\s*=|insertAdjacentHTML\s*\(|document\.write\s*\(`)

	anchor := regexp.MustCompile(`<a\s[^>]*>`)

	checked := 0
	err := fs.WalkDir(sub, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		ext := path.Ext(p)
		if ext != ".html" && ext != ".js" && ext != ".mjs" && ext != ".css" && ext != ".webmanifest" && ext != ".svg" {
			return nil
		}
		b, err := fs.ReadFile(sub, p)
		if err != nil {
			return err
		}
		s := string(b)
		vendored := strings.HasPrefix(p, "static/vendor/")
		checked++
		if ext == ".html" || ext == ".svg" {
			for _, m := range inlineScript.FindAllStringSubmatch(s, -1) {
				if !strings.Contains(m[1], "src=") || strings.TrimSpace(m[2]) != "" {
					t.Errorf("%s: inline script", p)
				}
			}
			if handlerAttr.MatchString(s) {
				t.Errorf("%s: inline event handler attribute", p)
			}
			if styleAttr.MatchString(s) {
				t.Errorf("%s: inline style attribute", p)
			}
			if strings.Contains(strings.ToLower(s), "<style") {
				t.Errorf("%s: inline <style> element", p)
			}
		}
		if jsURL.MatchString(s) && !vendored && !strings.HasSuffix(p, "markdown.js") {
			t.Errorf("%s: javascript: URL", p)
		}
		if ext == ".html" {
			s = anchor.ReplaceAllString(s, "") // a link loads nothing until it is followed
		}
		for _, re := range external {
			if loc := re.FindStringIndex(s); loc != nil {
				t.Errorf("%s: loads a resource from another origin: %q", p, s[loc[0]:min(len(s), loc[1]+40)])
			}
		}
		if ext == ".js" || ext == ".mjs" {
			if loc := evalLike.FindStringIndex(s); loc != nil {
				t.Errorf("%s: eval-like construct %q", p, s[loc[0]:min(len(s), loc[1]+20)])
			}
			if !vendored {
				if loc := innerHTML.FindStringIndex(s); loc != nil {
					t.Errorf("%s: HTML string injection %q", p, s[loc[0]:loc[1]])
				}
				// setAttribute('style', ...) is blocked by style-src; CSSOM
				// (el.style.x = ...) is not.
				if strings.Contains(s, "setAttribute('style'") || strings.Contains(s, `setAttribute("style"`) {
					t.Errorf("%s: style attribute set from script", p)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 20 {
		t.Fatalf("only %d files checked; embed pattern broken?", checked)
	}
}

// Every relative module import must resolve to an embedded file, or the app
// fails at runtime with a blank screen.
func TestModuleImportsResolve(t *testing.T) {
	sub, _ := fs.Sub(uiFS, "ui")
	imp := regexp.MustCompile(`(?m)(?:^\s*import\s[^;]*?from\s*|^\s*export\s[^;]*?from\s*|\bimport\s*\(\s*|new URL\(\s*)["'](\.{1,2}/[^"']+)["']`)
	n := 0
	err := fs.WalkDir(sub, "static/js", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(p) != ".js" {
			return err
		}
		b, _ := fs.ReadFile(sub, p)
		for _, m := range imp.FindAllStringSubmatch(string(b), -1) {
			target := path.Join(path.Dir(p), m[1])
			if _, err := fs.Stat(sub, target); err != nil {
				t.Errorf("%s imports %s, which is not embedded", p, m[1])
			}
			n++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n < 30 {
		t.Fatalf("only %d imports found; regexp broken?", n)
	}
}

func TestVersionStable(t *testing.T) {
	a, err := build(uiFS)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := build(uiFS)
	if a.version != b.version || len(a.version) != 12 {
		t.Fatalf("version %q vs %q", a.version, b.version)
	}
	if !bytes.Equal(a.index.body, b.index.body) {
		t.Fatal("index differs between builds")
	}
}

func TestVendoredDocumented(t *testing.T) {
	doc, err := fs.ReadFile(uiFS, "ui/static/vendor/xterm/LICENSE-xterm.txt")
	if err != nil || !strings.Contains(string(doc), "MIT") {
		t.Fatal("xterm licence missing from the embedded files")
	}
	// Every vendored font ships with its licence and is recorded.
	record, err := os.ReadFile("VENDORED.md")
	if err != nil {
		t.Fatal(err)
	}
	fonts, _ := fs.Glob(uiFS, "ui/static/vendor/fonts/*.woff2")
	if len(fonts) == 0 {
		t.Fatal("no vendored fonts found")
	}
	for _, f := range fonts {
		name := path.Base(f)
		if !strings.Contains(string(record), name) {
			t.Errorf("%s is not recorded in VENDORED.md", name)
		}
		family, _, _ := strings.Cut(name, "-latin-")
		if lic, err := fs.ReadFile(uiFS, "ui/static/vendor/fonts/LICENSE-"+family+".txt"); err != nil || !strings.Contains(string(lic), "Open Font License") {
			t.Errorf("licence of %s missing", name)
		}
	}
}

// The icons the scripts ask for must exist in the sprite, or a control
// renders without its glyph.
func TestIconsExist(t *testing.T) {
	sprite, err := fs.ReadFile(uiFS, "ui/static/icons/sprite.svg")
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, m := range regexp.MustCompile(`<symbol id="([a-z0-9-]+)"`).FindAllStringSubmatch(string(sprite), -1) {
		have[m[1]] = true
	}
	use := regexp.MustCompile(`\bicon\('([a-z0-9-]+)'`)
	sub, _ := fs.Sub(uiFS, "ui")
	n := 0
	fs.WalkDir(sub, "static/js", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(p) != ".js" {
			return err
		}
		b, _ := fs.ReadFile(sub, p)
		for _, m := range use.FindAllStringSubmatch(string(b), -1) {
			n++
			if !have[m[1]] {
				t.Errorf("%s uses icon %q, which is not in the sprite", p, m[1])
			}
		}
		return nil
	})
	if n < 100 || len(have) < 60 {
		t.Fatalf("only %d icon uses and %d symbols found; regexp broken?", n, len(have))
	}
}
