// Package wsync moves a working tree from the control plane to a node.
//
// The control plane describes the tree with BuildManifest and serves file
// contents with OpenBlob. The node calls Apply, which downloads only what
// differs, deletes what the previous manifest listed and this one does not,
// and leaves everything else (build outputs, caches) alone. Unchanged files
// keep their mtime, so incremental builds on the node stay incremental.
//
// # Why the control plane does not run git here
//
// BuildManifest and OpenBlob run in galactusd, outside the sandbox, as the
// service user, on a session checkout in which the agent owns every byte:
// the files, the symlinks, .git/config, the index, the hooks. BuildManifest
// used to run `git ls-files -co --exclude-standard` in that checkout. One
// line of repository configuration (core.fsmonitor, or an include, a
// config.worktree, a gitfile, a symlinked .git or a bare repository laid out
// in the tree leading to one) made that git run a program of the agent's
// choice as the service user: finding C1 of the review of 2026-12-21,
// reproduced by TestHostileRepositoryRunsNothing.
//
// The choices were:
//
//   - Keep git, but give it a private git directory and a scrubbed
//     environment and point only its work tree at the session. That closes
//     the configuration route, and it is what internal/project does where it
//     needs git's object machinery. It still hands an agent-written tree
//     (and, for "tracked", an agent-written index) to a large C program
//     whose behaviour on hostile input is a property of whatever git version
//     is installed: which files of a work tree git opens, which symlinks it
//     follows, which nested repositories it inspects and which new
//     configuration key runs a helper are not things this package can pin
//     down or test for future versions. It also costs a process and a
//     temporary directory per manifest.
//   - Do not run anything. Walk the tree in Go and decide "ignored or not"
//     with a port of git's matcher.
//
// This package does the second. Nothing is executed, so no content of the
// session can choose a program, whatever git learns to do next. What is left
// of .git is two files read as data with a size limit: info/exclude (ignore
// patterns; internal/project lists generated instruction files there) and
// index (see below). The price is that the ignore rules are reimplemented:
// ignore.go is a line-by-line port of git 2.56's dir.c and wildmatch.c, and
// TestIgnoreMatchesGit checks it against real git on random trees with
// random ignore files. No third-party matcher is used because the ones that
// exist approximate these rules, and an approximation either syncs build
// outputs or silently drops sources.
//
// # What a manifest lists
//
// The product syncs the working tree as it is, uncommitted changes included,
// so git's distinction between tracked and untracked files matters in one
// case only: a file that an ignore pattern matches but that is committed
// anyway (`git add -f`, or a pattern added after the file). git lists it,
// and a job on a node that lacks a committed file fails in ways nobody would
// connect to an ignore pattern, so it is listed here too. For that the index
// is parsed by gitindex.go as untrusted data; all it can do is keep an
// ignored path in the manifest, which the agent could have had by not
// ignoring it. If the index is missing or not understood (a split index, a
// future version) the manifest is the non-ignored files only.
//
// So a manifest is: every regular file and symlink that is not ignored by
// the .gitignore files of the tree or .git/info/exclude, plus ignored ones
// the index lists and all of a CargoDir; never anything named .git at any depth (the node's copy
// is deliberately not a repository, and Apply refuses such paths), never the
// .galactus state directory at the root, never a FIFO, socket or device.
// Differences from what `git ls-files -co --exclude-standard` printed:
// .gitignore files apply whether or not the tree is a repository, and apply
// inside nested repositories and submodules too (their own index is not
// read); the service user's global ignore file and core.excludesFile are not
// consulted; a repository in a parent directory is not looked for.
//
// # Reading a tree the agent is changing
//
// Every path is reached by opening one directory after the other through
// os.Root and checking, on the opened handle, that it is the very directory
// or regular file lstat saw under that name (see openDirNoFollow). A symlink
// is recorded as a link and never followed, not as the last component and
// not as a parent, and swapping a directory for a symlink between listing
// and opening makes the file count as gone instead of redirecting the read.
// Everything an agent can make arbitrarily large is bounded by treeLimits,
// and a file is read up to the size it had when it was opened, so a file
// that keeps growing does not keep the control plane reading.
package wsync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/megakuul/galactus/internal/proto"
)

// StateDir is the dot-directory at the root of an applied tree where Apply
// keeps its state. BuildManifest never lists it and Apply never accepts a
// manifest path inside it.
const StateDir = ".galactus"

// CargoDir begins the name of a directory at the root of the tree that is
// listed whole, whatever the ignore files say: what a job needs and Git must
// never pick up, for as long as a command runs (galactus blender, shrink3d).
const CargoDir = ".galactus-cargo-"

// ModeSymlink is set in ManifestEntry.Mode for symbolic links.
const ModeSymlink = 0o120000

// ErrChanged is returned by OpenBlob, or by the reader it hands out, when the
// file no longer has the content the manifest recorded.
var ErrChanged = errors.New("wsync: file changed since the manifest was built")

// ErrNotInManifest is returned by OpenBlob for a hash the manifest does not list.
var ErrNotInManifest = errors.New("wsync: hash not in manifest")

// ErrTreeTooLarge is wrapped by the error BuildManifest returns when the
// working tree exceeds one of the limits that keep a session from making the
// control plane work without bound. The message says which limit and how to
// get under it.
var ErrTreeTooLarge = errors.New("wsync: working tree is too large to sync")

// treeLimits bounds what one BuildManifest does. The tree is written by an
// agent that may be working against the control plane, and every number here
// is something it could otherwise grow for free (a sparse file costs no disk,
// an empty file no quota worth mentioning).
type treeLimits struct {
	entries     int   // files and symlinks in the manifest
	encoded     int64 // estimated size of the manifest as JSON
	content     int64 // sum of the sizes of the listed files
	scanned     int   // directory entries looked at, listed or not
	depth       int   // nesting of directories
	ignoreFile  int64 // one .gitignore or info/exclude
	ignoreTotal int64 // all ignore files of the tree together
	index       int64 // .git/index
	matchSteps  int64 // work spent matching ignore patterns
}

// The defaults are several times what a large real repository needs (the
// Linux kernel has about 90,000 files in 1.5 GiB and a 10 MiB index) and
// small enough that a hostile tree costs seconds, not hours. The node reads
// manifests of up to 1 GiB, so encoded is the tighter bound on both ends.
var defaultLimits = treeLimits{
	entries:     300_000,
	encoded:     96 << 20,
	content:     64 << 30,
	scanned:     2_000_000,
	depth:       128,
	ignoreFile:  1 << 20,
	ignoreTotal: 16 << 20,
	index:       64 << 20,
	matchSteps:  1 << 32,
}

// entryOverhead is what one manifest entry costs in JSON besides its path
// and link target: field names, mode, size and a 64-character hash.
const entryOverhead = 128

func tooLarge(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrTreeTooLarge, fmt.Sprintf(format, a...))
}

// racyWindow is how old a file's mtime must be, relative to the moment it was
// hashed, before the cached hash is trusted. A file rewritten within the same
// timestamp granule as the hash would otherwise look unchanged (the same
// problem git solves with "racily clean" index entries).
const racyWindow = 2 * time.Second

type hashEntry struct {
	size     int64
	mtime    int64 // UnixNano
	hashedAt int64 // UnixNano
	sum      string
}

var hashCache = struct {
	sync.Mutex
	m map[string]hashEntry
}{m: map[string]hashEntry{}}

// The cache is keyed by absolute path; a long-lived control plane serving
// many projects must not grow it without bound.
const hashCacheMax = 1 << 20

func cachedHash(abs string, fi fs.FileInfo) (string, bool) {
	hashCache.Lock()
	e, ok := hashCache.m[abs]
	hashCache.Unlock()
	if !ok || e.size != fi.Size() || e.mtime != fi.ModTime().UnixNano() {
		return "", false
	}
	if e.hashedAt-e.mtime < int64(racyWindow) {
		return "", false
	}
	return e.sum, true
}

func storeHash(abs string, fi fs.FileInfo, sum string, hashedAt time.Time) {
	hashCache.Lock()
	if len(hashCache.m) >= hashCacheMax {
		hashCache.m = map[string]hashEntry{}
	}
	hashCache.m[abs] = hashEntry{size: fi.Size(), mtime: fi.ModTime().UnixNano(), hashedAt: hashedAt.UnixNano(), sum: sum}
	hashCache.Unlock()
}

// errNotPlain says that a name is not, or is no longer, a real directory or
// a regular file directly in its directory: a symlink, a special file, or
// something swapped in between two looks at it.
var errNotPlain = errors.New("wsync: not a plain file or directory of the tree")

// gone reports whether an error means "this path is not a file of the tree
// (any more)", which while listing a tree that is being edited is not an
// error at all.
func gone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNotDir) || errors.Is(err, errNotPlain)
}

// openDirNoFollow opens the directory name of parent, refusing a symlink.
// os.Root keeps a path inside the root but follows symlinks that stay
// inside, so the check is made on the result: the handle is accepted only if
// it is the same file that lstat reports as a real directory under that
// name. Whatever the tree is changed to before, between or after the two
// calls, an accepted handle is a directory that was linked at this name, not
// one a symlink led to. fi is the lstat result if the caller has it.
func openDirNoFollow(parent *os.Root, name string, fi fs.FileInfo) (*os.Root, error) {
	if fi == nil {
		var err error
		if fi, err = parent.Lstat(name); err != nil {
			return nil, err
		}
	}
	if !fi.IsDir() {
		return nil, errNotPlain
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := child.Stat(".")
	if err != nil || !os.SameFile(fi, opened) {
		child.Close()
		if err == nil {
			err = errNotPlain
		}
		return nil, err
	}
	return child, nil
}

// openFileNoFollow opens the regular file name of dir for reading, with the
// same identity check as openDirNoFollow, and returns the handle's own stat.
// The open does not block if the name has just become a FIFO.
func openFileNoFollow(dir *os.Root, name string) (*os.File, fs.FileInfo, error) {
	fi, err := dir.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, errNotPlain
	}
	f, err := dir.OpenFile(name, os.O_RDONLY|openNonblock, 0)
	if err != nil {
		return nil, nil, err
	}
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(fi, opened) {
		f.Close()
		if err == nil {
			err = errNotPlain
		}
		return nil, nil, err
	}
	return f, opened, nil
}

// errOverLimit is returned by readFileNoFollow for a file larger than max.
var errOverLimit = errors.New("larger than the limit")

// readFileNoFollow reads a small file of dir, at most max bytes of it.
func readFileNoFollow(dir *os.Root, name string, max int64) ([]byte, error) {
	f, fi, err := openFileNoFollow(dir, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi.Size() > max {
		return nil, errOverLimit
	}
	return io.ReadAll(io.LimitReader(f, fi.Size()))
}

// treeOpener opens files of a tree by relative path without following
// symlinks. It keeps the directory of the last file open, because files are
// asked for in sorted order and mostly share it.
type treeOpener struct {
	top  *os.Root
	dir  string // slash path of cur, "" when cur is nil
	cur  *os.Root
	held bool
}

func (o *treeOpener) close() {
	if o.held {
		o.cur.Close()
	}
	o.cur, o.dir, o.held = nil, "", false
}

func (o *treeOpener) parent(dir string) (*os.Root, error) {
	if dir == "." {
		return o.top, nil
	}
	if o.held && o.dir == dir {
		return o.cur, nil
	}
	o.close()
	cur := o.top
	for _, c := range strings.Split(dir, "/") {
		next, err := openDirNoFollow(cur, c, nil)
		if cur != o.top {
			cur.Close()
		}
		if err != nil {
			return nil, err
		}
		cur = next
	}
	o.cur, o.dir, o.held = cur, dir, true
	return cur, nil
}

// open opens the regular file at the slash-separated path rel.
func (o *treeOpener) open(rel string) (*os.File, fs.FileInfo, error) {
	dir, err := o.parent(path.Dir(rel))
	if err != nil {
		return nil, nil, err
	}
	return openFileNoFollow(dir, path.Base(rel))
}

// hashUpTo hashes at most size bytes of f and returns how many there were.
// The bound is what keeps a file that grows while it is read (or a sparse
// file extended behind our back) from being read forever.
func hashUpTo(ctx context.Context, f io.Reader, size int64, buf []byte) (string, int64, error) {
	h := sha256.New()
	var n int64
	for n < size {
		if err := ctx.Err(); err != nil {
			return "", n, err
		}
		k, err := f.Read(buf[:min(int64(len(buf)), size-n)])
		h.Write(buf[:k])
		n += int64(k)
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", n, err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// found is one path the walk decided to list.
type found struct {
	rel  string
	fi   fs.FileInfo // lstat, for regular files
	link string      // target, for symlinks
}

type walker struct {
	ctx context.Context
	lim treeLimits
	m   matcher
	// tracked holds the paths of the index and trackedDirs their parent
	// directories; both nil when there is no usable index.
	tracked     map[string]struct{}
	trackedDirs map[string]struct{}

	out         []found
	scanned     int
	encoded     int64
	content     int64
	ignoreBytes int64
}

// loadIgnore reads one ignore file. Like git, it treats a file it cannot
// read (absent, a symlink, a directory, no permission) as having no
// patterns; unlike git it refuses one that is absurdly large.
func (w *walker) loadIgnore(dir *os.Root, name, shown string) ([]ignorePattern, error) {
	b, err := readFileNoFollow(dir, name, w.lim.ignoreFile)
	if errors.Is(err, errOverLimit) {
		return nil, tooLarge("%s is larger than %d bytes", shown, w.lim.ignoreFile)
	}
	if err != nil || len(b) == 0 {
		return nil, nil
	}
	if w.ignoreBytes += int64(len(b)); w.ignoreBytes > w.lim.ignoreTotal {
		return nil, tooLarge("the ignore files of the tree are larger than %d bytes together", w.lim.ignoreTotal)
	}
	return parseIgnore(b), nil
}

// loadGitDir reads the two files of .git that are used, as data.
func (w *walker) loadGitDir(top *os.Root) ([]ignorePattern, error) {
	gitDir, err := openDirNoFollow(top, ".git", nil)
	if err != nil {
		// Not a repository, or .git is a gitfile or a symlink: neither is
		// followed, and the tree is listed by its .gitignore files alone.
		return nil, nil
	}
	defer gitDir.Close()
	var exclude []ignorePattern
	if info, err := openDirNoFollow(gitDir, "info", nil); err == nil {
		exclude, err = w.loadIgnore(info, "exclude", ".git/info/exclude")
		info.Close()
		if err != nil {
			return nil, err
		}
	}
	if b, err := readFileNoFollow(gitDir, "index", w.lim.index); err == nil {
		if paths, ok := parseGitIndex(b); ok {
			w.tracked = make(map[string]struct{}, len(paths))
			w.trackedDirs = map[string]struct{}{}
			for _, p := range paths {
				w.tracked[p] = struct{}{}
				for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
					if _, ok := w.trackedDirs[d]; ok {
						break
					}
					w.trackedDirs[d] = struct{}{}
				}
			}
		}
	}
	return exclude, nil
}

func (w *walker) add(f found) error {
	if len(w.out) >= w.lim.entries {
		return tooLarge("more than %d files are not ignored; add build outputs and dependency directories to .gitignore", w.lim.entries)
	}
	if w.encoded += int64(len(f.rel)+len(f.link)) + entryOverhead; w.encoded > w.lim.encoded {
		return tooLarge("the manifest would be larger than %d bytes", w.lim.encoded)
	}
	if f.fi != nil {
		if w.content += f.fi.Size(); w.content > w.lim.content {
			return tooLarge("the files that are not ignored are larger than %d bytes together; add large generated files to .gitignore", w.lim.content)
		}
	}
	w.out = append(w.out, f)
	return nil
}

// walk lists the directory dir, whose slash path is rel ("" for the root).
// lists are the ignore files that apply so far. In trackedOnly mode the
// directory is ignored as a whole and only files the index lists are taken,
// which is what git does: it does not look for untracked files in an ignored
// directory, whatever a nested .gitignore negates.
func (w *walker) walk(dir *os.Root, rel string, lists []ignoreList, depth int, trackedOnly bool) error {
	if strings.HasPrefix(rel, CargoDir) {
		lists = nil
	} else if !trackedOnly {
		shown := ".gitignore"
		if rel != "" {
			shown = rel + "/.gitignore"
		}
		pats, err := w.loadIgnore(dir, ".gitignore", shown)
		if err != nil {
			return err
		}
		if len(pats) > 0 {
			lists = append(lists, ignoreList{base: rel, pats: pats})
		}
	}
	d, err := dir.Open(".")
	if err != nil {
		if gone(err) {
			return nil
		}
		return err
	}
	defer d.Close()
	for {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		// Names only: what each one is comes from lstat on the directory
		// handle below.
		names, rerr := d.Readdirnames(256)
		for _, name := range names {
			if name == ".git" || (rel == "" && name == StateDir) {
				continue
			}
			if w.scanned++; w.scanned > w.lim.scanned {
				return tooLarge("more than %d files and directories would have to be examined", w.lim.scanned)
			}
			childRel := name
			if rel != "" {
				childRel = rel + "/" + name
			}
			fi, err := dir.Lstat(name)
			if err != nil {
				if gone(err) {
					continue
				}
				return fmt.Errorf("wsync: %s: %w", childRel, err)
			}
			mode := fi.Mode()
			isLink := mode&fs.ModeSymlink != 0
			if !fi.IsDir() && !mode.IsRegular() && !isLink {
				// Sockets, devices and fifos are not part of a source
				// tree, and are never opened.
				continue
			}
			ignored := trackedOnly
			if !ignored && !strings.HasPrefix(childRel, CargoDir) {
				ignored = w.m.excluded(lists, childRel, name, fi.IsDir())
				if w.m.exhausted() {
					return tooLarge("matching the ignore patterns of the tree takes more than %d steps; simplify the .gitignore files", w.lim.matchSteps)
				}
			}
			_, tracked := w.tracked[childRel]
			if fi.IsDir() {
				sub := false // the mode for the directory
				if ignored && !tracked {
					if _, ok := w.trackedDirs[childRel]; !ok {
						continue
					}
					sub = true
				}
				// An ignored directory that the index itself lists is a
				// submodule; it is walked like any other directory.
				if depth >= w.lim.depth {
					return tooLarge("directories are nested deeper than %d levels at %s", w.lim.depth, childRel)
				}
				child, err := openDirNoFollow(dir, name, fi)
				if err != nil {
					if gone(err) {
						continue
					}
					return fmt.Errorf("wsync: %s: %w", childRel, err)
				}
				err = w.walk(child, childRel, lists, depth+1, sub)
				child.Close()
				if err != nil {
					return err
				}
				continue
			}
			if ignored && !tracked {
				continue
			}
			f := found{rel: childRel}
			if isLink {
				target, err := dir.Readlink(name)
				if err != nil {
					// No longer the link lstat saw.
					continue
				}
				f.link = filepath.ToSlash(target)
			} else {
				f.fi = fi
			}
			if err := w.add(f); err != nil {
				return err
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			if gone(rerr) {
				return nil
			}
			return fmt.Errorf("wsync: read directory %s: %w", rel, rerr)
		}
	}
}

// BuildManifest lists the files of the working tree at dir: every regular
// file and symlink that the tree's .gitignore files and .git/info/exclude do
// not ignore, plus ignored files the git index lists. See the package
// comment for the exact rule and for why git is not asked. Nothing under
// .git is executed or synced, symlinks are recorded and never followed, and
// a tree beyond the limits fails with ErrTreeTooLarge. Hashes are cached in
// memory by path, size and mtime, so calling it again on a mostly unchanged
// tree costs one lstat per file.
func BuildManifest(ctx context.Context, dir, workspaceID string) (proto.Manifest, error) {
	return buildManifest(ctx, dir, workspaceID, defaultLimits)
}

func buildManifest(ctx context.Context, dir, workspaceID string, lim treeLimits) (proto.Manifest, error) {
	m := proto.Manifest{WorkspaceID: workspaceID, Files: []proto.ManifestEntry{}}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return m, err
	}
	if fi, err := os.Stat(abs); err != nil {
		return m, err
	} else if !fi.IsDir() {
		return m, fmt.Errorf("wsync: %s is not a directory", dir)
	}
	top, err := os.OpenRoot(abs)
	if err != nil {
		return m, err
	}
	defer top.Close()

	w := &walker{ctx: ctx, lim: lim, m: matcher{steps: lim.matchSteps}}
	exclude, err := w.loadGitDir(top)
	if err != nil {
		return m, err
	}
	var lists []ignoreList
	if len(exclude) > 0 {
		lists = append(lists, ignoreList{pats: exclude})
	}
	if err := w.walk(top, "", lists, 0, false); err != nil {
		return m, err
	}
	sort.Slice(w.out, func(i, j int) bool { return w.out[i].rel < w.out[j].rel })

	entries := make([]proto.ManifestEntry, len(w.out))
	keep := make([]bool, len(w.out))
	var (
		wg       sync.WaitGroup
		firstErr error
		errOnce  sync.Once
		next     = make(chan int)
	)
	workers := runtime.GOMAXPROCS(0)
	if workers > 16 {
		workers = 16
	}
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h := &hasher{ctx: ctx, abs: abs, opener: treeOpener{top: top}}
			defer h.opener.close()
			for i := range next {
				e, ok, err := h.entry(w.out[i])
				if err != nil {
					errOnce.Do(func() { firstErr = err })
					continue
				}
				entries[i], keep[i] = e, ok
			}
		}()
	}
feed:
	for i := range w.out {
		select {
		case next <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(next)
	wg.Wait()
	if ctx.Err() != nil {
		return m, ctx.Err()
	}
	if firstErr != nil {
		return m, firstErr
	}
	for i, e := range entries {
		if keep[i] {
			// A name the nodes would refuse (not UTF-8, an alias of a
			// reserved directory) is reported here, where the tree is.
			if err := checkPath(e.Path); err != nil {
				return m, err
			}
			m.Files = append(m.Files, e)
		}
	}
	return m, nil
}

// hasher turns listed paths into manifest entries on one worker.
type hasher struct {
	ctx    context.Context
	abs    string
	opener treeOpener
	buf    []byte
}

func (h *hasher) entry(f found) (proto.ManifestEntry, bool, error) {
	if f.fi == nil {
		return proto.ManifestEntry{Path: f.rel, Mode: ModeSymlink | 0o777, Link: f.link}, true, nil
	}
	abs := filepath.Join(h.abs, filepath.FromSlash(f.rel))
	if sum, ok := cachedHash(abs, f.fi); ok {
		return proto.ManifestEntry{Path: f.rel, Mode: uint32(f.fi.Mode().Perm()), Size: f.fi.Size(), SHA256: sum}, true, nil
	}
	file, fi, err := h.opener.open(f.rel)
	if err != nil {
		if gone(err) {
			// Gone, or turned into something else, since it was listed.
			return proto.ManifestEntry{}, false, nil
		}
		return proto.ManifestEntry{}, false, fmt.Errorf("wsync: open %s: %w", f.rel, err)
	}
	defer file.Close()
	if h.buf == nil {
		h.buf = make([]byte, 256<<10)
	}
	now := time.Now()
	sum, n, err := hashUpTo(h.ctx, file, fi.Size(), h.buf)
	if err != nil {
		return proto.ManifestEntry{}, false, fmt.Errorf("wsync: hash %s: %w", f.rel, err)
	}
	// Only remember the hash if the file did not change under us.
	if after, err := file.Stat(); err == nil && after.Size() == n && after.ModTime().Equal(fi.ModTime()) {
		storeHash(abs, after, sum, now)
	}
	return proto.ManifestEntry{Path: f.rel, Mode: uint32(fi.Mode().Perm()), Size: n, SHA256: sum}, true, nil
}

// skipPath reports whether a relative path is never part of a manifest: the
// repository metadata and wsync's own state directory.
func skipPath(rel string) bool {
	if rel == StateDir || strings.HasPrefix(rel, StateDir+"/") {
		return true
	}
	for _, c := range strings.Split(rel, "/") {
		if c == ".git" {
			return true
		}
	}
	return false
}

// blobIndex maps hashes to entry indexes for the manifest most recently
// passed to OpenBlob, so serving every blob of a large manifest is not
// quadratic. It is keyed by the identity of the Files slice and every hit is
// re-checked against the slice, so a stale index can only cost a rescan.
var blobIndex struct {
	sync.Mutex
	data *proto.ManifestEntry
	n    int
	idx  map[string][]int
}

func lookupBlob(m proto.Manifest, sum string) []int {
	if len(m.Files) == 0 {
		return nil
	}
	blobIndex.Lock()
	defer blobIndex.Unlock()
	if blobIndex.data != unsafe.SliceData(m.Files) || blobIndex.n != len(m.Files) {
		idx := make(map[string][]int, len(m.Files))
		for i, e := range m.Files {
			if e.SHA256 != "" {
				idx[e.SHA256] = append(idx[e.SHA256], i)
			}
		}
		blobIndex.data, blobIndex.n, blobIndex.idx = unsafe.SliceData(m.Files), len(m.Files), idx
	}
	hits := blobIndex.idx[sum]
	for _, i := range hits {
		if m.Files[i].SHA256 != sum {
			// Same backing array, different content: rebuild by scanning.
			blobIndex.data = nil
			var out []int
			for j, e := range m.Files {
				if e.SHA256 == sum {
					out = append(out, j)
				}
			}
			return out
		}
	}
	return hits
}

// OpenBlob opens the file of the tree at dir whose manifest entry has the
// given sha256. It refuses paths that leave dir, paths with a symlink
// anywhere in them (the tree may have changed since the manifest was built:
// a directory that has become a symlink makes its files count as changed),
// anything that is not a regular file, and files whose size no longer
// matches. The returned reader delivers at most the size the manifest
// recorded, hashes what it delivers and fails with ErrChanged instead of
// io.EOF when the content is not what the manifest promised, so a receiver
// never mistakes a file edited mid-transfer for the blob it asked for and a
// file that keeps growing cannot hold the transfer open.
func OpenBlob(dir string, m proto.Manifest, sha256sum string) (io.ReadCloser, error) {
	hits := lookupBlob(m, sha256sum)
	if len(hits) == 0 || sha256sum == "" {
		return nil, ErrNotInManifest
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	opener := treeOpener{top: root}
	defer opener.close()
	absDir, _ := filepath.Abs(dir)
	lastErr := ErrChanged
	for _, i := range hits {
		e := m.Files[i]
		if err := checkPath(e.Path); err != nil {
			lastErr = err
			continue
		}
		if e.Mode&typeMask == ModeSymlink || e.Size < 0 {
			continue
		}
		f, fi, err := opener.open(e.Path)
		if err != nil {
			if !gone(err) {
				lastErr = err
			}
			continue
		}
		if fi.Size() != e.Size {
			f.Close()
			continue
		}
		if sum, ok := cachedHash(filepath.Join(absDir, filepath.FromSlash(e.Path)), fi); ok && sum != sha256sum {
			f.Close()
			continue
		}
		return &verifyReader{f: f, h: sha256.New(), want: sha256sum, left: e.Size}, nil
	}
	return nil, lastErr
}

type verifyReader struct {
	f    *os.File
	h    hash.Hash
	want string
	left int64 // bytes of the blob not yet delivered
	done bool
}

func (v *verifyReader) Read(p []byte) (int, error) {
	if v.done {
		return 0, io.EOF
	}
	var n int
	var err error
	if v.left > 0 {
		n, err = v.f.Read(p[:min(int64(len(p)), v.left)])
		v.h.Write(p[:n])
		v.left -= int64(n)
		if err != nil && err != io.EOF {
			return n, err
		}
		if v.left > 0 && err == nil {
			return n, nil
		}
	}
	// Either all promised bytes are out, or the file ended early.
	v.done = true
	if v.left > 0 || hex.EncodeToString(v.h.Sum(nil)) != v.want {
		return n, ErrChanged
	}
	return n, io.EOF
}

func (v *verifyReader) Close() error { return v.f.Close() }

// checkPath validates one manifest path: relative, slash-separated, clean,
// valid UTF-8, and outside the directories wsync and git own.
//
// The reserved names are compared the way the most forgiving file system a
// node may have compares them (reservedName): a manifest built on Linux can
// carry ".Git/hooks/x", which is .git on macOS and Windows.
func checkPath(p string) error {
	if p == "" {
		return errors.New("wsync: empty path in manifest")
	}
	if !utf8.ValidString(p) {
		// The state file is JSON, which cannot hold such a name: the file
		// would be recorded under another one.
		return fmt.Errorf("wsync: path %q is not valid UTF-8 and cannot be synced; rename the file", p)
	}
	if strings.ContainsRune(p, 0) {
		return fmt.Errorf("wsync: path %q contains NUL", p)
	}
	if strings.HasPrefix(p, "/") {
		return fmt.Errorf("wsync: path %q is absolute", p)
	}
	for i, c := range strings.Split(p, "/") {
		switch c {
		case "", ".", "..":
			return fmt.Errorf("wsync: path %q is not clean or escapes the tree", p)
		}
		if reservedName(c, ".git", "GIT~") {
			// Writing into .git would let a manifest plant hooks.
			return fmt.Errorf("wsync: path %q is inside .git (or a name that is .git on macOS or Windows)", p)
		}
		if i == 0 && reservedName(c, StateDir, "GALACT~") {
			return fmt.Errorf("wsync: path %q is inside the reserved %s directory (or a name that is %s on macOS or Windows)", p, StateDir, StateDir)
		}
	}
	if runtime.GOOS == "windows" {
		if strings.ContainsAny(p, `\:`) {
			return fmt.Errorf("wsync: path %q is not portable to windows", p)
		}
	}
	return nil
}

// reservedName reports whether the path component c names the directory
// reserved on a file system that ignores case (macOS, Windows) and trailing
// dots and spaces (Windows), or is one of its 8.3 short names (short + digits,
// e.g. GIT~1).
func reservedName(c, reserved, short string) bool {
	c = strings.ToLower(strings.TrimRight(c, ". "))
	if c == reserved {
		return true
	}
	n, ok := strings.CutPrefix(c, strings.ToLower(short))
	return ok && n != "" && strings.Trim(n, "0123456789") == ""
}
