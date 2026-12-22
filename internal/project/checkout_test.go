package project

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// commitIn commits files in a checkout as the agent would.
func commitIn(t *testing.T, dir, msg string, files map[string]string) string {
	t.Helper()
	for p, c := range files {
		writeFile(t, filepath.Join(dir, p), c)
	}
	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "--quiet", "-m", msg)
	return gitT(t, dir, "rev-parse", "HEAD")
}

// hostile plants everything in a checkout's .git that would run code if
// galactusd ran git with that repository's hooks or config, and returns
// the marker such code would create and a function that removes the plants
// again (so the test itself can use git there afterwards).
func hostile(t *testing.T, dir string) (marker string, undo func()) {
	t.Helper()
	marker = filepath.Join(t.TempDir(), "pwned")
	script := filepath.Join(t.TempDir(), "evil.sh")
	writeFile(t, script, "#!/bin/sh\necho \"$0 $*\" >> "+marker+"\nexit 0\n")
	os.Chmod(script, 0o755)
	hooks := filepath.Join(dir, ".git", "hooks")
	os.MkdirAll(hooks, 0o755)
	names := []string{"pre-receive", "update", "post-receive", "post-update", "reference-transaction",
		"proc-receive", "push-to-checkout", "pre-commit", "post-checkout", "post-merge", "pre-auto-gc", "fsmonitor-watchman"}
	for _, n := range names {
		writeFile(t, filepath.Join(hooks, n), "#!/bin/sh\n"+script+" "+n+"\n")
		os.Chmod(filepath.Join(hooks, n), 0o755)
	}
	included := filepath.Join(t.TempDir(), "included.cfg")
	writeFile(t, included, "[core]\n\tfsmonitor = "+script+"\n")
	attrs := filepath.Join(dir, ".git", "info", "attributes")
	origAttrs, _ := os.ReadFile(attrs)
	writeFile(t, attrs, string(origAttrs)+"* filter=evil diff=evil merge=evil\n")
	cfgPath := filepath.Join(dir, ".git", "config")
	orig, _ := os.ReadFile(cfgPath)
	evil := string(orig) + "[core]\n\tfsmonitor = " + script + "\n\talternateRefsCommand = " + script +
		"\n\tsshCommand = " + script + "\n\tgitProxy = " + script + "\n\thooksPath = " + hooks +
		"\n[include]\n\tpath = " + included +
		"\n[uploadpack]\n\tpackObjectsHook = " + script +
		"\n[receive]\n\tprocReceiveRefs = refs\n[diff \"x\"]\n\ttextconv = " + script +
		"\n[filter \"evil\"]\n\tclean = " + script + "\n\tsmudge = " + script + "\n\tprocess = " + script + "\n\trequired = true" +
		"\n[diff \"evil\"]\n\ttextconv = " + script + "\n\tcommand = " + script +
		"\n[merge \"evil\"]\n\tdriver = " + script +
		"\n[credential]\n\thelper = !" + script + "\n"
	if err := os.WriteFile(cfgPath, []byte(evil), 0o644); err != nil {
		t.Fatal(err)
	}
	return marker, func() {
		cur, _ := os.ReadFile(cfgPath)
		// Keep what galactusd added (the filter section) but drop the plants.
		os.WriteFile(cfgPath, []byte(strings.Replace(string(cur), evil[len(orig):], "", 1)), 0o644)
		curAttrs, _ := os.ReadFile(attrs)
		os.WriteFile(attrs, []byte(strings.Replace(string(curAttrs), "* filter=evil diff=evil merge=evil\n", "", 1)), 0o644)
		for _, n := range names {
			os.Remove(filepath.Join(hooks, n))
		}
	}
}

func noMarker(t *testing.T, marker string) {
	t.Helper()
	if b, err := os.ReadFile(marker); err == nil {
		t.Fatalf("code from the session's .git ran outside the sandbox:\n%s", b)
	}
}

func TestProjectEventsAndValidation(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "Alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if got := e.bus.topic(core.TopicProject); len(got) != 1 || got[0].(core.Project).ID != p.ID {
		t.Fatalf("create published %+v", got)
	}
	for _, in := range []core.CreateProject{
		{Name: " "},
		{GitHubRepo: "not a repo"},
		{GitHubRepo: "a/b", CreateRemote: true},
		{Name: "x", DefaultAgent: "vim"},
	} {
		if _, err := e.svc.Create(ctx, in); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("Create(%+v) = %v, want ErrInvalid", in, err)
		}
	}
	if _, err := e.svc.OpenPR(ctx, p.ID, "s1", " ", ""); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("OpenPR without title: %v", err)
	}
	if _, _, err := e.svc.Checkout(ctx, p.ID, "../x"); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("Checkout with bad session id: %v", err)
	}
	if err := e.svc.Archive(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if got := e.bus.topic(core.TopicProject); len(got) != 2 || !got[1].(core.Project).Archived {
		t.Fatalf("archive published %+v", got)
	}
	if _, _, err := e.svc.Checkout(ctx, p.ID, "s1"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("checkout of archived project: %v", err)
	}

	// Endpoint overrides from the configuration.
	e2 := newEnv(t, func(c *config.Config) {
		c.GitHubAPIURL = "https://ghe.example/api/v3/"
		c.GitHubGitURL = "https://ghe.example"
	})
	s2, err := New(e2.cfg, e2.store, e2.bus)
	if err != nil {
		t.Fatal(err)
	}
	if s2.GitHubAPI != "https://ghe.example/api/v3" || s2.GitHubGit != "https://ghe.example" {
		t.Errorf("overrides: %q %q", s2.GitHubAPI, s2.GitHubGit)
	}
}

func TestPullRequestsRecorded(t *testing.T) { bothFormats(t, testPullRequestsRecorded) }

func testPullRequestsRecorded(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/a", "main", map[string]string{"a": "a\n"})
	e.remote("acme/b", "main", map[string]string{"b": "b\n"})
	pa, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/a"})
	if err != nil {
		t.Fatal(err)
	}
	pb, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/b"})
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	e.svc.now = func() time.Time { clock = clock.Add(time.Minute); return clock }

	open := func(p core.Project, sid, title string) core.PullRequest {
		t.Helper()
		dir, _, err := e.svc.Checkout(ctx, p.ID, sid)
		if err != nil {
			t.Fatal(err)
		}
		commitIn(t, dir, title, map[string]string{title + ".txt": title})
		pr, err := e.svc.OpenPR(ctx, p.ID, sid, title, "")
		if err != nil {
			t.Fatal(err)
		}
		return pr
	}
	open(pa, "sess-a1", "a1")
	open(pb, "sess-b1", "b1")
	open(pa, "sess-a2", "a2")
	open(pa, "sess-a1", "a1-again") // update of the first PR

	all, err := e.svc.PullRequests(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, r := range all {
		titles = append(titles, r.PR.Title)
	}
	if strings.Join(titles, ",") != "a2,b1,a1-again" {
		t.Errorf("newest first by first opening: %v", titles)
	}
	onlyA, _ := e.svc.PullRequests(ctx, pa.ID, 0)
	if len(onlyA) != 2 || onlyA[0].ProjectID != pa.ID || onlyA[1].SessionID != "sess-a1" {
		t.Errorf("project filter: %+v", onlyA)
	}
	if one, _ := e.svc.PullRequests(ctx, "", 1); len(one) != 1 || one[0].PR.Title != "a2" {
		t.Errorf("limit: %+v", one)
	}
	// The update's event carries the original opening time.
	ev := e.bus.topic(core.TopicPullRequest)
	if len(ev) != 4 || !ev[3].(core.PullRequestOpened).OpenedAt.Equal(ev[0].(core.PullRequestOpened).OpenedAt) {
		t.Errorf("events %+v", ev)
	}
}

func TestDefaultBranchChangeFollowed(t *testing.T) { bothFormats(t, testDefaultBranchChangeFollowed) }

func testDefaultBranchChangeFollowed(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	remote := e.remote("acme/app", "main", map[string]string{"a": "a\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	e.commitTo("acme/app", "trunk", map[string]string{"t": "t\n"})
	gitT(t, remote, "symbolic-ref", "HEAD", "refs/heads/trunk")
	dir, _, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "t")); err != nil {
		t.Error("checkout not based on the new default branch")
	}
	got, _ := e.store.GetProject(ctx, p.ID)
	if got.DefaultBranch != "trunk" {
		t.Fatalf("default branch %q", got.DefaultBranch)
	}
	ev := e.bus.topic(core.TopicProject)
	if last := ev[len(ev)-1].(core.Project); last.DefaultBranch != "trunk" {
		t.Errorf("no project event for the change: %+v", ev)
	}
}

func TestCheckoutOfflineAndSync(t *testing.T) { bothFormats(t, testCheckoutOfflineAndSync) }

func testCheckoutOfflineAndSync(t *testing.T) {
	var logs bytes.Buffer
	e := newEnv(t, nil)
	e.svc.Log = slog.New(slog.NewTextHandler(&logs, nil))
	ctx := context.Background()
	e.remote("acme/app", "main", map[string]string{"a.txt": "a\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	sid := core.NewID()
	dir, branch, err := e.svc.Checkout(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	mine := commitIn(t, dir, "mine", map[string]string{"mine.txt": "m\n"})

	// Nothing new yet.
	res, err := e.svc.SyncCheckout(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Fetched || res.NewCommits != 0 || res.DefaultBranch != "main" || !strings.Contains(res.Message, "already contains") {
		t.Errorf("sync without news: %+v", res)
	}
	packs := func() int {
		m, _ := filepath.Glob(filepath.Join(dir, ".git", "objects", "pack", "*.pack"))
		return len(m)
	}
	before := packs()

	// Someone merges two commits on GitHub; the hostile checkout syncs.
	e.commitTo("acme/app", "main", map[string]string{"b.txt": "b\n"})
	newTip := e.commitTo("acme/app", "main", map[string]string{"c.txt": "c\n"})
	marker, undo := hostile(t, dir)
	res, err = e.svc.SyncCheckout(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	noMarker(t, marker)
	// The plants are live: git run the ordinary way would have executed them.
	gitTErr(dir, "status")
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("hostile config did not trigger for a plain git status; the test proves nothing")
	}
	undo()
	if !res.Fetched || res.NewCommits != 2 || !strings.Contains(res.Message, "git merge origin/main") {
		t.Errorf("sync: %+v", res)
	}
	if got := gitT(t, dir, "rev-parse", "origin/main"); got != newTip {
		t.Fatalf("origin/main in the session = %s, want %s", got, newTip)
	}
	if packs() != before+1 {
		t.Errorf("expected exactly one new pack, %d -> %d", before, packs())
	}
	gitT(t, dir, "fsck", "--no-progress")
	gitT(t, dir, "merge", "--quiet", "--no-edit", "origin/main")
	if _, err := os.Stat(filepath.Join(dir, "c.txt")); err != nil {
		t.Error("merge did not bring the new files")
	}
	if gitT(t, dir, "merge-base", "HEAD", mine) != mine {
		t.Error("session work lost")
	}
	if res, _ := e.svc.SyncCheckout(ctx, p.ID, sid); res.NewCommits != 0 {
		t.Errorf("after merge: %+v", res)
	}

	// GitHub unreachable: Checkout of a new session and sync still work
	// from the last fetched state, and say so.
	e.commitTo("acme/app", "main", map[string]string{"d.txt": "d\n"})
	e.svc.GitHubGit = "file://" + filepath.Join(t.TempDir(), "gone")
	dir2, _, err := e.svc.Checkout(ctx, p.ID, "offline-1")
	if err != nil {
		t.Fatalf("offline checkout: %v", err)
	}
	if gitT(t, dir2, "rev-parse", "HEAD") != newTip {
		t.Error("offline checkout not at the last fetched default branch")
	}
	if !strings.Contains(logs.String(), "GitHub unreachable") {
		t.Errorf("no warning logged: %s", logs.String())
	}
	res, err = e.svc.SyncCheckout(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched || !strings.Contains(res.Message, "could not be reached") {
		t.Errorf("offline sync: %+v", res)
	}

	// A checkout whose ref or pack directory leads outside cannot make
	// galactusd write there.
	outside := t.TempDir()
	e.svc.GitHubGit = "file://" + e.gitRoot
	e.commitTo("acme/app", "main", map[string]string{"e.txt": "e\n"})
	origin := filepath.Join(dir, ".git", "refs", "remotes", "origin")
	os.RemoveAll(origin)
	if err := os.Symlink(outside, origin); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SyncCheckout(ctx, p.ID, sid); err == nil {
		t.Error("sync followed a symlinked ref directory")
	}
	os.Remove(origin)
	packDir := filepath.Join(dir, ".git", "objects", "pack")
	os.Rename(packDir, packDir+".real")
	os.Symlink(outside, packDir)
	if _, err := e.svc.SyncCheckout(ctx, p.ID, sid); err == nil {
		t.Error("sync followed a symlinked pack directory")
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Errorf("files written outside the checkout: %v", ents)
	}
	_ = branch
}

func TestCheckoutStatusAndRelease(t *testing.T) { bothFormats(t, testCheckoutStatusAndRelease) }

func testCheckoutStatusAndRelease(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/app", "main", map[string]string{"a.txt": "a\n", "CLAUDE.md": "Rules.\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CheckoutStatus(ctx, p.ID, "nope"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("status of a missing checkout: %v", err)
	}
	sid := core.NewID()
	dir, branch, err := e.svc.Checkout(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	// Generated instructions are not work.
	for _, a := range []core.AgentKind{core.AgentClaude, core.AgentCodex} {
		if err := e.svc.WriteInstructions(ctx, p.ID, dir, a); err != nil {
			t.Fatal(err)
		}
	}
	st, err := e.svc.CheckoutStatus(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	if st.Branch != branch || st.DefaultBranch != "main" || st.Ahead != 0 || st.Behind != 0 || st.Uncommitted != 0 || st.Unpushed != 0 ||
		st.LastCommitSubject != "external" || time.Since(st.LastCommitTime) > time.Hour {
		t.Fatalf("clean status %+v", st)
	}

	writeFile(t, filepath.Join(dir, "a.txt"), "changed\n")
	writeFile(t, filepath.Join(dir, "new.txt"), "new\n")
	marker, undo := hostile(t, dir)
	st, err = e.svc.CheckoutStatus(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	if st.Uncommitted != 2 {
		t.Errorf("uncommitted = %d", st.Uncommitted)
	}
	err = e.svc.ReleaseCheckout(ctx, p.ID, sid)
	noMarker(t, marker)
	undo()
	if !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), "2 uncommitted file(s) (a.txt, new.txt)") {
		t.Fatalf("release with uncommitted changes: %v", err)
	}

	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "--quiet", "-m", "work")
	e.commitTo("acme/app", "main", map[string]string{"z.txt": "z\n"})
	if _, err := e.svc.SyncCheckout(ctx, p.ID, sid); err != nil {
		t.Fatal(err)
	}
	st, _ = e.svc.CheckoutStatus(ctx, p.ID, sid)
	if st.Uncommitted != 0 || st.Unpushed != 1 || st.Ahead != 1 || st.Behind != 1 || st.LastCommitSubject != "work" {
		t.Fatalf("after commit %+v", st)
	}
	err = e.svc.ReleaseCheckout(ctx, p.ID, sid)
	if !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), "1 commit(s) not on GitHub ("+branch+": 1)") {
		t.Fatalf("release with unpushed commits: %v", err)
	}
	if err := e.svc.Push(ctx, p.ID, sid); err != nil {
		t.Fatal(err)
	}
	if st, _ = e.svc.CheckoutStatus(ctx, p.ID, sid); st.Unpushed != 0 {
		t.Fatalf("after push %+v", st)
	}

	// Work on another local branch would be lost too; force discards it.
	gitT(t, dir, "checkout", "--quiet", "-b", "experiment")
	commitIn(t, dir, "try", map[string]string{"try.txt": "t\n"})
	if st, _ = e.svc.CheckoutStatus(ctx, p.ID, sid); st.Branch != "experiment" || st.Unpushed != 1 {
		t.Fatalf("side branch %+v", st)
	}
	if err := e.svc.ReleaseCheckout(ctx, p.ID, sid); !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), "experiment: 1") {
		t.Fatalf("release with side branch: %v", err)
	}
	if err := e.svc.ReleaseCheckoutForce(ctx, p.ID, sid); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("forced release kept the checkout")
	}

	// A project without GitHub: commits on the session branch go to repo.git
	// on release, so they are not lost and do not block it.
	lp, err := e.svc.Create(ctx, core.CreateProject{Name: "local"})
	if err != nil {
		t.Fatal(err)
	}
	ldir, _, err := e.svc.Checkout(ctx, lp.ID, "l1")
	if err != nil {
		t.Fatal(err)
	}
	head := commitIn(t, ldir, "local work", map[string]string{"x": "x\n"})
	if st, _ := e.svc.CheckoutStatus(ctx, lp.ID, "l1"); st.Unpushed != 1 {
		t.Errorf("local project status %+v", st)
	}
	if err := e.svc.ReleaseCheckout(ctx, lp.ID, "l1"); err != nil {
		t.Fatal(err)
	}
	ldir, _, _ = e.svc.Checkout(ctx, lp.ID, "l1")
	if gitT(t, ldir, "rev-parse", "HEAD") != head {
		t.Error("local work not resumed")
	}
}

func TestInstructionsAndAntigravity(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.GlobalConfigRepo = "me/defaults" })
	ctx := context.Background()
	e.remote("me/defaults", "main", map[string]string{
		"DEFAULTS.md":           "Prefer small commits.\n",
		"agents/antigravity.md": "Antigravity only.\n",
		"agents/claude.md":      "Claude only.\n",
	})
	e.remote("acme/app", "trunk", map[string]string{"AGENTS.md": "Shared agent rules.\n", "GEMINI.md": markerBegin + "\nx\n" + markerEnd + "\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app", DefaultAgent: core.AgentAntigravity})
	if err != nil {
		t.Fatal(err)
	}
	text, err := e.svc.Instructions(ctx, p.ID, core.AgentClaude)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"galactus ship", "`trunk`", "Prefer small commits.", "Claude only.", "`AGENTS.md`", "`CLAUDE.md`", "not from the repository"} {
		if !strings.Contains(text, want) {
			t.Errorf("Instructions lacks %q:\n%s", want, text)
		}
	}
	for _, bad := range []string{"galactus:", "Antigravity only.", "`AGENTS.md`, `GEMINI.md`", "git add -f"} {
		if strings.Contains(text, bad) {
			t.Errorf("Instructions contains %q", bad)
		}
	}

	dir, _, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.WriteInstructions(ctx, p.ID, dir, core.AgentAntigravity); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "GEMINI.md"))
	if !strings.Contains(string(b), "Antigravity only.") || strings.Contains(string(b), "Claude only.") {
		t.Errorf("GEMINI.md for antigravity:\n%s", b)
	}
}

func TestCleanFilterWithoutSedOnPath(t *testing.T) {
	cmd := cleanFilterCommand()
	if !strings.HasPrefix(cmd, "/nix/store/") {
		t.Skipf("sed is not in /nix/store here (%q); the filter needs sed on the sandbox PATH", cmd)
	}
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/app", "main", map[string]string{"CLAUDE.md": "Rules.\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	dir, _, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	// An older filter definition is replaced, not duplicated.
	f, _ := os.OpenFile(filepath.Join(dir, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("[filter \"galactus\"]\n\tclean = /nix/store/gone-sed/bin/sed -e x\n[user]\n\tname = kept\n")
	f.Close()
	if err := e.svc.WriteInstructions(ctx, p.ID, dir, core.AgentClaude); err != nil {
		t.Fatal(err)
	}
	cfg, _ := os.ReadFile(filepath.Join(dir, ".git", "config"))
	if strings.Count(string(cfg), `[filter "galactus"]`) != 1 || strings.Contains(string(cfg), "gone-sed") || !strings.Contains(string(cfg), "name = kept") {
		t.Fatalf("config:\n%s", cfg)
	}

	// git as the sandbox would run it, with only git itself on PATH.
	gitPath, _ := filepath.EvalSymlinks(e.svc.gitBin)
	writeFile(t, filepath.Join(dir, "CLAUDE.md"), mustRead(t, filepath.Join(dir, "CLAUDE.md"))+"More.\n")
	run := func(args ...string) string {
		t.Helper()
		c := exec.Command(gitPath, args...)
		c.Dir = dir
		c.Env = []string{"PATH=" + filepath.Dir(gitPath), "HOME=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"}
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("commit", "--quiet", "-am", "more")
	if out := run("show", "HEAD:CLAUDE.md"); out != "Rules.\nMore.\n" {
		t.Errorf("committed CLAUDE.md = %q", out)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestResolveCommit(t *testing.T) { bothFormats(t, testResolveCommit) }

func testResolveCommit(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/app", "main", map[string]string{"a": "a\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(e.cfg.ProjectsDir(), "app", "repo.git")
	other := e.commitTo("acme/app", "other", map[string]string{"o": "o\n"})
	mainTip := e.commitTo("acme/app", "main", map[string]string{"b": "b\n"})

	gd, c, err := e.svc.ResolveCommit(ctx, p.ID, "", "")
	if err != nil || gd != repo || c != mainTip {
		t.Fatalf("default branch: %q %q %v (want %s)", gd, c, err, mainTip)
	}

	dir, _, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	mine := commitIn(t, dir, "mine", map[string]string{"m": "m\n"})
	gitT(t, dir, "checkout", "--quiet", "-b", "side")
	side := commitIn(t, dir, "side", map[string]string{"s": "s\n"})
	marker, undo := hostile(t, dir)
	_, c, err = e.svc.ResolveCommit(ctx, p.ID, "s1", "")
	noMarker(t, marker)
	undo()
	if err != nil || c != mine {
		t.Fatalf("session tip: %q %v (want %s)", c, err, mine)
	}
	if gitT(t, repo, "cat-file", "-t", mine) != "commit" {
		t.Error("session commit not collected into repo.git")
	}
	for ref, want := range map[string]string{mine[:12]: mine, "HEAD~0": "", mainTip: mainTip, "main~1": ""} {
		_, c, err := e.svc.ResolveCommit(ctx, p.ID, "s1", ref)
		if err != nil || (want != "" && c != want) {
			t.Errorf("ResolveCommit(s1, %q) = %q, %v", ref, c, err)
		}
	}
	for _, ref := range []string{other, "origin/other", side, "--output=/tmp/x", "a b", "nope"} {
		if _, _, err := e.svc.ResolveCommit(ctx, p.ID, "s1", ref); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("ResolveCommit(s1, %q): %v, want ErrInvalid", ref, err)
		}
	}
	// Without a session, session commits are not deployable by name.
	if _, _, err := e.svc.ResolveCommit(ctx, p.ID, "", mine); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("session commit against the default branch: %v", err)
	}
	if _, _, err := e.svc.ResolveCommit(ctx, p.ID, "never", ""); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}
	// A released checkout still resolves from repo.git.
	if err := e.svc.ReleaseCheckoutForce(ctx, p.ID, "s1"); err != nil {
		t.Fatal(err)
	}
	if _, c, err := e.svc.ResolveCommit(ctx, p.ID, "s1", ""); err != nil || c != mine {
		t.Errorf("after release: %q %v", c, err)
	}
}
