package project

// Project icons.
//
// Icon finds the image a project is recognised by (its favicon or app icon)
// in the tree of the default branch of repo.git. Nothing is checked out: one
// `git ls-tree -r` lists the paths, rankIcons orders the ones that look like
// an icon, and the blobs of the best few are read until one passes sniffIcon.
//
// Where it looks, in this order:
//
//  1. Files with a well-known name (rankIcons): favicon.*, icon.*, app-icon.*,
//     icon-192.png, android-chrome-192x192.png, apple-touch-icon*.png,
//     logo.*, Android launcher icons (mipmap-*/ic_launcher.*), iOS app icons
//     (*.appiconset), size-named files in an icons directory (Tauri, hicolor).
//     A file scores higher the closer it is to the root and the more of its
//     directories are ones that usually hold assets (public, static, assets,
//     icons, ...); SVG beats PNG beats ICO; rasters named with a size below
//     64px lose, large ones gain. Vendored and generated directories are
//     skipped.
//  2. The icons of a web manifest (manifest.json, *.webmanifest), resolved
//     relative to the manifest.
//  3. <link rel="icon"> of an index.html near the root, repository-relative
//     hrefs only.
//
// galactus.json is not consulted: it is the deploy declaration, parsed
// strictly (internal/deploy), and an icon has no place in it.
//
// The bytes come from a repository that agents and third parties write to and
// end up in the console, so sniffIcon decides the type from the content and
// lets through only raster formats with the right magic bytes and SVG that
// svgSafe accepts (no script, no event handlers, no external references). A
// file that fails is not an icon; the next candidate is tried.
//
// Results are cached per project and commit of the default branch, also the
// result "none". The commit is looked up again at most every iconRecheck and
// after every fetch, so a page that lists every project runs no git at all
// most of the time. Icon never fetches and does not take the project lock: a
// slow fetch must not hold up the project list.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

const (
	// iconMaxBytes is the largest file considered at all, iconMaxSVGBytes the
	// largest SVG: an SVG is parsed in full before it is accepted.
	iconMaxBytes    = 512 << 10
	iconMaxSVGBytes = 256 << 10
	// iconMetaMaxBytes bounds a manifest or index.html that is read to find
	// what it refers to.
	iconMetaMaxBytes = 256 << 10
	// iconMaxProbe is how many candidate blobs are read per stage before
	// giving up, iconMaxMeta how many manifests and how many index.html.
	iconMaxProbe = 8
	iconMaxMeta  = 2
	// iconRecheck is how long a cached answer is used without asking git
	// whether the default branch moved.
	iconRecheck = 30 * time.Second
	// iconCacheMax bounds the cache; the entry checked longest ago goes first.
	iconCacheMax = 256
)

// ProjectIcon is the image a project is shown with.
type ProjectIcon struct {
	Data []byte
	// ContentType is decided from the content, never from the file name, and
	// is one of image/svg+xml, image/png, image/x-icon, image/jpeg,
	// image/webp, image/gif.
	ContentType string
	// ETag is a quoted entity tag that changes with the content.
	ETag string
	// Path is where the image was found in the repository.
	Path string
}

type iconEntry struct {
	commit  string
	icon    *ProjectIcon // nil: the commit has no icon
	checked time.Time
}

func (e *iconEntry) result() (ProjectIcon, error) {
	if e.icon == nil {
		return ProjectIcon{}, fmt.Errorf("%w: the project has no icon", core.ErrNotFound)
	}
	return *e.icon, nil
}

// iconCache is usable as its zero value.
type iconCache struct {
	mu sync.Mutex
	m  map[string]*iconEntry
}

func (c *iconCache) get(id string) *iconEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[id]
}

func (c *iconCache) put(id string, e *iconEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]*iconEntry{}
	}
	if _, ok := c.m[id]; !ok && len(c.m) >= iconCacheMax {
		oldest := ""
		for k, v := range c.m {
			if oldest == "" || v.checked.Before(c.m[oldest].checked) {
				oldest = k
			}
		}
		delete(c.m, oldest)
	}
	c.m[id] = e
}

func (c *iconCache) drop(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, id)
}

// stale makes the next Icon call ask git for the commit again. The entry
// stays: when the commit did not change it is used as it is.
func (c *iconCache) stale(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.m[id]; e != nil {
		c.m[id] = &iconEntry{commit: e.commit, icon: e.icon}
	}
}

// Icon returns the icon of the project, found in the tree of its default
// branch as repo.git has it, or core.ErrNotFound when there is none. The
// caller must not modify Data.
func (s *Service) Icon(ctx context.Context, projectID string) (ProjectIcon, error) {
	fresh := func() *iconEntry {
		if e := s.icons.get(projectID); e != nil && s.now().Sub(e.checked) < iconRecheck {
			return e
		}
		return nil
	}
	if e := fresh(); e != nil {
		return e.result()
	}
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return ProjectIcon{}, err
	}
	// A key of its own: this only reads objects, which is safe next to a
	// fetch, and must not wait for one.
	unlock := s.lock("icon:" + p.ID)
	defer unlock()
	if e := fresh(); e != nil {
		return e.result()
	}
	repo := s.repoDir(p)
	if _, err := os.Stat(repo); err != nil {
		return ProjectIcon{}, fmt.Errorf("%w: the project has no repository yet", core.ErrNotFound)
	}
	commit, err := s.revParse(ctx, repo, "refs/heads/"+p.DefaultBranch)
	if err != nil {
		return ProjectIcon{}, err
	}
	e := &iconEntry{commit: commit, checked: s.now()}
	if old := s.icons.get(p.ID); old != nil && old.commit == commit {
		e.icon = old.icon
	} else if commit != "" {
		if e.icon, err = s.findIcon(ctx, repo, commit); err != nil {
			return ProjectIcon{}, err
		}
	}
	s.icons.put(p.ID, e)
	return e.result()
}

func (s *Service) findIcon(ctx context.Context, repo, commit string) (*ProjectIcon, error) {
	out, err := s.git(ctx, repo, "ls-tree", "-r", "-l", "-z", commit)
	if err != nil {
		return nil, err
	}
	return pickIcon(parseIconTree(out), func(f iconFile) ([]byte, error) {
		return s.blob(ctx, repo, f.sha)
	})
}

// iconFile is a regular file of the tree.
type iconFile struct {
	path string
	size int64
	sha  string
}

// parseIconTree reads the output of `git ls-tree -r -l -z`. Symbolic links
// and submodules are left out: only a regular file can be an image.
func parseIconTree(out string) []iconFile {
	var fs []iconFile
	for _, rec := range strings.Split(out, "\x00") {
		meta, p, ok := strings.Cut(rec, "\t")
		if !ok {
			continue
		}
		f := strings.Fields(meta)
		if len(f) != 4 || f[1] != "blob" || !strings.HasPrefix(f[0], "100") {
			continue
		}
		size, err := strconv.ParseInt(f[3], 10, 64)
		if err != nil {
			continue
		}
		fs = append(fs, iconFile{path: p, size: size, sha: f[2]})
	}
	return fs
}

// pickIcon goes through the stages described at the top of the file. read
// returns the content of a file of the tree. An image that is valid but a
// poor icon (far from square, or tiny) is only used when nothing better
// turns up.
func pickIcon(files []iconFile, read func(iconFile) ([]byte, error)) (*ProjectIcon, error) {
	var weak *ProjectIcon
	try := func(cands []iconFile) (*ProjectIcon, error) {
		for i, f := range cands {
			if i >= iconMaxProbe {
				break
			}
			b, err := read(f)
			if err != nil {
				return nil, err
			}
			ct, good, ok := sniffIcon(b)
			if !ok {
				continue
			}
			sum := sha256.Sum256(append([]byte(ct+"\x00"), b...))
			ic := &ProjectIcon{Data: b, ContentType: ct, ETag: `"` + hex.EncodeToString(sum[:8]) + `"`, Path: f.path}
			if good {
				return ic, nil
			}
			if weak == nil {
				weak = ic
			}
		}
		return nil, nil
	}
	if ic, err := try(rankIcons(files)); ic != nil || err != nil {
		return ic, err
	}
	refs, err := referencedIcons(files, read)
	if err != nil {
		return nil, err
	}
	if ic, err := try(refs); ic != nil || err != nil {
		return ic, err
	}
	return weak, nil
}

// ------------------------------------------------------------ by file name

// iconFormats maps an extension to how much the format is preferred. SVG is
// worth more than the best raster with its size bonus.
var iconFormats = map[string]int{".svg": 14, ".png": 8, ".webp": 7, ".jpg": 5, ".jpeg": 5, ".gif": 4, ".ico": 2}

// iconSkipDirs are directories whose content is not the project's own or is
// not meant to be looked at: dependencies, fixtures, build output.
var iconSkipDirs = map[string]bool{
	"node_modules": true, "vendor": true, "vendored": true, "third_party": true, "third-party": true,
	"thirdparty": true, "bower_components": true, "pods": true, "site-packages": true, ".venv": true, "venv": true,
	"testdata": true, "fixtures": true, "__tests__": true, "__fixtures__": true, "__snapshots__": true,
	"examples": true, "example": true, "dist": true, ".git": true,
}

// iconAssetDirs are directories an icon is expected in. Being inside one
// costs a third of being inside any other directory.
var iconAssetDirs = map[string]bool{
	"public": true, "static": true, "assets": true, "asset": true, "web": true, "www": true, "site": true,
	"docs": true, "doc": true, ".github": true, "branding": true, "brand": true, "resources": true,
	"resource": true, "res": true, "icons": true, "icon": true, "images": true, "image": true, "img": true,
	"media": true, "art": true, "logo": true, "logos": true, "favicon": true, "src": true, "app": true,
	"ui": true, "build": true, "src-tauri": true,
}

// mipmapPx is the launcher icon size of an Android density bucket.
var mipmapPx = map[string]int{"ldpi": 36, "mdpi": 48, "hdpi": 72, "xhdpi": 96, "xxhdpi": 144, "xxxhdpi": 192}

// iconSizeRe splits "icon-192", "favicon-32x32", "128x128@2x" or
// "apple-touch-icon-180x180" into the name and the size.
var iconSizeRe = regexp.MustCompile(`^(.*?)[-_.@]?(\d{2,4})(?:x\d{2,4})?(?:px)?(?:@([1-4])x)?$`)

func splitIconSize(stem string) (name string, px int) {
	m := iconSizeRe.FindStringSubmatch(stem)
	if m == nil {
		return stem, 0
	}
	px, _ = strconv.Atoi(m[2])
	if m[3] != "" {
		px *= int(m[3][0] - '0')
	}
	return m[1], px
}

// dirCost says how far from the root the directory is: 1 per directory that
// usually holds assets, 3 per other one, at most 12. ok is false inside a
// directory that is skipped.
func dirCost(dir string) (cost int, ok bool) {
	if dir == "" {
		return 0, true
	}
	for _, seg := range strings.Split(dir, "/") {
		switch {
		case iconSkipDirs[seg]:
			return 0, false
		case strings.HasPrefix(seg, "mipmap-") || strings.HasSuffix(seg, ".xcassets") || strings.HasSuffix(seg, ".appiconset"):
			// Part of the platform's fixed layout, says nothing about depth.
		case iconAssetDirs[seg]:
			cost++
		default:
			cost += 3
		}
	}
	return min(cost, 12), true
}

// iconScore rates a path by its name alone; ok is false when it does not
// look like an icon. Higher is better.
func iconScore(p string) (score int, ok bool) {
	lower := strings.ToLower(p)
	dir, file := path.Split(lower)
	dir = strings.TrimSuffix(dir, "/")
	ext := path.Ext(file)
	format, known := iconFormats[ext]
	if !known {
		return 0, false
	}
	cost, allowed := dirCost(dir)
	if !allowed {
		return 0, false
	}
	stem := strings.TrimSuffix(file, ext)
	name, px := splitIconSize(stem)
	last := path.Base(dir)
	raster := ext != ".svg"

	base := 0
	switch {
	case strings.HasPrefix(last, "mipmap-"):
		if stem != "ic_launcher" {
			return 0, false
		}
		density, _, _ := strings.Cut(strings.TrimPrefix(last, "mipmap-"), "-")
		base, px = 78, mipmapPx[density]
	case strings.HasSuffix(last, ".appiconset"):
		if !raster {
			return 0, false
		}
		base = 78
	case name == "favicon" || name == "icon" || name == "app-icon" || name == "app_icon" || name == "appicon":
		// The plain name is the one made to be the icon; a sized one is one
		// of several renderings of it.
		base = 100
		if px != 0 {
			base = 88
		}
	case name == "android-chrome" && px != 0:
		base = 88
	case name == "apple-touch-icon" || name == "apple-touch-icon-precomposed" || name == "apple-icon":
		base = 85
	case name == "logomark" || name == "logo-mark" || name == "logo-icon" || name == "logo-square" || name == "logo_square":
		base = 82
	case name == "logo":
		base = 80
	case name == "" && px != 0 && (last == "icons" || last == "icon"):
		base = 75
	case strings.HasPrefix(name, "logo-") || strings.HasPrefix(name, "logo_") || strings.HasSuffix(name, "-logo") || strings.HasSuffix(name, "_logo"):
		base = 55
	case name == "mstile" && px != 0:
		base = 50
	default:
		return 0, false
	}

	score = base - 2*cost + format
	if raster && px != 0 {
		switch {
		case px < 64:
			score -= 25
		case px >= 192:
			score += 4
		case px >= 128:
			score += 3
		}
	}
	return score, true
}

// rankIcons returns the files that look like an icon by their path, best
// first. Among equals the smaller file wins: every one of them is larger
// than it will be shown.
func rankIcons(files []iconFile) []iconFile {
	type scored struct {
		f     iconFile
		score int
	}
	var cs []scored
	for _, f := range files {
		if f.size <= 0 || f.size > iconMaxBytes {
			continue
		}
		if sc, ok := iconScore(f.path); ok {
			cs = append(cs, scored{f, sc})
		}
	}
	sort.SliceStable(cs, func(i, j int) bool {
		a, b := cs[i], cs[j]
		if a.score != b.score {
			return a.score > b.score
		}
		if a.f.size != b.f.size {
			return a.f.size < b.f.size
		}
		return a.f.path < b.f.path
	})
	out := make([]iconFile, len(cs))
	for i, c := range cs {
		out[i] = c.f
	}
	return out
}

// ------------------------------------------------ by manifest and index.html

// referencedIcons returns the images that the web manifests and index.html
// files nearest to the root name as icons, in the order they should be tried.
func referencedIcons(files []iconFile, read func(iconFile) ([]byte, error)) ([]iconFile, error) {
	byPath := make(map[string]iconFile, len(files))
	for _, f := range files {
		byPath[f.path] = f
	}
	type meta struct {
		f    iconFile
		cost int
	}
	var manifests, pages []meta
	for _, f := range files {
		if f.size <= 0 || f.size > iconMetaMaxBytes {
			continue
		}
		lower := strings.ToLower(f.path)
		base := path.Base(lower)
		isManifest := base == "manifest.json" || strings.HasSuffix(base, ".webmanifest")
		if !isManifest && base != "index.html" {
			continue
		}
		cost, ok := dirCost(strings.TrimSuffix(strings.TrimSuffix(lower, base), "/"))
		if !ok || cost > 6 {
			continue
		}
		if isManifest {
			manifests = append(manifests, meta{f, cost})
		} else {
			pages = append(pages, meta{f, cost})
		}
	}
	nearest := func(ms []meta) []meta {
		sort.SliceStable(ms, func(i, j int) bool {
			if ms[i].cost != ms[j].cost {
				return ms[i].cost < ms[j].cost
			}
			return ms[i].f.path < ms[j].f.path
		})
		return ms[:min(len(ms), iconMaxMeta)]
	}

	var out []iconFile
	seen := map[string]bool{}
	collect := func(ms []meta, refs func([]byte) []string) error {
		for _, m := range ms {
			b, err := read(m.f)
			if err != nil {
				return err
			}
			for _, ref := range refs(b) {
				for _, p := range resolveIconRef(path.Dir(m.f.path), ref) {
					f, ok := byPath[p]
					if !ok {
						continue
					}
					_, known := iconFormats[strings.ToLower(path.Ext(p))]
					if _, allowed := dirCost(strings.ToLower(path.Dir(p))); known && allowed && !seen[p] && f.size > 0 && f.size <= iconMaxBytes {
						seen[p] = true
						out = append(out, f)
					}
					break
				}
			}
		}
		return nil
	}
	if err := collect(nearest(manifests), manifestIconRefs); err != nil {
		return nil, err
	}
	if err := collect(nearest(pages), htmlIconRefs); err != nil {
		return nil, err
	}
	return out, nil
}

// refRank orders references found in one document: by format, then by the
// declared size like iconScore does.
func refRank(ref string, px int) int {
	clean, _, _ := strings.Cut(ref, "?")
	rank := iconFormats[strings.ToLower(path.Ext(clean))]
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
	linkTagRe  = regexp.MustCompile(`(?is)<link\b[^>]*>`)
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
		href := strings.TrimSpace(attr["href"])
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

var schemeRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)

// resolveIconRef turns a URL from a manifest or a page in directory dir into
// the repository paths it may stand for, likeliest first; none for a URL
// that leaves the repository. A site-absolute URL ("/favicon.svg") is
// relative to wherever the site's root is, which is usually the document's
// directory or a public/ or static/ next to it.
func resolveIconRef(dir, ref string) []string {
	ref = strings.TrimSpace(ref)
	// Create React App's placeholder for the site root.
	ref = strings.TrimPrefix(ref, "%PUBLIC_URL%")
	if i := strings.IndexAny(ref, "?#"); i >= 0 {
		ref = ref[:i]
	}
	if ref == "" || strings.HasPrefix(ref, "//") || strings.ContainsAny(ref, "\\\x00") || schemeRe.MatchString(ref) {
		return nil
	}
	if u, err := url.PathUnescape(ref); err == nil {
		ref = u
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

// ------------------------------------------------------------ content checks

// sniffIcon decides from the content what kind of image data is. ok is false
// for anything that is not one of the allowed formats or is not safe to hand
// to a browser. good is false for an image that makes a poor icon: far from
// square, or smaller than 32px.
func sniffIcon(data []byte) (contentType string, good, ok bool) {
	if len(data) == 0 || len(data) > iconMaxBytes {
		return "", false, false
	}
	shape := func(w, h int) bool {
		if w <= 0 || h <= 0 {
			return true // unknown: no reason to doubt it
		}
		return min(w, h) >= 32 && 2*max(w, h) <= 3*min(w, h)
	}
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		w, h := 0, 0
		if len(data) >= 24 && string(data[12:16]) == "IHDR" {
			w, h = int(binary.BigEndian.Uint32(data[16:20])), int(binary.BigEndian.Uint32(data[20:24]))
		}
		return "image/png", shape(w, h), true
	case bytes.HasPrefix(data, []byte("\xff\xd8\xff")):
		return "image/jpeg", true, true
	case bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a")):
		w, h := 0, 0
		if len(data) >= 10 {
			w, h = int(binary.LittleEndian.Uint16(data[6:8])), int(binary.LittleEndian.Uint16(data[8:10]))
		}
		return "image/gif", shape(w, h), true
	case len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp", true, true
	case bytes.HasPrefix(data, []byte{0, 0, 1, 0}):
		px, valid := icoSize(data)
		if !valid {
			return "", false, false
		}
		return "image/x-icon", px >= 32, true
	}
	if len(data) <= iconMaxSVGBytes {
		if square, safe := svgSafe(data); safe {
			return "image/svg+xml", square, true
		}
	}
	return "", false, false
}

// icoSize checks the directory of an ICO file and returns the edge of its
// largest image.
func icoSize(data []byte) (px int, ok bool) {
	if len(data) < 6 {
		return 0, false
	}
	n := int(binary.LittleEndian.Uint16(data[4:6]))
	if n < 1 || n > 64 || len(data) < 6+16*n {
		return 0, false
	}
	for i := 0; i < n; i++ {
		w := int(data[6+16*i])
		if w == 0 {
			w = 256
		}
		px = max(px, w)
	}
	return px, true
}

// svgDenied are elements that run code, embed foreign content or load
// something, whatever namespace they are written in.
var svgDenied = map[string]bool{
	"script": true, "foreignobject": true, "iframe": true, "object": true, "embed": true, "audio": true,
	"video": true, "handler": true, "listener": true, "link": true, "meta": true, "base": true, "form": true,
}

const svgNS = "http://www.w3.org/2000/svg"

// svgSafe reports whether data is an SVG document that can be shown as an
// image without it doing anything: well-formed XML with an <svg> root in the
// SVG namespace, no element of svgDenied, no event handler attribute, no
// javascript: URL, and no reference to anything outside the document (href
// and src must be a fragment or an embedded raster image, CSS url() a
// fragment). The check works on the parsed document, so entity and character
// references cannot hide anything from it; a document that defines entities
// of its own or is not UTF-8 is refused. square is false when the root says
// that the image is far from square.
func svgSafe(data []byte) (square, ok bool) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !bytes.HasPrefix(bytes.TrimLeft(data, " \t\r\n"), []byte("<")) {
		return false, false
	}
	// Cheap, and independent of how the parser below reads the document.
	lower := bytes.ToLower(data)
	for _, bad := range []string{"<script", "<foreignobject", "javascript:", "<!entity"} {
		if bytes.Contains(lower, []byte(bad)) {
			return false, false
		}
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	square = true
	depth, root := 0, false
	var open []string // local names of the open elements
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return false, false
		}
		switch t := tok.(type) {
		case xml.ProcInst:
			if t.Target != "xml" {
				return false, false
			}
		case xml.Directive:
			if bytes.Contains(bytes.ToLower(t), []byte("entity")) || bytes.ContainsAny(t, "[") {
				return false, false
			}
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if depth == 0 {
				if root || name != "svg" || t.Name.Space != svgNS {
					return false, false
				}
				root = true
				square = svgSquare(t.Attr)
			}
			if svgDenied[name] {
				return false, false
			}
			for _, a := range t.Attr {
				if !svgAttrSafe(a) {
					return false, false
				}
			}
			depth++
			open = append(open, name)
		case xml.EndElement:
			depth--
			open = open[:len(open)-1]
		case xml.CharData:
			if len(open) > 0 && open[len(open)-1] == "style" && !cssSafe(string(t)) {
				return false, false
			}
		}
	}
	return square, root && depth == 0
}

// squash removes what a browser ignores when it reads a URL scheme or a CSS
// function name, so that "java\tscript:" and "URL (" are seen for what they
// are.
func squash(s string) string {
	return strings.Map(func(r rune) rune {
		if r <= ' ' || r == 0x7f {
			return -1
		}
		return r
	}, strings.ToLower(s))
}

func svgAttrSafe(a xml.Attr) bool {
	name := strings.ToLower(a.Name.Local)
	// Namespace declarations are URLs by nature and load nothing.
	if a.Name.Space == "xmlns" || (a.Name.Space == "" && name == "xmlns") {
		return true
	}
	if strings.HasPrefix(name, "on") {
		return false
	}
	v := squash(a.Value)
	if strings.Contains(v, "javascript:") || strings.Contains(v, "vbscript:") || strings.Contains(v, "data:text/") {
		return false
	}
	if name == "href" || name == "src" {
		embedded := false
		for _, p := range []string{"data:image/png;", "data:image/jpeg;", "data:image/gif;", "data:image/webp;"} {
			embedded = embedded || strings.HasPrefix(v, p)
		}
		return v == "" || strings.HasPrefix(v, "#") || embedded
	}
	// Editors leave file paths in attributes of their own namespaces
	// (inkscape:export-filename); those are not CSS and may hold anything.
	if a.Name.Space == "" || a.Name.Space == svgNS {
		return cssSafe(a.Value)
	}
	return !strings.Contains(v, "url(")
}

// cssSafe reports whether a style sheet, a style attribute or a presentation
// attribute refers to nothing but fragments of its own document.
func cssSafe(css string) bool {
	v := squash(css)
	// An escape could spell any of the names below.
	if strings.Contains(v, "\\") || strings.Contains(v, "@import") || strings.Contains(v, "image-set(") ||
		strings.Contains(v, "javascript:") || strings.Contains(v, "expression(") {
		return false
	}
	for rest := v; ; {
		i := strings.Index(rest, "url(")
		if i < 0 {
			return true
		}
		rest = strings.TrimLeft(rest[i+4:], `"'`)
		if !strings.HasPrefix(rest, "#") {
			return false
		}
	}
}

// svgSquare reads the proportions of the root element: from viewBox, else
// from width and height. Unknown counts as square.
func svgSquare(attrs []xml.Attr) bool {
	num := func(s string) float64 {
		f, _ := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(s), "px"), 64)
		return f
	}
	var w, h, vw, vh float64
	for _, a := range attrs {
		if a.Name.Space != "" {
			continue
		}
		switch a.Name.Local {
		case "width":
			w = num(a.Value)
		case "height":
			h = num(a.Value)
		case "viewBox":
			if f := strings.FieldsFunc(a.Value, func(r rune) bool { return r == ' ' || r == ',' || r == '\t' || r == '\n' }); len(f) == 4 {
				vw, vh = num(f[2]), num(f[3])
			}
		}
	}
	if vw > 0 && vh > 0 {
		w, h = vw, vh
	}
	if w <= 0 || h <= 0 {
		return true
	}
	return 2*max(w, h) <= 3*min(w, h)
}
