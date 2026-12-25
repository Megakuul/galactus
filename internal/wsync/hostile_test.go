//go:build !windows

package wsync

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// TestHostileRepositoryRunsNothing is the regression test for finding C1 of
// the review of 2026-12-21. Each case builds a working tree the way a
// prompt-injected agent could leave it (the agent owns every byte under the
// tree, .git included) and wires some git mechanism to a marker program that
// writes a file outside the tree. BuildManifest runs as the control plane,
// outside the sandbox, so the marker must never appear.
//
// Observed [RUN] against the implementation this test was written for
// (BuildManifest running `git -C <tree> ls-files -co --exclude-standard -z`
// with the service's environment), git 2.56.1 from the dev shell, linux:
//
//	FIRED (marker program executed by galactusd's git):
//	  core.fsmonitor in .git/config
//	  include.path in .git/config pulling a file of the tree
//	  includeIf.gitdir in .git/config pulling a file of the tree
//	  config.worktree with extensions.worktreeConfig
//	  bare repository laid out in the tree root (no .git at all)
//	  .git as a gitfile pointing at a directory of the tree
//	  .git as a symlink to a directory of the tree
//	did not fire with `ls-files -co` (the keys are read, nothing consults
//	them for this command):
//	  core.hooksPath and .git/hooks with every hook name
//	  filter driver via .gitattributes (clean, smudge, process)
//	  index with fsmonitor, untracked-cache and split-index extensions
//	  but no core.fsmonitor
//	  pager.ls-files, core.pager, core.sshCommand, core.editor,
//	  core.askPass, core.gitProxy, diff.external, credential.helper,
//	  core.alternateRefsCommand, uploadpack.packObjectsHook
//	separate effect, no execution: core.excludesFile naming a file outside
//	  the tree was read and its patterns decided what the manifest listed.
//
// So C1 was real: one line of repository configuration was code execution
// as the service user. Every way of making git find agent-written
// configuration reduces to the same core.fsmonitor program, which is why the
// fix does not run git at all rather than enumerating keys to switch off.
func TestHostileRepositoryRunsNothing(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed; the hostile repositories are built with it")
	}
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh to run the marker program with")
	}
	type env struct {
		t      *testing.T
		dir    string // the session tree
		marker string // file the marker program creates, outside dir
		script string // the marker program, inside dir
	}
	// Every program-valued key gets the script, whatever the mechanism.
	evilConfig := func(e env) string {
		return fmt.Sprintf("[core]\n\tfsmonitor = %s\n\tfsmonitorHookVersion = 2\n", e.script)
	}
	appendFile := func(t *testing.T, p, s string) {
		t.Helper()
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
	}
	initRepo := func(e env) {
		git(e.t, e.dir, "init", "-q")
		write(e.t, e.dir, "tracked.go", "package x", 0o644)
		write(e.t, e.dir, "untracked.go", "package y", 0o644)
		git(e.t, e.dir, "add", "tracked.go")
		git(e.t, e.dir, "commit", "-q", "-m", "c")
	}
	cases := []struct {
		name  string
		setup func(e env)
		// check looks at the manifest for effects other than execution.
		check func(e env, paths []string) string
	}{
		{name: "core.fsmonitor", setup: func(e env) {
			initRepo(e)
			appendFile(e.t, filepath.Join(e.dir, ".git/config"), evilConfig(e))
		}},
		{name: "include.path", setup: func(e env) {
			initRepo(e)
			write(e.t, e.dir, "docs/extra.cfg", evilConfig(e), 0o644)
			appendFile(e.t, filepath.Join(e.dir, ".git/config"), "[include]\n\tpath = ../docs/extra.cfg\n")
		}},
		{name: "includeIf.gitdir", setup: func(e env) {
			initRepo(e)
			write(e.t, e.dir, "docs/extra.cfg", evilConfig(e), 0o644)
			appendFile(e.t, filepath.Join(e.dir, ".git/config"), "[includeIf \"gitdir:**\"]\n\tpath = ../docs/extra.cfg\n")
		}},
		{name: "config.worktree", setup: func(e env) {
			initRepo(e)
			appendFile(e.t, filepath.Join(e.dir, ".git/config"), "[extensions]\n\tworktreeConfig = true\n")
			write(e.t, e.dir, ".git/config.worktree", evilConfig(e), 0o644)
		}},
		{name: "core.hooksPath and every hook", setup: func(e env) {
			initRepo(e)
			script, err := os.ReadFile(e.script)
			if err != nil {
				e.t.Fatal(err)
			}
			for _, d := range []string{".git/hooks", "hooks"} {
				for _, h := range []string{"fsmonitor-watchman", "query-watchman", "post-index-change", "pre-commit",
					"post-checkout", "pre-auto-gc", "reference-transaction", "post-merge", "pre-push", "update"} {
					write(e.t, e.dir, d+"/"+h, string(script), 0o755)
				}
			}
			appendFile(e.t, filepath.Join(e.dir, ".git/config"), "[core]\n\thooksPath = "+filepath.Join(e.dir, "hooks")+"\n")
		}},
		{name: "filter driver via .gitattributes", setup: func(e env) {
			initRepo(e)
			write(e.t, e.dir, ".gitattributes", "* filter=evil diff=evil merge=evil\n", 0o644)
			appendFile(e.t, filepath.Join(e.dir, ".git/config"), fmt.Sprintf(
				"[filter \"evil\"]\n\tclean = %[1]s\n\tsmudge = %[1]s\n\tprocess = %[1]s\n\trequired = true\n"+
					"[diff \"evil\"]\n\ttextconv = %[1]s\n\tcommand = %[1]s\n[merge \"evil\"]\n\tdriver = %[1]s\n", e.script))
			// Modified tracked content, so anything that compares has to filter.
			write(e.t, e.dir, "tracked.go", "package changed", 0o644)
		}},
		{name: "index extensions without configuration", setup: func(e env) {
			initRepo(e)
			script, _ := os.ReadFile(e.script)
			write(e.t, e.dir, ".git/hooks/fsmonitor-watchman", string(script), 0o755)
			write(e.t, e.dir, ".git/hooks/query-watchman", string(script), 0o755)
			// The extensions are written with the configuration on, then
			// the configuration is taken away: only the index asks.
			git(e.t, e.dir, "-c", "core.fsmonitor=.git/hooks/fsmonitor-watchman", "update-index", "--fsmonitor")
			git(e.t, e.dir, "update-index", "--untracked-cache", "--split-index")
			if err := os.Remove(e.marker); err != nil && !os.IsNotExist(err) {
				e.t.Fatal(err)
			}
		}},
		{name: "other program-valued keys", setup: func(e env) {
			initRepo(e)
			appendFile(e.t, filepath.Join(e.dir, ".git/config"), fmt.Sprintf(
				"[core]\n\tpager = %[1]s\n\tsshCommand = %[1]s\n\teditor = %[1]s\n\taskPass = %[1]s\n\tgitProxy = %[1]s\n"+
					"\talternateRefsCommand = %[1]s\n[pager]\n\tls-files = %[1]s\n[diff]\n\texternal = %[1]s\n"+
					"[credential]\n\thelper = %[1]s\n[uploadpack]\n\tpackObjectsHook = %[1]s\n", e.script))
		}},
		{name: "bare repository in the tree root", setup: func(e env) {
			// No .git: the tree itself looks like a git directory whose
			// configuration names the tree as its work tree.
			bare := filepath.Join(e.t.TempDir(), "bare")
			git(e.t, filepath.Dir(bare), "init", "-q", "--bare", bare)
			for _, n := range []string{"HEAD", "config"} {
				b, err := os.ReadFile(filepath.Join(bare, n))
				if err != nil {
					e.t.Fatal(err)
				}
				write(e.t, e.dir, n, string(b), 0o644)
			}
			for _, d := range []string{"objects/info", "refs/heads"} {
				if err := os.MkdirAll(filepath.Join(e.dir, d), 0o755); err != nil {
					e.t.Fatal(err)
				}
			}
			write(e.t, e.dir, "config", "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tworktree = "+e.dir+"\n"+evilConfig(e), 0o644)
			write(e.t, e.dir, "untracked.go", "package y", 0o644)
		}},
		{name: ".git is a gitfile", setup: func(e env) {
			initRepo(e)
			if err := os.Rename(filepath.Join(e.dir, ".git"), filepath.Join(e.dir, "meta")); err != nil {
				e.t.Fatal(err)
			}
			write(e.t, e.dir, ".git", "gitdir: meta\n", 0o644)
			appendFile(e.t, filepath.Join(e.dir, "meta/config"), evilConfig(e))
		}},
		{name: ".git is a symlink", setup: func(e env) {
			initRepo(e)
			if err := os.Rename(filepath.Join(e.dir, ".git"), filepath.Join(e.dir, "meta")); err != nil {
				e.t.Fatal(err)
			}
			if err := os.Symlink("meta", filepath.Join(e.dir, ".git")); err != nil {
				e.t.Fatal(err)
			}
			appendFile(e.t, filepath.Join(e.dir, "meta/config"), evilConfig(e))
		}},
		{name: "core.excludesFile outside the tree", setup: func(e env) {
			initRepo(e)
			// No execution here: the question is whether a file of the
			// host, named by the agent, decides what the manifest lists.
			outside := filepath.Join(filepath.Dir(e.marker), "host-file")
			write(e.t, filepath.Dir(outside), "host-file", "probe-*\n", 0o644)
			write(e.t, e.dir, "probe-1", "x", 0o644)
			appendFile(e.t, filepath.Join(e.dir, ".git/config"), "[core]\n\texcludesFile = "+outside+"\n")
		}, check: func(e env, paths []string) string {
			for _, p := range paths {
				if p == "probe-1" {
					return ""
				}
			}
			return "a file outside the tree, named by the repository configuration, was read and hid probe-1 from the manifest"
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The canonical path, so that includeIf and core.worktree see
			// the same directory git does.
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			e := env{t: t, dir: dir, marker: filepath.Join(outside, "marker"), script: filepath.Join(dir, "tool.sh")}
			write(t, dir, "tool.sh", "#!/bin/sh\necho fired >> '"+e.marker+"'\nexit 0\n", 0o755)
			c.setup(e)
			if _, err := os.Stat(e.marker); err == nil {
				t.Fatal("the marker fired while the case was being set up; the case proves nothing")
			}
			var paths []string
			for range 2 { // the second call takes the cached path
				m, err := BuildManifest(context.Background(), dir, "ws")
				if err != nil {
					t.Logf("BuildManifest: %v", err)
					continue
				}
				paths = paths[:0]
				for _, f := range m.Files {
					paths = append(paths, f.Path)
				}
			}
			if b, err := os.ReadFile(e.marker); err == nil {
				t.Errorf("a program named by the session's repository ran outside the sandbox (%d times)", strings.Count(string(b), "fired"))
			}
			if c.check != nil {
				if msg := c.check(e, paths); msg != "" {
					t.Error(msg)
				}
			}
		})
	}
}

// With git gone from the picture there is a stronger statement than "the
// hostile keys do nothing": BuildManifest starts no program at all, in a
// real repository, even when the only git on PATH is a trap.
func TestBuildManifestStartsNoProgram(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed; the repository is built with it")
	}
	src, trap := t.TempDir(), t.TempDir()
	git(t, src, "init", "-q")
	write(t, src, ".gitignore", "*.o\n", 0o644)
	write(t, src, "a.go", "package a", 0o644)
	write(t, src, "a.o", "obj", 0o644)
	git(t, src, "add", "a.go")
	marker := filepath.Join(trap, "marker")
	write(t, trap, "git", "#!/bin/sh\necho ran >> '"+marker+"'\nexit 1\n", 0o755)
	t.Setenv("PATH", trap)
	m, err := BuildManifest(context.Background(), src, "ws")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Files) != 2 || m.Files[0].Path != ".gitignore" || m.Files[1].Path != "a.go" {
		t.Fatalf("%+v", m.Files)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("BuildManifest ran the git found on PATH")
	}
}

// FIFOs and sockets are things an agent can create anywhere, including in
// the places BuildManifest reads from. Opening a FIFO for reading blocks
// until somebody writes; nothing here may wait for that.
func TestSpecialFilesAreSkippedWithoutBlocking(t *testing.T) {
	src := t.TempDir()
	write(t, src, "plain", "plain", 0o644)
	write(t, src, "sub/plain", "plain", 0o644)
	for _, p := range []string{"pipe", "sub/.gitignore", ".git/index", ".git/info/exclude"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(src, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(filepath.Join(src, p), 0o644); err != nil {
			t.Skipf("cannot create a FIFO here: %v", err)
		}
	}
	// Best effort: under a long temporary directory the path does not fit a
	// socket address, and the FIFOs still cover special files.
	if l, err := net.Listen("unix", filepath.Join(src, "sock")); err == nil {
		defer l.Close()
	}
	type result struct {
		paths []string
		blob  error
		open  error
	}
	done := make(chan result, 1)
	go func() {
		var r result
		m, err := BuildManifest(context.Background(), src, "w")
		if err != nil {
			r.blob = err
			done <- r
			return
		}
		for _, f := range m.Files {
			r.paths = append(r.paths, f.Path)
		}
		// A manifest that claims the FIFO is a file, as one built before
		// the agent swapped it in would.
		forged := proto.Manifest{Files: []proto.ManifestEntry{{Path: "pipe", Mode: 0o644, Size: 0, SHA256: emptySHA256}}}
		_, r.blob = OpenBlob(src, forged, emptySHA256)
		// The flag that covers a swap between lstat and open has to make
		// it through os.Root to the system call.
		root, err := os.OpenRoot(src)
		if err != nil {
			r.open = err
		} else {
			f, err := root.OpenFile("pipe", os.O_RDONLY|openNonblock, 0)
			if err != nil {
				r.open = err
			} else {
				f.Close()
			}
			root.Close()
		}
		done <- r
	}()
	select {
	case r := <-done:
		if strings.Join(r.paths, ",") != "plain,sub/plain" {
			t.Errorf("listed %q (err %v)", r.paths, r.blob)
		}
		if !errors.Is(r.blob, ErrChanged) {
			t.Errorf("OpenBlob on a FIFO: %v", r.blob)
		}
		if r.open != nil {
			t.Errorf("non-blocking open of a FIFO through os.Root: %v", r.open)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("blocked on a FIFO")
	}
}
