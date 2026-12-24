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
//     (*.appiconset), size-named files in an icons directory (Tauri, hicolor),
//     also with a variant at the end (logo-dark.svg). A file scores higher the
//     closer it is to the root and the more of its directories are ones that
//     usually hold assets (public, static, assets, icons, ...); SVG beats PNG
//     beats ICO; rasters named with a size below 64px lose, large ones gain.
//     Vendored and generated directories are skipped.
//  2. What the repository itself says is its icon (iconrefs.go): web
//     manifests, <link rel="icon"> of pages, layouts and templates (also one
//     written into the page as a data: URL), the icon named in a project file
//     such as package.json, app.json or a .csproj.
//  3. Files whose name only suggests it: acme-logo.svg, brand.png, a file
//     named like the project.
//  4. The first square images of the README.
//
// The icons that project generators put into every new project (iconstock.go)
// are used only when there is nothing else, wherever they are.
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
// A raster larger than iconShrinkBytes is scaled down before it is served
// (iconscale.go): logos are often committed at full size, and the console
// shows an icon at 40px at most.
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
	"encoding/xml"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

const (
	// iconMaxBytes is the largest image that is served, iconMaxSVGBytes the
	// largest SVG: an SVG is parsed in full before it is accepted.
	// iconMaxSource is the largest raster that is read to be scaled down.
	iconMaxBytes    = 512 << 10
	iconMaxSVGBytes = 512 << 10
	iconMaxSource   = 8 << 20
	// iconMetaMaxBytes bounds a manifest or index.html that is read to find
	// what it refers to.
	iconMetaMaxBytes = 256 << 10
	// iconMaxProbe is how many candidate blobs are read per stage before
	// giving up, iconMaxMeta how many manifests, how many pages and how many
	// project files.
	iconMaxProbe = 8
	iconMaxMeta  = 6
	// iconSearchTimeout bounds one search. It does not end with the request
	// that started it, so that a slow one is not started again and again.
	iconSearchTimeout = 2 * time.Minute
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

func (e *iconEntry) version() string {
	if e.icon == nil {
		return ""
	}
	return e.icon.ETag
}

// iconCache is usable as its zero value.
type iconCache struct {
	mu sync.Mutex
	m  map[string]*iconEntry
	// searches counts the searches that are running.
	searches sync.WaitGroup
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
// stays: when the commit did not change it is used as it is. It reports
// whether there is one.
func (c *iconCache) stale(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.m[id]
	if e != nil {
		c.m[id] = &iconEntry{commit: e.commit, icon: e.icon}
	}
	return e != nil
}

// Icon returns the icon of the project, found in the tree of its default
// branch as repo.git has it, or core.ErrNotFound when there is none. The
// caller must not modify Data. When ctx ends first the search goes on, and
// core.TopicProject is published if it finds an icon.
func (s *Service) Icon(ctx context.Context, projectID string) (ProjectIcon, error) {
	if e := s.freshIcon(projectID); e != nil {
		return e.result()
	}
	type answer struct {
		icon ProjectIcon
		err  error
	}
	done := make(chan answer) // unbuffered: a send that succeeds was received
	s.icons.searches.Go(func() {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), iconSearchTimeout)
		defer cancel()
		p, ic, changed, err := s.searchIcon(bg, projectID)
		if changed {
			s.publish(core.TopicProject, p)
		}
		select {
		case done <- answer{ic, err}:
		case <-ctx.Done():
			switch {
			case err == nil && !changed:
				s.publish(core.TopicProject, p)
			case err != nil && !errors.Is(err, core.ErrNotFound):
				s.warn("project icon: search failed", "project", projectID, "err", err)
			}
		}
	})
	select {
	case a := <-done:
		return a.icon, a.err
	case <-ctx.Done():
		return ProjectIcon{}, ctx.Err()
	}
}

// iconMoved is called when the default branch may have moved. A project whose
// icon was asked for before is searched again at once, so that a new icon
// reaches the console without a reload.
func (s *Service) iconMoved(projectID string) {
	if !s.icons.stale(projectID) {
		return
	}
	s.icons.searches.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), iconSearchTimeout)
		defer cancel()
		if p, _, changed, _ := s.searchIcon(ctx, projectID); changed {
			s.publish(core.TopicProject, p)
		}
	})
}

func (s *Service) freshIcon(projectID string) *iconEntry {
	if e := s.icons.get(projectID); e != nil && s.now().Sub(e.checked) < iconRecheck {
		return e
	}
	return nil
}

// searchIcon looks at the repository unless the cache is fresh. changed says
// that the project had another icon, or none, when it was last looked at.
func (s *Service) searchIcon(ctx context.Context, projectID string) (p core.Project, ic ProjectIcon, changed bool, err error) {
	if p, err = s.Get(ctx, projectID); err != nil {
		return p, ic, false, err
	}
	// A key of its own: this only reads objects, which is safe next to a
	// fetch, and must not wait for one.
	unlock := s.lock("icon:" + p.ID)
	defer unlock()
	if e := s.freshIcon(projectID); e != nil {
		ic, err = e.result()
		return p, ic, false, err
	}
	repo := s.repoDir(p)
	if _, err := os.Stat(repo); err != nil {
		return p, ic, false, fmt.Errorf("%w: the project has no repository yet", core.ErrNotFound)
	}
	commit, err := s.revParse(ctx, repo, "refs/heads/"+p.DefaultBranch)
	if err != nil {
		return p, ic, false, err
	}
	e := &iconEntry{commit: commit, checked: s.now()}
	old := s.icons.get(p.ID)
	if old != nil && old.commit == commit {
		e.icon = old.icon
	} else {
		if commit != "" {
			if e.icon, err = s.findIcon(ctx, repo, commit, p); err != nil {
				return p, ic, false, err
			}
		}
		if s.Log != nil {
			from := "none found"
			if e.icon != nil {
				from = e.icon.Path
			}
			s.Log.Info("project icon", "project", p.Slug, "from", from)
		}
	}
	s.icons.put(p.ID, e)
	changed = old != nil && old.version() != e.version()
	ic, err = e.result()
	return p, ic, changed, err
}

func (s *Service) findIcon(ctx context.Context, repo, commit string, p core.Project) (*ProjectIcon, error) {
	out, err := s.git(ctx, repo, "ls-tree", "-r", "-l", "-z", commit)
	if err != nil {
		return nil, err
	}
	return pickIconFor(iconHints{names: []string{p.Name, p.Slug, path.Base(p.GitHubRepo)}, repo: p.GitHubRepo}, parseIconTree(out), func(f iconFile) ([]byte, error) {
		return s.blob(ctx, repo, f.sha)
	})
}

// iconFile is a regular file of the tree.
type iconFile struct {
	path string
	size int64
	sha  string
	// data is the content of an image that is not a file: one written into
	// a page as a data: URL. path is then the page.
	data []byte
}

// iconHints is what is known about a project besides its tree.
type iconHints struct {
	names []string // what the project is called
	repo  string   // owner/name on GitHub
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

func newProjectIcon(p, contentType string, data []byte) *ProjectIcon {
	sum := sha256.Sum256(append([]byte(contentType+"\x00"), data...))
	return &ProjectIcon{Data: data, ContentType: contentType, ETag: `"` + hex.EncodeToString(sum[:8]) + `"`, Path: p}
}

func pickIcon(files []iconFile, read func(iconFile) ([]byte, error)) (*ProjectIcon, error) {
	return pickIconFor(iconHints{}, files, read)
}

// pickIconFor goes through the stages described at the top of the file. read
// returns the content of a file of the tree. An image that is valid but a
// poor icon (far from square, or tiny) is only used when nothing better
// turns up, and one that came with a project template after that.
func pickIconFor(hints iconHints, files []iconFile, read func(iconFile) ([]byte, error)) (*ProjectIcon, error) {
	var weak *ProjectIcon
	var stock []iconFile
	try := func(cands []iconFile, keepWeak bool) (*ProjectIcon, error) {
		probed := 0
		for _, f := range cands {
			if stockIcon(f) {
				stock = append(stock, f)
				continue
			}
			if probed++; probed > iconMaxProbe {
				break
			}
			b := f.data
			if b == nil {
				var err error
				if b, err = read(f); err != nil {
					return nil, err
				}
			}
			b = shrinkIcon(b)
			ct, good, ok := sniffIcon(b)
			if !ok {
				continue
			}
			ic := newProjectIcon(f.path, ct, b)
			if good && (keepWeak || nearSquare(b)) {
				return ic, nil
			}
			if weak == nil && keepWeak {
				weak = ic
			}
		}
		return nil, nil
	}
	sure, maybe := rankIconsFor(hints, files)
	if ic, err := try(sure, true); ic != nil || err != nil {
		return ic, err
	}
	refs, err := referencedIcons(files, read)
	if err != nil {
		return nil, err
	}
	if ic, err := try(refs, true); ic != nil || err != nil {
		return ic, err
	}
	if ic, err := try(maybe, true); ic != nil || err != nil {
		return ic, err
	}
	// A wide picture in a README is a banner or a screenshot, not a mark.
	pics, err := readmeIcons(hints, files, read)
	if err != nil {
		return nil, err
	}
	if ic, err := try(pics, false); ic != nil || err != nil {
		return ic, err
	}
	if weak != nil {
		return weak, nil
	}
	for _, f := range stock[:min(len(stock), iconMaxProbe)] {
		b, err := read(f)
		if err != nil {
			return nil, err
		}
		b = shrinkIcon(b)
		if ct, _, ok := sniffIcon(b); ok {
			return newProjectIcon(f.path, ct, b), nil
		}
	}
	return nil, nil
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
	"examples": true, "example": true, "dist": true, ".git": true, ".next": true, ".nuxt": true, ".output": true,
	".svelte-kit": true, "target": true, "coverage": true, "deriveddata": true, "__pycache__": true,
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

// iconVariantRe is a word at the end of a name that says which rendering of
// the icon the file is.
var iconVariantRe = regexp.MustCompile(`[-_. ](light|dark|color|colour|white|black|mono|full|transparent|rounded|round|square|master|source|original|large|small|default|main|final|new|v\d)$`)

// iconMakers are names that stand before or after "logo" when the file is
// somebody else's: a login button, a list of integrations.
var iconMakers = map[string]bool{
	"github": true, "gitlab": true, "google": true, "apple": true, "microsoft": true, "facebook": true, "meta": true,
	"twitter": true, "x": true, "discord": true, "slack": true, "linkedin": true, "youtube": true, "instagram": true,
	"stripe": true, "paypal": true, "visa": true, "mastercard": true, "aws": true, "azure": true, "gcp": true,
	"docker": true, "kubernetes": true, "linux": true, "windows": true, "android": true, "macos": true, "nixos": true,
	"openai": true, "anthropic": true, "claude": true, "gemini": true, "codex": true, "ollama": true,
	"react": true, "vue": true, "svelte": true, "angular": true, "next": true, "nextjs": true, "vite": true,
	"node": true, "nodejs": true, "python": true, "rust": true, "go": true, "golang": true, "typescript": true,
	"javascript": true, "tailwind": true, "postgres": true, "redis": true, "expo": true, "partner": true,
	"customer": true, "client": true, "sponsor": true,
}

// iconOwnWords stand before "icon" when the icon is the program's own.
// Anything else ("search-icon") is part of a user interface.
var iconOwnWords = map[string]bool{
	"app": true, "application": true, "main": true, "brand": true, "site": true, "project": true, "game": true,
	"launcher": true, "window": true, "tray": true, "program": true, "product": true, "store": true, "playstore": true,
	"desktop": true, "web": true, "extension": true, "plugin": true, "addon": true, "mod": true,
}

// plainName reduces a name to its letters and digits, so that "My App",
// "my-app" and "MyApp" are the same.
func plainName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.ToLower(s))
}

// looseIconName rates a name that only suggests an icon; 0 when it does not.
// own holds the plainName of what the project is called.
func looseIconName(name string, own map[string]bool) int {
	name = strings.ReplaceAll(strings.ReplaceAll(name, "_", "-"), " ", "-")
	plain := plainName(name)
	if own[plain] {
		return 60
	}
	switch name {
	case "mark", "brand", "brandmark", "emblem", "logotype", "wordmark", "avatar-logo":
		return 50
	}
	for _, kind := range []string{"logo", "icon", "favicon"} {
		rest, before := strings.CutSuffix(name, "-"+kind)
		if !before {
			var after bool
			if rest, after = strings.CutPrefix(name, kind+"-"); !after {
				continue
			}
		}
		switch {
		case own[plainName(rest)] && kind == "logo":
			return 65
		case own[plainName(rest)]:
			return 58
		case kind == "logo" && !iconMakers[rest]:
			return 55
		case kind == "icon" && before && iconOwnWords[rest]:
			return 55
		}
	}
	return 0
}

// iconScore rates a path by its name alone; ok is false when it does not
// look like an icon. Higher is better. loose says that the name only
// suggests it.
func iconScore(p string, own map[string]bool) (score int, loose, ok bool) {
	lower := strings.ToLower(p)
	dir, file := path.Split(lower)
	dir = strings.TrimSuffix(dir, "/")
	ext := path.Ext(file)
	format, known := iconFormats[ext]
	if !known {
		return 0, false, false
	}
	cost, allowed := dirCost(dir)
	if !allowed {
		return 0, false, false
	}
	stem := strings.TrimSuffix(file, ext)
	name, px := splitIconSize(stem)
	variant := false
	if m := iconVariantRe.FindStringIndex(name); m != nil && m[0] > 0 {
		short, n := splitIconSize(name[:m[0]])
		switch short {
		case "favicon", "icon", "app-icon", "app_icon", "appicon", "logo", "logomark":
			name, px, variant = short, max(px, n), true
		}
	}
	last := path.Base(dir)
	raster := ext != ".svg"

	base := 0
	switch {
	case strings.HasPrefix(last, "mipmap-"):
		if stem != "ic_launcher" && stem != "launcher_icon" {
			return 0, false, false
		}
		density, _, _ := strings.Cut(strings.TrimPrefix(last, "mipmap-"), "-")
		base, px = 78, mipmapPx[density]
	case strings.HasSuffix(last, ".appiconset"):
		if !raster {
			return 0, false, false
		}
		base = 78
	case name == "ic_launcher-playstore":
		base = 84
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
	case name == "mstile" && px != 0:
		base = 50
	default:
		if base = looseIconName(name, own); base == 0 {
			return 0, false, false
		}
		loose = true
	}
	if variant {
		base -= 6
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
	return score, loose, true
}

// rankIcons returns the files that look like an icon by their path, best
// first.
func rankIcons(files []iconFile) []iconFile {
	sure, maybe := rankIconsFor(iconHints{}, files)
	return append(sure, maybe...)
}

// rankIconsFor returns the files with a well-known name and those whose name
// only suggests an icon, each best first. Among equals the smaller file wins:
// every one of them is larger than it will be shown.
func rankIconsFor(hints iconHints, files []iconFile) (sure, maybe []iconFile) {
	own := map[string]bool{}
	for _, n := range hints.names {
		// Two letters are too few to mean anything.
		if n = plainName(n); len(n) > 2 {
			own[n] = true
		}
	}
	type scored struct {
		f     iconFile
		score int
		loose bool
	}
	var cs []scored
	for _, f := range files {
		if !iconFits(f) {
			continue
		}
		if sc, loose, ok := iconScore(f.path, own); ok {
			cs = append(cs, scored{f, sc, loose})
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
	for _, c := range cs {
		if c.loose {
			maybe = append(maybe, c.f)
		} else {
			sure = append(sure, c.f)
		}
	}
	return sure, maybe
}

// iconFits reports whether the file has the extension and the size of an
// image that can be used.
func iconFits(f iconFile) bool {
	ext := strings.ToLower(path.Ext(f.path))
	if _, known := iconFormats[ext]; !known || f.size <= 0 {
		return false
	}
	if shrinkable[ext] {
		return f.size <= iconMaxSource
	}
	return f.size <= iconMaxBytes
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
		c, err := jpeg.DecodeConfig(bytes.NewReader(data))
		return "image/jpeg", err != nil || shape(c.Width, c.Height), true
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
