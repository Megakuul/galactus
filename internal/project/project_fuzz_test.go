package project

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

var slugRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func FuzzSlugify(f *testing.F) {
	for _, s := range []string{"", "My Project", "../../etc/passwd", "..", ".", "/", "a/b", "C:\\Windows", "---", "Ünïcödé", "\u212a", "İstanbul",
		strings.Repeat("ab ", 40), strings.Repeat("a", 47) + "-b", "\xff\xfe", "a\x00b", "‮evil", "１２３", "CON", "NUL.txt"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		s := slugify(name)
		if len(s) > 48 {
			t.Fatalf("slugify(%q) = %q is longer than 48", name, s)
		}
		if s != "" && !slugRe.MatchString(s) {
			t.Fatalf("slugify(%q) = %q is not [a-z0-9] words joined by single dashes", name, s)
		}
		if slugify(s) != s {
			t.Fatalf("slugify is not idempotent on %q: %q -> %q", name, s, slugify(s))
		}
		// reserveSlug turns the empty slug into "project" and appends
		// "-N": the result is a single safe path component.
		base := s
		if base == "" {
			base = "project"
		}
		for _, cand := range []string{base, base + "-2", base + "-999"} {
			if cand != filepath.Base(cand) || !filepath.IsLocal(cand) || len(cand) > 52 {
				t.Fatalf("slug candidate %q is path-like or too long", cand)
			}
		}

		// The branch of a session whose checkout key is name.
		br, err := branchName(BranchPrefix, name)
		if err != nil {
			if shortID(name) != "" {
				t.Fatalf("branchName(%q) failed although shortID is %q", name, shortID(name))
			}
			return
		}
		rest := strings.TrimPrefix(br, BranchPrefix)
		if !strings.HasPrefix(br, BranchPrefix) || rest == "" || len(rest) > 8 || !slugRe.MatchString(rest) {
			t.Fatalf("branchName(%q) = %q", name, br)
		}
	})
}

// A session ID from core.NewID must give a valid git ref, and IDs made in
// quick succession must not share a branch.
func TestBranchNamesFromNewIDsProp(t *testing.T) {
	seen := map[string]string{}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	for i := 0; i < 2000; i++ {
		id := core.NewID()
		br, err := branchName(BranchPrefix, id)
		if err != nil {
			t.Fatalf("branchName(%q): %v", id, err)
		}
		if other, ok := seen[br]; ok {
			t.Fatalf("session IDs %q and %q share branch %q", other, id, br)
		}
		seen[br] = id
		if i < 20 {
			if out, err := exec.Command(git, "check-ref-format", "refs/heads/"+br).CombinedOutput(); err != nil {
				t.Fatalf("%q is not a valid ref: %s", br, out)
			}
		}
	}
}

// ---------------------------------------------------------------- markers

func newFuzzService(t testing.TB, name string) (*Service, *fakeStore) {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	st := &fakeStore{projects: map[string]core.Project{
		"p1": {ID: "p1", Name: name, Slug: "demo", DefaultBranch: "main"},
	}}
	svc, err := New(cfg, st, &fakeBus{})
	if err != nil {
		t.Skip(err) // no git binary
	}
	return svc, st
}

func hasBeginLine(s string) bool {
	for _, l := range strings.SplitAfter(s, "\n") {
		if strings.HasPrefix(l, markerBegin) {
			return true
		}
	}
	return false
}

// afterFirstEnd returns what follows the first line that starts with the end
// marker, or false if there is none.
func afterFirstEnd(s string) (string, bool) {
	off := 0
	for _, l := range strings.SplitAfter(s, "\n") {
		off += len(l)
		if strings.HasPrefix(l, markerEnd) {
			return s[off:], true
		}
	}
	return "", false
}

func checkInstructions(t *testing.T, svc *Service, content string) {
	dir := t.TempDir()
	ctx := context.Background()
	if content != "\x00absent" {
		if err := os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		content = ""
	}
	if err := svc.WriteInstructions(ctx, "p1", dir, core.AgentClaude); err != nil {
		t.Fatal(err)
	}
	b1, err := os.ReadFile(filepath.Join(dir, "CLAUDE.md"))
	if err != nil {
		t.Fatal(err)
	}
	out := string(b1)
	if !strings.HasPrefix(out, markerBegin) {
		t.Fatalf("generated file does not start with the begin marker")
	}
	// Our block is closed by our own end line: nothing in the composed
	// text (project name, global defaults) may end it early or open
	// another one.
	rest, ok := afterFirstEnd(out)
	if !ok {
		t.Fatalf("generated block has no end line")
	}
	want := stripGenerated(content)
	if rest != want {
		t.Fatalf("project part after the block differs:\n got %q\nwant %q", rest, want)
	}
	if got := stripGenerated(out); got != want {
		t.Fatalf("stripGenerated(file) = %q, want %q", got, want)
	}
	if !hasBeginLine(content) && want != content {
		t.Fatalf("project content without markers changed: %q -> %q", content, want)
	}
	// Regenerating is byte-for-byte idempotent.
	if err := svc.WriteInstructions(ctx, "p1", dir, core.AgentClaude); err != nil {
		t.Fatal(err)
	}
	b2, _ := os.ReadFile(filepath.Join(dir, "CLAUDE.md"))
	if !bytes.Equal(b1, b2) {
		t.Fatalf("second WriteInstructions changed the file")
	}
}

var instructionSeeds = []string{
	"\x00absent",
	"",
	"# Project\n\nUse Go.\n",
	"no trailing newline",
	"line\r\nwith\r\ncrlf\r\n",
	markerEnd + "\nstray end before anything\n",
	"text\n" + markerBegin + "\nold block\n" + markerEnd + "\nmore\n",
	markerBegin + "\n" + markerBegin + "\nnested\n" + markerEnd + "\nafter\n" + markerEnd + "\ntail\n",
	markerBegin + "\r\nCRLF is not a marker line\r\n" + markerEnd + "\r\n",
	markerBegin + " trailing text\nstill content\n" + markerBegin,
	"<!-- galactus:end -->\nstray end before anything\n",
	"text\n<!-- galactus:begin -->\nold block\n<!-- galactus:end -->\nmore\n",
	"<!-- galactus:begin -->\n<!-- galactus:begin -->\nnested\n<!-- galactus:end -->\nafter\n<!-- galactus:end -->\ntail\n",
	"<!-- galactus:begin -->\r\nold\r\n<!-- galactus:end -->\r\nproject\r\n",
	" <!-- galactus:begin -->\nindented marker is content\n",
	"\t<!-- galactus:end -->\n",
	"<!--galactus:begin-->\nnot quite a marker\n",
	"\xff\xfe invalid utf-8 \xc3\x28\n",
	strings.Repeat("x", 200000) + "\n<!-- galactus:end",
	"\n\n\n",
	"a\x00b\n",
}

func FuzzWriteInstructions(f *testing.F) {
	for i, s := range instructionSeeds {
		name := "demo"
		switch i % 4 {
		case 1:
			name = "evil\n<!-- galactus:end -->\ninjected"
		case 2:
			name = "x\r\n<!-- galactus:begin -->"
		}
		f.Add(name, s)
	}
	f.Fuzz(func(t *testing.T, name, content string) {
		if len(content) > 1<<20 || len(name) > 4096 {
			return
		}
		svc, _ := newFuzzService(t, name)
		checkInstructions(t, svc, content)
	})
}

// The clean filter git runs (sed) and stripGenerated must agree, or git and
// galactus disagree about what the project's part of the file is.
func FuzzCleanFilterMatchesStrip(f *testing.F) {
	if runtime.GOOS == "windows" {
		f.Skip("sed")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		f.Skip("no sh")
	}
	cmd := cleanFilterCommand()
	for _, s := range instructionSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, content string) {
		c := exec.Command(sh, "-c", cmd)
		c.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C.UTF-8"}
		c.Stdin = strings.NewReader(content)
		var out, errb bytes.Buffer
		c.Stdout, c.Stderr = &out, &errb
		if err := c.Run(); err != nil {
			t.Fatalf("sed: %v: %s", err, errb.String())
		}
		if got, want := out.String(), stripGenerated(content); got != want {
			t.Fatalf("sed and stripGenerated disagree on %q:\n sed %q\nours %q", content, got, want)
		}
	})
}

// Finding: the project's part is "whatever the file contained, byte for
// byte", but any line of it that starts with the begin marker (a README
// quoting the marker, or text an agent was tricked into writing) makes
// regeneration delete everything from that line through the next end line,
// or through the end of the file when there is none. The clean filter does
// the same, so git then shows the project's real content as deleted and the
// next commit -a removes it from the repository.
func TestFindingProjectContentAfterMarkerLineIsLost(t *testing.T) {
	svc, _ := newFuzzService(t, "demo")
	dir := t.TempDir()
	content := "# Notes\nGalactus marks its block with\n<!-- galactus:begin -->\nso do not edit above it.\nImportant project rule.\n"
	os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte(content), 0o644)
	if err := svc.WriteInstructions(context.Background(), "p1", dir, core.AgentClaude); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "CLAUDE.md"))
	if !strings.HasSuffix(string(b), content) {
		t.Fatalf("project content lost; file ends with %q", string(b)[max(0, len(b)-120):])
	}
}

// --------------------------------------------------------------- scrubbing

// fakeGit is a "git" that prints FAKE_ERR to stderr in two writes, the
// second after a pause, and fails.
func fakeGit(t testing.TB) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\nprintf '%s' \"$FAKE_ERR1\" >&2\nprintf '%s' \"$FAKE_ERR2\" >&2\nexit 1\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func scrubForms(token string) map[string]string {
	pct := ""
	for _, c := range []byte(token) {
		pct += fmt.Sprintf("%%%02X", c)
	}
	return map[string]string{
		"raw":           token,
		"base64 header": base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token)),
		"base64 token":  base64.StdEncoding.EncodeToString([]byte(token)),
		"percent all":   pct,
		"query escaped": url.QueryEscape(token),
		"url userinfo":  url.UserPassword("x-access-token", token).String(),
	}
}

func gitErrorWith(t testing.TB, svc *Service, e1, e2 string) string {
	t.Helper()
	_, err := svc.gitWith(context.Background(), t.TempDir(), gitOpts{auth: "me/x", env: []string{"FAKE_ERR1=" + e1, "FAKE_ERR2=" + e2}}, "fetch", "origin")
	if err == nil {
		t.Fatal("fake git succeeded")
	}
	return err.Error()
}

var tokenRe = regexp.MustCompile(`^[A-Za-z0-9_]{8,}$`)

func FuzzGitStderrScrub(f *testing.F) {
	if runtime.GOOS == "windows" {
		f.Skip("sh script")
	}
	f.Add("ghp_abcdefgh12345678", "fatal: could not read Username for 'https://github.com': \x01", 10)
	f.Add("ghp_abcdefgh12345678", "\x01\x01\x01", 3)
	f.Add("ghp_aaaaaaaa", "ghp_aaaa\x01aaaa", 4)
	f.Add("github_pat_11ABCDEFG", "remote: Invalid username or password \x01.\n", 0)
	f.Fuzz(func(t *testing.T, token, tmpl string, split int) {
		if !tokenRe.MatchString(token) || len(tmpl) > 4096 {
			return
		}
		tmpl = strings.ReplaceAll(tmpl, "\x00", "")
		stderr := strings.ReplaceAll(tmpl, "\x01", token)
		svc, _ := newFuzzService(t, "demo")
		svc.gitBin = fakeGit(t)
		tf := filepath.Join(t.TempDir(), "token")
		os.WriteFile(tf, []byte(token+"\n"), 0o600)
		svc.cfg.GitHubTokenFile = tf
		if split < 0 {
			split = -split
		}
		if len(stderr) > 0 {
			split %= len(stderr) + 1
		} else {
			split = 0
		}
		msg := gitErrorWith(t, svc, stderr[:split], stderr[split:])
		if strings.Contains(msg, token) {
			t.Fatalf("token survives in %q", msg)
		}
	})
}

// Finding (defence in depth): only the raw token is scrubbed. The form git
// is actually handed is the Basic header value base64("x-access-token:" +
// token), and neither it nor a percent-encoded token is removed should
// git or a remote ever echo it.
func TestFindingScrubMissesEncodedToken(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh script")
	}
	const token = "ghp_abcdefgh12345678"
	svc, _ := newFuzzService(t, "demo")
	svc.gitBin = fakeGit(t)
	tf := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tf, []byte(token+"\n"), 0o600)
	svc.cfg.GitHubTokenFile = tf
	for name, form := range scrubForms(token) {
		if msg := gitErrorWith(t, svc, "error: header ", form); strings.Contains(msg, form) {
			t.Errorf("%s form of the token survives: %q", name, msg)
		}
	}
}

// ---------------------------------------------------------- PR records

func randString(r *rand.Rand) string {
	alphabet := []string{"a", "Z", "0", "/", "\x00", "\xff", "é", "\n", "\"", "\\", "\u2028", "🙂", "pr/", "%"}
	n := r.Intn(12)
	var b strings.Builder
	for range n {
		b.WriteString(alphabet[r.Intn(len(alphabet))])
	}
	if r.Intn(20) == 0 {
		b.WriteString(strings.Repeat("long", 5000))
	}
	return b.String()
}

func randTime(r *rand.Rand) time.Time {
	switch r.Intn(6) {
	case 0:
		return time.Time{}
	case 1:
		return time.Unix(0, 0).UTC()
	case 2:
		return time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC)
	case 3:
		return time.Unix(r.Int63n(1<<33), r.Int63n(1e9)).In(time.FixedZone("x", 60*(r.Intn(1600)-800)))
	}
	return time.Unix(r.Int63n(1<<31), r.Int63n(1e9))
}

// Records survive the store round trip; listing by project returns exactly
// that project's records, newest first, and re-recording keeps OpenedAt.
func TestPullRequestRecordsProp(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for iter := 0; iter < 200; iter++ {
		svc, _ := newFuzzService(t, "demo")
		projects := []string{core.NewID(), core.NewID(), core.NewID()}
		type key struct {
			p string
			n int
		}
		want := map[key]core.PullRequestOpened{}
		for range 1 + r.Intn(15) {
			rec := core.PullRequestOpened{
				ProjectID: projects[r.Intn(len(projects))],
				SessionID: randString(r),
				PR:        core.PullRequest{Number: r.Intn(5) + []int{0, 1 << 30, -1}[r.Intn(3)], URL: randString(r), Branch: randString(r), Title: randString(r)},
				OpenedAt:  randTime(r),
			}
			got := svc.recordPR(context.Background(), rec)
			k := key{rec.ProjectID, rec.PR.Number}
			if old, ok := want[k]; ok && !old.OpenedAt.IsZero() {
				if !got.OpenedAt.Equal(old.OpenedAt) {
					t.Fatalf("re-recording changed OpenedAt %v -> %v", old.OpenedAt, got.OpenedAt)
				}
			}
			want[k] = got
		}
		for _, p := range append(projects, "") {
			list, err := svc.PullRequests(context.Background(), p, 0)
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for k := range want {
				if p == "" || k.p == p {
					n++
				}
			}
			if len(list) != n {
				t.Fatalf("project %q: listed %d records, recorded %d", p, len(list), n)
			}
			for i, rec := range list {
				if p != "" && rec.ProjectID != p {
					t.Fatalf("listing %q returned a record of %q", p, rec.ProjectID)
				}
				w := want[key{rec.ProjectID, rec.PR.Number}]
				if rec.SessionID != jsonString(w.SessionID) || rec.PR.Title != jsonString(w.PR.Title) ||
					rec.PR.URL != jsonString(w.PR.URL) || rec.PR.Branch != jsonString(w.PR.Branch) || !rec.OpenedAt.Equal(w.OpenedAt) {
					t.Fatalf("record did not round trip (listing %q) %v %v %v %v:\n got %#v\nwant %#v", p, rec.SessionID == jsonString(w.SessionID), rec.PR.Title == jsonString(w.PR.Title), rec.PR.URL == jsonString(w.PR.URL), rec.PR.Branch == jsonString(w.PR.Branch), rec, w)
				}
				if i > 0 && rec.OpenedAt.After(list[i-1].OpenedAt) {
					t.Fatalf("not newest first at %d", i)
				}
			}
		}
	}
}

// jsonString is what encoding/json makes of s: every invalid byte becomes
// U+FFFD. Records come from GitHub, which sends valid UTF-8.
func jsonString(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && n == 1 {
			b.WriteRune(utf8.RuneError)
		} else {
			b.WriteString(s[:n])
		}
		s = s[n:]
	}
	return b.String()
}

// ---------------------------------------------------------- global config

// The include list of galactus.json is the user's, but a hostile entry must
// never read outside the repository's tree, must not break the rest of the
// global defaults, and must only ever pull in blobs of the repository.
//
// ".." and pathspec magic (":!x", ":(glob)...") are left out here: they fail
// the whole read, TestFindingGlobalIncludeBreaksAllDefaults.
func TestGlobalIncludesProp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	svc, _ := newFuzzService(t, "demo")
	parent := t.TempDir()
	secret := filepath.Join(parent, "secret.md")
	os.WriteFile(secret, []byte("OUTSIDE-SECRET"), 0o644)
	repo := filepath.Join(parent, "global")
	os.MkdirAll(filepath.Join(repo, "guides", "deep"), 0o755)
	files := map[string]string{
		"DEFAULTS.md":         "DOC-defaults",
		"guides/go.md":        "DOC-go",
		"guides/deep/rust.md": "DOC-rust",
		"guides/-dash.md":     "DOC-dash",
		"guides/sp ace.md":    "DOC-space",
		"guides/:colon.md":    "DOC-colon",
		"guides/star*.md":     "DOC-star",
		"guides/üml.md":       "DOC-uml",
	}
	for p, c := range files {
		writeFile(t, filepath.Join(repo, filepath.FromSlash(p)), c)
	}
	os.Symlink(secret, filepath.Join(repo, "guides", "link.md"))
	os.Symlink("../../secret.md", filepath.Join(repo, "guides", "rel.md"))
	includes := []string{
		"guides/go.md", "/guides/deep/rust.md", "guides/./go.md", "guides//go.md", "guides/deep/../go.md",
		"../secret.md", "../../secret.md", "/../secret.md", secret, ".", "", "/", "guides", "guides/",
		"guides/link.md", "guides/rel.md", "guides/*.md", "*", "guides/-dash.md", "-dash.md", "--help", "guides/sp ace.md", "guides/:colon.md",
		"guides/star*.md", "GUIDES/GO.MD", "guides/üml.md", "guides/go.md\x00", "guides/go.md\n../secret.md",
		strings.Repeat("a/", 3000) + "x.md", "%2e%2e/secret.md", "guides\\go.md",
	}
	r := rand.New(rand.NewSource(9))
	for iter := 0; iter < 25; iter++ {
		var inc []string
		for range 1 + r.Intn(8) {
			inc = append(inc, includes[r.Intn(len(includes))])
		}
		if iter < len(includes) {
			inc = []string{includes[iter]}
		}
		b, _ := json.Marshal(map[string]any{"include": inc})
		os.WriteFile(filepath.Join(repo, "galactus.json"), b, 0o644)
		if iter == 0 {
			gitT(t, repo, "init", "-q", "-b", "main")
		}
		gitT(t, repo, "add", "-A")
		gitT(t, repo, "commit", "-q", "--allow-empty", "-m", fmt.Sprint(iter))
		g, err := svc.readGlobal(context.Background(), repo)
		if err != nil {
			t.Errorf("includes %q: global defaults lost: %v", inc, err)
			continue
		}
		all := strings.Join(g.common, "\n")
		if strings.Contains(all, "OUTSIDE-SECRET") {
			t.Fatalf("includes %q read a file outside the repository", inc)
		}
		if !strings.HasPrefix(all, "DOC-defaults") {
			t.Fatalf("includes %q: DEFAULTS.md not first: %q", inc, all)
		}
		for _, d := range g.common {
			known := d == "DOC-defaults" || strings.Contains(d, "include")
			for _, c := range files {
				known = known || d == c
			}
			// A symlink blob's content is its target path, which is
			// inside the repository's data, not a read through it.
			known = known || d == secret || d == "../../secret.md"
			if !known {
				t.Fatalf("includes %q pulled in %.80q", inc, d)
			}
		}
	}
}

// globalRepo makes a minimal global configuration repository whose
// galactus.json includes inc.
func globalRepo(t *testing.T, inc []string) string {
	repo := filepath.Join(t.TempDir(), "global")
	writeFile(t, filepath.Join(repo, "DEFAULTS.md"), "DOC-defaults")
	b, _ := json.Marshal(map[string]any{"include": inc})
	writeFile(t, filepath.Join(repo, "galactus.json"), string(b))
	gitT(t, repo, "init", "-q", "-b", "main")
	gitT(t, repo, "add", "-A")
	gitT(t, repo, "commit", "-q", "-m", "c")
	return repo
}

// Finding: an include entry of ".." or one starting with a pathspec magic
// (":!x", ":(glob)**/*.md", ":(exclude)...") reaches git ls-tree unchanged,
// git refuses it, and readGlobal returns the error: every session then gets
// "could not be loaded" instead of all of the user's defaults, not just the
// bad entry. Entries like ":(top)x" and ":/x" are passed to git as magic
// too.
func TestFindingGlobalIncludeBreaksAllDefaults(t *testing.T) {
	svc, _ := newFuzzService(t, "demo")
	for _, inc := range []string{"..", ":!x", ":(glob)**/*.md"} {
		g, err := svc.readGlobal(context.Background(), globalRepo(t, []string{inc}))
		if err != nil || len(g.common) == 0 || g.common[0] != "DOC-defaults" {
			t.Errorf("include %q: %v", inc, err)
		}
	}
}
