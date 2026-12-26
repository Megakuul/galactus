package wsync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/proto"
)

// trustedGit runs git in a repository the test itself created, with no
// configuration but the repository's own, so that the developer's global
// ignore file cannot change what the oracle says.
func trustedGit(t testing.TB, dir string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t",
		"-c", "init.defaultBranch=main", "-c", "core.excludesFile=", "-c", "core.fsmonitor=false"}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "LC_ALL=C"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, stderr.String())
	}
	return out
}

func needGit(t testing.TB) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed; it is the oracle of this test")
	}
}

func manifestPaths(t testing.TB, dir string) []string {
	t.Helper()
	m, err := BuildManifest(context.Background(), dir, "ws")
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	paths := []string{}
	for _, f := range m.Files {
		paths = append(paths, f.Path)
	}
	return paths
}

// gitListing is what the old implementation asked git for, reduced to the
// paths that exist in the working tree.
func gitListing(t testing.TB, dir string) []string {
	t.Helper()
	seen := map[string]bool{}
	out := []string{}
	for _, p := range strings.Split(string(trustedGit(t, dir, "ls-files", "-co", "--exclude-standard", "-z")), "\x00") {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(p))); err != nil {
			continue // in the index, deleted from the tree
		}
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// Names are few and similar on purpose: random patterns over a large
// alphabet would almost never match anything.
var oracleNames = []string{"a", "b", "c", "ab", "abc", "a.c", "a.o", "b.o", "foo", "bar", "build", "out",
	"x y", "Foo", "a[b]", "é", "#h", "!n", "t ", "-", "a*", "b?", "1", "a1", ".hid", "a\\b", "w\tx"}

var oraclePieces = []string{"*", "**", "?", "*.o", "*.c", "a*", "*b*", "*b", "[ab]", "[!a]", "[^b]c", "[a-c]",
	"[[:alpha:]]", "[[:digit:]]*", "[[:upper:]]oo", "[[:punct:]]*", "[[:space:]]", "[[:nope:]]", "\\*", "\\?", "f?o", "**b",
	"a**", "[]a]", "[a-]", "[", "a[", "\\", "a\\*", "[a\\]b]", "[a-c]*[!o]", "?*", "*?", "***", ".*", "[[:alpha:]", "[b-a]",
	"*a*b*c*", "a.[co]", "[\\a]", "[!]", "[!]a]", "x*y", "t\\ "}

func oraclePattern(r *rand.Rand, existing []string) string {
	var p string
	switch {
	case len(existing) > 0 && r.Intn(3) == 0:
		// A real path, sometimes with one component turned into a wildcard.
		parts := strings.Split(existing[r.Intn(len(existing))], "/")
		if r.Intn(2) == 0 {
			parts = parts[r.Intn(len(parts)):]
		}
		if r.Intn(2) == 0 {
			parts[r.Intn(len(parts))] = oraclePieces[r.Intn(len(oraclePieces))]
		}
		p = strings.Join(parts, "/")
	default:
		n := 1
		if r.Intn(3) == 0 {
			n += r.Intn(3)
		}
		var parts []string
		for range n {
			if r.Intn(2) == 0 {
				parts = append(parts, oracleNames[r.Intn(len(oracleNames))])
			} else {
				parts = append(parts, oraclePieces[r.Intn(len(oraclePieces))])
			}
		}
		p = strings.Join(parts, "/")
	}
	if r.Intn(4) == 0 {
		p = "/" + p
	}
	if r.Intn(4) == 0 {
		p += "/"
	}
	if r.Intn(5) == 0 {
		p = "!" + p
	}
	switch r.Intn(12) {
	case 0:
		p += "  "
	case 1:
		p += "\\ "
	case 2:
		p += "\t"
	}
	return p
}

func oracleIgnoreFile(r *rand.Rand, existing []string) string {
	var lines []string
	for range 1 + r.Intn(6) {
		switch r.Intn(16) {
		case 0:
			lines = append(lines, []string{"", "# comment", "   ", "!", "/", "//", "\\#h", "\\!n", "#h", "!!n", "**", "/**", "**/", "*/", "!*/"}[r.Intn(15)])
		default:
			lines = append(lines, oraclePattern(r, existing))
		}
	}
	sep := "\n"
	if r.Intn(10) == 0 {
		sep = "\r\n"
	}
	s := strings.Join(lines, sep)
	if r.Intn(4) != 0 {
		s += sep
	}
	if r.Intn(20) == 0 {
		s = "\xef\xbb\xbf" + s
	}
	return s
}

// TestIgnoreMatchesGit is the property test for the ignore rules: on random
// trees with random .gitignore files, random info/exclude and a random set
// of tracked files (some of them ignored, in both hash formats and index
// versions), BuildManifest lists exactly what `git ls-files -co
// --exclude-standard` lists in a clean repository the test created itself.
func TestIgnoreMatchesGit(t *testing.T) {
	needGit(t)
	if runtime.GOOS == "windows" {
		t.Skip("the generated file names are not valid on windows")
	}
	trees := 150
	if s := os.Getenv("GALACTUS_WSYNC_ORACLE_TREES"); s != "" {
		trees, _ = strconv.Atoi(s)
	}
	seed := int64(1)
	if s := os.Getenv("GALACTUS_WSYNC_ORACLE_SEED"); s != "" {
		seed, _ = strconv.ParseInt(s, 10, 64)
	}
	repos := map[string]string{"sha1": t.TempDir(), "sha256": t.TempDir()}
	for format, dir := range repos {
		trustedGit(t, dir, "init", "-q", "--object-format="+format)
	}
	// What the trees exercised, so that a generator that stopped producing
	// ignored files would not leave a test that passes by listing everything.
	var listed, ignored, keptByIndex int
	for i := range trees {
		r := rand.New(rand.NewSource(seed + int64(i)))
		format := []string{"sha1", "sha256"}[i%2]
		dir := repos[format]
		// Same repository, new tree: everything but .git goes.
		ents, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			if e.Name() != ".git" {
				if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
					t.Fatal(err)
				}
			}
		}
		os.Remove(filepath.Join(dir, ".git/index"))
		os.Remove(filepath.Join(dir, ".git/info/exclude"))

		var dirs = []string{""}
		for range r.Intn(8) {
			parent := dirs[r.Intn(len(dirs))]
			if strings.Count(parent, "/") >= 3 {
				continue
			}
			d := filepath.ToSlash(filepath.Join(parent, oracleNames[r.Intn(len(oracleNames))]))
			if fi, err := os.Lstat(filepath.Join(dir, d)); err == nil && !fi.IsDir() {
				continue
			}
			if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
				t.Fatal(err)
			}
			dirs = append(dirs, d)
		}
		var files, all []string
		all = append(all, dirs[1:]...)
		for range 5 + r.Intn(30) {
			p := filepath.ToSlash(filepath.Join(dirs[r.Intn(len(dirs))], oracleNames[r.Intn(len(oracleNames))]))
			abs := filepath.Join(dir, p)
			if _, err := os.Lstat(abs); err == nil {
				continue
			}
			switch r.Intn(12) {
			case 0:
				// To a file, to a directory, to nothing, out of the tree.
				target := []string{"a", "..", "nowhere", "/etc", "."}[r.Intn(5)]
				if err := os.Symlink(target, abs); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.WriteFile(abs, []byte(p), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			files = append(files, p)
			all = append(all, p)
		}
		// Some files are tracked before any ignore file exists, some of
		// those are then deleted from the tree.
		var deleted []string
		if r.Intn(3) != 0 {
			var tracked []string
			for _, p := range files {
				if r.Intn(3) == 0 {
					tracked = append(tracked, p)
				}
			}
			if len(tracked) > 0 {
				trustedGit(t, dir, append([]string{"add", "-f", "--"}, tracked...)...)
				if r.Intn(3) == 0 {
					trustedGit(t, dir, "update-index", "--index-version", "4")
				}
				if r.Intn(4) == 0 {
					p := tracked[r.Intn(len(tracked))]
					trustedGit(t, dir, "update-index", "--skip-worktree", "--", p) // extended flags: index version 3
				}
				if r.Intn(4) == 0 {
					p := tracked[r.Intn(len(tracked))]
					os.Remove(filepath.Join(dir, p))
					deleted = append(deleted, p)
				}
			}
		}
		ignores := map[string]string{}
		for _, d := range dirs {
			if d != "" && r.Intn(3) != 0 {
				continue
			}
			p := filepath.ToSlash(filepath.Join(d, ".gitignore"))
			var local []string
			for _, a := range all {
				if d == "" {
					local = append(local, a)
				} else if strings.HasPrefix(a, d+"/") {
					local = append(local, a[len(d)+1:])
				}
			}
			ignores[p] = oracleIgnoreFile(r, local)
		}
		if r.Intn(4) == 0 {
			ignores[".git/info/exclude"] = oracleIgnoreFile(r, all)
		}
		for p, c := range ignores {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, p), []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		want := gitListing(t, dir)
		got := manifestPaths(t, dir)
		if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
			var b strings.Builder
			fmt.Fprintf(&b, "tree %d (seed %d, %s) differs from git\n", i, seed+int64(i), format)
			wantSet, gotSet := map[string]bool{}, map[string]bool{}
			for _, p := range want {
				wantSet[p] = true
			}
			for _, p := range got {
				gotSet[p] = true
				if !wantSet[p] {
					fmt.Fprintf(&b, "  listed, but git ignores it: %q\n", p)
				}
			}
			for _, p := range want {
				if !gotSet[p] {
					fmt.Fprintf(&b, "  not listed, but git lists it: %q\n", p)
				}
			}
			for p, c := range ignores {
				fmt.Fprintf(&b, "  %s: %q\n", p, c)
			}
			fmt.Fprintf(&b, "  tree: %q\n  index: %q (deleted %q)\n", all, strings.Split(string(trustedGit(t, dir, "ls-files", "-c", "-z")), "\x00"), deleted)
			t.Fatal(b.String())
		}
		listed += len(got)
		inGot := map[string]bool{}
		for _, p := range got {
			inGot[p] = true
		}
		for _, p := range files {
			if _, err := os.Lstat(filepath.Join(dir, p)); err == nil && !inGot[p] {
				ignored++
			}
		}
		if _, err := os.Stat(filepath.Join(dir, ".git/index")); err == nil {
			for _, p := range strings.Split(string(trustedGit(t, dir, "ls-files", "-ci", "--exclude-standard", "-z")), "\x00") {
				if _, err := os.Lstat(filepath.Join(dir, p)); p != "" && err == nil {
					keptByIndex++
				}
			}
		}
	}
	t.Logf("%d trees: %d paths listed, %d ignored, %d of the listed ones ignored but tracked", trees, listed, ignored, keptByIndex)
	if trees >= 100 && (ignored < trees || keptByIndex < trees/20 || listed < trees) {
		t.Fatal("the generated trees no longer exercise the ignore rules")
	}
}

// TestIgnoreRules pins the rules a reader of gitignore(5) expects, each also
// checked against git, so a failure names the rule instead of a seed.
func TestIgnoreRules(t *testing.T) {
	needGit(t)
	cases := []struct {
		name   string
		ignore map[string]string // ignore file -> content
		files  []string
		want   []string // besides the ignore files themselves
	}{
		{"basename anywhere", map[string]string{".gitignore": "*.log\nnode_modules\n"},
			[]string{"a.log", "d/b.log", "d/c.txt", "node_modules/x/y.js", "d/node_modules/z"}, []string{"d/c.txt"}},
		{"leading slash anchors", map[string]string{".gitignore": "/build\n"},
			[]string{"build/a", "src/build/a"}, []string{"src/build/a"}},
		{"middle slash anchors", map[string]string{".gitignore": "doc/*.txt\n"},
			[]string{"doc/a.txt", "doc/sub/b.txt", "x/doc/c.txt"}, []string{"doc/sub/b.txt", "x/doc/c.txt"}},
		{"trailing slash is directories only", map[string]string{".gitignore": "out/\n"},
			[]string{"out/a", "src/out", "x/out/b"}, []string{"src/out"}},
		{"negation", map[string]string{".gitignore": "*.o\n!keep.o\n"},
			[]string{"a.o", "keep.o", "d/keep.o"}, []string{"d/keep.o", "keep.o"}},
		{"cannot re-include below an ignored directory", map[string]string{".gitignore": "dist/\n!dist/keep\n"},
			[]string{"dist/keep", "dist/x"}, nil},
		{"re-include with directory wildcard", map[string]string{".gitignore": "dist/*\n!dist/keep\n"},
			[]string{"dist/keep", "dist/x"}, []string{"dist/keep"}},
		{"double star prefix", map[string]string{".gitignore": "**/tmp\n"},
			[]string{"tmp/a", "x/tmp/b", "x/y/tmp", "x/tmpl"}, []string{"x/tmpl"}},
		{"double star suffix", map[string]string{".gitignore": "gen/**\n"},
			[]string{"gen/a", "gen/b/c", "x/gen/d"}, []string{"x/gen/d"}},
		{"double star middle", map[string]string{".gitignore": "a/**/z\n"},
			[]string{"a/z", "a/b/z", "a/b/c/z", "b/a/z", "a/zz"}, []string{"a/zz", "b/a/z"}},
		{"nested file wins over parent", map[string]string{".gitignore": "*.gen\n", "keep/.gitignore": "!*.gen\n"},
			[]string{"a.gen", "keep/b.gen", "other/c.gen"}, []string{"keep/b.gen"}},
		{"nested file is relative to its directory", map[string]string{"sub/.gitignore": "/x\ny/z\n"},
			[]string{"x", "sub/x", "sub/d/x", "y/z", "sub/y/z"}, []string{"sub/d/x", "x", "y/z"}},
		{"escapes and trailing spaces", map[string]string{".gitignore": "\\#lit\n\\!bang\ntrail  \nkept\\ \n"},
			[]string{"#lit", "!bang", "trail", "kept ", "kept"}, []string{"kept"}},
		{"character classes", map[string]string{".gitignore": "[ab].txt\n[!x]y\nv[0-9]\n"},
			[]string{"a.txt", "c.txt", "ay", "xy", "v1", "vv"}, []string{"c.txt", "vv", "xy"}},
		{"info/exclude has the lowest precedence", map[string]string{".git/info/exclude": "/AGENTS.md\n*.tmp\n", ".gitignore": "!keep.tmp\n"},
			[]string{"AGENTS.md", "sub/AGENTS.md", "a.tmp", "keep.tmp"}, []string{"keep.tmp", "sub/AGENTS.md"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			trustedGit(t, dir, "init", "-q")
			want := append([]string{}, c.want...)
			for _, f := range c.files {
				write(t, dir, f, f, 0o644)
			}
			for p, content := range c.ignore {
				write(t, dir, p, content, 0o644)
				if !strings.HasPrefix(p, ".git/") {
					want = append(want, p)
				}
			}
			sort.Strings(want)
			got := manifestPaths(t, dir)
			if oracle := gitListing(t, dir); strings.Join(oracle, "\n") != strings.Join(want, "\n") {
				t.Fatalf("the test's expectation is wrong: git lists %q, the test expects %q", oracle, want)
			}
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Fatalf("got %q\nwant %q", got, want)
			}
		})
	}
}

// A committed file that an ignore pattern matches is part of the project and
// has to reach the node; an ignored directory is still not searched for
// anything else.
func TestTrackedButIgnoredIsListed(t *testing.T) {
	needGit(t)
	for _, variant := range []string{"v2", "v4", "sha256", "split"} {
		t.Run(variant, func(t *testing.T) {
			dir := t.TempDir()
			if variant == "sha256" {
				trustedGit(t, dir, "init", "-q", "--object-format=sha256")
			} else {
				trustedGit(t, dir, "init", "-q")
			}
			write(t, dir, ".gitignore", "dist/\n*.log\n", 0o644)
			write(t, dir, "dist/action.js", "committed", 0o644)
			write(t, dir, "dist/deep/also.js", "committed", 0o644)
			write(t, dir, "dist/scratch.js", "not committed", 0o644)
			write(t, dir, "fixtures/sample.log", "committed", 0o644)
			write(t, dir, "debug.log", "not committed", 0o644)
			write(t, dir, "main.go", "package main", 0o644)
			trustedGit(t, dir, "add", "-f", "dist/action.js", "dist/deep/also.js", "fixtures/sample.log", "main.go", ".gitignore")
			trustedGit(t, dir, "commit", "-q", "-m", "c")
			switch variant {
			case "v4":
				trustedGit(t, dir, "update-index", "--index-version", "4")
			case "split":
				trustedGit(t, dir, "update-index", "--split-index")
			}
			got := manifestPaths(t, dir)
			want := gitListing(t, dir)
			if variant == "split" {
				// A split index is not read (its entries are in a second
				// file); the documented fallback is the ignore rules alone.
				want = []string{".gitignore", "main.go"}
			}
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Fatalf("got %q\nwant %q", got, want)
			}
		})
	}
}

func TestParseGitIndexAgainstGit(t *testing.T) {
	needGit(t)
	for _, format := range []string{"sha1", "sha256"} {
		for _, version := range []string{"2", "3", "4"} {
			t.Run(format+"/v"+version, func(t *testing.T) {
				dir := t.TempDir()
				trustedGit(t, dir, "init", "-q", "--object-format="+format)
				long := strings.Repeat("long-directory-name/", 220) + "f" // over the 4095 bytes the flags can hold
				var files []string
				for _, p := range []string{"a.b", "a/b", "a/c/d", "ab", "z", "é/ü", "sp ace/x"} {
					write(t, dir, p, p, 0o644)
					files = append(files, p)
				}
				trustedGit(t, dir, "add", "-A")
				// Too long for the file system, so it goes into the index only.
				blob := strings.TrimSpace(string(trustedGit(t, dir, "hash-object", "-w", "z")))
				trustedGit(t, dir, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+long)
				files = append(files, long)
				if version == "3" {
					// Extended flags exist from version 3 on; git writes
					// version 3 exactly when an entry has one.
					write(t, dir, "intent", "x", 0o644)
					trustedGit(t, dir, "add", "-N", "intent")
					files = append(files, "intent")
				} else {
					trustedGit(t, dir, "update-index", "--index-version", version)
				}
				b, err := os.ReadFile(filepath.Join(dir, ".git/index"))
				if err != nil {
					t.Fatal(err)
				}
				if v := b[7]; string(rune('0'+v)) != version {
					t.Fatalf("git wrote index version %d, the case wants %s", v, version)
				}
				got, ok := parseGitIndex(b)
				if !ok {
					t.Fatal("index not understood")
				}
				sort.Strings(files)
				sort.Strings(got)
				if strings.Join(got, "\n") != strings.Join(files, "\n") {
					t.Fatalf("got %d paths, want %d", len(got), len(files))
				}
				// Damage must be noticed, never guessed around.
				for _, cut := range []int{1, 7, 20, 33, len(b) / 2} {
					if _, ok := parseGitIndex(b[:len(b)-cut]); ok {
						t.Fatalf("index truncated by %d bytes accepted", cut)
					}
				}
			})
		}
	}
	for _, junk := range [][]byte{nil, []byte("DIRC"), bytes.Repeat([]byte{0xff}, 4096),
		append([]byte("DIRC\x00\x00\x00\x02\xff\xff\xff\xff"), make([]byte, 64)...)} {
		if _, ok := parseGitIndex(junk); ok {
			t.Fatalf("junk accepted as an index: %q", junk[:min(len(junk), 16)])
		}
	}
}

func FuzzParseGitIndex(f *testing.F) {
	f.Add([]byte("DIRC\x00\x00\x00\x02\x00\x00\x00\x00" + strings.Repeat("\x00", 20)))
	f.Add([]byte("DIRC\x00\x00\x00\x04\x00\x00\x00\x01" + strings.Repeat("\x00", 62) + "\x00a\x00" + strings.Repeat("\x00", 20)))
	f.Fuzz(func(t *testing.T, b []byte) {
		paths, ok := parseGitIndex(b)
		if !ok && paths != nil {
			t.Fatal("paths returned for a rejected index")
		}
	})
}

// The matcher must terminate on anything, within its budget.
func FuzzIgnoreMatch(f *testing.F) {
	f.Add("*.o\n!a/**/b\n[[:alpha:]]x/\n", "a/b/c.o")
	f.Add("**/**/**\n*a*a*a*a*b\n[!]-a]\\\n", "aaaaaaaaaaaaaaaaaaaa")
	f.Fuzz(func(t *testing.T, ignore, rel string) {
		if rel == "" || strings.ContainsRune(rel, 0) || strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") || strings.Contains(rel, "//") {
			return
		}
		m := matcher{steps: 1 << 20}
		lists := []ignoreList{{pats: parseIgnore([]byte(ignore))}}
		m.excluded(lists, rel, rel[strings.LastIndexByte(rel, '/')+1:], false)
		m.excluded(lists, rel, rel[strings.LastIndexByte(rel, '/')+1:], true)
	})
}

func TestManifestNeverFollowsSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs symlinks")
	}
	src, outside := t.TempDir(), t.TempDir()
	write(t, outside, "secret", "host secret", 0o644)
	write(t, outside, "dir/inner", "host secret", 0o644)
	write(t, src, "real/file", "in tree", 0o644)
	write(t, src, "sub/.git/config", "[core]", 0o644)
	write(t, src, "sub/.git/hooks/pre-commit", "#!/bin/sh", 0o755)
	write(t, src, "sub/kept", "k", 0o644)
	write(t, src, "gitfile/.git", "gitdir: ../real", 0o644)
	write(t, src, "gitfile/kept", "k", 0o644)
	for link, target := range map[string]string{
		"to-secret":   filepath.Join(outside, "secret"),
		"to-dir":      filepath.Join(outside, "dir"),
		"to-real":     "real",
		"up":          "..",
		"loop":        "loop",
		"real/.git":   filepath.Join(outside, "dir"),
		"sub/to-root": "/",
		".gitignore":  filepath.Join(outside, "secret"), // not read: a symlinked ignore file has no patterns
	} {
		if err := os.Symlink(target, filepath.Join(src, link)); err != nil {
			t.Fatal(err)
		}
	}
	m, err := BuildManifest(context.Background(), src, "w")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]proto.ManifestEntry{}
	for _, e := range m.Files {
		got[e.Path] = e
	}
	want := map[string]string{ // path -> link target, "" for a file
		".gitignore": filepath.Join(outside, "secret"), "to-secret": filepath.Join(outside, "secret"),
		"to-dir": filepath.Join(outside, "dir"), "to-real": "real", "up": "..", "loop": "loop",
		"sub/to-root": "/", "real/file": "", "sub/kept": "", "gitfile/kept": "",
	}
	for p, link := range want {
		e, ok := got[p]
		if !ok {
			t.Errorf("%s missing", p)
			continue
		}
		if e.Link != link || (link != "") != (e.Mode&typeMask == ModeSymlink) || (link != "" && e.SHA256 != "") {
			t.Errorf("%s: %+v, want link %q", p, e, link)
		}
		delete(got, p)
	}
	for p := range got {
		t.Errorf("listed but must not be: %s", p)
	}
	for _, e := range m.Files {
		if e.SHA256 == sum("host secret") {
			t.Errorf("%s carries content from outside the tree", e.Path)
		}
	}
}

// The tree changes between listing and opening: a directory becomes a
// symlink to another directory, inside or outside the tree. Neither read may
// go through the link, although the file "at that path" still exists.
func TestOpenBlobRefusesSwappedParents(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs symlinks")
	}
	for _, where := range []string{"inside", "outside"} {
		t.Run(where, func(t *testing.T) {
			src, outside := t.TempDir(), t.TempDir()
			write(t, src, "d/sub/f", "content", 0o644)
			write(t, src, "elsewhere/sub/f", "content", 0o644)
			write(t, outside, "sub/f", "content", 0o644)
			only := proto.Manifest{Files: []proto.ManifestEntry{{Path: "d/sub/f", Mode: 0o644, Size: 7, SHA256: sum("content")}}}
			if rc, err := OpenBlob(src, only, sum("content")); err != nil {
				t.Fatal(err)
			} else {
				rc.Close()
			}
			if err := os.Rename(filepath.Join(src, "d"), filepath.Join(src, "d.real")); err != nil {
				t.Fatal(err)
			}
			target := "elsewhere"
			if where == "outside" {
				target = outside
			}
			if err := os.Symlink(target, filepath.Join(src, "d")); err != nil {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(filepath.Join(src, "d/sub/f")); err != nil || string(b) != "content" {
				t.Fatalf("the swapped path should still resolve for a naive reader: %v", err)
			}
			if rc, err := OpenBlob(src, only, sum("content")); !errors.Is(err, ErrChanged) {
				if rc != nil {
					rc.Close()
				}
				t.Fatalf("read through a symlinked parent: err = %v", err)
			}
			// The same for a symlink in the last place.
			write(t, src, "plain", "content", 0o644)
			os.Remove(filepath.Join(src, "plain"))
			if err := os.Symlink("elsewhere/sub/f", filepath.Join(src, "plain")); err != nil {
				t.Fatal(err)
			}
			last := proto.Manifest{Files: []proto.ManifestEntry{{Path: "plain", Mode: 0o644, Size: 7, SHA256: sum("content")}}}
			if rc, err := OpenBlob(src, last, sum("content")); !errors.Is(err, ErrChanged) {
				if rc != nil {
					rc.Close()
				}
				t.Fatalf("read through a symlink: err = %v", err)
			}
			// BuildManifest lists the links and nothing behind them.
			for _, p := range manifestPaths(t, src) {
				if strings.HasPrefix(p, "d/") {
					t.Fatalf("descended into a symlinked directory: %s", p)
				}
			}
		})
	}
}

// A file that grows after the manifest was built is refused up front, and a
// reader that is already open delivers the promised bytes and stops.
func TestBlobReadIsBoundedBySize(t *testing.T) {
	src := t.TempDir()
	write(t, src, "log", "0123456789", 0o644)
	m, err := BuildManifest(context.Background(), src, "w")
	if err != nil {
		t.Fatal(err)
	}
	rc, err := OpenBlob(src, m, sum("0123456789"))
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	f, err := os.OpenFile(filepath.Join(src, "log"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(strings.Repeat("more", 1<<16))
	f.Close()
	b, err := io.ReadAll(rc)
	if err != nil || string(b) != "0123456789" {
		t.Fatalf("read %d bytes, err %v", len(b), err)
	}
	if rc2, err := OpenBlob(src, m, sum("0123456789")); !errors.Is(err, ErrChanged) {
		if rc2 != nil {
			rc2.Close()
		}
		t.Fatalf("grown file served: %v", err)
	}
	// Shrunk while open: ErrChanged, not a short blob.
	write(t, src, "log", "0123456789", 0o644)
	rc3, err := OpenBlob(src, m, sum("0123456789"))
	if err != nil {
		t.Fatal(err)
	}
	defer rc3.Close()
	if err := os.Truncate(filepath.Join(src, "log"), 4); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(rc3); !errors.Is(err, ErrChanged) {
		t.Fatalf("short file: err = %v", err)
	}
}

// endless is a file that never ends, however far it is read.
type endless struct{ read int64 }

func (e *endless) Read(p []byte) (int, error) {
	e.read += int64(len(p))
	return len(p), nil
}

func TestHashStopsAtTheSizeSeen(t *testing.T) {
	src := &endless{}
	_, n, err := hashUpTo(context.Background(), src, 1000, make([]byte, 64))
	if err != nil || n != 1000 || src.read != 1000 {
		t.Fatalf("hashed %d, read %d, err %v", n, src.read, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := hashUpTo(ctx, &endless{}, 1<<40, make([]byte, 64)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestTreeLimits(t *testing.T) {
	small := defaultLimits
	build := func(dir string, change func(*treeLimits)) error {
		lim := small
		change(&lim)
		_, err := buildManifest(context.Background(), dir, "w", lim)
		return err
	}
	src := t.TempDir()
	for i := range 20 {
		write(t, src, fmt.Sprintf("d/f%02d", i), "0123456789", 0o644)
	}
	write(t, src, "a/b/c/d/e/f", "deep", 0o644)
	write(t, src, ".gitignore", "ignored-*\n", 0o644)
	write(t, src, "ignored-1", "x", 0o644)
	if err := build(src, func(*treeLimits) {}); err != nil {
		t.Fatalf("within limits: %v", err)
	}
	for name, change := range map[string]func(*treeLimits){
		"entries":     func(l *treeLimits) { l.entries = 21 },
		"encoded":     func(l *treeLimits) { l.encoded = 22 * entryOverhead },
		"content":     func(l *treeLimits) { l.content = 200 },
		"scanned":     func(l *treeLimits) { l.scanned = 25 },
		"depth":       func(l *treeLimits) { l.depth = 4 },
		"ignoreFile":  func(l *treeLimits) { l.ignoreFile = 5 },
		"ignoreTotal": func(l *treeLimits) { l.ignoreFile, l.ignoreTotal = 100, 5 },
		"matchSteps":  func(l *treeLimits) { l.matchSteps = 10 },
	} {
		err := build(src, change)
		if !errors.Is(err, ErrTreeTooLarge) {
			t.Errorf("%s: err = %v, want ErrTreeTooLarge", name, err)
		} else if len(err.Error()) < len(ErrTreeTooLarge.Error())+10 {
			t.Errorf("%s: the error does not say which limit: %v", name, err)
		}
	}
	// Exactly at the limits is fine.
	if err := build(src, func(l *treeLimits) { l.entries, l.depth, l.content = 22, 5, 215 }); err != nil {
		t.Fatalf("at the limits: %v", err)
	}
	// An oversized index is not an error: the index is an optimisation of
	// correctness for committed-but-ignored files, not a requirement.
	write(t, src, ".git/index", strings.Repeat("x", 100), 0o644)
	if err := build(src, func(l *treeLimits) { l.index = 10 }); err != nil {
		t.Fatalf("oversized index: %v", err)
	}
}

// Matching costs files times patterns, and the agent writes both. A tree
// built to make that product huge must end in the budget error, not in a
// control plane that stops answering.
func TestIgnorePatternBombIsBounded(t *testing.T) {
	src := t.TempDir()
	var ignore strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&ignore, "**/*a*a*a*%d*/**/b\n", i)
	}
	write(t, src, ".gitignore", ignore.String(), 0o644)
	for i := range 200 {
		write(t, src, fmt.Sprintf("aaaa/aaaa/aaaa/%s%d", strings.Repeat("a", 200), i), "x", 0o644)
	}
	lim := defaultLimits
	lim.matchSteps = 5_000_000
	_, err := buildManifest(context.Background(), src, "w", lim)
	if !errors.Is(err, ErrTreeTooLarge) {
		t.Fatalf("err = %v", err)
	}
	// The same tree fits the default budget, so the budget is not what
	// ordinary large ignore files run into.
	if _, err := BuildManifest(context.Background(), src, "w"); err != nil {
		t.Fatal(err)
	}
}

func TestBuildManifestCancel(t *testing.T) {
	src := t.TempDir()
	for i := range 50 {
		write(t, src, fmt.Sprintf("f%d", i), "x", 0o644)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := BuildManifest(ctx, src, "w"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

// Git leaves a cargo directory alone, and a job gets all of it.
func TestCargo(t *testing.T) {
	needGit(t)
	dir := t.TempDir()
	trustedGit(t, dir, "init", "-q")
	for name, text := range map[string]string{
		".gitignore": "*.glb\n.galactus-*\n", "a.glb": "x", CargoDir + "1/.gitignore": "*\n", CargoDir + "1/original.glb": "x", CargoDir + "1/sub/b.glb": "x",
		"sub/" + CargoDir + "1/c.glb": "x", "sub/" + CargoDir + "1/.gitignore": "*\n",
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{CargoDir + "1/.gitignore", CargoDir + "1/original.glb", CargoDir + "1/sub/b.glb", ".gitignore"}
	sort.Strings(want)
	if got := manifestPaths(t, dir); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("manifest %q, want %q", got, want)
	}
	trustedGit(t, dir, "add", "-A")
	if got := strings.TrimSpace(string(trustedGit(t, dir, "ls-files"))); got != ".gitignore" {
		t.Errorf("git took %q", got)
	}
}
