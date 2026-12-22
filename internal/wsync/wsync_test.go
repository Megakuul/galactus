package wsync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

func write(t testing.TB, root, rel, content string, mode fs.FileMode) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	os.Remove(p)
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// snapshot describes a tree as path -> "mode content" / "-> target",
// ignoring .git and the wsync state directory.
func snapshot(t testing.TB, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if skipPath(rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			l, _ := os.Readlink(p)
			out[rel] = "-> " + l
		case fi.Mode().IsRegular():
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			out[rel] = fmt.Sprintf("%o %s", fi.Mode().Perm(), b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func diff(a, b map[string]string) string {
	var out []string
	for k, v := range a {
		if w, ok := b[k]; !ok {
			out = append(out, "missing in dst: "+k)
		} else if v != w {
			out = append(out, fmt.Sprintf("differs: %s (%q vs %q)", k, v, w))
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, "extra in dst: "+k)
		}
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

func fetcherFor(src string, m proto.Manifest, count *atomic.Int64) Fetcher {
	return func(ctx context.Context, s string) (io.ReadCloser, error) {
		if count != nil {
			count.Add(1)
		}
		return OpenBlob(src, m, s)
	}
}

func sync1(t testing.TB, src, dst string) (proto.Manifest, Stats, int64) {
	t.Helper()
	m, err := BuildManifest(context.Background(), src, "ws")
	if err != nil {
		t.Fatal(err)
	}
	var n atomic.Int64
	st, err := Apply(context.Background(), dst, m, fetcherFor(src, m, &n))
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	return m, st, n.Load()
}

func TestRoundTripBasics(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	write(t, src, "a.txt", "hello", 0o644)
	write(t, src, "bin/run.sh", "#!/bin/sh\n", 0o755)
	write(t, src, "deep/er/est/f", "x", 0o600)
	write(t, src, "empty", "", 0o644)
	if err := os.Symlink("a.txt", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../a.txt", filepath.Join(src, "deep", "up")); err != nil {
		t.Fatal(err)
	}
	m, st, fetched := sync1(t, src, dst)
	if d := diff(snapshot(t, src), snapshot(t, dst)); d != "" {
		t.Fatal(d)
	}
	if len(m.Files) != 6 || st.Files != 6 || st.Symlinks != 2 {
		t.Fatalf("stats %+v, %d entries", st, len(m.Files))
	}
	// The empty file needs no round trip.
	if fetched != 3 || st.Downloaded != 3 {
		t.Fatalf("fetched %d, stats %+v", fetched, st)
	}
	for _, e := range m.Files {
		if e.Path == "link" && (e.Mode&ModeSymlink == 0 || e.Link != "a.txt" || e.SHA256 != "") {
			t.Fatalf("bad symlink entry %+v", e)
		}
		if e.Path == "bin/run.sh" && (e.Mode != 0o755 || e.SHA256 != sum("#!/bin/sh\n") || e.Size != 10) {
			t.Fatalf("bad entry %+v", e)
		}
	}

	// A second sync does nothing and preserves mtimes.
	before, _ := os.Lstat(filepath.Join(dst, "a.txt"))
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(dst, "bin/run.sh"), old, old)
	_, st, fetched = sync1(t, src, dst)
	if fetched != 0 || st.Unchanged != 6 || st.Downloaded != 0 || st.Deleted != 0 {
		t.Fatalf("second sync did work: fetched %d, %+v", fetched, st)
	}
	after, _ := os.Lstat(filepath.Join(dst, "a.txt"))
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("mtime of unchanged file changed")
	}
	// Even a file whose mtime no longer matches the state is left alone when
	// its content is right.
	if fi, _ := os.Lstat(filepath.Join(dst, "bin/run.sh")); !fi.ModTime().Equal(old) {
		t.Fatal("mtime of content-identical file was reset")
	}
}

func TestChangeDeleteAndKeepForeignFiles(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	write(t, src, "keep.txt", "keep", 0o644)
	write(t, src, "change.txt", "v1", 0o644)
	write(t, src, "gone/one", "1", 0o644)
	write(t, src, "gone/two", "2", 0o644)
	write(t, src, "half/tracked", "t", 0o644)
	write(t, src, "mode.sh", "m", 0o644)
	sync1(t, src, dst)

	// What a build leaves behind on the node.
	write(t, dst, "target/out.o", "obj", 0o644)
	write(t, dst, "half/built.o", "obj", 0o644)
	write(t, dst, "untracked.log", "log", 0o644)
	keepBefore, _ := os.Lstat(filepath.Join(dst, "keep.txt"))

	time.Sleep(10 * time.Millisecond)
	write(t, src, "change.txt", "v2 longer", 0o644)
	os.RemoveAll(filepath.Join(src, "gone"))
	os.Remove(filepath.Join(src, "half/tracked"))
	os.Chmod(filepath.Join(src, "mode.sh"), 0o755)
	modeBefore, _ := os.Lstat(filepath.Join(dst, "mode.sh"))

	_, st, fetched := sync1(t, src, dst)
	if fetched != 1 || st.Downloaded != 1 || st.Deleted != 3 {
		t.Fatalf("fetched %d, %+v", fetched, st)
	}
	got := snapshot(t, dst)
	want := snapshot(t, src)
	want["target/out.o"] = "644 obj"
	want["half/built.o"] = "644 obj"
	want["untracked.log"] = "644 log"
	if d := diff(want, got); d != "" {
		t.Fatal(d)
	}
	if _, err := os.Stat(filepath.Join(dst, "gone")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("empty directory of deleted files was kept")
	}
	if _, err := os.Stat(filepath.Join(dst, "half")); err != nil {
		t.Fatal("directory with build output was removed")
	}
	keepAfter, _ := os.Lstat(filepath.Join(dst, "keep.txt"))
	if !keepBefore.ModTime().Equal(keepAfter.ModTime()) {
		t.Fatal("mtime of unchanged file changed")
	}
	modeAfter, _ := os.Lstat(filepath.Join(dst, "mode.sh"))
	if runtime.GOOS != "windows" && (modeAfter.Mode().Perm() != 0o755 || !modeBefore.ModTime().Equal(modeAfter.ModTime())) {
		t.Fatalf("mode change: %v, mtime kept: %v", modeAfter.Mode(), modeBefore.ModTime().Equal(modeAfter.ModTime()))
	}
}

func TestLocalEditOnNodeIsRepaired(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	write(t, src, "f", "original", 0o644)
	sync1(t, src, dst)
	time.Sleep(5 * time.Millisecond)
	write(t, dst, "f", "tampered", 0o644) // same size, different content
	_, st, _ := sync1(t, src, dst)
	if st.Downloaded != 1 {
		t.Fatalf("%+v", st)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "f")); string(b) != "original" {
		t.Fatalf("got %q", b)
	}
}

func TestRenameAndDuplicatesAreCopiedLocally(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	big := strings.Repeat("payload ", 1000)
	write(t, src, "old/name.bin", big, 0o644)
	sync1(t, src, dst)
	os.MkdirAll(filepath.Join(src, "new"), 0o755)
	os.Rename(filepath.Join(src, "old/name.bin"), filepath.Join(src, "new/name.bin"))
	write(t, src, "dup1", "same", 0o644)
	write(t, src, "dup2", "same", 0o600)
	_, st, fetched := sync1(t, src, dst)
	if fetched != 1 || st.Downloaded != 1 || st.Copied != 2 || st.Deleted != 1 {
		t.Fatalf("fetched %d, %+v", fetched, st)
	}
	if d := diff(snapshot(t, src), snapshot(t, dst)); d != "" {
		t.Fatal(d)
	}
}

func TestTypeChanges(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	write(t, src, "a", "file", 0o644)
	write(t, src, "d/x", "x", 0o644)
	write(t, src, "target", "t", 0o644)
	os.Symlink("target", filepath.Join(src, "l"))
	os.Symlink("d", filepath.Join(src, "dl"))
	sync1(t, src, dst)

	// file -> dir, dir -> file, symlink -> file, file -> symlink, symlinked
	// dir -> real dir with the same child name.
	os.Remove(filepath.Join(src, "a"))
	write(t, src, "a/inner", "now a dir", 0o644)
	os.RemoveAll(filepath.Join(src, "d"))
	write(t, src, "d", "now a file", 0o644)
	os.Remove(filepath.Join(src, "l"))
	write(t, src, "l", "now a file", 0o644)
	os.Remove(filepath.Join(src, "target"))
	os.Symlink("l", filepath.Join(src, "target"))
	os.Remove(filepath.Join(src, "dl"))
	write(t, src, "dl/x", "real", 0o644)
	sync1(t, src, dst)
	if d := diff(snapshot(t, src), snapshot(t, dst)); d != "" {
		t.Fatal(d)
	}
}

func TestEscapesRefused(t *testing.T) {
	outside := t.TempDir()
	h := sum("x")
	file := func(p string) proto.ManifestEntry {
		return proto.ManifestEntry{Path: p, Mode: 0o644, Size: 1, SHA256: h}
	}
	link := func(p, target string) proto.ManifestEntry {
		return proto.ManifestEntry{Path: p, Mode: ModeSymlink | 0o777, Link: target}
	}
	bad := map[string][]proto.ManifestEntry{
		"dotdot":            {file("../evil")},
		"inner dotdot":      {file("a/../../evil")},
		"absolute":          {file("/etc/evil")},
		"dot":               {file("./a")},
		"empty component":   {file("a//b")},
		"empty":             {file("")},
		"git hook":          {file(".git/hooks/pre-commit")},
		"nested git":        {file("sub/.git/config")},
		"state dir":         {file(".galactus/wsync/state.json")},
		"abs symlink":       {link("l", outside)},
		"escaping symlink":  {link("l", "../outside")},
		"deep escape":       {link("a/b/l", "../../../x")},
		"through symlink":   {link("l", "sub"), file("l/evil")},
		"file as dir":       {file("a"), file("a/b")},
		"duplicate":         {file("a"), file("a")},
		"bad hash":          {{Path: "a", Mode: 0o644, Size: 1, SHA256: "../../x"}},
		"link without mode": {{Path: "a", Mode: 0o644, Link: "b"}},
		"directory type":    {{Path: "a", Mode: 0o040755}},
		"empty link":        {link("l", "")},
	}
	for name, files := range bad {
		t.Run(name, func(t *testing.T) {
			dst := t.TempDir()
			write(t, dst, "existing", "e", 0o644)
			called := false
			_, err := Apply(context.Background(), dst, proto.Manifest{Files: files}, func(context.Context, string) (io.ReadCloser, error) {
				called = true
				return io.NopCloser(strings.NewReader("x")), nil
			})
			if err == nil {
				t.Fatal("accepted")
			}
			if called {
				t.Fatal("fetched before validating")
			}
			if got := snapshot(t, dst); len(got) != 1 {
				t.Fatalf("tree modified: %v", got)
			}
			if ents, _ := os.ReadDir(outside); len(ents) != 0 {
				t.Fatal("wrote outside")
			}
		})
	}
}

// A symlink that a job (not a manifest) left in the tree must not redirect
// what Apply writes or deletes.
func TestForeignSymlinksDoNotRedirect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on windows")
	}
	outside := t.TempDir()
	write(t, outside, "victim", "precious", 0o644)
	h := sum("x")
	fetch := func(context.Context, string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("x")), nil
	}

	// A parent that is a symlink to outside.
	dst := t.TempDir()
	os.Symlink(outside, filepath.Join(dst, "d"))
	_, err := Apply(context.Background(), dst, proto.Manifest{Files: []proto.ManifestEntry{{Path: "d/victim", Mode: 0o644, Size: 1, SHA256: h}}}, fetch)
	if err == nil {
		t.Fatal("wrote through a foreign symlink")
	}
	if b, _ := os.ReadFile(filepath.Join(outside, "victim")); string(b) != "precious" {
		t.Fatal("outside file was modified")
	}

	// The final component is a symlink to outside: it is replaced, not followed.
	dst = t.TempDir()
	os.Symlink(filepath.Join(outside, "victim"), filepath.Join(dst, "f"))
	if _, err := Apply(context.Background(), dst, proto.Manifest{Files: []proto.ManifestEntry{{Path: "f", Mode: 0o644, Size: 1, SHA256: h}}}, fetch); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(outside, "victim")); string(b) != "precious" {
		t.Fatal("outside file was modified")
	}
	if fi, _ := os.Lstat(filepath.Join(dst, "f")); !fi.Mode().IsRegular() {
		t.Fatal("symlink not replaced by the file")
	}

	// Deletion: the previous manifest listed d/victim as a real file; a job
	// then replaced d by a symlink to outside.
	dst = t.TempDir()
	m := proto.Manifest{Files: []proto.ManifestEntry{{Path: "d/victim", Mode: 0o644, Size: 1, SHA256: h}}}
	if _, err := Apply(context.Background(), dst, m, fetch); err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(filepath.Join(dst, "d"))
	os.Symlink(outside, filepath.Join(dst, "d"))
	if _, err := Apply(context.Background(), dst, proto.Manifest{}, fetch); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(outside, "victim")); string(b) != "precious" {
		t.Fatal("deleted through a foreign symlink")
	}

	// The staging directory replaced by a symlink.
	dst = t.TempDir()
	os.MkdirAll(filepath.Join(dst, StateDir), 0o755)
	os.Symlink(outside, filepath.Join(dst, StateDir, "wsync"))
	if _, err := Apply(context.Background(), dst, m, fetch); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 1 {
		t.Fatalf("staged outside the tree: %v", ents)
	}
}

func TestFailedFetchLeavesTreeUntouched(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	write(t, src, "a", "a1", 0o644)
	write(t, src, "b", "b1", 0o644)
	write(t, src, "c", "c1", 0o644)
	sync1(t, src, dst)
	before := snapshot(t, dst)

	write(t, src, "a", "a2!", 0o644)
	write(t, src, "b", "b2!", 0o644)
	os.Remove(filepath.Join(src, "c"))
	m, err := BuildManifest(context.Background(), src, "ws")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]Fetcher{
		"error": func(ctx context.Context, s string) (io.ReadCloser, error) {
			if s == sum("b2!") {
				return nil, errors.New("boom")
			}
			return OpenBlob(src, m, s)
		},
		"corrupt": func(ctx context.Context, s string) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("zzz")), nil
		},
		"short": func(ctx context.Context, s string) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("a")), nil
		},
		"oversized": func(ctx context.Context, s string) (io.ReadCloser, error) {
			return io.NopCloser(io.LimitReader(neverEnding('x'), 1<<30)), nil
		},
	}
	for name, f := range cases {
		if _, err := Apply(context.Background(), dst, m, f); err == nil {
			t.Fatalf("%s: no error", name)
		}
		if d := diff(before, snapshot(t, dst)); d != "" {
			t.Fatalf("%s: tree changed:\n%s", name, d)
		}
	}
	// And it recovers, still deleting c.
	if _, err := Apply(context.Background(), dst, m, fetcherFor(src, m, nil)); err != nil {
		t.Fatal(err)
	}
	if d := diff(snapshot(t, src), snapshot(t, dst)); d != "" {
		t.Fatal(d)
	}
}

type neverEnding byte

func (b neverEnding) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}

func TestApplyCancel(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	write(t, src, "a", "aaa", 0o644)
	m, _ := BuildManifest(context.Background(), src, "ws")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Apply(ctx, dst, m, fetcherFor(src, m, nil)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func git(t testing.TB, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "init.defaultBranch=main"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestBuildManifestGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	src := t.TempDir()
	git(t, src, "init", "-q")
	write(t, src, ".gitignore", "target/\n*.log\n", 0o644)
	write(t, src, "tracked.go", "package x", 0o644)
	write(t, src, "untracked.go", "package y", 0o644)
	write(t, src, "target/big.o", "ignored", 0o644)
	write(t, src, "debug.log", "ignored", 0o644)
	write(t, src, "deleted.go", "to be deleted", 0o644)
	write(t, src, "sub/dir/file", "f", 0o644)
	write(t, src, StateDir+"/wsync/state.json", "{}", 0o644)
	os.Symlink("tracked.go", filepath.Join(src, "ln"))
	git(t, src, "add", "tracked.go", "deleted.go", ".gitignore", "ln")
	git(t, src, "commit", "-q", "-m", "c")
	os.Remove(filepath.Join(src, "deleted.go"))

	m, err := BuildManifest(context.Background(), src, "ws1")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range m.Files {
		got = append(got, e.Path)
	}
	want := []string{".gitignore", "ln", "sub/dir/file", "tracked.go", "untracked.go"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v want %v", got, want)
	}
	if m.WorkspaceID != "ws1" {
		t.Fatal("workspace id not set")
	}

	// Applying must reproduce exactly the listed files.
	dst := t.TempDir()
	if _, err := Apply(context.Background(), dst, m, fetcherFor(src, m, nil)); err != nil {
		t.Fatal(err)
	}
	snap := snapshot(t, dst)
	if len(snap) != len(want) {
		t.Fatalf("dst has %v", snap)
	}
	// A manifest built from an applied tree must not list wsync's state.
	m2, err := BuildManifest(context.Background(), dst, "ws1")
	if err != nil {
		t.Fatal(err)
	}
	if len(m2.Files) != len(want) {
		t.Fatalf("manifest of applied tree: %+v", m2.Files)
	}
}

func TestBuildManifestWalkSkipsGitDir(t *testing.T) {
	src := t.TempDir()
	// Not a git tree, but with something named .git further down: it is
	// skipped at any depth, whatever it is.
	write(t, src, "a", "a", 0o644)
	write(t, src, "sub/.git/config", "not ours", 0o644)
	write(t, src, "sub/b", "b", 0o644)
	m, err := BuildManifest(context.Background(), src, "w")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Files) != 2 || m.Files[0].Path != "a" || m.Files[1].Path != "sub/b" {
		t.Fatalf("%+v", m.Files)
	}
	if _, err := BuildManifest(context.Background(), filepath.Join(src, "nope"), "w"); err == nil {
		t.Fatal("missing directory accepted")
	}
}

func TestHashCache(t *testing.T) {
	src := t.TempDir()
	write(t, src, "old", "old content", 0o644)
	write(t, src, "fresh", "fresh content", 0o644)
	past := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(src, "old"), past, past)
	m1, err := BuildManifest(context.Background(), src, "w")
	if err != nil {
		t.Fatal(err)
	}
	abs := filepath.Join(src, "old")
	fi, _ := os.Lstat(abs)
	if s, ok := cachedHash(abs, fi); !ok || s != sum("old content") {
		t.Fatal("settled file not cached")
	}
	// A file written moments ago could be rewritten within the same
	// timestamp, so its hash is not trusted yet.
	fresh := filepath.Join(src, "fresh")
	ffi, _ := os.Lstat(fresh)
	if _, ok := cachedHash(fresh, ffi); ok {
		t.Fatal("racily clean file was trusted")
	}
	// Same size and mtime, different content, is the documented blind spot
	// for settled files; a different mtime must be noticed.
	write(t, src, "old", "new content", 0o644)
	m2, err := BuildManifest(context.Background(), src, "w")
	if err != nil {
		t.Fatal(err)
	}
	if m1.Files[1].SHA256 == m2.Files[1].SHA256 {
		t.Fatal("change not noticed")
	}
}

func TestOpenBlob(t *testing.T) {
	src := t.TempDir()
	write(t, src, "a", "alpha", 0o644)
	write(t, src, "b", "bravo", 0o644)
	m, err := BuildManifest(context.Background(), src, "w")
	if err != nil {
		t.Fatal(err)
	}
	rc, err := OpenBlob(src, m, sum("alpha"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || string(b) != "alpha" {
		t.Fatalf("%q %v", b, err)
	}
	if _, err := OpenBlob(src, m, sum("nope")); !errors.Is(err, ErrNotInManifest) {
		t.Fatalf("err = %v", err)
	}
	if _, err := OpenBlob(src, m, ""); !errors.Is(err, ErrNotInManifest) {
		t.Fatalf("err = %v", err)
	}
	// Changed size: refused up front.
	write(t, src, "a", "alpha plus", 0o644)
	if _, err := OpenBlob(src, m, sum("alpha")); !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v", err)
	}
	// Same size, different content: the reader fails instead of ending.
	write(t, src, "b", "BRAVO", 0o644)
	rc, err = OpenBlob(src, m, sum("bravo"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(rc)
	rc.Close()
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v", err)
	}
	// A crafted manifest cannot read outside the tree.
	outside := t.TempDir()
	write(t, outside, "secret", "secret", 0o644)
	rel, _ := filepath.Rel(src, filepath.Join(outside, "secret"))
	evil := proto.Manifest{Files: []proto.ManifestEntry{
		{Path: filepath.ToSlash(rel), Mode: 0o644, Size: 6, SHA256: sum("secret")},
		{Path: filepath.ToSlash(filepath.Join(outside, "secret")), Mode: 0o644, Size: 6, SHA256: sum("secret")},
		{Path: "viaLink/secret", Mode: 0o644, Size: 6, SHA256: sum("secret")},
	}}
	if runtime.GOOS != "windows" {
		os.Symlink(outside, filepath.Join(src, "viaLink"))
	}
	if rc, err := OpenBlob(src, evil, sum("secret")); err == nil {
		rc.Close()
		t.Fatal("read outside the tree")
	}
	// The index survives being handed a different manifest in between.
	write(t, src, "a", "alpha", 0o644)
	if rc, err := OpenBlob(src, m, sum("alpha")); err != nil {
		t.Fatal(err)
	} else {
		rc.Close()
	}
}

// TestRandomMutations is the property test: whatever sequence of edits the
// source tree goes through, applying its manifest makes the destination
// equal to it, plus exactly the foreign files the destination already had.
func TestRandomMutations(t *testing.T) {
	seeds := []int64{1, 2, 3, 4, 5, 6}
	if testing.Short() {
		seeds = seeds[:2]
	}
	for _, seed := range seeds {
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewSource(seed))
			src, dst := t.TempDir(), t.TempDir()
			useGit := seed%2 == 0
			if useGit {
				if _, err := exec.LookPath("git"); err != nil {
					t.Skip("git not installed")
				}
				git(t, src, "init", "-q")
				write(t, src, ".gitignore", "*.ignored\n", 0o644)
			}
			foreign := map[string]string{}
			names := []string{"a", "b", "c", "dir", "dir2", "x.go", "y.rs", "Makefile", "sub", "deep"}
			randPath := func() string {
				n := 1 + rng.Intn(3)
				parts := make([]string, n)
				for i := range parts {
					parts[i] = names[rng.Intn(len(names))]
				}
				return strings.Join(parts, "/")
			}
			contents := []string{"", "one", "two", strings.Repeat("large", 5000), "same", "same"}
			for round := 0; round < 25; round++ {
				for range 1 + rng.Intn(12) {
					p := randPath()
					full := filepath.Join(src, filepath.FromSlash(p))
					switch rng.Intn(10) {
					case 0, 1, 2, 3: // write a file, replacing whatever is there
						if !clearFor(src, p) {
							continue
						}
						os.RemoveAll(full)
						c := contents[rng.Intn(len(contents))] + fmt.Sprint(rng.Intn(4))
						mode := []fs.FileMode{0o644, 0o755, 0o600}[rng.Intn(3)]
						write(t, src, p, c, mode)
					case 4, 5: // delete
						os.RemoveAll(full)
					case 6: // symlink, possibly dangling, always inside
						if !clearFor(src, p) || runtime.GOOS == "windows" {
							continue
						}
						os.RemoveAll(full)
						os.MkdirAll(filepath.Dir(full), 0o755)
						os.Symlink(names[rng.Intn(len(names))], full)
					case 7: // chmod
						if fi, err := os.Lstat(full); err == nil && fi.Mode().IsRegular() {
							os.Chmod(full, []fs.FileMode{0o644, 0o755}[rng.Intn(2)])
						}
					case 8: // rename
						q := randPath()
						if !clearFor(src, q) {
							continue
						}
						if _, err := os.Lstat(full); err == nil {
							to := filepath.Join(src, filepath.FromSlash(q))
							os.RemoveAll(to)
							os.MkdirAll(filepath.Dir(to), 0o755)
							os.Rename(full, to)
						}
					case 9: // an ignored file in a git tree must not travel
						if useGit {
							write(t, src, "junk"+fmt.Sprint(rng.Intn(3))+".ignored", "junk", 0o644)
						}
					}
				}
				if useGit && rng.Intn(3) == 0 {
					git(t, src, "add", "-A")
					if rng.Intn(2) == 0 {
						git(t, src, "commit", "-q", "--allow-empty", "-m", "c")
					}
				}
				// The node side builds things between syncs.
				if rng.Intn(2) == 0 {
					p := "build-out/" + fmt.Sprint(rng.Intn(5)) + ".o"
					write(t, dst, p, "obj", 0o644)
					foreign[p] = "644 obj"
				}

				m, err := BuildManifest(context.Background(), src, "ws")
				if err != nil {
					t.Fatal(err)
				}
				st, err := Apply(context.Background(), dst, m, fetcherFor(src, m, nil))
				if err != nil {
					t.Fatalf("round %d: %v", round, err)
				}
				want := snapshot(t, src)
				for k := range want {
					if strings.HasSuffix(k, ".ignored") {
						delete(want, k)
					}
				}
				for k, v := range foreign {
					want[k] = v
				}
				if d := diff(want, snapshot(t, dst)); d != "" {
					t.Fatalf("round %d (stats %+v):\n%s", round, st, d)
				}
				// Idempotent: applying again changes nothing.
				st2, err := Apply(context.Background(), dst, m, func(context.Context, string) (io.ReadCloser, error) {
					return nil, errors.New("second apply must not fetch")
				})
				if err != nil || st2.Unchanged != len(m.Files) || st2.Deleted != 0 {
					t.Fatalf("round %d: second apply: %v %+v", round, err, st2)
				}
			}
		})
	}
}

// clearFor removes files that sit where p needs a directory and reports
// whether p can be created (false when p is the foreign build-out area).
func clearFor(root, p string) bool {
	parts := strings.Split(p, "/")
	for i := 1; i < len(parts); i++ {
		parent := filepath.Join(root, filepath.Join(parts[:i]...))
		if fi, err := os.Lstat(parent); err == nil && !fi.IsDir() {
			os.Remove(parent)
		}
	}
	return true
}

func TestLargeTreeSecondRunIsFast(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	payload := bytes.Repeat([]byte("0123456789abcdef"), 4096) // 64 KiB
	for i := range 400 {
		p := filepath.Join(src, fmt.Sprintf("d%02d/f%03d", i%20, i))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, append(payload, byte(i), byte(i>>8)), 0o644)
		old := time.Now().Add(-time.Hour)
		os.Chtimes(p, old, old)
	}
	_, st, fetched := sync1(t, src, dst)
	if fetched != 400 || st.Downloaded != 400 {
		t.Fatalf("%+v", st)
	}
	start := time.Now()
	_, st, fetched = sync1(t, src, dst)
	if fetched != 0 || st.Unchanged != 400 {
		t.Fatalf("%+v", st)
	}
	t.Logf("no-op manifest+apply of 400 files (26 MiB): %v", time.Since(start))
}
