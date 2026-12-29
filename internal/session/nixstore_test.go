package session

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/sandbox"
	"github.com/megakuul/galactus/internal/storage"
)

// sh runs a script the way a session's processes run and returns what it
// printed.
func (h *harness) sh(id, script string) string {
	h.t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		h.t.Skip("bash not installed")
	}
	if bash, err = filepath.EvalSymlinks(bash); err != nil {
		h.t.Fatal(err)
	}
	p, err := h.m.sb.Start(h.m.lookup(id).spec([]string{bash, "-c", "exec 2>&1\n" + script}, nil, nil))
	if err != nil {
		h.t.Fatal(err)
	}
	p.Stdin().Close()
	go io.Copy(io.Discard, p.Stderr())
	stop := time.AfterFunc(time.Minute, p.Kill)
	defer stop.Stop()
	b, _ := io.ReadAll(p.Stdout())
	p.Wait()
	return string(b)
}

// TestSharedNixStore runs the real nix in two sessions of a project.
func TestSharedNixStore(t *testing.T) { testSharedNixStore(t, false) }

func TestNixStoreOnDisk(t *testing.T) { testSharedNixStore(t, true) }

// addDisk gives the server a further disk, which new directories go to.
func (h *harness) addDisk() (dir string) {
	h.t.Helper()
	dir = filepath.Join(h.root, "disks", "one", "galactus")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	if s, err := storage.Stat(dir); err != nil || s.Free < 5<<30 {
		h.t.Skipf("the temporary directory has too little room to pass for a disk: %d bytes, %v", s.Free, err)
	}
	h.m.disks = storage.New(h.cfg.DataDir, filepath.Join(h.root, "disks"))
	return dir
}

func (h *harness) isLink(path string) bool {
	h.t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		h.t.Fatal(err)
	}
	return fi.Mode()&os.ModeSymlink != 0
}

func testSharedNixStore(t *testing.T, onDisk bool) {
	requireGit(t)
	sb := config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}} // the fake CLI
	if _, err := sandbox.New(sb, nil); errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("bubblewrap not usable here: %v", err)
	}
	if _, err := exec.LookPath("nix-daemon"); err != nil {
		t.Skip("nix not installed")
	}
	h := newHarness(t, sb)
	if onDisk {
		h.addDisk()
	}
	session := func(project string) core.Session {
		s := h.start(core.StartSession{ProjectID: project, Prompt: "say:done"})
		h.waitState(s.ID, core.SessionIdle)
		if h.m.lookup(s.ID).nix == nil {
			t.Skip("the temporary directory has too long a path for sockets")
		}
		return s
	}
	a, b := session("p1"), session("p1")
	const build = `nix --extra-experimental-features nix-command build --offline --no-link --print-out-paths --impure --expr '
derivation { name = "shared"; system = builtins.currentSystem; builder = "/bin/sh"; args = [ "-c" "SCRIPT" ]; }'`
	const plain = "echo made > $out"
	root, _ := h.m.lookup(a.ID).nix.dirs()
	if h.isLink(h.m.projectCache("p1")) != onDisk {
		t.Fatal("the store is on the wrong disk")
	}
	out := h.sh(a.ID, strings.Replace(build, "SCRIPT", plain, 1))
	if !strings.Contains(out, "building '") {
		if strings.Contains(out, "namespace") || strings.Contains(out, "ermission") || strings.Contains(out, "ermitted") {
			t.Skipf("nix cannot build in a sandbox here: %s", out)
		}
		t.Fatalf("the first build: %s", out)
	}
	if out := h.sh(b.ID, strings.Replace(build, "SCRIPT", plain, 1)); strings.Contains(out, "building '") || !strings.Contains(out, "-shared") {
		t.Errorf("the second session did not get what the first one built: %s", out)
	}
	if out := h.sh(b.ID, "cat "+root+"/nix/store/*-shared; ls $HOME/.local/share/nix"); !strings.Contains(out, "made") || !strings.Contains(out, "No such file") {
		t.Errorf("the store as a session sees it: %s", out)
	}

	// Sessions, and what they have built, cannot change the store, and the
	// daemon does as it was told, not as its client wants.
	if out := h.sh(b.ID, "echo x > "+root+"/nix/store/evil; rm -rf "+root+"/nix/store/*-shared; nix --extra-experimental-features nix-command store info"); !strings.Contains(out, "Read-only file system") || !strings.Contains(out, "Trusted: 0") {
		t.Errorf("a session wrote to the store or is trusted: %s", out)
	}
	h.sh(b.ID, strings.Replace(strings.Replace(build, "SCRIPT", "echo x > "+root+"/nix/store/evil; echo y > $out", 1), "--offline", "--offline --option sandbox false --option sandbox-fallback true", 1))
	if left, _ := filepath.Glob(filepath.Join(root, "nix", "store", "evil")); len(left) > 0 {
		t.Error("a build wrote to the store")
	}
	if left, _ := filepath.Glob(filepath.Join(root, "nix", "store", "*-shared")); len(left) == 0 {
		t.Error("a session deleted from the store")
	}
	// It is not left with the host's daemon either.
	if out := h.sh(a.ID, "ls /nix/var/nix/daemon-socket"); !strings.Contains(out, "No such file") {
		t.Errorf("the host's daemon can be seen: %s", out)
	}

	// What a build takes counts for the session, and can be stopped alone.
	built := make(chan string, 1)
	go func() {
		built <- h.sh(b.ID, strings.Replace(strings.Replace(build, "SCRIPT", "while :; do :; done", 1), `"shared"`, `"busy"`, 1))
	}()
	stopped := false
	for deadline := time.Now().Add(20 * time.Second); !stopped && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		table, err := sandbox.Look()
		if err != nil {
			t.Fatal(err)
		}
		c := h.m.capacity
		c.mu.Lock()
		for p, r := range c.procs {
			for _, x := range p.Usage(table).Commands {
				if r.id == b.ID && x.CPU > 200*time.Millisecond {
					stopped = p.Stop(x, "stopped") == nil
				}
			}
		}
		c.mu.Unlock()
	}
	if !stopped {
		t.Error("a build was not seen among the session's commands")
	}
	select {
	case out := <-built:
		if !strings.Contains(out, "failed") {
			t.Errorf("the build that was stopped: %s", out)
		}
	case <-time.After(30 * time.Second):
		t.Error("the build went on")
	}

	if err := h.m.Close(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if out := h.sh(b.ID, "cat "+root+"/nix/store/*-shared"); !strings.Contains(out, "made") {
		t.Errorf("the store went with the first session: %s", out)
	}
	if _, err := os.Stat(filepath.Join(h.base(a.ID), "nx.sock")); !os.IsNotExist(err) {
		t.Errorf("the socket of the closed session: %v", err)
	}
	h.shutdown(h.m)
	h.waitNoProcesses()
}

// Sessions of a project share the Go caches, those of another do not see them.
func TestSharedGoCaches(t *testing.T) {
	requireGit(t)
	sb := config.Sandbox{ExtraROPaths: []string{filepath.Dir(os.Args[0])}}
	if _, err := sandbox.New(sb, nil); errors.Is(err, sandbox.ErrUnavailable) {
		t.Skipf("bubblewrap not usable here: %v", err)
	}
	h := newHarness(t, sb)
	var ids []string
	for _, project := range []string{"p1", "p1", "p2"} {
		s := h.start(core.StartSession{ProjectID: project, Prompt: "say:done"})
		h.waitState(s.ID, core.SessionIdle)
		ids = append(ids, s.ID)
	}
	first := h.m.projectCache("p1")
	h.sh(ids[0], `echo built > "$GOCACHE/a"; echo module > "$GOMODCACHE/b"`)
	if out := h.sh(ids[1], `cat "$GOCACHE/a" "$GOMODCACHE/b"`); out != "built\nmodule\n" {
		t.Errorf("the second session sees %q", out)
	}
	if out := h.sh(ids[2], `ls "$GOCACHE" "$GOMODCACHE"; cat `+first+`/go-build/a`); strings.Contains(out, "built") || !strings.Contains(out, "No such file") {
		t.Errorf("a session of another project sees %q", out)
	}
}

// What a project's sessions shared goes when nobody has used it for the time
// the files of a session are kept.
func TestSweepCaches(t *testing.T) { testSweepCaches(t, false) }

func TestSweepCachesOnDisk(t *testing.T) { testSweepCaches(t, true) }

func testSweepCaches(t *testing.T, onDisk bool) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	var disk string
	if onDisk {
		disk = h.addDisk()
	}
	s := h.start(core.StartSession{Prompt: "say:done"})
	h.waitState(s.ID, core.SessionIdle)
	h.shutdown(h.m)
	dir := h.m.projectCache("p1")
	if h.isLink(dir) != onDisk {
		t.Fatal("the caches are on the wrong disk")
	}
	if onDisk {
		// How old the link is does not count.
		link := time.Now().Add(-30 * 24 * time.Hour)
		if out, err := exec.Command("touch", "-h", "-d", link.UTC().Format("2006-01-02T15:04:05Z"), dir).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	pkg := filepath.Join(dir, "nix", "root", "nix", "store", "abc")
	os.MkdirAll(pkg, 0o755)
	os.WriteFile(filepath.Join(pkg, "f"), []byte("x"), 0o444)
	os.Chmod(pkg, 0o555)
	half := filepath.Join(h.cfg.CachesDir(), removingPrefix+"p2")
	os.MkdirAll(half, 0o755)

	old := time.Now().Add(-8 * 24 * time.Hour)
	os.Chtimes(dir, old, old)
	has := func(want bool, why string) {
		t.Helper()
		if err := h.m.sweepCaches(ctx, 7); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(pkg); (err == nil) != want {
			t.Errorf("%s: %v", why, err)
		}
	}
	has(true, "a session is open")
	got, _ := h.store.GetSession(ctx, s.ID)
	got.State = core.SessionClosed
	_ = h.store.PutSession(ctx, got)
	os.Chtimes(dir, time.Now(), time.Now())
	has(true, "used just now")
	os.Chtimes(dir, old, old)
	has(false, "nobody used it for a week")
	if _, err := os.Stat(half); !os.IsNotExist(err) {
		t.Errorf("an interrupted deletion was not finished: %v", err)
	}
	if onDisk {
		if left, _ := filepath.Glob(filepath.Join(disk, "caches-p1-*")); len(left) > 0 {
			t.Errorf("left on the disk: %v", left)
		}
	}
}

// The button deletes the caches of what is at rest, whatever its state, and
// leaves alone what a process may be using.
func TestCleanUnusedCaches(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	var ids []string
	for _, project := range []string{"p1", "p2"} {
		s := h.start(core.StartSession{ProjectID: project, Prompt: "say:done"})
		h.waitState(s.ID, core.SessionIdle)
		ids = append(ids, s.ID)
	}
	file := func(parts ...string) string {
		p := filepath.Join(parts...)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	there := func(want bool, paths ...string) {
		t.Helper()
		for _, p := range paths {
			if _, err := os.Stat(p); (err == nil) != want {
				t.Errorf("%s: %v, should be there: %v", p, err, want)
			}
		}
	}
	busyHome, busyShared := file(h.base(ids[0]), "home", ".cache", "f"), file(h.m.projectCache("p1"), "go-build", "f")
	restHome, restShared := file(h.base(ids[1]), "home", ".cache", "f"), file(h.m.projectCache("p2"), "go-build", "f")
	mine, upload := file(h.base(ids[1]), "home", "notes"), file(h.base(ids[1]), "uploads", "f")

	// Whatever the fake CLIs are doing, the first is at work, the second not.
	h.m.cleanup.busyMu.Lock()
	h.m.cleanup.busy = map[string]int{ids[0]: 1, "p1": 1}
	h.m.cleanup.busyMu.Unlock()
	got, err := h.m.CleanCaches(ctx)
	if err != nil || got.AtWork != 1 || got.FreedBytes == 0 {
		t.Errorf("%+v, %v", got, err)
	}
	there(true, busyHome, busyShared, mine, upload)
	there(false, restHome, restShared)
	if left, _ := filepath.Glob(filepath.Join(h.base(ids[1]), removingPrefix+"*")); len(left) > 0 {
		t.Errorf("left %v", left)
	}
}

// While space is short the caches of a project at work go when its last
// process ends; after the button, and long after a shortage, they stay.
func TestCachesGoWhenProjectRests(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	cleanMain := func(ctx context.Context) (core.CacheCleanup, error) { return h.m.CleanDisk(ctx, "") }
	for i, c := range []struct {
		clean func(context.Context) (core.CacheCleanup, error)
		age   time.Duration
		stays bool
	}{{cleanMain, 0, false}, {h.m.CleanCaches, 0, true}, {cleanMain, owedFor, true}} {
		h.m.cleanup.busyMu.Lock()
		h.m.cleanup.owed = nil
		h.m.cleanup.busyMu.Unlock()
		f := filepath.Join(h.m.projectCache("p1"), "go-build", "f")
		os.MkdirAll(filepath.Dir(f), 0o755)
		os.WriteFile(f, []byte("x"), 0o600)
		h.m.countProcess("s1", "p1", 1)
		h.m.countProcess("s2", "p1", 1)
		if _, err := c.clean(ctx); err != nil {
			t.Fatal(err)
		}
		h.m.cleanup.busyMu.Lock()
		if at, ok := h.m.cleanup.owed["p1"]; ok {
			h.m.cleanup.owed["p1"] = at.Add(-c.age)
		}
		h.m.cleanup.busyMu.Unlock()
		there := func() bool { _, err := os.Stat(f); return err == nil }
		h.m.countProcess("s1", "p1", -1)
		time.Sleep(20 * time.Millisecond)
		if !there() {
			t.Fatalf("%d: deleted while a process runs", i)
		}
		h.m.countProcess("s2", "p1", -1)
		if c.stays {
			time.Sleep(50 * time.Millisecond)
			if !there() {
				t.Errorf("%d: deleted", i)
			}
			continue
		}
		for end := time.Now().Add(5 * time.Second); there(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%d: still there", i)
			}
		}
	}
}

// Caches on a further disk: a shortage there deletes them, one on the main
// disk does not, and they are made again on the disk with room.
func TestCleanCachesOnDisk(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	disk := h.addDisk()
	s := h.start(core.StartSession{Prompt: "say:done"})
	h.waitState(s.ID, core.SessionIdle)
	shared := filepath.Join(h.m.projectCache("p1"), "go-build", "f")
	home := filepath.Join(h.base(s.ID), "home", ".cache", "f")
	for _, p := range []string{shared, home} {
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.m.cleanup.busyMu.Lock()
	h.m.cleanup.busy = nil // whatever the fake CLI is doing
	h.m.cleanup.busyMu.Unlock()
	if got, err := h.m.CleanDisk(ctx, ""); err != nil || got.FreedBytes != 0 {
		t.Errorf("for the main disk: %+v, %v", got, err)
	}
	if _, err := os.Stat(shared); err != nil {
		t.Errorf("deleted although it is on another disk: %v", err)
	}
	if got, err := h.m.CleanDisk(ctx, disk); err != nil || got.FreedBytes == 0 {
		t.Errorf("for the disk they are on: %+v, %v", got, err)
	}
	for _, p := range []string{shared, home} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s: %v", p, err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(disk, "caches-*")); len(left) > 0 {
		t.Errorf("left on the disk: %v", left)
	}
	h.m.lookup(s.ID).makeGoCaches()
	if !h.isLink(h.m.projectCache("p1")) {
		t.Error("made again on the main disk")
	}
}

// Processes are counted from start to end, and find the shared caches even
// if those were deleted after their spec was made.
func TestProcessesAreCounted(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:done"})
	h.waitState(s.ID, core.SessionIdle)
	r := h.m.lookup(s.ID)
	busy := func(id string) int {
		h.m.cleanup.busyMu.Lock()
		defer h.m.cleanup.busyMu.Unlock()
		return h.m.cleanup.busy[id]
	}
	// The hook that runs after a turn may not have ended yet.
	before := busy(s.ID)
	for quiet := 0; quiet < 20; quiet++ {
		time.Sleep(2 * time.Millisecond)
		if now := busy(s.ID); now != before {
			before, quiet = now, 0
		}
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	spec := r.spec([]string{sh, "-c", "exec sleep 60"}, nil, nil)
	os.RemoveAll(h.m.projectCache("p1"))
	p, err := r.startProcess(spec)
	if err != nil {
		t.Fatal(err)
	}
	if busy(s.ID) != before+1 || busy("p1") != before+1 {
		t.Errorf("busy: %d and %d, before %d", busy(s.ID), busy("p1"), before)
	}
	if _, err := os.Stat(filepath.Join(h.m.projectCache("p1"), "go-mod")); err != nil {
		t.Error(err)
	}
	p.Kill()
	p.Wait()
	for end := time.Now().Add(5 * time.Second); busy("p1") != before; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("still %d after the end", busy("p1"))
		}
	}
}
