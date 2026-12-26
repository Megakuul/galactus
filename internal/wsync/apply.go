package wsync

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/megakuul/galactus/internal/proto"
)

// Fetcher returns the content of the blob with the given sha256. Apply
// verifies size and hash itself, so a Fetcher does not have to.
type Fetcher func(ctx context.Context, sha256 string) (io.ReadCloser, error)

// Stats says what one Apply did.
type Stats struct {
	Files      int   // entries in the manifest
	Unchanged  int   // already correct, not touched (mtime preserved)
	Downloaded int   // files whose content came from the Fetcher
	Copied     int   // files whose content was found locally (renames, duplicates)
	Symlinks   int   // symlinks created or replaced
	Deleted    int   // files removed because the manifest no longer lists them
	Bytes      int64 // bytes received from the Fetcher
	Duration   time.Duration
}

const (
	stateRel    = StateDir + "/wsync/state.json"
	tmpRel      = StateDir + "/wsync/tmp"
	emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	typeMask    = 0o170000
	typeRegular = 0o100000
)

type stateFile struct {
	Mode   uint32 `json:"mode"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256,omitempty"`
	Link   string `json:"link,omitempty"`
	// MTime is the local mtime (UnixNano) right after the file was written
	// or last verified. A file whose size and mtime still match is taken to
	// still have SHA256 without reading it.
	MTime int64 `json:"mtime,omitempty"`
}

type state struct {
	Version     int                  `json:"version"`
	WorkspaceID string               `json:"workspace_id"`
	Files       map[string]stateFile `json:"files"`
}

var applyLocks sync.Map // abs dir -> *sync.Mutex

type action int

const (
	actUnchanged action = iota
	actChmod
	actContent
	actLink
)

type plan struct {
	e   proto.ManifestEntry
	act action
	tmp string // staged content, relative to root
	fi  fs.FileInfo
}

// Apply makes dir match the manifest. See the package comment for the
// guarantees. All content is staged and verified before the tree is modified,
// so a failed download leaves the tree as it was.
func Apply(ctx context.Context, dir string, m proto.Manifest, fetch Fetcher) (Stats, error) {
	start := time.Now()
	st := Stats{Files: len(m.Files)}
	dirs, err := validate(m)
	if err != nil {
		return st, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return st, err
	}
	muAny, _ := applyLocks.LoadOrStore(abs, &sync.Mutex{})
	mu := muAny.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()

	if err := os.MkdirAll(abs, 0o755); err != nil {
		return st, err
	}
	// Every file operation goes through the root, which refuses to resolve
	// a path to anything outside dir whatever symlinks the tree contains.
	root, err := os.OpenRoot(abs)
	if err != nil {
		return st, err
	}
	defer root.Close()
	a := &applier{root: root, abs: abs, fetch: fetch, dirOK: map[string]bool{}}
	if err := a.prepareStateDir(); err != nil {
		return st, err
	}
	defer root.RemoveAll(filepath.FromSlash(tmpRel))

	prev := a.loadState()
	next := state{Version: 1, WorkspaceID: m.WorkspaceID, Files: make(map[string]stateFile, len(m.Files))}
	for p, f := range prev.Files {
		next.Files[p] = f
	}
	// Whatever happens below, the state file must describe what this tree
	// holds from a manifest, or a later Apply could not clean up after us.
	saved := false
	save := func() error { saved = true; return a.saveState(next) }
	defer func() {
		if !saved {
			save()
		}
	}()

	inNew := make(map[string]struct{}, len(m.Files))
	for _, e := range m.Files {
		inNew[e.Path] = struct{}{}
	}

	// Phase A: find out what differs.
	plans := make([]plan, len(m.Files))
	if err := parallel(ctx, len(m.Files), 16, func(i int) error {
		p, err := a.classify(m.Files[i], prev)
		plans[i] = p
		return err
	}); err != nil {
		return st, err
	}

	// Local files known to hold a given hash: a renamed or duplicated file
	// is copied instead of downloaded.
	sources := map[string]string{}
	for _, p := range plans {
		if p.act == actUnchanged || p.act == actChmod {
			if p.e.SHA256 != "" {
				sources[p.e.SHA256] = p.e.Path
			}
		}
	}
	for pth, f := range prev.Files {
		if f.SHA256 == "" {
			continue
		}
		if _, ok := sources[f.SHA256]; ok {
			continue
		}
		if fi, err := a.lstat(pth); err == nil && fi.Mode().IsRegular() && fi.Size() == f.Size && fi.ModTime().UnixNano() == f.MTime {
			sources[f.SHA256] = pth
		}
	}

	// Phase B: stage content, one download per distinct hash.
	groups := map[string][]int{}
	var order []string
	for i, p := range plans {
		if p.act != actContent {
			continue
		}
		if _, ok := groups[p.e.SHA256]; !ok {
			order = append(order, p.e.SHA256)
		}
		groups[p.e.SHA256] = append(groups[p.e.SHA256], i)
	}
	var downloaded, copied, bytesIn atomic.Int64
	if err := parallel(ctx, len(order), 8, func(gi int) error {
		idx := groups[order[gi]]
		first := &plans[idx[0]]
		tmp, fromNet, n, err := a.stage(ctx, first.e, sources[first.e.SHA256])
		if err != nil {
			return err
		}
		first.tmp = tmp
		if fromNet {
			downloaded.Add(1)
			bytesIn.Add(n)
		} else {
			copied.Add(1)
		}
		for _, i := range idx[1:] {
			t, err := a.copyToTmp(tmp, plans[i].e)
			if err != nil {
				return err
			}
			plans[i].tmp = t
			copied.Add(1)
		}
		return nil
	}); err != nil {
		return st, err
	}
	st.Downloaded, st.Copied, st.Bytes = int(downloaded.Load()), int(copied.Load()), bytesIn.Load()

	// Phase C: delete what the previous manifest listed and this one does not.
	var stale []string
	for p := range prev.Files {
		if _, ok := inNew[p]; !ok {
			stale = append(stale, p)
		}
	}
	sort.Strings(stale)
	prune := map[string]struct{}{}
	for _, p := range stale {
		if checkPath(p) != nil {
			delete(next.Files, p)
			continue
		}
		fi, err := a.lstat(p)
		if err == nil && !fi.IsDir() {
			if err := root.Remove(filepath.FromSlash(p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return st, fmt.Errorf("wsync: delete %s: %w", p, err)
			}
			st.Deleted++
		}
		delete(next.Files, p)
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			if _, keep := dirs[d]; !keep {
				prune[d] = struct{}{}
			}
		}
	}
	// Directories that only held deleted files go too; a directory with
	// anything else in it (build output) fails to remove and stays.
	pruneList := make([]string, 0, len(prune))
	for d := range prune {
		pruneList = append(pruneList, d)
	}
	sort.Slice(pruneList, func(i, j int) bool { return len(pruneList[i]) > len(pruneList[j]) })
	for _, d := range pruneList {
		if fi, err := a.lstat(d); err == nil && fi.IsDir() {
			root.Remove(filepath.FromSlash(d))
		}
	}
	a.dirOK = map[string]bool{}

	// Phase D: put everything in place.
	for i := range plans {
		if err := ctx.Err(); err != nil {
			return st, err
		}
		p := &plans[i]
		name := filepath.FromSlash(p.e.Path)
		switch p.act {
		case actUnchanged:
			st.Unchanged++
		case actChmod:
			if err := root.Chmod(name, fs.FileMode(p.e.Mode&0o777)); err != nil {
				return st, fmt.Errorf("wsync: chmod %s: %w", p.e.Path, err)
			}
			st.Unchanged++
		case actContent:
			if err := a.clearWay(p.e.Path); err != nil {
				return st, err
			}
			if err := a.rename(filepath.FromSlash(p.tmp), name); err != nil {
				return st, fmt.Errorf("wsync: place %s: %w", p.e.Path, err)
			}
			if p.fi, err = root.Lstat(name); err != nil {
				return st, err
			}
		case actLink:
			if err := a.clearWay(p.e.Path); err != nil {
				return st, err
			}
			if _, err := root.Lstat(name); err == nil {
				if err := root.Remove(name); err != nil {
					return st, fmt.Errorf("wsync: replace %s: %w", p.e.Path, err)
				}
			}
			if err := root.Symlink(filepath.FromSlash(p.e.Link), name); err != nil {
				return st, fmt.Errorf("wsync: symlink %s: %w", p.e.Path, err)
			}
			st.Symlinks++
		}
		sf := stateFile{Mode: p.e.Mode, Size: p.e.Size, SHA256: p.e.SHA256, Link: p.e.Link}
		if p.fi != nil && p.e.Link == "" {
			sf.MTime = p.fi.ModTime().UnixNano()
		}
		next.Files[p.e.Path] = sf
	}
	st.Duration = time.Since(start)
	return st, save()
}

type applier struct {
	root  *os.Root
	abs   string
	fetch Fetcher

	mu    sync.Mutex
	dirOK map[string]bool // slash path -> is a real directory (not a symlink)
}

func (a *applier) prepareStateDir() error {
	a.root.RemoveAll(filepath.FromSlash(tmpRel))
	// The state directory itself must be a real directory: a symlink planted
	// there by a job could otherwise redirect our staging area.
	for _, d := range []string{StateDir, StateDir + "/wsync", tmpRel} {
		name := filepath.FromSlash(d)
		fi, err := a.root.Lstat(name)
		if err == nil && !fi.IsDir() {
			if err := a.root.Remove(name); err != nil {
				return err
			}
			err = fs.ErrNotExist
		}
		if err != nil {
			if err := a.root.Mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("wsync: state dir: %w", err)
			}
		}
	}
	// Keeps `git status` in a synced tree quiet about our state.
	ign := filepath.Join(StateDir, ".gitignore")
	if _, err := a.root.Lstat(ign); err != nil {
		a.writeNew(StateDir+"/.gitignore", []byte("*\n"), 0o644)
	}
	return nil
}

// The state of a tree with a million files has some 200 MB. A larger one is
// read as none.
const (
	maxStateBytes = 256 << 20
	maxStateFiles = 1 << 20
)

// openPlain opens a regular file of the tree for reading. Jobs may be running
// in it and can put a FIFO there, which would block the open for ever.
func (a *applier) openPlain(p string) (*os.File, fs.FileInfo, error) {
	f, err := a.root.OpenFile(filepath.FromSlash(p), os.O_RDONLY|openNonblock, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = errNotPlain
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

// writeNew writes a file that must not exist yet: what a job put there is not
// opened.
func (a *applier) writeNew(name string, b []byte, perm fs.FileMode) error {
	f, err := a.root.OpenFile(filepath.FromSlash(name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// readState decodes piece by piece: a few bytes for each of very many files
// would take many times their size in memory.
func readState(r io.Reader) (state, error) {
	s := state{Files: map[string]stateFile{}}
	d := json.NewDecoder(r)
	open := func() error {
		t, err := d.Token()
		if err == nil && t != json.Delim('{') {
			err = errors.New("wsync: the state is not an object")
		}
		return err
	}
	key := func() (string, error) {
		t, err := d.Token()
		k, _ := t.(string)
		return k, err
	}
	if err := open(); err != nil {
		return s, err
	}
	for d.More() {
		k, err := key()
		if err != nil {
			return s, err
		}
		switch k {
		case "version":
			err = d.Decode(&s.Version)
		case "workspace_id":
			err = d.Decode(&s.WorkspaceID)
		case "files":
			if err = open(); err != nil {
				return s, err
			}
			for d.More() {
				if len(s.Files) >= maxStateFiles {
					return s, errOverLimit
				}
				name, err := key()
				if err != nil {
					return s, err
				}
				var f stateFile
				if err := d.Decode(&f); err != nil {
					return s, err
				}
				s.Files[name] = f
			}
			_, err = d.Token()
		default:
			err = errors.New("wsync: the state has an unknown field")
		}
		if err != nil {
			return s, err
		}
	}
	_, err := d.Token()
	return s, err
}

func (a *applier) loadState() state {
	none := state{Files: map[string]stateFile{}}
	f, fi, err := a.openPlain(stateRel)
	if err != nil {
		return none
	}
	defer f.Close()
	if fi.Size() > maxStateBytes {
		return none
	}
	loaded, err := readState(io.LimitReader(f, maxStateBytes))
	if err != nil || loaded.Version != 1 {
		// Unreadable state means we no longer know what we put here; the
		// safe reading is "nothing", which deletes nothing.
		return none
	}
	// The state file lives in the tree, where any job can rewrite it. An
	// entry no manifest could have put there is ignored: nothing below may
	// act on a path that was never checked.
	for p := range loaded.Files {
		if checkPath(p) != nil {
			delete(loaded.Files, p)
		}
	}
	return loaded
}

func (a *applier) saveState(s state) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := filepath.FromSlash(stateRel + ".tmp")
	if err := a.root.RemoveAll(tmp); err != nil {
		return fmt.Errorf("wsync: save state: %w", err)
	}
	if err := a.writeNew(stateRel+".tmp", b, 0o600); err != nil {
		return fmt.Errorf("wsync: save state: %w", err)
	}
	return a.rename(tmp, filepath.FromSlash(stateRel))
}

func (a *applier) rename(from, to string) error {
	err := a.root.Rename(from, to)
	if err != nil && runtime.GOOS == "windows" {
		// Windows refuses to replace a read-only file.
		a.root.Chmod(to, 0o644)
		a.root.Remove(to)
		err = a.root.Rename(from, to)
	}
	return err
}

// lstat is Lstat that treats a path behind a symlinked or non-directory
// parent as absent. The manifest describes real directories, so whatever
// such a parent leads to is not the file the manifest means.
func (a *applier) lstat(p string) (fs.FileInfo, error) {
	if d := path.Dir(p); d != "." && !a.realDir(d) {
		return nil, fs.ErrNotExist
	}
	return a.root.Lstat(filepath.FromSlash(p))
}

func (a *applier) realDir(d string) bool {
	a.mu.Lock()
	ok, known := a.dirOK[d]
	a.mu.Unlock()
	if known {
		return ok
	}
	ok = true
	// parent == d: path.Dir of an absolute path never reaches ".".
	if parent := path.Dir(d); parent != "." && parent != d {
		ok = a.realDir(parent)
	}
	if ok {
		fi, err := a.root.Lstat(filepath.FromSlash(d))
		ok = err == nil && fi.IsDir()
	}
	a.mu.Lock()
	a.dirOK[d] = ok
	a.mu.Unlock()
	return ok
}

func (a *applier) classify(e proto.ManifestEntry, prev state) (plan, error) {
	p := plan{e: e}
	fi, err := a.lstat(e.Path)
	if e.Mode&typeMask == ModeSymlink {
		p.act = actLink
		if err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			if cur, err := a.root.Readlink(filepath.FromSlash(e.Path)); err == nil && filepath.ToSlash(cur) == e.Link {
				p.act = actUnchanged
			}
		}
		return p, nil
	}
	p.act = actContent
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != e.Size {
		return p, nil
	}
	sum := ""
	if old, ok := prev.Files[e.Path]; ok && old.SHA256 != "" && old.Size == fi.Size() && old.MTime == fi.ModTime().UnixNano() {
		sum = old.SHA256
	} else {
		f, _, err := a.openPlain(e.Path)
		if err != nil {
			return p, nil
		}
		h := sha256.New()
		_, err = io.Copy(h, io.LimitReader(f, e.Size+1)) // it can grow meanwhile
		f.Close()
		if err != nil {
			return p, nil
		}
		sum = hex.EncodeToString(h.Sum(nil))
	}
	if sum != e.SHA256 {
		return p, nil
	}
	p.fi = fi
	p.act = actUnchanged
	// Windows has no permission bits beyond read-only; comparing them would
	// chmod every file on every sync.
	if runtime.GOOS != "windows" && uint32(fi.Mode().Perm()) != e.Mode&0o777 {
		p.act = actChmod
	}
	return p, nil
}

func (a *applier) tmpName() string {
	var b [12]byte
	rand.Read(b[:])
	return tmpRel + "/" + hex.EncodeToString(b[:])
}

// stage produces a verified temporary file with the entry's content, from a
// local file when one is known to hold it, otherwise from the Fetcher.
func (a *applier) stage(ctx context.Context, e proto.ManifestEntry, localSrc string) (tmp string, fromNet bool, n int64, err error) {
	if e.SHA256 == emptySHA256 && e.Size == 0 {
		tmp, err = a.writeTmp(e, strings.NewReader(""))
		return tmp, false, 0, err
	}
	if localSrc != "" {
		if f, _, err := a.openPlain(localSrc); err == nil {
			tmp, err = a.writeTmp(e, f)
			f.Close()
			if err == nil {
				return tmp, false, 0, nil
			}
			// The local copy was not what the state file said; download.
		}
	}
	if a.fetch == nil {
		return "", false, 0, fmt.Errorf("wsync: %s needs blob %s but no fetcher was given", e.Path, e.SHA256)
	}
	rc, err := a.fetch(ctx, e.SHA256)
	if err != nil {
		return "", false, 0, fmt.Errorf("wsync: fetch %s (%s): %w", e.SHA256, e.Path, err)
	}
	defer rc.Close()
	tmp, err = a.writeTmp(e, rc)
	if err != nil {
		return "", false, 0, fmt.Errorf("wsync: fetch %s (%s): %w", e.SHA256, e.Path, err)
	}
	return tmp, true, e.Size, nil
}

func (a *applier) copyToTmp(srcTmp string, e proto.ManifestEntry) (string, error) {
	f, _, err := a.openPlain(srcTmp)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return a.writeTmp(e, f)
}

// writeTmp writes r to a new temporary file with the entry's mode and
// removes it again unless size and hash are exactly what the entry says.
func (a *applier) writeTmp(e proto.ManifestEntry, r io.Reader) (string, error) {
	tmp := a.tmpName()
	name := filepath.FromSlash(tmp)
	f, err := a.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	// One byte more than promised is enough to detect an oversized body
	// without letting a broken server fill the disk.
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, e.Size+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != e.Size {
		err = fmt.Errorf("size is %d, manifest says %d", n, e.Size)
	}
	if err == nil && hex.EncodeToString(h.Sum(nil)) != e.SHA256 {
		err = errors.New("content does not match its sha256")
	}
	if err == nil {
		// Chmod after creation: the mode given to open is cut by the umask.
		err = a.root.Chmod(name, fs.FileMode(e.Mode&0o777))
	}
	if err != nil {
		a.root.Remove(name)
		return "", err
	}
	return tmp, nil
}

// clearWay makes sure the parents of p are real directories and that p
// itself is not a directory, without removing anything we did not create.
func (a *applier) clearWay(p string) error {
	var prefixes []string
	for d := path.Dir(p); d != "."; d = path.Dir(d) {
		prefixes = append(prefixes, d)
	}
	for i := len(prefixes) - 1; i >= 0; i-- {
		d := prefixes[i]
		a.mu.Lock()
		ok := a.dirOK[d]
		a.mu.Unlock()
		if ok {
			continue
		}
		name := filepath.FromSlash(d)
		fi, err := a.root.Lstat(name)
		switch {
		case err != nil:
			if err := a.root.Mkdir(name, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("wsync: mkdir %s: %w", d, err)
			}
		case !fi.IsDir():
			return fmt.Errorf("wsync: %s is needed as a directory for %s but a file or symlink not created by a previous sync is in the way", d, p)
		}
		a.mu.Lock()
		a.dirOK[d] = true
		a.mu.Unlock()
	}
	name := filepath.FromSlash(p)
	if fi, err := a.root.Lstat(name); err == nil && fi.IsDir() {
		// Only an empty directory may be replaced by a file.
		if err := a.root.Remove(name); err != nil {
			return fmt.Errorf("wsync: %s is a file in the manifest but a non-empty directory on disk", p)
		}
	}
	return nil
}

// validate checks the whole manifest before anything is touched and returns
// the set of directories it implies.
func validate(m proto.Manifest) (map[string]struct{}, error) {
	seen := make(map[string]struct{}, len(m.Files))
	dirs := map[string]struct{}{}
	for _, e := range m.Files {
		if err := checkPath(e.Path); err != nil {
			return nil, err
		}
		if _, dup := seen[e.Path]; dup {
			return nil, fmt.Errorf("wsync: path %q listed twice", e.Path)
		}
		seen[e.Path] = struct{}{}
		for d := path.Dir(e.Path); d != "."; d = path.Dir(d) {
			if _, ok := dirs[d]; ok {
				break
			}
			dirs[d] = struct{}{}
		}
		switch e.Mode & typeMask {
		case ModeSymlink:
			if err := checkLink(e.Path, e.Link); err != nil {
				return nil, err
			}
		case 0, typeRegular:
			if e.Link != "" {
				return nil, fmt.Errorf("wsync: %q has a link target but is not marked as a symlink", e.Path)
			}
			if e.Size < 0 {
				return nil, fmt.Errorf("wsync: %q has negative size", e.Path)
			}
			if !isSHA256(e.SHA256) {
				return nil, fmt.Errorf("wsync: %q has an invalid sha256", e.Path)
			}
		default:
			return nil, fmt.Errorf("wsync: %q has unsupported file type %o", e.Path, e.Mode&typeMask)
		}
	}
	for p := range seen {
		if _, ok := dirs[p]; ok {
			return nil, fmt.Errorf("wsync: %q is listed both as a file and as a directory of another entry", p)
		}
	}
	links := map[string]struct{}{}
	for _, e := range m.Files {
		if e.Mode&typeMask == ModeSymlink {
			links[e.Path] = struct{}{}
		}
	}
	for _, e := range m.Files {
		if e.Mode&typeMask == ModeSymlink {
			if err := checkLinkChain(e.Path, e.Link, links); err != nil {
				return nil, err
			}
		}
	}
	return dirs, nil
}

// checkLinkChain refuses a symlink whose target passes through another
// symlink of the manifest. checkLink judges a target lexically, but the
// kernel resolves it through the links on the way: with a/s -> "..", the
// target "s/.." of a/t reads as "a" and is the parent of the tree. A target
// may end at another link (that one is checked by itself), it may not go on
// from there.
func checkLinkChain(p, target string, links map[string]struct{}) error {
	if runtime.GOOS == "windows" {
		target = strings.ReplaceAll(target, `\`, "/")
	}
	cur := strings.Split(path.Dir(p), "/")
	if cur[0] == "." {
		cur = nil
	}
	through := ""
	for _, c := range strings.Split(target, "/") {
		if c == "" || c == "." {
			continue
		}
		if through != "" {
			return fmt.Errorf("wsync: symlink %q -> %q passes through the symlink %q and may leave the tree", p, target, through)
		}
		if c == ".." {
			if len(cur) == 0 {
				return fmt.Errorf("wsync: symlink %q -> %q leaves the tree", p, target)
			}
			cur = cur[:len(cur)-1]
			continue
		}
		cur = append(cur, c)
		if at := strings.Join(cur, "/"); at != p {
			if _, ok := links[at]; ok {
				through = at
			}
		}
	}
	return nil
}

// checkLink refuses symlinks whose target is absolute or lexically leaves
// the tree. Lexical checking cannot see through chains of links, so this is
// the first line of defence only: Apply's own writes are confined by os.Root
// regardless of what links exist.
func checkLink(p, target string) error {
	if target == "" {
		return fmt.Errorf("wsync: symlink %q has no target", p)
	}
	if strings.ContainsRune(target, 0) {
		return fmt.Errorf("wsync: symlink %q has NUL in its target", p)
	}
	if !utf8.ValidString(target) {
		return fmt.Errorf("wsync: symlink %q has a target that is not valid UTF-8 and cannot be synced", p)
	}
	if strings.HasPrefix(target, "/") || strings.HasPrefix(target, `\`) || filepath.IsAbs(target) || filepath.VolumeName(target) != "" {
		return fmt.Errorf("wsync: symlink %q -> %q is absolute and would leave the tree", p, target)
	}
	t := target
	if runtime.GOOS == "windows" {
		t = strings.ReplaceAll(t, `\`, "/")
	}
	resolved := path.Join(path.Dir(p), t)
	if resolved == ".." || strings.HasPrefix(resolved, "../") {
		return fmt.Errorf("wsync: symlink %q -> %q leaves the tree", p, target)
	}
	return nil
}

func isSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// parallel runs fn(0..n-1) on up to workers goroutines and returns the first
// error; remaining work is skipped once an error or cancellation is seen.
func parallel(ctx context.Context, n, workers int, fn func(i int) error) error {
	if n == 0 {
		return ctx.Err()
	}
	if workers > n {
		workers = n
	}
	var (
		wg      sync.WaitGroup
		next    atomic.Int64
		failed  atomic.Bool
		errOnce sync.Once
		first   error
	)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= n || failed.Load() {
					return
				}
				err := ctx.Err()
				if err == nil {
					err = fn(i)
				}
				if err != nil {
					errOnce.Do(func() { first = err })
					failed.Store(true)
					return
				}
			}
		}()
	}
	wg.Wait()
	return first
}
