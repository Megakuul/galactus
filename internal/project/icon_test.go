package project

import (
	"context"
	"encoding/binary"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func iconFiles(paths ...string) []iconFile {
	fs := make([]iconFile, len(paths))
	for i, p := range paths {
		fs[i] = iconFile{path: p, size: 1000, sha: p}
	}
	return fs
}

func rankedPaths(paths ...string) []string {
	var out []string
	for _, f := range rankIcons(iconFiles(paths...)) {
		out = append(out, f.path)
	}
	return out
}

// thisRepository is `git ls-files` of this repository, trimmed: every image,
// manifest and page, and enough of the rest to be a realistic tree.
var thisRepository = strings.Fields(`
README.md
cmd/galactusd/main.go
cmd/galactus-node/main.go
docs/API.md
docs/deployments.md
examples/projects/web-app/public/index.html
flake.nix
go.mod
internal/api/routes.go
internal/project/project.go
internal/screencast/viewer/favicon.svg
internal/screencast/viewer/index.html
internal/web/DESIGN.md
internal/web/ui/index.html
internal/web/ui/manifest.webmanifest
internal/web/ui/static/css/kit.css
internal/web/ui/static/icons/badge-96.png
internal/web/ui/static/icons/icon-180.png
internal/web/ui/static/icons/icon-192.png
internal/web/ui/static/icons/icon-512.png
internal/web/ui/static/icons/icon.svg
internal/web/ui/static/icons/maskable-512.png
internal/web/ui/static/icons/providers.svg
internal/web/ui/static/icons/sprite.svg
internal/web/ui/static/icons/stars.svg
internal/web/ui/static/js/app.js
internal/web/ui/static/vendor/fonts/inter-latin-wght-normal.woff2
internal/web/ui/sw.js
justfile
nix/module.nix
`)

func TestRankIconsThisRepository(t *testing.T) {
	got := rankedPaths(thisRepository...)
	if len(got) == 0 || got[0] != "internal/web/ui/static/icons/icon.svg" {
		t.Fatalf("ranked %v, want the app mark first", got)
	}
	for _, p := range got {
		if strings.HasSuffix(p, "sprite.svg") || strings.HasSuffix(p, "providers.svg") || strings.Contains(p, "maskable") || strings.HasPrefix(p, "examples/") {
			t.Errorf("%s is not an icon of the project", p)
		}
	}
}

func TestRankIcons(t *testing.T) {
	for _, c := range []struct {
		name  string
		paths []string
		want  string // the first; "" for none
	}{
		{"nothing", []string{"README.md", "main.go", "docs/screenshot.png", "assets/hero.jpg"}, ""},
		{"svg over png over ico", []string{"favicon.ico", "favicon.png", "favicon.svg"}, "favicon.svg"},
		{"png over ico", []string{"public/favicon.ico", "public/favicon.png"}, "public/favicon.png"},
		{"an svg one directory down beats the ico at the root", []string{"favicon.ico", "public/favicon.svg"}, "public/favicon.svg"},
		{"shallow over deep", []string{"packages/site/public/favicon.svg", "public/favicon.svg"}, "public/favicon.svg"},
		{"favicon over logo", []string{"logo.svg", "static/favicon.png"}, "static/favicon.png"},
		{"logo when there is nothing else", []string{"docs/logo.png", "docs/architecture.png"}, "docs/logo.png"},
		{"tiny rasters lose", []string{"public/favicon-16x16.png", "public/favicon-32x32.png", "public/android-chrome-192x192.png"}, "public/android-chrome-192x192.png"},
		{"apple touch icon", []string{"public/apple-touch-icon.png", "public/favicon-16x16.png"}, "public/apple-touch-icon.png"},
		{"next.js app icon", []string{"src/app/icon.png", "src/app/page.tsx"}, "src/app/icon.png"},
		{"electron", []string{"build/icon.png", "src/main.ts"}, "build/icon.png"},
		{"tauri", []string{"src-tauri/icons/32x32.png", "src-tauri/icons/128x128.png", "src-tauri/icons/128x128@2x.png", "src-tauri/icons/icon.icns"}, "src-tauri/icons/128x128@2x.png"},
		{"android: the largest density", []string{
			"app/src/main/res/mipmap-mdpi/ic_launcher.png", "app/src/main/res/mipmap-xxhdpi/ic_launcher.png",
			"app/src/main/res/mipmap-xxxhdpi/ic_launcher.png", "app/src/main/res/mipmap-xxxhdpi/ic_launcher_round.png",
			"app/src/main/res/drawable/ic_arrow.png"}, "app/src/main/res/mipmap-xxxhdpi/ic_launcher.png"},
		{"ios asset catalog", []string{"ios/App/Assets.xcassets/AppIcon.appiconset/AppIcon-20.png", "ios/App/Assets.xcassets/AppIcon.appiconset/AppIcon-1024.png",
			"ios/App/Assets.xcassets/Splash.imageset/splash.png"}, "ios/App/Assets.xcassets/AppIcon.appiconset/AppIcon-1024.png"},
		{"vendored and generated trees are skipped", []string{"node_modules/x/favicon.svg", "vendor/y/logo.png", "third_party/z/icon.png",
			"testdata/favicon.ico", "examples/app/public/favicon.svg", "dist/favicon.svg", "web/static/logo.png"}, "web/static/logo.png"},
		{"case does not matter", []string{"Assets/Logo.PNG"}, "Assets/Logo.PNG"},
		{"a named logo", []string{"assets/acme-logo.svg", "assets/diagram.svg"}, "assets/acme-logo.svg"},
		{".github", []string{".github/logo.png", "src/lib.rs"}, ".github/logo.png"},
	} {
		got := rankedPaths(c.paths...)
		first := ""
		if len(got) > 0 {
			first = got[0]
		}
		if first != c.want {
			t.Errorf("%s: first is %q, want %q (ranked %v)", c.name, first, c.want, got)
		}
	}

	// Over the size cap or empty: not a candidate. Among equals the smaller.
	fs := []iconFile{{path: "favicon.svg", size: iconMaxBytes + 1}, {path: "icon.svg", size: 0}, {path: "a/icon-512.png", size: 900}, {path: "a/icon-192.png", size: 300}}
	got := rankIcons(fs)
	if len(got) != 2 || got[0].path != "a/icon-192.png" {
		t.Errorf("ranked %v", got)
	}
}

func TestSplitIconSize(t *testing.T) {
	for stem, want := range map[string]struct {
		name string
		px   int
	}{
		"icon": {"icon", 0}, "icon-192": {"icon", 192}, "favicon-32x32": {"favicon", 32}, "128x128@2x": {"", 256},
		"apple-touch-icon-180x180": {"apple-touch-icon", 180}, "icon512": {"icon", 512}, "logo_64px": {"logo", 64}, "1024": {"", 1024},
	} {
		if name, px := splitIconSize(stem); name != want.name || px != want.px {
			t.Errorf("splitIconSize(%q) = %q, %d; want %q, %d", stem, name, px, want.name, want.px)
		}
	}
}

// testPNG is the start of a PNG file of the given size: all sniffIcon reads.
func testPNG(w, h int) []byte {
	b := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR")
	b = binary.BigEndian.AppendUint32(b, uint32(w))
	b = binary.BigEndian.AppendUint32(b, uint32(h))
	return append(b, 8, 6, 0, 0, 0)
}

const testSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><defs><linearGradient id="g"><stop offset="0" stop-color="#7c6bff"/></linearGradient></defs><circle cx="12" cy="12" r="10" fill="url(#g)"/></svg>`

func TestSniffIcon(t *testing.T) {
	ico := append([]byte{0, 0, 1, 0, 1, 0, 48, 48, 0, 0, 1, 0, 32, 0}, make([]byte, 8)...)
	for _, c := range []struct {
		name     string
		data     []byte
		wantType string
		wantGood bool
	}{
		{"png", testPNG(192, 192), "image/png", true},
		{"wide png", testPNG(600, 120), "image/png", false},
		{"tiny png", testPNG(16, 16), "image/png", false},
		{"jpeg", []byte("\xff\xd8\xff\xe0\x00\x10JFIF"), "image/jpeg", true},
		{"gif", []byte("GIF89a\x40\x00\x40\x00\x00"), "image/gif", true},
		{"webp", []byte("RIFF\x10\x00\x00\x00WEBPVP8 "), "image/webp", true},
		{"ico", ico, "image/x-icon", true},
		{"ico without a directory", []byte{0, 0, 1, 0, 9, 0}, "", false},
		{"svg", []byte(testSVG), "image/svg+xml", true},
		{"svg with a prolog", []byte("\xef\xbb\xbf<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!-- a mark -->\n" + testSVG), "image/svg+xml", true},
		{"wide svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 400 100"><path d="M0 0h400"/></svg>`), "image/svg+xml", false},
		{"html", []byte("<!doctype html><html><body><script>alert(1)</script></body></html>"), "", false},
		{"html named like a png", []byte("<html><img src=x></html>"), "", false},
		{"text", []byte("not an image"), "", false},
		{"empty", nil, "", false},
	} {
		ct, good, ok := sniffIcon(c.data)
		if ct != c.wantType || ok != (c.wantType != "") || good != c.wantGood {
			t.Errorf("%s: sniffIcon = %q, good %v, ok %v; want %q, good %v", c.name, ct, good, ok, c.wantType, c.wantGood)
		}
	}
	// An SVG over its own cap is refused even under the general one.
	big := []byte(strings.Replace(testSVG, "<defs>", "<!--"+strings.Repeat("x", iconMaxSVGBytes)+"--><defs>", 1))
	if _, _, ok := sniffIcon(big); ok {
		t.Error("an oversized SVG was accepted")
	}
}

func TestSVGSafe(t *testing.T) {
	wrap := func(inner string) string {
		return `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 10 10">` + inner + `</svg>`
	}
	safe := map[string]string{
		"plain":            testSVG,
		"doctype":          `<?xml version="1.0"?><!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd">` + testSVG,
		"use a fragment":   wrap(`<g id="a"/><use href="#a"/><use xlink:href="#a"/>`),
		"style element":    wrap(`<style>.a{fill:url(#g);stroke:#fff}</style><rect class="a" width="1" height="1"/>`),
		"style attribute":  wrap(`<rect style="fill: url('#g')" width="1" height="1"/>`),
		"embedded raster":  wrap(`<image href="data:image/png;base64,iVBORw0KGgo=" width="1" height="1"/>`),
		"editor metadata":  `<svg xmlns="http://www.w3.org/2000/svg" xmlns:inkscape="http://www.inkscape.org/namespaces/inkscape" xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:dc="http://purl.org/dc/elements/1.1/" inkscape:export-filename="C:\Users\me\icon.png" viewBox="0 0 1 1"><metadata><rdf:RDF><dc:type rdf:resource="http://purl.org/dc/dcmitype/StillImage"/></rdf:RDF></metadata></svg>`,
		"animation":        wrap(`<circle r="1"><animate attributeName="r" values="1;2;1" dur="2s" repeatCount="indefinite"/></circle>`),
		"character entity": wrap(`<title>a &amp; b &#169;</title>`),
	}
	for name, doc := range safe {
		if _, ok := svgSafe([]byte(doc)); !ok {
			t.Errorf("%s: refused: %s", name, doc)
		}
	}
	unsafe := map[string]string{
		"script":                        wrap(`<script>alert(1)</script>`),
		"script, other case":            wrap(`<SCRIPT>alert(1)</SCRIPT>`),
		"script in a foreign namespace": `<svg xmlns="http://www.w3.org/2000/svg" xmlns:h="http://www.w3.org/1999/xhtml"><h:script>alert(1)</h:script></svg>`,
		"script by reference":           wrap(`<script href="https://evil.example/x.js"/>`),
		"event handler":                 wrap(`<rect onclick="alert(1)" width="1" height="1"/>`),
		"onload on the root":            `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`,
		"handler, other case":           wrap(`<rect ONLOAD="x()" width="1" height="1"/>`),
		"foreignObject":                 wrap(`<foreignObject><body xmlns="http://www.w3.org/1999/xhtml">x</body></foreignObject>`),
		"iframe":                        wrap(`<iframe xmlns="http://www.w3.org/1999/xhtml" src="#"/>`),
		"javascript url":                wrap(`<a href="javascript:alert(1)"><rect width="1" height="1"/></a>`),
		"javascript url, split":         wrap(`<a xlink:href="java&#9;script:alert(1)"><rect width="1" height="1"/></a>`),
		"javascript url, by reference":  wrap(`<a href="&#106;avascript:alert(1)"><rect width="1" height="1"/></a>`),
		"javascript through animation":  wrap(`<a><set attributeName="href" to="javascript:alert(1)"/></a>`),
		"external image":                wrap(`<image href="https://evil.example/track.png"/>`),
		"protocol-relative image":       wrap(`<image xlink:href="//evil.example/track.png"/>`),
		"relative image":                wrap(`<image href="other.svg"/>`),
		"external use":                  wrap(`<use href="http://evil.example/a.svg#x"/>`),
		"html data url":                 wrap(`<a href="data:text/html,&lt;script&gt;alert(1)&lt;/script&gt;">x</a>`),
		"svg data url":                  wrap(`<image href="data:image/svg+xml;base64,PHN2Zz4="/>`),
		"css url":                       wrap(`<rect fill="url(https://evil.example/p.svg#a)"/>`),
		"css url in style":              wrap(`<rect style="background: URL( 'http://evil.example/x' )"/>`),
		"css url in a sheet":            wrap(`<style>rect{fill:url(//evil.example/x)}</style>`),
		"css import":                    wrap(`<style>@import "http://evil.example/x.css";</style>`),
		"css escape":                    wrap(`<style>rect{fill:u\72l(http://evil.example/x)}</style>`),
		"stylesheet instruction":        `<?xml-stylesheet href="http://evil.example/x.css"?>` + testSVG,
		"own entities":                  `<!DOCTYPE svg [<!ENTITY x "javascript:alert(1)">]><svg xmlns="http://www.w3.org/2000/svg"><a href="&x;"/></svg>`,
		"no namespace":                  `<svg viewBox="0 0 1 1"/>`,
		"not svg":                       `<html xmlns="http://www.w3.org/1999/xhtml"><body/></html>`,
		"malformed":                     `<svg xmlns="http://www.w3.org/2000/svg"><g></svg>`,
		"two roots":                     testSVG + testSVG,
		"other encoding":                `<?xml version="1.0" encoding="UTF-7"?>` + testSVG,
		"nothing":                       `   `,
	}
	for name, doc := range unsafe {
		if _, ok := svgSafe([]byte(doc)); ok {
			t.Errorf("%s: accepted: %s", name, doc)
		}
	}
}

func TestIconRefs(t *testing.T) {
	manifest := `{"name":"x","icons":[
		{"src":"img/tile-48.png","sizes":"48x48","type":"image/png"},
		{"src":"/img/tile-192.png","sizes":"192x192","type":"image/png","purpose":"any"},
		{"src":"img/mask.png","sizes":"512x512","purpose":"maskable"},
		{"src":"img/mark.svg","sizes":"any"},
		{"src":"https://cdn.example/x.png","sizes":"512x512"}]}`
	want := []string{"img/mark.svg", "/img/tile-192.png", "https://cdn.example/x.png", "img/tile-48.png", "img/mask.png"}
	if got := manifestIconRefs([]byte(manifest)); !reflect.DeepEqual(got, want) {
		t.Errorf("manifest refs %v, want %v", got, want)
	}
	// A browser extension's manifest.
	if got := manifestIconRefs([]byte(`{"manifest_version":3,"icons":{"16":"i/16.png","128":"i/128.png","48":"i/48.png"}}`)); !reflect.DeepEqual(got, []string{"i/128.png", "i/16.png", "i/48.png"}) {
		t.Errorf("extension manifest refs %v", got)
	}
	if got := manifestIconRefs([]byte(`{"icons":"nope"}`)); got != nil {
		t.Errorf("refs of a broken manifest: %v", got)
	}

	page := `<!doctype html><html><head>
		<link rel="stylesheet" href="/app.css">
		<link rel="shortcut icon" href="/favicon.ico">
		<LINK REL='icon' type="image/png" sizes="32x32" href='%PUBLIC_URL%/tile-32.png'>
		<link href=brand/mark.svg rel=icon>
		<link rel="mask-icon" href="/mask.svg" color="#000">
		<link rel="apple-touch-icon" href="/touch.png?v=3">
		</head></html>`
	want = []string{"brand/mark.svg", "/touch.png?v=3", "/favicon.ico", "%PUBLIC_URL%/tile-32.png"}
	if got := htmlIconRefs([]byte(page)); !reflect.DeepEqual(got, want) {
		t.Errorf("html refs %v, want %v", got, want)
	}

	for _, c := range []struct {
		dir, ref string
		want     []string
	}{
		{"web", "img/a.png", []string{"web/img/a.png", "web/public/img/a.png", "web/static/img/a.png"}},
		{".", "/favicon.svg", []string{"favicon.svg", "public/favicon.svg", "static/favicon.svg"}},
		{"site", "/a%20b.png?v=1#x", []string{"site/a b.png", "a b.png", "site/public/a b.png", "site/static/a b.png", "public/a b.png", "static/a b.png"}},
		{"public", "%PUBLIC_URL%/favicon.ico", []string{"public/favicon.ico", "favicon.ico", "public/public/favicon.ico", "public/static/favicon.ico", "static/favicon.ico"}},
		{"a/b", "../icon.png", []string{"a/icon.png"}},
		{"a", "../../etc/passwd", nil},
		{"", "https://cdn.example/x.png", nil},
		{"", "//cdn.example/x.png", nil},
		{"", "data:image/png;base64,AAAA", nil},
		{"", `..\x.png`, nil},
		{"", "", nil},
	} {
		if got := resolveIconRef(c.dir, c.ref); !reflect.DeepEqual(got, c.want) {
			t.Errorf("resolveIconRef(%q, %q) = %v, want %v", c.dir, c.ref, got, c.want)
		}
	}
}

func TestPickIcon(t *testing.T) {
	pick := func(files map[string]string) (*ProjectIcon, []string) {
		var fs []iconFile
		for p, c := range files {
			fs = append(fs, iconFile{path: p, size: int64(len(c)), sha: p})
		}
		var reads []string
		ic, err := pickIcon(fs, func(f iconFile) ([]byte, error) {
			reads = append(reads, f.path)
			return []byte(files[f.path]), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return ic, reads
	}
	png, wide := string(testPNG(256, 256)), string(testPNG(800, 200))

	// The best name wins and nothing else is read.
	ic, reads := pick(map[string]string{"public/favicon.svg": testSVG, "public/favicon.ico": "x", "README.md": "hi", "index.html": "<html>"})
	if ic == nil || ic.Path != "public/favicon.svg" || ic.ContentType != "image/svg+xml" || len(reads) != 1 || !strings.HasPrefix(ic.ETag, `"`) || len(ic.ETag) != 18 {
		t.Errorf("icon %+v, reads %v", ic, reads)
	}
	// A file that is not what its name says is passed over.
	ic, _ = pick(map[string]string{"favicon.svg": `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`, "favicon.png": "<html>", "assets/logo.png": png})
	if ic == nil || ic.Path != "assets/logo.png" || ic.ContentType != "image/png" {
		t.Errorf("icon %+v", ic)
	}
	// The type follows the content, not the extension.
	ic, _ = pick(map[string]string{"favicon.ico": png})
	if ic == nil || ic.ContentType != "image/png" {
		t.Errorf("icon %+v", ic)
	}
	// A wordmark is used only when there is nothing square.
	ic, _ = pick(map[string]string{"logo.png": wide, "docs/logo.png": png})
	if ic == nil || ic.Path != "docs/logo.png" {
		t.Errorf("icon %+v", ic)
	}
	ic, _ = pick(map[string]string{"logo.png": wide})
	if ic == nil || ic.Path != "logo.png" {
		t.Errorf("icon %+v", ic)
	}
	// Nothing by name: the manifest, then the page.
	ic, _ = pick(map[string]string{"web/manifest.json": `{"icons":[{"src":"img/brand-192.png","sizes":"192x192"}]}`, "web/img/brand-192.png": png, "web/img/other.png": png})
	if ic == nil || ic.Path != "web/img/brand-192.png" {
		t.Errorf("icon from the manifest: %+v", ic)
	}
	ic, _ = pick(map[string]string{"index.html": `<link rel="icon" type="image/svg+xml" href="/vite.svg">`, "public/vite.svg": testSVG, "src/assets/react.svg": testSVG})
	if ic == nil || ic.Path != "public/vite.svg" {
		t.Errorf("icon from the page: %+v", ic)
	}
	// A reference into a skipped tree, to another site or to a non-image is not followed.
	ic, reads = pick(map[string]string{"index.html": `<link rel="icon" href="node_modules/x/a.png"><link rel="icon" href="https://e.example/a.png"><link rel="icon" href="main.js">`,
		"node_modules/x/a.png": png, "main.js": "x"})
	if ic != nil || len(reads) != 1 {
		t.Errorf("icon %+v, reads %v", ic, reads)
	}
	if ic, _ = pick(map[string]string{"main.go": "package main"}); ic != nil {
		t.Errorf("icon %+v", ic)
	}
}

func TestParseIconTree(t *testing.T) {
	out := "100644 blob aaa     120\tfavicon.svg\x00" +
		"100755 blob bbb      77\tdir/with space/icon.png\x00" +
		"120000 blob ccc      11\tlogo.png\x00" + // a symbolic link
		"160000 commit ddd       -\tsub\x00"
	want := []iconFile{{"favicon.svg", 120, "aaa"}, {"dir/with space/icon.png", 77, "bbb"}}
	if got := parseIconTree(out); !reflect.DeepEqual(got, want) {
		t.Errorf("parsed %v, want %v", got, want)
	}
}

func TestIconFromRepository(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/app", "main", map[string]string{"README.md": "hi\n", "web/static/logo.png": string(testPNG(128, 128))})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	ic, err := e.svc.Icon(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ic.Path != "web/static/logo.png" || ic.ContentType != "image/png" || string(ic.Data) != string(testPNG(128, 128)) {
		t.Errorf("icon %q %q, %d bytes", ic.Path, ic.ContentType, len(ic.Data))
	}

	// GitHub moves on. Icon does not fetch, so it keeps its answer until
	// something else does; then it follows the default branch.
	e.commitTo("acme/app", "main", map[string]string{"public/favicon.svg": testSVG})
	if again, err := e.svc.Icon(ctx, p.ID); err != nil || again.ETag != ic.ETag {
		t.Errorf("before the fetch: %q %v", again.Path, err)
	}
	e.svc.RefreshInterval = 0
	if _, err := e.svc.Memory(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	next, err := e.svc.Icon(ctx, p.ID)
	if err != nil || next.Path != "public/favicon.svg" || next.ContentType != "image/svg+xml" || next.ETag == ic.ETag {
		t.Errorf("after the fetch: %q %q %v", next.Path, next.ContentType, err)
	}

	// Cached: with the repository gone the answer is still there.
	e.svc.gitBin = "/nonexistent/git"
	if cached, err := e.svc.Icon(ctx, p.ID); err != nil || cached.ETag != next.ETag {
		t.Errorf("not served from the cache: %v", err)
	}
	if _, err := e.svc.Icon(ctx, "nope"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown project: %v", err)
	}
}

func TestIconNoneIsCached(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/lib", "main", map[string]string{"README.md": "hi\n", "favicon.svg": `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/lib"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Icon(ctx, p.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("a repository whose only candidate is unsafe: %v", err)
	}
	git := e.svc.gitBin
	e.svc.gitBin = "/nonexistent/git"
	if _, err := e.svc.Icon(ctx, p.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("the negative answer was not cached: %v", err)
	}
	// Past the recheck interval git is asked for the commit only; the tree
	// is not listed again while the commit is the same.
	e.svc.gitBin = git
	now := e.svc.now()
	e.svc.now = func() time.Time { return now.Add(2 * iconRecheck) }
	if _, err := e.svc.Icon(ctx, p.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("after the recheck: %v", err)
	}
	if got := e.svc.icons.get(p.ID); got == nil || got.icon != nil || got.commit == "" || !got.checked.After(now) {
		t.Errorf("cache entry %+v", got)
	}
}

func TestIconCacheBounded(t *testing.T) {
	var c iconCache
	t0 := time.Unix(1000, 0)
	for i := 0; i < iconCacheMax+10; i++ {
		c.put(strconv.Itoa(i), &iconEntry{checked: t0.Add(time.Duration(i) * time.Second)})
	}
	if len(c.m) != iconCacheMax || c.get("0") != nil || c.get(strconv.Itoa(iconCacheMax+9)) == nil {
		t.Errorf("%d entries, oldest kept: %v", len(c.m), c.get("0") != nil)
	}
	c.stale("20")
	if e := c.get("20"); e == nil || !e.checked.IsZero() {
		t.Errorf("stale left %+v", e)
	}
}
