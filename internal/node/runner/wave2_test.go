package runner

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

func writeFile(t *testing.T, path string, size int) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, bytes.Repeat([]byte{0xa5}, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestWorkspaceGC: least recently used workspaces go first, only as many as
// the budget needs, and never one with a running job.
func TestWorkspaceGC(t *testing.T) {
	skipWindows(t)
	r := newRunner(t, Config{Mode: "native", Limiter: "soft"})
	root := r.cfg.WorkRoot
	rec := newRecorder()
	// Four workspaces of about 1 MiB each, used in the order a, b, c, d.
	for i, ws := range []string{"a", "b", "c", "d"} {
		tree, _ := r.WorkspaceDir(ws)
		writeFile(t, filepath.Join(tree, "data"), 1<<20)
		// A read-only directory, as Go's module cache leaves them.
		ro := filepath.Join(filepath.Dir(tree), "home", "go", "pkg")
		writeFile(t, filepath.Join(ro, "f"), 10)
		os.Chmod(ro, 0o555)
		t.Cleanup(func() { os.Chmod(ro, 0o755) })
		spec := sh("job-"+ws, "true")
		spec.WorkspaceID = ws
		if err := r.Start(spec, rec); err != nil {
			t.Fatal(err)
		}
		if e := rec.wait(t, "job-"+ws, 20*time.Second); e.ExitCode != 0 {
			t.Fatalf("%+v", e)
		}
		// Distinct, ordered times of use without sleeping.
		when := time.Now().Add(time.Duration(i-10) * time.Hour)
		os.Chtimes(filepath.Join(root, ws, lastUsedName), when, when)
	}
	// A job starts in the oldest workspace, which makes it the most
	// recently used one, and in use.
	busy := sh("busy", "echo up; sleep 100")
	busy.WorkspaceID = "a"
	r.Start(busy, rec)
	waitFor(t, 10*time.Second, "the busy job", func() bool { return rec.output("busy", "stdout") != "" })

	// Dry run first: nothing may change.
	ws, err := GC(root, GCOptions{Budget: 2<<20 + 512<<10, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "b")); err != nil {
		t.Fatal("a dry run removed a workspace")
	}
	// Budget for two and a half: b and c go (oldest
	// first), d and a stay.
	ws, err = GC(root, GCOptions{Budget: 2<<20 + 512<<10})
	if err != nil {
		t.Fatal(err)
	}
	state := map[string]WorkspaceUsage{}
	var order []string
	for _, u := range ws {
		state[u.ID] = u
		order = append(order, u.ID)
		if u.Err != nil {
			t.Errorf("%s: %v", u.ID, u.Err)
		}
	}
	if strings.Join(order, "") != "bcda" {
		t.Errorf("workspaces not considered oldest first: %v", order)
	}
	if state["a"].Removed || !state["b"].Removed || !state["c"].Removed || state["d"].Removed {
		t.Fatalf("eviction: %+v", ws)
	}
	for ws, want := range map[string]bool{"a": true, "b": false, "c": false, "d": true} {
		_, err := os.Stat(filepath.Join(root, ws))
		if (err == nil) != want {
			t.Errorf("workspace %s exists=%v, want %v", ws, err == nil, want)
		}
	}
	if state["b"].Bytes < 1<<20 || state["b"].Bytes > 2<<20 {
		t.Errorf("size of b measured as %d", state["b"].Bytes)
	}
	// Asked to remove everything, the collector still leaves the workspace
	// with the running job alone.
	ws, _ = GC(root, GCOptions{All: true})
	if len(ws) != 2 || !ws[0].Removed || ws[1].ID != "a" || !ws[1].InUse || ws[1].Removed {
		t.Fatalf("collecting everything beside a running job: %+v", ws)
	}
	// The job in the surviving workspace was not disturbed, and once it
	// has ended its workspace can go too.
	tree, _ := r.WorkspaceDir("a")
	if _, err := os.Stat(filepath.Join(tree, "data")); err != nil {
		t.Fatal("the workspace of a running job was touched")
	}
	r.Cancel("busy")
	rec.wait(t, "busy", 20*time.Second)
	ws, _ = GC(root, GCOptions{All: true})
	for _, u := range ws {
		if !u.Removed {
			t.Errorf("--all left %s: %+v", u.ID, u)
		}
	}
	// A removed workspace is simply created again by its next job.
	again := sh("again", "echo back")
	again.WorkspaceID = "b"
	r.Start(again, rec)
	if e := rec.wait(t, "again", 20*time.Second); e.ExitCode != 0 || rec.output("again", "stdout") != "back\n" {
		t.Fatalf("job after eviction: %+v", e)
	}
	// Age: a workspace unused for longer than MaxAge goes whatever the budget.
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(filepath.Join(root, "b", lastUsedName), old, old)
	ws, _ = GC(root, GCOptions{MaxAge: 24 * time.Hour})
	if len(ws) != 1 || !ws[0].Removed {
		t.Fatalf("max age: %+v", ws)
	}
	if left, _ := filepath.Glob(filepath.Join(root, lockDirName, "*")); len(left) != 0 {
		t.Errorf("lock files of removed workspaces left behind: %v", left)
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{"0": 0, "1024": 1024, "500M": 500 << 20, "50GiB": 50 << 30, "1.5g": 3 << 29, "2 kb": 2048, "1TiB": 1 << 40} {
		if got, err := ParseSize(in); err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "lots", "-1G", "5x"} {
		if _, err := ParseSize(in); err == nil {
			t.Errorf("ParseSize(%q) accepted", in)
		}
	}
}

// TestArtifactCommands: "galactus-node cat" and "galactus-node tar" as a
// job's argv run the helper itself, natively and inside a container, and
// return files unchanged.
func TestArtifactCommands(t *testing.T) {
	skipWindows(t)
	runners := map[string]*Runner{"native": newRunner(t, Config{Mode: "native", Limiter: "soft"})}
	for name, r := range containerRunners(t) {
		runners[name] = r
	}
	for name, r := range runners {
		t.Run(name, func(t *testing.T) {
			tree, _ := r.WorkspaceDir("ws")
			bin := make([]byte, 3<<20+17)
			for i := range bin {
				bin[i] = byte(i * 7)
			}
			os.MkdirAll(filepath.Join(tree, "dist", "sub"), 0o755)
			os.WriteFile(filepath.Join(tree, "dist", "app"), bin, 0o755)
			os.WriteFile(filepath.Join(tree, "dist", "sub", "note.txt"), []byte("hello"), 0o644)
			os.Symlink("app", filepath.Join(tree, "dist", "latest"))
			rec := newRecorder()

			r.Start(proto.JobSpec{JobID: "cat", WorkspaceID: "ws", Argv: []string{"galactus-node", "cat", "dist/app", "dist/sub/note.txt"}, Toolchain: proto.ToolchainNone}, rec)
			if e := rec.wait(t, "cat", 60*time.Second); e.ExitCode != 0 {
				t.Fatalf("%+v: %s", e, rec.output("cat", "stderr"))
			}
			if got := rec.output("cat", "stdout"); got != string(bin)+"hello" {
				t.Fatalf("cat returned %d bytes, want %d", len(got), len(bin)+5)
			}

			r.Start(proto.JobSpec{JobID: "tar", WorkspaceID: "ws", Argv: []string{"galactus-node", "tar", "dist"}, Toolchain: proto.ToolchainNone}, rec)
			if e := rec.wait(t, "tar", 60*time.Second); e.ExitCode != 0 {
				t.Fatalf("%+v: %s", e, rec.output("tar", "stderr"))
			}
			found := map[string]string{}
			tr := tar.NewReader(strings.NewReader(rec.output("tar", "stdout")))
			for {
				h, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				b, _ := io.ReadAll(tr)
				found[h.Name] = string(b) + h.Linkname
				if h.Name == "dist/app" && h.Mode&0o111 == 0 {
					t.Error("the executable bit was lost")
				}
			}
			if found["dist/app"] != string(bin) || found["dist/sub/note.txt"] != "hello" || found["dist/latest"] != "app" {
				t.Fatalf("archive holds %d entries; app intact: %v", len(found), found["dist/app"] == string(bin))
			}
			if _, ok := found["dist/"]; !ok {
				t.Error("no directory entry")
			}

			r.Start(proto.JobSpec{JobID: "missing", WorkspaceID: "ws", Argv: []string{"galactus-node", "cat", "nope"}, Toolchain: proto.ToolchainNone}, rec)
			if e := rec.wait(t, "missing", 60*time.Second); e.ExitCode != 1 || !strings.Contains(rec.output("missing", "stderr"), "nope") {
				t.Fatalf("missing file: %+v %q", e, rec.output("missing", "stderr"))
			}
		})
	}
}

// TestPackageToolchain: the runner's side of the Windows toolchain fallback
// (R8.2), with the package manager faked: the job is "preparing" while the
// toolchain is made present, sees its output and its environment, and
// fails cleanly when it cannot be provided.
func TestPackageToolchain(t *testing.T) {
	skipWindows(t)
	r := newRunner(t, Config{Mode: "native", Limiter: "soft"})
	calls := 0
	var fail error
	r.pkgToolchain = &pkgToolchain{
		detect: func(tree string) bool {
			_, err := os.Stat(filepath.Join(tree, "scoopfile.json"))
			return err == nil
		},
		ensure: func(ctx context.Context, tree, cache string, note func(string), out io.Writer) (map[string]string, error) {
			calls++
			if fail != nil {
				return nil, fail
			}
			note("installing 7zip")
			out.Write([]byte("Installing '7zip'\n"))
			return map[string]string{"SCOOP": "/scoop", "TOOL_MARK": "from-scoop"}, nil
		},
	}
	tree, _ := r.WorkspaceDir("ws")
	os.MkdirAll(tree, 0o755)
	rec := newRecorder()
	auto := proto.JobSpec{JobID: "none", WorkspaceID: "ws", Argv: []string{"sh", "-c", `echo "[$SCOOP][$TOOL_MARK]"`}}
	r.Start(auto, rec)
	rec.wait(t, "none", 20*time.Second)
	if calls != 0 || rec.output("none", "stdout") != "[][]\n" {
		t.Fatalf("no scoopfile: %d calls, %q", calls, rec.output("none", "stdout"))
	}
	os.WriteFile(filepath.Join(tree, "scoopfile.json"), []byte(`{"apps":[]}`), 0o644)
	auto.JobID, auto.Env = "with", map[string]string{"TOOL_MARK": "from-the-job"}
	r.Start(auto, rec)
	if e := rec.wait(t, "with", 20*time.Second); e.ExitCode != 0 {
		t.Fatalf("%+v", e)
	}
	// The job's own environment wins over the toolchain's.
	if out := rec.output("with", "stdout"); out != "[/scoop][from-the-job]\n" {
		t.Fatalf("environment: %q", out)
	}
	if p := rec.phases("with"); len(p) != 2 || p[0] != proto.PhasePreparing || p[1] != proto.PhaseRunning {
		t.Fatalf("phases %v", p)
	}
	if !strings.Contains(rec.output("with", "stderr"), "Installing '7zip'") || !strings.Contains(rec.stateLog("with"), "installing 7zip") {
		t.Fatalf("progress not shown: %q / %s", rec.output("with", "stderr"), rec.stateLog("with"))
	}
	// Toolchain none never touches the package manager.
	before := calls
	none := sh("off", `echo "[$SCOOP]"`)
	r.Start(none, rec)
	rec.wait(t, "off", 20*time.Second)
	if calls != before || rec.output("off", "stdout") != "[]\n" {
		t.Fatal("toolchain none used the package manager")
	}
	fail = errors.New("scoop install 7zip: exit status 1")
	auto.JobID = "broken"
	r.Start(auto, rec)
	if e := rec.wait(t, "broken", 20*time.Second); e.Reason != ReasonStartFailed || !strings.Contains(e.Error, "scoop install 7zip") {
		t.Fatalf("%+v", e)
	}
}

func TestSetEnvFoldsCase(t *testing.T) {
	env := map[string]string{"Path": `C:\Windows`}
	setEnv(env, "PATH", `C:\scoop\shims;C:\Windows`, true)
	if len(env) != 1 || env["PATH"] != `C:\scoop\shims;C:\Windows` {
		t.Fatalf("%v", env)
	}
	setEnv(env, "path", "x", false)
	if len(env) != 2 {
		t.Fatalf("without folding names are distinct: %v", env)
	}
}

// TestStopReasons: every way a job ends from outside is named in
// JobExit.Reason, and Error stays for jobs that could not run at all.
func TestStopReasons(t *testing.T) {
	skipWindows(t)
	r := newRunner(t, Config{Mode: "native", Limiter: "soft"})
	rec := newRecorder()
	r.Start(sh("lost", "echo up; sleep 100"), rec)
	waitFor(t, 10*time.Second, "output", func() bool { return rec.output("lost", "stdout") != "" })
	r.Stop("lost", ReasonNodeLost)
	if e := rec.wait(t, "lost", 20*time.Second); e.Reason != ReasonNodeLost || e.Error != "" || e.ExitCode == 0 {
		t.Fatalf("%+v", e)
	}
	r.Start(sh("ok", "exit 0"), rec)
	if e := rec.wait(t, "ok", 20*time.Second); e.Reason != "" || e.Error != "" || e.ExitCode != 0 {
		t.Fatalf("own exit: %+v", e)
	}
	r.Start(sh("fails", "exit 9"), rec)
	if e := rec.wait(t, "fails", 20*time.Second); e.Reason != "" || e.Error != "" || e.ExitCode != 9 {
		t.Fatalf("own failure: %+v", e)
	}
	r.Start(proto.JobSpec{JobID: "nocmd", WorkspaceID: "ws", Argv: []string{"no-such-command-here"}, Toolchain: proto.ToolchainNone}, rec)
	if e := rec.wait(t, "nocmd", 20*time.Second); e.Reason != ReasonStartFailed || e.Error == "" {
		t.Fatalf("start failure: %+v", e)
	}
	// Notices are marked as such; phases are not.
	for _, u := range rec.states["lost"] {
		if u.Notice && u.Detail == "" {
			t.Errorf("empty notice %+v", u)
		}
	}
}

func TestResize(t *testing.T) {
	skipWindows(t)
	r := newRunner(t, Config{Mode: "native", Limiter: "soft"})
	rec := newRecorder()
	if err := r.Resize("nope", 80, 24); err == nil {
		t.Error("resize of an unknown job accepted")
	}
	r.Start(sh("pipes", "sleep 100"), rec)
	waitFor(t, 10*time.Second, "running", func() bool { return len(rec.phases("pipes")) > 0 })
	if err := r.Resize("pipes", 80, 24); err == nil {
		t.Error("resize of a job without a terminal accepted")
	}
	r.Cancel("pipes")
	rec.wait(t, "pipes", 20*time.Second)
	spec := sh("tty", `stty size; trap 'stty size; exit 0' WINCH; while :; do sleep 0.05; done`)
	spec.TTY, spec.TTYCols, spec.TTYRows = true, 90, 20
	r.Start(spec, rec)
	waitFor(t, 10*time.Second, "initial size", func() bool { return strings.Contains(rec.output("tty", "stdout"), "20 90") })
	if err := r.Resize("tty", 0, 10); err == nil {
		t.Error("zero columns accepted")
	}
	time.Sleep(200 * time.Millisecond)
	if err := r.Resize("tty", 133, 51); err != nil {
		t.Fatal(err)
	}
	rec.wait(t, "tty", 20*time.Second)
	if !strings.Contains(rec.output("tty", "stdout"), "51 133") {
		t.Fatalf("after resize: %q", rec.output("tty", "stdout"))
	}
}

func TestNixTrustedUsers(t *testing.T) {
	for _, c := range []struct {
		entries string
		want    bool
	}{{"root", false}, {"root linus", true}, {"root @wheel", true}, {"*", true}, {"root @admin other", false}, {"", false}} {
		if got := trustedBy(strings.Fields(c.entries), "linus", []string{"users", "wheel"}); got != c.want {
			t.Errorf("trusted-users %q: %v, want %v", c.entries, got, c.want)
		}
	}
}
