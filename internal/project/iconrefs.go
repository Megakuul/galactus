package project

import (
	"encoding/base64"
	"encoding/json"
	"html"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// What a repository says about its icon: web manifests, pages and templates,
// project files, the README. See the top of icon.go for the order.

// pageStems are the names, without any extension, of files that usually hold
// the <head> of a site.
var pageStems = map[string]bool{
	"index": true, "app": true, "_app": true, "base": true, "_base": true, "layout": true, "_layout": true,
	"+layout": true, "root": true, "__root": true, "document": true, "_document": true, "+document": true,
	"+html": true, "head": true, "_head": true, "basehead": true, "header": true, "_header": true, "main": true,
	"default": true, "application": true, "baselayout": true, "mainlayout": true, "rootlayout": true,
	"_host": true, "page": true, "shell": true, "template": true, "seo": true, "meta": true,
}

// pageExts are the extensions such a file has.
var pageExts = map[string]bool{
	".html": true, ".htm": true, ".xhtml": true, ".astro": true, ".vue": true, ".svelte": true, ".tsx": true,
	".jsx": true, ".templ": true, ".tmpl": true, ".gohtml": true, ".gotmpl": true, ".tpl": true, ".ejs": true,
	".hbs": true, ".mustache": true, ".njk": true, ".liquid": true, ".jinja": true, ".jinja2": true, ".j2": true,
	".php": true, ".erb": true, ".heex": true, ".eex": true, ".cshtml": true, ".razor": true, ".twig": true,
}

type iconMetaKind int

const (
	iconMetaNone iconMetaKind = iota
	iconMetaManifest
	iconMetaPage
	iconMetaProject
)

// iconMeta says whether a file, given by its lower-case path, is one that may
// name the icon.
func iconMeta(lower string) iconMetaKind {
	base := path.Base(lower)
	switch base {
	case "manifest.json", "site.webmanifest":
		return iconMetaManifest
	case "package.json", "app.json", "app.config.js", "app.config.ts", "tauri.conf.json", "project.godot", "pubspec.yaml",
		"nuxt.config.ts", "nuxt.config.js", "docusaurus.config.js", "docusaurus.config.ts", "astro.config.mjs",
		"astro.config.ts", "mkdocs.yml", "mint.json", "docs.json", "wails.json", "fabric.mod.json":
		return iconMetaProject
	}
	if strings.HasSuffix(lower, ".vitepress/config.ts") || strings.HasSuffix(lower, ".vitepress/config.mts") ||
		strings.HasSuffix(lower, ".vitepress/config.js") || strings.HasSuffix(lower, ".vitepress/config.mjs") {
		return iconMetaProject
	}
	ext := path.Ext(base)
	switch ext {
	case ".webmanifest":
		return iconMetaManifest
	case ".csproj", ".fsproj", ".vbproj", ".nuspec":
		return iconMetaProject
	}
	// The name before the first dot: index.html.tmpl, app.blade.php.
	if stem, _, _ := strings.Cut(base, "."); pageExts[ext] && pageStems[stem] {
		return iconMetaPage
	}
	return iconMetaNone
}

// referencedIcons returns the images that manifests, pages and project files
// name as icons, those of the files nearest to the root first.
func referencedIcons(files []iconFile, read func(iconFile) ([]byte, error)) ([]iconFile, error) {
	type meta struct {
		f    iconFile
		cost int
	}
	metas := map[iconMetaKind][]meta{}
	for _, f := range files {
		if f.size <= 0 || f.size > iconMetaMaxBytes {
			continue
		}
		lower := strings.ToLower(f.path)
		kind := iconMeta(lower)
		if kind == iconMetaNone {
			continue
		}
		cost, ok := dirCost(strings.TrimSuffix(strings.TrimSuffix(lower, path.Base(lower)), "/"))
		if !ok || cost > 9 {
			continue
		}
		// An index.html is a page for certain, the others only by habit.
		if kind == iconMetaPage && path.Base(lower) != "index.html" {
			cost++
		}
		metas[kind] = append(metas[kind], meta{f, cost})
	}

	tree := newIconTree(files)
	var out []iconFile
	seen := map[string]bool{}
	for _, step := range []struct {
		kind iconMetaKind
		refs func([]byte) []string
	}{{iconMetaManifest, manifestIconRefs}, {iconMetaPage, pageIconRefs}, {iconMetaProject, projectIconRefs}} {
		ms := metas[step.kind]
		sort.SliceStable(ms, func(i, j int) bool {
			if ms[i].cost != ms[j].cost {
				return ms[i].cost < ms[j].cost
			}
			return ms[i].f.path < ms[j].f.path
		})
		for _, m := range ms[:min(len(ms), iconMaxMeta)] {
			b, err := read(m.f)
			if err != nil {
				return nil, err
			}
			for _, ref := range step.refs(b) {
				if data := inlineIcon(ref); data != nil {
					out = append(out, iconFile{path: m.f.path, size: int64(len(data)), data: data})
				} else if f, ok := tree.find(path.Dir(m.f.path), ref); ok && !seen[f.path] {
					seen[f.path] = true
					out = append(out, f)
				}
			}
		}
	}
	return out, nil
}

// iconTree finds the images of a tree by what a URL says about them.
type iconTree struct {
	byPath map[string]iconFile
	images []iconFile
}

func newIconTree(files []iconFile) *iconTree {
	t := &iconTree{byPath: map[string]iconFile{}}
	for _, f := range files {
		if !iconFits(f) {
			continue
		}
		if _, allowed := dirCost(strings.ToLower(strings.TrimPrefix(path.Dir(f.path), "."))); !allowed {
			continue
		}
		t.byPath[f.path] = f
		t.images = append(t.images, f)
	}
	return t
}

// find returns the image that ref, written in a file of directory dir, stands
// for. When it is in none of the places resolveIconRef knows, the site has a
// root of its own: the directories above dir are tried, and then an image
// whose path ends in ref, if there is exactly one.
func (t *iconTree) find(dir, ref string) (iconFile, bool) {
	tries := resolveIconRef(dir, ref)
	for _, p := range tries {
		if f, ok := t.byPath[p]; ok {
			return f, true
		}
	}
	if len(tries) == 0 {
		return iconFile{}, false
	}
	rel := iconRefPath(ref)
	if rel == "" || strings.HasPrefix(rel, "../") {
		return iconFile{}, false
	}
	for d := dir; d != "." && d != "/" && d != ""; {
		d = path.Dir(d)
		for _, sub := range []string{"", "public", "static", "assets"} {
			if f, ok := t.byPath[path.Join(d, sub, rel)]; ok {
				return f, true
			}
		}
	}
	// "/static/img/x.png" may be served from web/files/img/x.png.
	for rel != "" {
		var hits []iconFile
		for _, f := range t.images {
			if strings.HasSuffix(f.path, "/"+rel) {
				hits = append(hits, f)
			}
		}
		if len(hits) == 1 {
			return hits[0], true
		}
		if len(hits) > 1 {
			break
		}
		_, rel, _ = strings.Cut(rel, "/")
	}
	return iconFile{}, false
}

// inlineIcon returns the content of a data: URL of an image, nil for any
// other reference. What it holds is checked like a file.
func inlineIcon(ref string) []byte {
	ref = strings.TrimSpace(ref)
	if len(ref) < 5 || !strings.EqualFold(ref[:5], "data:") {
		return nil
	}
	head, body, ok := strings.Cut(ref[5:], ",")
	head = strings.ToLower(head)
	if !ok || !strings.HasPrefix(head, "image/") || body == "" {
		return nil
	}
	// Browsers take a stray "%" (width='100%') as it is.
	raw := looseUnescape(body)
	if !strings.HasSuffix(head, ";base64") {
		return []byte(raw)
	}
	raw = strings.TrimRight(strings.Join(strings.Fields(raw), ""), "=")
	data, err := base64.RawStdEncoding.DecodeString(raw)
	if err != nil || len(data) == 0 {
		return nil
	}
	return data
}

var percentRe = regexp.MustCompile(`%[0-9a-fA-F]{2}`)

func looseUnescape(s string) string {
	return percentRe.ReplaceAllStringFunc(s, func(h string) string {
		n, _ := strconv.ParseUint(h[1:], 16, 8)
		return string([]byte{byte(n)})
	})
}

// refRank orders references found in one document: by format, then by the
// declared size like iconScore does.
func refRank(ref string, px int) int {
	clean, _, _ := strings.Cut(ref, "?")
	rank := iconFormats[strings.ToLower(path.Ext(clean))]
	if strings.HasPrefix(ref, "data:") {
		rank = iconFormats[".png"]
		if strings.HasPrefix(ref, "data:image/svg") {
			rank = iconFormats[".svg"]
		}
	}
	switch {
	case px == 0:
	case px < 64:
		rank -= 25
	case px >= 192:
		rank += 4
	case px >= 128:
		rank += 3
	}
	return rank
}

// sizesPx is the largest edge named in a `sizes` value ("192x192 512x512");
// 0 for "any" or nothing.
func sizesPx(sizes string) int {
	px := 0
	for _, s := range strings.Fields(strings.ToLower(sizes)) {
		w, _, _ := strings.Cut(s, "x")
		if n, err := strconv.Atoi(w); err == nil && n > px {
			px = n
		}
	}
	return px
}

func sortRefs(refs []string, rank map[string]int) []string {
	sort.SliceStable(refs, func(i, j int) bool { return rank[refs[i]] > rank[refs[j]] })
	return refs
}

// manifestIconRefs returns the `src` of the icons of a web manifest, best
// first. A browser extension's manifest.json, whose `icons` is an object of
// size to path, is understood too.
func manifestIconRefs(data []byte) []string {
	var doc struct {
		Icons json.RawMessage `json:"icons"`
	}
	if json.Unmarshal(data, &doc) != nil || len(doc.Icons) == 0 {
		return nil
	}
	rank := map[string]int{}
	var refs []string
	add := func(src string, r int) {
		if src == "" {
			return
		}
		if old, ok := rank[src]; !ok {
			refs = append(refs, src)
			rank[src] = r
		} else if r > old {
			rank[src] = r
		}
	}
	var list []struct {
		Src     string `json:"src"`
		Sizes   string `json:"sizes"`
		Purpose string `json:"purpose"`
	}
	var bySize map[string]string
	if json.Unmarshal(doc.Icons, &list) == nil {
		for _, ic := range list {
			r := refRank(ic.Src, sizesPx(ic.Sizes))
			// A maskable or monochrome icon is drawn to be cropped or tinted.
			if p := strings.Fields(strings.ToLower(ic.Purpose)); len(p) > 0 && !slices.Contains(p, "any") {
				r -= 30
			}
			add(ic.Src, r)
		}
	} else if json.Unmarshal(doc.Icons, &bySize) == nil {
		for size, src := range bySize {
			add(src, refRank(src, sizesPx(size)))
		}
		sort.Strings(refs) // map order is random
	}
	return sortRefs(refs, rank)
}

var (
	// A quoted value may hold a ">": the page's icon as a data: URL.
	linkTagRe  = regexp.MustCompile(`(?is)<link\b(?:"[^"]*"|'[^']*'|[^>"'])*>`)
	linkAttrRe = regexp.MustCompile(`(?is)\b(rel|href|sizes)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))`)
)

// htmlIconRefs returns the href of every <link rel="icon"> (also "shortcut
// icon" and "apple-touch-icon") of an HTML document, best first. A
// "mask-icon" is a one-colour silhouette and is left out.
func htmlIconRefs(data []byte) []string {
	rank := map[string]int{}
	var refs []string
	for _, tag := range linkTagRe.FindAll(data, -1) {
		attr := map[string]string{}
		for _, m := range linkAttrRe.FindAllSubmatch(tag, -1) {
			attr[strings.ToLower(string(m[1]))] = string(m[2]) + string(m[3]) + string(m[4])
		}
		rel := strings.Fields(strings.ToLower(attr["rel"]))
		href := strings.TrimSpace(html.UnescapeString(attr["href"]))
		if strings.ContainsAny(href, "{}") || strings.Contains(href, "<%") || strings.Contains(href, "<?") {
			if !strings.HasPrefix(href, "data:") {
				// A template: the path is a literal somewhere inside, and
				// its quotes may have ended the attribute early.
				href = imagePathRe.FindString(string(tag[strings.Index(string(tag), "href"):]))
			}
		}
		if href == "" || !(slices.Contains(rel, "icon") || slices.Contains(rel, "apple-touch-icon") || slices.Contains(rel, "apple-touch-icon-precomposed")) {
			continue
		}
		if _, ok := rank[href]; !ok {
			refs = append(refs, href)
			rank[href] = refRank(href, sizesPx(attr["sizes"]))
		}
	}
	return sortRefs(refs, rank)
}

// imagePathRe finds the path of an image inside something else.
var imagePathRe = regexp.MustCompile(`(?i)[\w@./~+-]+\.(?:svg|png|ico|webp|jpe?g|gif)\b`)

var (
	// The forms of a framework's head: {rel: 'icon', href: '/x.svg'} either
	// way around, and icons: {icon: [{url: '/x.svg'}]}.
	relHrefRe  = regexp.MustCompile(`(?is)\brel["']?\s*:\s*["'](?:shortcut )?icon["'][^{}]*?\bhref["']?\s*:\s*["'` + "`" + `]([^"'` + "`" + `]+)`)
	hrefRelRe  = regexp.MustCompile(`(?is)\bhref["']?\s*:\s*["'` + "`" + `]([^"'` + "`" + `]+)["'` + "`" + `][^{}]*?\brel["']?\s*:\s*["'](?:shortcut )?icon["']`)
	iconsURLRe = regexp.MustCompile(`(?is)\bicons["']?\s*:\s*[\[{][^;]{0,300}?\burl["']?\s*:\s*["'` + "`" + `]([^"'` + "`" + `]+)`)
	// A key that is an icon with an image as its value, in JSON, YAML,
	// JavaScript, Godot's and MSBuild's formats.
	iconKeyRe = regexp.MustCompile(`(?i)(?:^|[\s"'<{,/])(?:icons?|favicon|shortcut|applicationicon|packageicon|image_path|logo)["']?\s*(?:[:=>]|:\s*\[)\s*["'` + "`" + `]?([^"'` + "`" + `<>\r\n,]+\.(?:svg|png|ico|webp|jpe?g|gif))\b`)
)

func codeIconRefs(data []byte, res ...*regexp.Regexp) []string {
	rank := map[string]int{}
	var refs []string
	for _, re := range res {
		for _, m := range re.FindAllSubmatch(data, -1) {
			ref := strings.TrimSpace(string(m[1]))
			if _, ok := rank[ref]; !ok {
				refs = append(refs, ref)
				rank[ref] = refRank(ref, 0)
			}
		}
	}
	return sortRefs(refs, rank)
}

// pageIconRefs returns what a page, a layout or a template names as icon.
func pageIconRefs(data []byte) []string {
	return append(htmlIconRefs(data), codeIconRefs(data, relHrefRe, hrefRelRe, iconsURLRe)...)
}

// projectIconRefs returns what a project file names as icon.
func projectIconRefs(data []byte) []string {
	return append(htmlIconRefs(data), codeIconRefs(data, relHrefRe, hrefRelRe, iconKeyRe)...)
}

var schemeRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)

// iconRefRoots are placeholders for the root of the site or the project:
// Create React App, SvelteKit, Vite, Godot.
var iconRefRoots = []string{"%PUBLIC_URL%", "%sveltekit.assets%", "%BASE_URL%", "res://"}

// cleanIconRef returns the path of a URL, "" when it leaves the repository.
func cleanIconRef(ref string) string {
	ref = strings.TrimSpace(ref)
	for _, root := range iconRefRoots {
		if rest, ok := strings.CutPrefix(ref, root); ok {
			ref = "/" + strings.TrimPrefix(rest, "/")
			break
		}
	}
	if i := strings.IndexAny(ref, "?#"); i >= 0 {
		ref = ref[:i]
	}
	if ref == "" || strings.HasPrefix(ref, "//") || strings.ContainsAny(ref, "\\\x00") || schemeRe.MatchString(ref) {
		return ""
	}
	if u, err := url.PathUnescape(ref); err == nil {
		ref = u
	}
	return ref
}

// iconRefPath is cleanIconRef without a leading "/" or "./".
func iconRefPath(ref string) string {
	if ref = cleanIconRef(ref); ref == "" {
		return ""
	}
	if ref = path.Clean(strings.TrimLeft(ref, "/")); ref == "." || ref == ".." {
		return ""
	}
	return ref
}

// resolveIconRef turns a URL from a manifest or a page in directory dir into
// the repository paths it may stand for, likeliest first; none for a URL
// that leaves the repository. A site-absolute URL ("/favicon.svg") is
// relative to wherever the site's root is, which is usually the document's
// directory or a public/ or static/ next to it.
func resolveIconRef(dir, ref string) []string {
	ref = cleanIconRef(ref)
	if ref == "" {
		return nil
	}
	if dir == "." {
		dir = ""
	}
	abs := strings.HasPrefix(ref, "/")
	rel := path.Clean(strings.TrimLeft(ref, "/"))
	tries := []string{path.Join(dir, rel)}
	// "../x" says exactly where the file is; there is nothing to guess.
	if rel != ".." && !strings.HasPrefix(rel, "../") {
		if abs {
			tries = append(tries, rel)
		}
		tries = append(tries, path.Join(dir, "public", rel), path.Join(dir, "static", rel))
		if abs {
			tries = append(tries, path.Join("public", rel), path.Join("static", rel))
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, p := range tries {
		p = path.Clean(p)
		if p == "." || p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// ---------------------------------------------------------------- the README

const (
	// readmeHead is how much of a README is looked at, readmeIconMax how many
	// of its images: a mark stands at the top.
	readmeHead    = 6 << 10
	readmeIconMax = 3
)

var (
	readmeImageRe = regexp.MustCompile(`(?is)<(?:img|source)\b[^>]*?\bsrc(?:set)?\s*=\s*["']([^"'\s]+)|!\[[^\]]*\]\(\s*<?([^)\s>]+)`)
	// notAMarkRe matches the names of pictures that show something else.
	notAMarkRe = regexp.MustCompile(`(?i)screen|shot|demo|banner|diagram|architect|hero|preview|chart|graph|example|badge|cover|overview|flow|result|output|render|photo`)
)

// readmeIcons returns the first images of the README at the root that are
// files of this repository.
func readmeIcons(hints iconHints, files []iconFile, read func(iconFile) ([]byte, error)) ([]iconFile, error) {
	var readme *iconFile
	for i, f := range files {
		switch strings.ToLower(f.path) {
		case "readme.md", "readme", "readme.markdown", ".github/readme.md", "docs/readme.md":
			if f.size > 0 && f.size <= iconMetaMaxBytes && (readme == nil || len(f.path) < len(readme.path)) {
				readme = &files[i]
			}
		}
	}
	if readme == nil {
		return nil, nil
	}
	b, err := read(*readme)
	if err != nil {
		return nil, err
	}
	tree := newIconTree(files)
	var out []iconFile
	for _, m := range readmeImageRe.FindAllSubmatch(b[:min(len(b), readmeHead)], -1) {
		ref := ownFileURL(hints.repo, html.UnescapeString(string(m[1])+string(m[2])))
		f, ok := tree.find(path.Dir(readme.path), ref)
		if !ok || notAMarkRe.MatchString(path.Base(f.path)) {
			continue
		}
		if out = append(out, f); len(out) == readmeIconMax {
			break
		}
	}
	return out, nil
}

// ownFileURL turns the address of a file of repo (owner/name) on GitHub into
// its path. Any other reference is returned as it is.
func ownFileURL(repo, ref string) string {
	if repo == "" {
		return ref
	}
	u, err := url.Parse(ref)
	if err != nil || u.Scheme != "https" {
		return ref
	}
	rest, own := strings.CutPrefix(strings.ToLower(u.Path), "/"+strings.ToLower(repo)+"/")
	if !own {
		return ref
	}
	rest = u.Path[len(u.Path)-len(rest):]
	switch strings.ToLower(u.Host) {
	case "github.com":
		kind, after, _ := strings.Cut(rest, "/")
		if kind != "blob" && kind != "raw" {
			return ref
		}
		rest = after
	case "raw.githubusercontent.com":
	default:
		return ref
	}
	rest = strings.TrimPrefix(rest, "refs/heads/")
	_, file, ok := strings.Cut(rest, "/") // the branch
	if !ok {
		return ref
	}
	return "/" + (&url.URL{Path: file}).EscapedPath()
}
