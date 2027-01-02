// Package web serves the browser UI: a single-page app written as plain
// HTML, CSS and JavaScript modules, embedded into the binary as-is (no build
// step). The API it talks to is described in docs/API.md.
//
// URL layout:
//
//	/static/<version>/...   immutable assets; <version> is a hash of all files
//	/sw.js                  service worker (scope "/"), never cached
//	/manifest.webmanifest   PWA manifest
//	/welcome, /credits      documents of their own (welcome.html, credits.html)
//	anything else           index.html (client-side routing)
//
// index.html, sw.js and the manifest refer to assets through the placeholder
// __STATIC__, replaced at start with /static/<version>. A new binary therefore
// changes every asset URL, which is what makes year-long caching safe without
// a bundler that hashes file names.
package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed all:ui
var uiFS embed.FS

const (
	staticPrefix = "/static/"
	placeholder  = "__STATIC__"
	// shellPlaceholder in sw.js is replaced with the JSON list of asset URLs
	// to precache, so the list never drifts from the embedded files.
	shellPlaceholder = `["__SHELL__"]`

	cacheImmutable = "public, max-age=31536000, immutable"
	cacheNone      = "no-cache"
)

type asset struct {
	body  []byte
	gz    []byte // nil when compression does not pay off
	ctype string
	etag  string
	cache string
}

type site struct {
	version string
	static  map[string]*asset // key: path below ui/static, e.g. "js/app.js"
	root    map[string]*asset // key: URL path, e.g. "/sw.js"
	index   *asset
}

var (
	once  sync.Once
	built *site
	// modTime is fixed so that http.ServeContent does not emit Last-Modified
	// from an arbitrary clock; ETags carry the validation.
	modTime = time.Time{}
)

// Handler returns the handler for the web UI. Mount it at "/" after the API
// routes; it answers /api/ and /preview/ with 404 so that a missing API route
// never turns into an HTML page.
func Handler() http.Handler {
	once.Do(func() {
		s, err := build(uiFS)
		if err != nil {
			// The files are embedded at compile time; failing here is a
			// programming error that tests catch.
			panic("web: " + err.Error())
		}
		built = s
	})
	return built
}

// Version is the asset version of the embedded UI.
func Version() string {
	Handler()
	return built.version
}

func build(fsys fs.FS) (*site, error) {
	sub, err := fs.Sub(fsys, "ui")
	if err != nil {
		return nil, err
	}
	var names []string
	err = fs.WalkDir(sub, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			names = append(names, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(names)

	raw := map[string][]byte{}
	h := sha256.New()
	for _, n := range names {
		b, err := fs.ReadFile(sub, n)
		if err != nil {
			return nil, err
		}
		raw[n] = b
		h.Write([]byte(n))
		h.Write([]byte{0})
		h.Write(b)
	}
	version := hex.EncodeToString(h.Sum(nil))[:12]
	base := staticPrefix + version

	s := &site{version: version, static: map[string]*asset{}, root: map[string]*asset{}}
	var shell []string
	for _, n := range names {
		if rel, ok := strings.CutPrefix(n, "static/"); ok {
			s.static[rel] = newAsset(rel, raw[n], cacheImmutable)
			// The terminal emulator is large and only needed on one screen, there
			// are many photographs, and the landing page is not part of the app;
			// all that is cached when first used instead of at install.
			if !strings.HasPrefix(rel, "vendor/xterm/") && !strings.HasPrefix(rel, "photos/") && !strings.Contains(rel, "newsreader") && rel != "css/welcome.css" && !strings.HasSuffix(rel, ".txt") && !strings.HasSuffix(rel, ".md") {
				shell = append(shell, base+"/"+rel)
			}
		}
	}
	shellJSON, _ := json.Marshal(append([]string{"/"}, shell...))

	fill := func(b []byte) []byte {
		b = bytes.ReplaceAll(b, []byte(placeholder), []byte(base))
		return bytes.ReplaceAll(b, []byte(shellPlaceholder), shellJSON)
	}
	for _, n := range names {
		if strings.HasPrefix(n, "static/") {
			continue
		}
		a := newAsset(n, fill(raw[n]), cacheNone)
		if n == "index.html" {
			s.index = a
			continue
		}
		s.root["/"+strings.TrimSuffix(n, ".html")] = a
	}
	// Browsers, bookmarks and link previews ask for this path unprompted.
	if ico, ok := raw["static/icons/tab.ico"]; ok {
		s.root["/favicon.ico"] = newAsset("favicon.ico", ico, cacheNone)
	}
	if s.index == nil {
		return nil, fs.ErrNotExist
	}
	return s, nil
}

var contentTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".json":        "application/json",
	".webmanifest": "application/manifest+json",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".webp":        "image/webp",
	".ico":         "image/x-icon",
	".txt":         "text/plain; charset=utf-8",
	".md":          "text/markdown; charset=utf-8",
	".woff2":       "font/woff2",
}

func newAsset(name string, body []byte, cache string) *asset {
	ct, ok := contentTypes[path.Ext(name)]
	if !ok {
		ct = "application/octet-stream"
	}
	sum := sha256.Sum256(body)
	a := &asset{body: body, ctype: ct, etag: `"` + hex.EncodeToString(sum[:8]) + `"`, cache: cache}
	if compressible(ct) && len(body) > 512 {
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		zw.Write(body)
		zw.Close()
		if buf.Len() < len(body)*9/10 {
			a.gz = buf.Bytes()
		}
	}
	return a
}

func compressible(ct string) bool {
	return strings.HasPrefix(ct, "text/") || strings.Contains(ct, "json") || strings.Contains(ct, "svg")
}

func (s *site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/api/") || p == "/api" || strings.HasPrefix(p, "/preview/"):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":"not found"}` + "\n"))
	case strings.HasPrefix(p, staticPrefix):
		s.serveStatic(w, r, strings.TrimPrefix(p, staticPrefix))
	default:
		if a, ok := s.root[p]; ok {
			serve(w, r, a, a.cache)
			return
		}
		// Paths that look like files are not client routes; answering them
		// with HTML would hide broken links and confuse MIME sniffing.
		if strings.Contains(path.Base(p), ".") {
			http.NotFound(w, r)
			return
		}
		serve(w, r, s.index, cacheNone)
	}
}

func (s *site) serveStatic(w http.ResponseWriter, r *http.Request, rest string) {
	ver, rel, ok := strings.Cut(rest, "/")
	if !ok || rel == "" || strings.Contains(rel, "..") {
		http.NotFound(w, r)
		return
	}
	a, found := s.static[rel]
	if !found {
		http.NotFound(w, r)
		return
	}
	cache := cacheImmutable
	if ver != s.version {
		// A page loaded before an upgrade asks for its old version. It gets
		// the current file, but must not pin it under the old URL forever.
		cache = cacheNone
	}
	serve(w, r, a, cache)
}

func serve(w http.ResponseWriter, r *http.Request, a *asset, cache string) {
	h := w.Header()
	h.Set("Content-Type", a.ctype)
	h.Set("Cache-Control", cache)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Add("Vary", "Accept-Encoding")
	body, etag := a.body, a.etag
	if a.gz != nil && acceptsGzip(r) {
		body = a.gz
		etag = strings.TrimSuffix(a.etag, `"`) + `-gz"`
		h.Set("Content-Encoding", "gzip")
	}
	h.Set("ETag", etag)
	http.ServeContent(w, r, "", modTime, bytes.NewReader(body))
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		enc, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.TrimSpace(enc) != "gzip" {
			continue
		}
		q := strings.TrimSpace(params)
		if v, ok := strings.CutPrefix(q, "q="); ok {
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			return err == nil && f > 0
		}
		return true
	}
	return false
}
