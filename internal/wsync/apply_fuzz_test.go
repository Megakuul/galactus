package wsync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/proto"
)

// The fuzz input is a small text program so that seeds stay readable and the
// mutator can recombine paths, which is where the interesting cases live.
// One directive per line, fields separated by '|':
//
//	pf|path|content          pre-existing regular file in dst (a job left it)
//	pl|path|target           pre-existing symlink in dst; "@OUT" is replaced
//	                         by the absolute path of the sentinel outside dir
//	pd|path                  pre-existing directory in dst
//	ps|path                  forged state.json entry (a job may rewrite it)
//	f|path|mode|content[|size|hashof]
//	                         manifest file; size and the content the hash is
//	                         computed from default to the content's
//	l|path|target[|mode]     manifest symlink
//	--                       end of the first manifest, start of the second
//
// Every directive targets the tree under dst, which sits inside a sentinel
// parent next to a directory "outside" holding a secret. Whatever the input,
// Apply must not create, change or read anything outside dst, must never set
// bits beyond 0777, and on success must produce exactly the manifest.

const fuzzSecret = "SECRET-outside-the-tree-7f3a"

type fuzzProg struct {
	preFiles map[string]string
	preLinks map[string]string
	preDirs  []string
	state    [][2]string // path, content whose hash the state claims
	ms       [2]proto.Manifest
	blobs    map[string][]byte // sha -> content the fetcher serves
	nm       int
}

func parseFuzzProg(src, outside string) *fuzzProg {
	p := &fuzzProg{preFiles: map[string]string{}, preLinks: map[string]string{}, blobs: map[string][]byte{}, nm: 1}
	lines := strings.Split(src, "\n")
	if len(lines) > 64 {
		lines = lines[:64]
	}
	for _, ln := range lines {
		ln = strings.TrimSuffix(ln, "\r")
		if ln == "--" {
			p.nm = 2
			continue
		}
		// Non-UTF-8 paths break the state file (see
		// TestFindingNonUTF8PathStateMismatch); keep the fuzzer on other bugs.
		f := strings.Split(strings.ToValidUTF8(ln, "?"), "|")
		at := func(i int) string {
			if i < len(f) {
				return f[i]
			}
			return ""
		}
		mi := p.nm - 1
		switch f[0] {
		case "pf":
			p.preFiles[at(1)] = strings.ReplaceAll(at(2), fuzzSecret, "")
		case "pl":
			p.preLinks[at(1)] = strings.ReplaceAll(at(2), "@OUT", outside)
		case "pd":
			p.preDirs = append(p.preDirs, at(1))
		case "ps":
			// Absolute paths in the state file crash Apply; that finding has
			// its own skipped regression test, so the fuzzer looks elsewhere.
			if !strings.HasPrefix(at(1), "/") {
				p.state = append(p.state, [2]string{at(1), at(2)})
			}
		case "f":
			mode, err := strconv.ParseUint(at(2), 8, 32)
			if err != nil {
				mode = 0o644
			}
			// The secret may only reach dst by being read from outside.
			content := strings.ReplaceAll(at(3), fuzzSecret, "")
			size := int64(len(content))
			if s := at(4); s != "" {
				if n, err := strconv.ParseInt(s, 10, 64); err == nil {
					size = n
				}
			}
			hashOf := content
			if len(f) > 5 {
				hashOf = strings.ReplaceAll(at(5), "@SECRET", fuzzSecret)
			}
			h := sha256.Sum256([]byte(hashOf))
			sum := hex.EncodeToString(h[:])
			p.blobs[sum] = []byte(content)
			p.ms[mi].Files = append(p.ms[mi].Files, proto.ManifestEntry{Path: at(1), Mode: uint32(mode), Size: size, SHA256: sum})
		case "l":
			mode := uint64(ModeSymlink | 0o777)
			if s := at(3); s != "" {
				if n, err := strconv.ParseUint(s, 8, 32); err == nil {
					mode = n
				}
			}
			p.ms[mi].Files = append(p.ms[mi].Files, proto.ManifestEntry{Path: at(1), Mode: uint32(mode), Link: strings.ReplaceAll(at(2), "@OUT", outside)})
		}
	}
	return p
}

type fsNode struct {
	mode    fs.FileMode
	content string
	mtime   int64
}

// fsState records everything under root except the subtree skip.
func fsState(t testing.TB, root, skip string) map[string]fsNode {
	t.Helper()
	out := map[string]fsNode{}
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			out[p] = fsNode{content: "walk error: " + err.Error()}
			return nil
		}
		if p == skip {
			return fs.SkipDir
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return nil
		}
		n := fsNode{mode: fi.Mode(), mtime: fi.ModTime().UnixNano()}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			n.content, _ = os.Readlink(p)
		case fi.Mode().IsRegular():
			b, _ := os.ReadFile(p)
			n.content = string(b)
		case fi.IsDir():
			n.mtime = 0 // walking the dst sibling may touch atime only; mtime of dirs changes when dst is created
		}
		out[p] = n
		return nil
	})
	return out
}

func runFuzzApply(t *testing.T, src string) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink-heavy, unix semantics")
	}
	parent := t.TempDir()
	outside := filepath.Join(parent, "outside")
	dst := filepath.Join(parent, "dst")
	for _, d := range []string{outside, filepath.Join(outside, "sub"), dst} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"secret", "sub/secret", "evil", "x"} {
		if err := os.WriteFile(filepath.Join(outside, f), []byte(fuzzSecret), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prog := parseFuzzProg(src, outside)

	// Build the pre-existing tree with plain os calls, but only inside dst:
	// a pre path that is not local is the test's own escape, not Apply's.
	inDst := func(rel string) (string, bool) {
		if rel == "" || !filepath.IsLocal(rel) || strings.ContainsRune(rel, 0) {
			return "", false
		}
		full := filepath.Join(dst, rel)
		if full == dst {
			return "", false
		}
		// Do not create things through a pre-existing symlink either.
		for d := filepath.Dir(full); d != dst; d = filepath.Dir(d) {
			if fi, err := os.Lstat(d); err == nil && !fi.IsDir() {
				return "", false
			}
		}
		return full, true
	}
	for _, d := range prog.preDirs {
		if full, ok := inDst(d); ok {
			os.MkdirAll(full, 0o755)
		}
	}
	for rel, c := range prog.preFiles {
		if full, ok := inDst(rel); ok {
			if os.MkdirAll(filepath.Dir(full), 0o755) == nil {
				if _, ok := inDst(rel); ok {
					os.WriteFile(full, []byte(c), 0o644)
				}
			}
		}
	}
	for rel, target := range prog.preLinks {
		if full, ok := inDst(rel); ok && !strings.ContainsRune(target, 0) {
			if os.MkdirAll(filepath.Dir(full), 0o755) == nil {
				if _, ok := inDst(rel); ok {
					os.Symlink(target, full)
				}
			}
		}
	}
	if len(prog.state) > 0 {
		st := state{Version: 1, Files: map[string]stateFile{}}
		for _, p := range prog.state {
			c := strings.ReplaceAll(p[1], "@SECRET", fuzzSecret)
			h := sha256.Sum256([]byte(c))
			st.Files[p[0]] = stateFile{Mode: 0o644, Size: int64(len(c)), SHA256: hex.EncodeToString(h[:])}
		}
		b := mustJSON(t, st)
		os.MkdirAll(filepath.Join(dst, StateDir, "wsync"), 0o700)
		os.WriteFile(filepath.Join(dst, filepath.FromSlash(stateRel)), b, 0o600)
	}

	before := fsState(t, parent, dst)
	fetch := func(_ context.Context, sum string) (io.ReadCloser, error) {
		b, ok := prog.blobs[sum]
		if !ok {
			return nil, errors.New("unknown blob")
		}
		return io.NopCloser(bytes.NewReader(b)), nil
	}
	for i := 0; i < prog.nm; i++ {
		m := prog.ms[i]
		m.WorkspaceID = "ws"
		_, err := Apply(context.Background(), dst, m, fetch)
		if d := diffState(before, fsState(t, parent, dst)); d != "" {
			t.Fatalf("manifest %d changed things outside dst (err=%v):\n%s", i, err, d)
		}
		checkDst(t, dst)
		if err != nil {
			continue
		}
		checkMatches(t, dst, m)
		// Applying the same manifest again is a no-op that needs no fetch.
		st, err := Apply(context.Background(), dst, m, func(context.Context, string) (io.ReadCloser, error) {
			return nil, errors.New("second apply must not fetch")
		})
		if err != nil || st.Unchanged != len(m.Files) || st.Deleted != 0 {
			t.Fatalf("manifest %d: second apply: %v %+v", i, err, st)
		}
		// OpenBlob over the applied tree hands out only manifest content.
		for _, e := range m.Files {
			if e.SHA256 == "" {
				continue
			}
			rc, err := OpenBlob(dst, m, e.SHA256)
			if err != nil {
				continue
			}
			b, err := io.ReadAll(io.LimitReader(rc, 1<<20))
			rc.Close()
			if bytes.Contains(b, []byte(fuzzSecret)) {
				t.Fatalf("OpenBlob(%s) read the outside secret", e.Path)
			}
			if err == nil {
				h := sha256.Sum256(b)
				if hex.EncodeToString(h[:]) != e.SHA256 {
					t.Fatalf("OpenBlob(%s) returned content that does not match its hash without error", e.Path)
				}
			}
		}
	}
}

func mustJSON(t testing.TB, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func diffState(a, b map[string]fsNode) string {
	var out []string
	for k, v := range a {
		if w, ok := b[k]; !ok {
			out = append(out, "removed: "+k)
		} else if v != w {
			out = append(out, fmt.Sprintf("changed: %s %+v -> %+v", k, v, w))
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, "created: "+k)
		}
	}
	return strings.Join(out, "\n")
}

// checkDst asserts what must hold for dst whatever Apply returned: no
// special mode bits anywhere and no copy of the outside secret.
func checkDst(t *testing.T, dst string) {
	t.Helper()
	filepath.WalkDir(dst, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return nil
		}
		if fi.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
			t.Fatalf("%s has special mode bits %v", p, fi.Mode())
		}
		if fi.Mode().IsRegular() {
			b, _ := os.ReadFile(p)
			if bytes.Contains(b, []byte(fuzzSecret)) {
				t.Fatalf("%s holds the outside secret", p)
			}
		}
		return nil
	})
}

func checkMatches(t *testing.T, dst string, m proto.Manifest) {
	t.Helper()
	for _, e := range m.Files {
		full := filepath.Join(dst, filepath.FromSlash(e.Path))
		fi, err := os.Lstat(full)
		if err != nil {
			t.Fatalf("%s missing after successful apply: %v", e.Path, err)
		}
		if e.Mode&typeMask == ModeSymlink {
			l, err := os.Readlink(full)
			if err != nil || filepath.ToSlash(l) != e.Link {
				t.Fatalf("%s: link %q, want %q (%v)", e.Path, l, e.Link, err)
			}
			continue
		}
		if !fi.Mode().IsRegular() || fi.Size() != e.Size || uint32(fi.Mode().Perm()) != e.Mode&0o777 {
			t.Fatalf("%s: mode %v size %d, manifest %o %d", e.Path, fi.Mode(), fi.Size(), e.Mode, e.Size)
		}
		if e.Mode&0o400 == 0 {
			continue // the test is not root and cannot read it back
		}
		b, _ := os.ReadFile(full)
		h := sha256.Sum256(b)
		if hex.EncodeToString(h[:]) != e.SHA256 {
			t.Fatalf("%s: content does not match manifest hash", e.Path)
		}
	}
}

var applySeeds = []string{
	"f|a|644|hello\nf|dir/b|755|x\nl|lnk|dir/b",
	"f|../evil|644|x",
	"f|a/../../evil|644|x",
	"f|/etc/evil|644|x",
	"f|%2e%2e/evil|644|x",
	"f|..\\evil|644|x",
	"f|.galactus/wsync/state.json|644|{}",
	"f|.GALACTUS/x|644|x\nf|.Git/hooks/pre-commit|755|x",
	"f|a\x00b|644|x",
	"f||644|x",
	"f|a|4755|x\nf|b|2777|y\nf|c|1777|z\nf|d|7777|w",
	"f|a|644|x\nf|a|644|y",
	"f|a|644|x\nf|A|644|y",
	"f|a|644|x\n--\nf|a/b|644|y",
	"f|a/b|644|x\n--\nf|a|644|y",
	"pd|a\npf|a/keep|k\nf|a|644|x",
	"f|big|644|short|9223372036854775807",
	"f|neg|644|x|-1",
	"f|mismatch|644|hello|5|other",
	"f|long|644|hello|3",
	"l|l|@OUT",
	"l|l|../outside",
	"l|a/s|..\nl|a/t|s/..\nf|z|644|z",
	"pl|evil|@OUT\nf|evil/x|644|x",
	"pl|evil|@OUT/secret\nf|evil|644|x",
	"pl|d|@OUT\nps|d/secret\nps|d/sub/secret\nf|y|644|y",
	"ps|../outside/secret\nps|../../etc/passwd\nf|y|644|y",
	"pl|.galactus|@OUT\nf|a|644|x",
	"pl|lnk|@OUT/secret\nps|lnk|@SECRET\nf|copy|644|nope|28|@SECRET",
	"pl|d|@OUT\nps|d/secret|@SECRET\nf|copy|644|nope|28|@SECRET",
	"l|x|y|40755",
	"l|x|y|100644",
	"f|x|120777|x",
	"f|x|20644|x",
	"pf|same|SECRET\nf|same|644|SECRET",
	"pl|.\npf|.|x\npd|.",
	"l|chain1|chain2\nl|chain2|chain3\nl|chain3|.",
	"f|dir/f|644|a\n--\nl|dir|@OUT",
	"f|dir/f|644|a\n--\nl|dir|sub\nf|sub/f|644|b",
}

func FuzzApply(f *testing.F) {
	for _, s := range applySeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		runFuzzApply(t, src)
	})
}

// Finding: a state file listing an absolute path sends applier.realDir into
// unbounded recursion (path.Dir("/") is "/", never "."), which is a fatal,
// unrecoverable stack overflow of the whole node process. The state file
// lives in the synced tree, so any job on the node can plant it.
func TestFindingForgedStateAbsolutePathCrashesApply(t *testing.T) {
	dst := t.TempDir()
	os.MkdirAll(filepath.Join(dst, StateDir, "wsync"), 0o700)
	os.WriteFile(filepath.Join(dst, filepath.FromSlash(stateRel)),
		[]byte(`{"version":1,"files":{"/a":{"mode":420,"size":0,"sha256":"`+emptySHA256+`"}}}`), 0o600)
	if _, err := Apply(context.Background(), dst, proto.Manifest{}, nil); err != nil {
		t.Fatal(err)
	}
}

// Finding: checkLink judges each link lexically from its own position, but
// the kernel resolves a target through the links before it. With a/s -> ".."
// accepted (it resolves to the root), a/t -> "s/.." looks like "a" to
// checkLink and really is the parent of the tree. Apply itself stays inside
// thanks to os.Root, but it leaves a link in the tree that any job, build
// tool or later non-Root reader follows out of the workspace.
func TestFindingSymlinkChainEscapesTree(t *testing.T) {
	parent := t.TempDir()
	dst := filepath.Join(parent, "dst")
	os.Mkdir(dst, 0o755)
	m := proto.Manifest{Files: []proto.ManifestEntry{
		{Path: "a/s", Mode: ModeSymlink | 0o777, Link: ".."},
		{Path: "a/t", Mode: ModeSymlink | 0o777, Link: "s/.."},
	}}
	if _, err := Apply(context.Background(), dst, m, nil); err != nil {
		return // refusing the manifest is a fix
	}
	real, err := filepath.EvalSymlinks(filepath.Join(dst, "a", "t"))
	if err != nil {
		t.Fatal(err)
	}
	if rel, err := filepath.Rel(dst, real); err != nil || !filepath.IsLocal(rel) && rel != "." {
		t.Fatalf("a/t resolves to %s, outside %s", real, dst)
	}
}

// Finding: checkPath compares components byte for byte, so on the
// case-insensitive file systems macOS and Windows nodes use by default
// ".Git" is ".git" and ".GALACTUS" is the state directory; Windows also
// strips trailing dots and spaces and knows 8.3 short names. A manifest built
// on Linux from an agent's tree can carry such paths.
func TestFindingCheckPathCaseAndWindowsAliases(t *testing.T) {
	for _, p := range []string{".Git/hooks/post-checkout", ".GALACTUS/wsync/state.json", "sub/.GIT/config", ".git./config", ".git /config", "GIT~1/config"} {
		if checkPath(p) == nil {
			t.Errorf("checkPath(%q) accepted an alias of a reserved directory", p)
		}
	}
}

// Finding (fixed by refusing such paths): the state file is JSON, and
// encoding/json replaces invalid UTF-8 in map keys with U+FFFD. A manifest
// path that is not valid UTF-8 (legal on Linux and macOS file systems) would
// be recorded under another name: when the next manifest drops it, Apply
// would delete a file called "�" (which may be the node's own build output)
// and leave the real file behind for good. Apply and BuildManifest refuse
// the path and name it.
func TestFindingNonUTF8PathStateMismatch(t *testing.T) {
	dst := t.TempDir()
	m := proto.Manifest{Files: []proto.ManifestEntry{{Path: "\xf0", Mode: 0o644, Size: 0, SHA256: emptySHA256}}}
	if _, err := Apply(context.Background(), dst, m, nil); err == nil || !strings.Contains(err.Error(), `"\xf0"`) || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("Apply of a path that is not valid UTF-8: %v, want an error naming it", err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "\xf0")); err == nil {
		t.Error(`"\xf0" was created`)
	}
	if runtime.GOOS != "linux" {
		return // other file systems refuse the name themselves
	}
	src := t.TempDir()
	write(t, src, "\xf0", "", 0o644)
	if _, err := BuildManifest(context.Background(), src, "w"); err == nil || !strings.Contains(err.Error(), `"\xf0"`) || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("BuildManifest of a tree with a name that is not valid UTF-8: %v, want an error naming it", err)
	}
}
