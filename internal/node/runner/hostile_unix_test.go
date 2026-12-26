//go:build linux || darwin

package runner

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// What a job can do to the helper outside of its walls through the
// directories the two share.

func mustWrite(t *testing.T, p, text string) os.FileInfo {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

// within fails the test when f is still busy after d.
func within(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not end", what)
	}
}

func TestFlakeShadowParentIsLink(t *testing.T) {
	for name, target := range map[string]func(root string) string{
		"outside":           func(root string) string { return filepath.Join(root, "outside") },
		"in the workspace":  func(string) string { return "../home" },
		"relative, outside": func(string) string { return "../../outside" },
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			tree := filepath.Join(root, "ws", "tree")
			mustWrite(t, filepath.Join(tree, "flake.nix"), "{}")
			mustWrite(t, filepath.Join(root, "outside", "id"), "secret")
			mustWrite(t, filepath.Join(root, "ws", "home", "id"), "secret")
			os.Symlink(target(root), filepath.Join(tree, "src"))
			shadow, err := (&Runner{}).flakeShadow(tree, []string{"flake.nix", "src/id"})
			if err != nil {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(filepath.Join(shadow, "src", "id")); err == nil {
				t.Fatalf("the shadow shows %q", b)
			}
			if _, err := os.Stat(filepath.Join(shadow, "flake.nix")); err != nil {
				t.Fatal("the rest of the source is missing:", err)
			}
		})
	}
}

// A job swaps a directory of the tree for a link and back while the helper
// links the sources, and another one watches the shadow all the time.
func TestFlakeShadowRace(t *testing.T) {
	root := t.TempDir()
	tree := filepath.Join(root, "ws", "tree")
	mine := mustWrite(t, filepath.Join(tree, "src", "id"), "mine")
	mustWrite(t, filepath.Join(root, "outside", "id"), "secret")
	mustWrite(t, filepath.Join(root, "ws", "home", "id"), "secret")
	os.Symlink(filepath.Join(root, "outside"), filepath.Join(tree, "far"))
	os.Symlink("../home", filepath.Join(tree, "near"))
	shadow := filepath.Join(root, "ws", "flake-src")

	stop := make(chan struct{})
	var wg sync.WaitGroup
	loop := func(f func()) {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					f()
				}
			}
		})
	}
	src, away := filepath.Join(tree, "src"), filepath.Join(tree, "away")
	loop(func() {
		for _, link := range []string{"far", "near"} {
			l := filepath.Join(tree, link)
			os.Rename(src, away)
			os.Rename(l, src)
			time.Sleep(5 * time.Microsecond)
			os.Rename(src, l)
			os.Rename(away, src)
			time.Sleep(5 * time.Microsecond)
		}
	})
	seen := func() {
		if fi, err := os.Lstat(filepath.Join(shadow, "src", "id")); err == nil && !os.SameFile(fi, mine) {
			t.Error("a file from outside of the tree is in the shadow")
		}
	}
	loop(seen)
	r := &Runner{}
	linked := 0
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end) && !t.Failed(); {
		os.RemoveAll(filepath.Join(shadow, "src"))
		if _, err := r.flakeShadow(tree, []string{"src/id"}); err != nil {
			t.Error(err)
		}
		seen()
		if _, err := os.Lstat(filepath.Join(shadow, "src", "id")); err == nil {
			linked++
		}
	}
	close(stop)
	wg.Wait()
	if linked == 0 {
		t.Error("the file was never linked, so the race was not run")
	}
	if left, _ := filepath.Glob(filepath.Join(root, "ws", ".flake-src-*")); len(left) > 0 {
		t.Errorf("left behind: %q", left)
	}
}

func TestFlakeShadowKeepsFiles(t *testing.T) {
	tree := filepath.Join(t.TempDir(), "tree")
	mustWrite(t, filepath.Join(tree, "a", "b", "tool.sh"), "#!/bin/sh")
	os.Chmod(filepath.Join(tree, "a", "b", "tool.sh"), 0o755)
	os.Symlink("a/b", filepath.Join(tree, "dir"))
	r := &Runner{}
	files := []string{"a/b/tool.sh", "dir"}
	shadow, err := r.flakeShadow(tree, files)
	if err != nil {
		t.Fatal(err)
	}
	stat := func(name string) os.FileInfo {
		fi, err := os.Lstat(filepath.Join(shadow, name))
		if err != nil {
			t.Fatal(err)
		}
		return fi
	}
	tool, link := stat("a/b/tool.sh"), stat("dir")
	if tool.Mode().Perm() != 0o755 || link.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("modes %v and %v", tool.Mode(), link.Mode())
	}
	if _, err := r.flakeShadow(tree, files); err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(tool, stat("a/b/tool.sh")) || !os.SameFile(link, stat("dir")) {
		t.Fatal("unchanged files were made again")
	}
	// Files and directories take each other's place.
	os.RemoveAll(filepath.Join(tree, "a"))
	os.Remove(filepath.Join(tree, "dir"))
	mustWrite(t, filepath.Join(tree, "a"), "a file now")
	mustWrite(t, filepath.Join(tree, "dir", "x"), "a directory now")
	if _, err := r.flakeShadow(tree, []string{"a", "dir/x"}); err != nil {
		t.Fatal(err)
	}
	if !stat("a").Mode().IsRegular() || !stat("dir").IsDir() || !stat("dir/x").Mode().IsRegular() {
		t.Fatal("the shadow did not follow the tree")
	}
}

func TestNixEnvKeyHostileFiles(t *testing.T) {
	tree := t.TempDir()
	mustWrite(t, filepath.Join(tree, "flake.nix"), "{}")
	mustWrite(t, filepath.Join(tree, "sub", "flake.nix"), "{}")
	key := func() (k string) {
		within(t, 20*time.Second, "the key", func() { k = nixEnvKey("nix", tree, tree, []string{"flake.nix"}) })
		return k
	}
	plain := key()
	toolchain := filepath.Join(tree, "rust-toolchain")
	os.Symlink("/dev/zero", toolchain)
	if key() != plain {
		t.Error("a device counts")
	}
	os.Remove(toolchain)
	if err := unix.Mkfifo(toolchain, 0o600); err != nil {
		t.Fatal(err)
	}
	if key() != plain {
		t.Error("a FIFO counts")
	}
	// Links inside of the tree are ordinary.
	os.Remove(toolchain)
	mustWrite(t, filepath.Join(tree, "ci", "toolchain"), "1.90")
	os.Symlink("ci/toolchain", toolchain)
	old := key()
	mustWrite(t, filepath.Join(tree, "ci", "toolchain"), "1.91")
	if old == plain || key() == old {
		t.Error("a linked toolchain file does not count")
	}
	if nixEnvKey("nix", tree, filepath.Join(tree, "sub"), nil) == plain {
		t.Error("the flake's directory does not count")
	}
}

func TestHostileUsageFile(t *testing.T) {
	r := newRunner(t, Config{Mode: "native", Limiter: "soft"})
	rec := newRecorder()
	for id, script := range map[string]string{
		"usage-zero": `ln -s /dev/zero ../run/usage-zero/usage.json`,
		"usage-fifo": `mkfifo ../run/usage-fifo/usage.json`,
		"usage-huge": `dd if=/dev/zero of=../run/usage-huge/usage.json bs=1048576 count=0 seek=100000 2>/dev/null`,
	} {
		if err := r.Start(sh(id, script), rec); err != nil {
			t.Fatal(err)
		}
		if e := rec.wait(t, id, 30*time.Second); e.ExitCode != 0 || e.CPUSeconds > 60 {
			t.Errorf("%s: %+v %s", id, e, rec.output(id, "stderr"))
		}
	}
	if err := r.Start(sh("usage-real", `echo '{"cpu_seconds":1234}' >../run/usage-real/usage.json`), rec); err != nil {
		t.Fatal(err)
	}
	if e := rec.wait(t, "usage-real", 30*time.Second); e.CPUSeconds != 1234 {
		t.Errorf("an ordinary usage file is not read: %+v", e)
	}
}

func TestEnvCacheBehindLink(t *testing.T) {
	root := t.TempDir()
	home, outside := filepath.Join(root, "home"), filepath.Join(root, "outside")
	mustWrite(t, filepath.Join(outside, "key"), "k")
	os.MkdirAll(filepath.Join(home, ".cache"), 0o755)
	cache := filepath.Join(".cache", "galactus-nix-env")
	os.Symlink(outside, filepath.Join(home, cache))
	if err := removeWithin(home, filepath.Join(cache, "key")); err == nil {
		t.Error("no error")
	}
	if _, err := os.Stat(filepath.Join(outside, "key")); err != nil {
		t.Error("a file outside of the home was removed:", err)
	}
	os.Remove(filepath.Join(home, cache))
	unix.Mkfifo(filepath.Join(home, cache), 0o600)
	within(t, 10*time.Second, "looking into a FIFO", func() { nixEnvCached(home, cache, "k") })
	os.Remove(filepath.Join(home, cache))
	os.Mkdir(filepath.Join(home, cache), 0o755)
	unix.Mkfifo(filepath.Join(home, cache, "key"), 0o600)
	within(t, 10*time.Second, "reading a FIFO", func() { nixEnvCached(home, cache, "k") })
	if err := removeWithin(home, filepath.Join(cache, "key")); err != nil {
		t.Error(err)
	}
}

// A job without a terminal must not inherit the one the helper was started in.
func TestJobHasOwnSession(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	io_, err := setupStdio(cmd, false, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer io_.closeParent()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	io_.closeChild()
	pid := cmd.Process.Pid
	sid, err := unix.Getsid(pid)
	if err != nil || sid != pid {
		t.Errorf("session %d (%v), want its own, %d", sid, err, pid)
	}
	if pgid, err := unix.Getpgid(pid); err != nil || pgid != pid {
		t.Errorf("process group %d (%v), want its own, %d", pgid, err, pid)
	}
	killGroup(pid, unix.SIGKILL)
	cmd.Wait()
}

func TestEnvMain(t *testing.T) {
	file := filepath.Join(t.TempDir(), "environment")
	want := "# not a comment\nsecond line = \"quoted\" \\ $HOME \xff "
	if err := writeEnv(file, map[string]string{"JOB_VALUE": want, "EMPTY": "", "PATH": "/job/bin"}); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	cmd := exec.Command(os.Args[0], helperEnv, file, "--", "/bin/sh", "-c", `printf '%s|%s|%s|%s' "$JOB_VALUE" "${EMPTY-unset}" "$PATH" "$KEPT"`)
	cmd.Env = append(os.Environ(), "KEPT=kept", "PATH=/image/bin")
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != want+"||/job/bin|kept" {
		t.Errorf("%v: %q", err, out)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("the file is still there")
	}
}

func TestSingleUserNixNote(t *testing.T) {
	root := t.TempDir()
	if n := singleUserNixNote(root); n != "" {
		t.Error("without Nix:", n)
	}
	os.Mkdir(filepath.Join(root, "store"), 0o755)
	n := singleUserNixNote(root)
	if !strings.Contains(n, "single user") {
		t.Errorf("without a daemon: %q", n)
	}
	for isolation, want := range map[string]bool{IsolatedContainer: true, IsolatedSandbox: true, NotIsolated: false} {
		r := &Runner{storeNote: n, launchers: &launchers{auto: claims(isolation), none: always(claims(isolation)), standard: never("no"), strong: never("no")}}
		if got := strings.Contains(strings.Join(r.Info().Notes, "\n"), n); got != want {
			t.Errorf("%s: noted %v", isolation, got)
		}
	}
	mustWrite(t, filepath.Join(root, "var/nix/daemon-socket/socket"), "")
	if n := singleUserNixNote(root); n != "" {
		t.Error("with a daemon:", n)
	}
}

// claims is a launcher that only says how it isolates.
type claims string

func (c claims) info() Info   { return Info{Isolation: string(c)} }
func (c claims) rusage() bool { return false }
func (c claims) prepare(launchSpec) (*exec.Cmd, control, error) {
	return nil, nil, exec.ErrNotFound
}
