//go:build linux

package sandbox

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
)

func testLogger(t *testing.T) *slog.Logger {
	return slog.New(slog.NewTextHandler(testWriter{t}, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(b []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(b), "\n"))
	return len(b), nil
}

// newRunner skips the test where bubblewrap cannot work (no binary, or
// unprivileged user namespaces disabled, as in many CI containers).
func newRunner(t *testing.T, cfg config.Sandbox) *Runner {
	t.Helper()
	r, err := New(cfg, testLogger(t))
	if errors.Is(err, ErrUnavailable) {
		t.Skipf("bubblewrap not usable here: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	return r
}

type layout struct {
	root, work, config, home, otherProject, otherAccount, dataSecret string
}

func newLayout(t *testing.T) layout {
	t.Helper()
	root := t.TempDir()
	l := layout{
		root:         root,
		work:         filepath.Join(root, "data", "projects", "mine", "work"),
		config:       filepath.Join(root, "data", "accounts", "a1"),
		home:         filepath.Join(root, "data", "sessions", "s1", "home"),
		otherProject: filepath.Join(root, "data", "projects", "other"),
		otherAccount: filepath.Join(root, "data", "accounts", "a2"),
		dataSecret:   filepath.Join(root, "data", "galactus.db"),
	}
	for _, d := range []string{l.work, l.config, l.home, l.otherProject, l.otherAccount} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{l.dataSecret, filepath.Join(l.otherProject, "secret"), filepath.Join(l.otherAccount, "credentials")} {
		if err := os.WriteFile(f, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

func (l layout) spec(script string, args ...string) Spec {
	return Spec{
		Name:      "s1",
		Argv:      append([]string{"/bin/sh", "-c", script, "sh"}, args...),
		Env:       []string{"PATH=" + os.Getenv("PATH"), "MARKER=from-spec"},
		WorkDir:   l.work,
		ConfigDir: l.config,
		Home:      l.home,
	}
}

func run(t *testing.T, r *Runner, spec Spec) (string, string, Exit) {
	t.Helper()
	spec.Env = append([]string{}, spec.Env...)
	for i, kv := range spec.Env {
		if strings.HasPrefix(kv, "PATH=") {
			spec.Env[i] = "PATH=" + r.VisiblePath(strings.TrimPrefix(kv, "PATH="))
		}
	}
	p, err := r.Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	p.Stdin().Close()
	errCh := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(p.Stderr())
		errCh <- string(b)
	}()
	out, _ := io.ReadAll(p.Stdout())
	exit, _ := p.Wait()
	return string(out), <-errCh, exit
}

func TestSandboxVisibility(t *testing.T) {
	r := newRunner(t, config.Sandbox{})
	l := newLayout(t)
	hostHome, _ := os.UserHomeDir()
	script := `
echo "home=$HOME"
echo "pwd=$(pwd)"
echo "marker=$MARKER"
echo "xdg=${XDG_RUNTIME_DIR:-unset}"
echo hi > "$PWD/written" && echo work-writable
echo hi > "$1/written" && echo config-writable
echo hi > "$HOME/written" && echo home-writable
echo hi > /tmp/x && echo tmp-writable
[ -e "$2" ] && echo LEAK-other-project
[ -e "$3" ] && echo LEAK-other-account
[ -e "$4" ] && echo LEAK-data-dir-file
[ -n "$5" ] && [ -e "$5" ] && echo LEAK-host-home
[ -d /nix/store ] && ! ( : > /nix/store/galactus-test ) 2>/dev/null && echo store-readonly
[ -r /etc/resolv.conf ] && echo resolv-ok
[ -e /etc/shadow ] && echo LEAK-shadow
[ -e /proc/1/cmdline ] && echo proc-ok
echo done
`
	out, stderr, exit := run(t, r, l.spec(script, l.config, l.otherProject, l.otherAccount, l.dataSecret, hostHome))
	t.Logf("stdout:\n%s\nstderr:\n%s", out, stderr)
	if exit.Code != 0 {
		t.Fatalf("exit: %v", exit)
	}
	for _, want := range []string{
		"home=" + l.home, "pwd=" + l.work, "marker=from-spec", "xdg=unset",
		"work-writable", "config-writable", "home-writable", "tmp-writable",
		"resolv-ok", "proc-ok", "done",
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("missing %q", want)
		}
	}
	if _, err := os.Stat("/nix/store"); err == nil && !strings.Contains(out, "store-readonly") {
		t.Error("/nix/store is not visible read-only")
	}
	if strings.Contains(out, "LEAK") {
		t.Errorf("sandbox leaks host paths:\n%s", out)
	}
	// Writes inside the sandbox land in the real directories; /tmp does not.
	for _, f := range []string{filepath.Join(l.work, "written"), filepath.Join(l.config, "written"), filepath.Join(l.home, "written")} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("write did not reach the host: %v", err)
		}
	}
	if _, err := os.Stat("/tmp/x"); err == nil {
		t.Error("/tmp inside the sandbox is the host's /tmp")
	}
}

func TestSandboxProcessesAreHidden(t *testing.T) {
	r := newRunner(t, config.Sandbox{})
	l := newLayout(t)
	out, _, exit := run(t, r, l.spec(`ls /proc | grep -c '^[0-9][0-9]*$'`))
	if exit.Code != 0 {
		t.Skipf("no ls/grep on PATH inside the sandbox: %v", exit)
	}
	n, _ := strconv.Atoi(strings.TrimSpace(out))
	// bwrap's init, the shell and the pipeline; nothing of the host.
	if n < 1 || n > 6 {
		t.Errorf("expected only the sandbox's own processes in /proc, found %d", n)
	}
}

func TestSandboxExtraPaths(t *testing.T) {
	l := newLayout(t)
	ro := filepath.Join(l.root, "toolchain")
	rw := filepath.Join(l.root, "gitdir")
	sock := filepath.Join(l.root, "agent.sock")
	for _, d := range []string{ro, rw} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(filepath.Join(ro, "tool"), []byte("x"), 0o644)
	os.WriteFile(sock, nil, 0o600)
	r := newRunner(t, config.Sandbox{ExtraROPaths: []string{ro}})
	spec := l.spec(`
[ -r "$1/tool" ] && echo ro-visible
( : > "$1/new" ) 2>/dev/null || echo ro-readonly
: > "$2/new" && echo rw-writable
[ -e "$3" ] && echo socket-visible
`, ro, rw, sock)
	spec.RW = []string{rw}
	spec.SocketPath = sock
	out, stderr, _ := run(t, r, spec)
	for _, want := range []string{"ro-visible", "ro-readonly", "rw-writable", "socket-visible"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q (stderr %q)", want, out, stderr)
		}
	}
}

// What is mounted over a directory hides it: writes go to the source.
func TestSandboxBinds(t *testing.T) {
	l := newLayout(t)
	shared, private := filepath.Join(l.root, "shared"), filepath.Join(l.root, "private")
	for _, d := range []string{filepath.Join(shared, "data"), private} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(filepath.Join(shared, "data", "theirs"), []byte("x"), 0o644)
	spec := l.spec(`
[ -e "$1/data/theirs" ] || echo hidden
echo mine > "$1/data/new" && echo settings > "$1/settings"
`, shared)
	spec.RW = []string{shared}
	spec.Binds = []Bind{{Source: private, Target: filepath.Join(shared, "data")}}
	out, stderr, _ := run(t, newRunner(t, config.Sandbox{}), spec)
	if !strings.Contains(out, "hidden") {
		t.Errorf("the directory shows through: %q %q", out, stderr)
	}
	for path, want := range map[string]bool{
		filepath.Join(private, "new"): true, filepath.Join(shared, "settings"): true, filepath.Join(shared, "data", "new"): false,
	} {
		if _, err := os.Stat(path); (err == nil) != want {
			t.Errorf("%s: %v", path, err)
		}
	}
}

func TestSandboxMissingPathIsAnError(t *testing.T) {
	r := newRunner(t, config.Sandbox{})
	l := newLayout(t)
	spec := l.spec("true")
	spec.RO = []string{filepath.Join(l.root, "does-not-exist")}
	if _, err := r.Start(spec); err == nil {
		t.Fatal("expected an error for a path that does not exist")
	}
	spec = l.spec("true")
	spec.Argv = []string{"sh"}
	if _, err := r.Start(spec); err == nil {
		t.Fatal("expected an error for a relative command")
	}
}

func TestSandboxTmpfsHome(t *testing.T) {
	r := newRunner(t, config.Sandbox{})
	l := newLayout(t)
	spec := l.spec(`echo "home=$HOME"; : > "$HOME/f" && echo writable`)
	spec.Home = ""
	out, _, _ := run(t, r, spec)
	if !strings.Contains(out, "home="+tmpfsHome) || !strings.Contains(out, "writable") {
		t.Errorf("unexpected output %q", out)
	}
}

func testStdio(t *testing.T, r *Runner) {
	l := newLayout(t)
	p, err := r.Start(l.spec(`while read -r line; do echo "echo:$line"; done; echo err >&2; exit 3`))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Kill()
	out := bufio.NewReader(p.Stdout())
	for _, msg := range []string{"one", "two"} {
		fmt.Fprintln(p.Stdin(), msg)
		line, err := out.ReadString('\n')
		if err != nil || line != "echo:"+msg+"\n" {
			t.Fatalf("got %q, %v", line, err)
		}
	}
	p.Stdin().Close()
	stderr, _ := io.ReadAll(p.Stderr())
	if string(stderr) != "err\n" {
		t.Errorf("stderr %q", stderr)
	}
	if exit, _ := p.Wait(); exit.Code != 3 {
		t.Errorf("exit %v", exit)
	}
	if err := p.Interrupt(); !errors.Is(err, ErrNotRunning) {
		t.Errorf("Interrupt after exit: %v", err)
	}
}

func TestSandboxStdio(t *testing.T)  { testStdio(t, newRunner(t, config.Sandbox{})) }
func TestDisabledStdio(t *testing.T) { testStdio(t, newRunner(t, config.Sandbox{Disabled: true})) }

// The agent CLIs treat SIGINT as "stop the turn, keep the conversation", so
// it has to reach the command itself and must not tear the sandbox down.
func testInterrupt(t *testing.T, r *Runner) {
	l := newLayout(t)
	spec := l.spec(`trap 'echo got-int; exit 7' INT; echo ready; while :; do read -r x || exit 0; done`)
	p, err := r.Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Kill()
	out := bufio.NewReader(p.Stdout())
	if line, _ := out.ReadString('\n'); line != "ready\n" {
		t.Fatalf("got %q", line)
	}
	if err := p.Interrupt(); err != nil {
		t.Fatal(err)
	}
	// The shell runs the trap once its blocking read returns.
	fmt.Fprintln(p.Stdin(), "wake")
	line, _ := out.ReadString('\n')
	exit, _ := p.Wait()
	if line != "got-int\n" || exit.Code != 7 {
		t.Fatalf("the command did not handle SIGINT itself: output %q, %v", line, exit)
	}
}

func TestSandboxInterrupt(t *testing.T) { testInterrupt(t, newRunner(t, config.Sandbox{})) }
func TestDisabledInterrupt(t *testing.T) {
	testInterrupt(t, newRunner(t, config.Sandbox{Disabled: true}))
}

func testKill(t *testing.T, r *Runner) {
	l := newLayout(t)
	// A grandchild that ignores every polite signal and holds stdout open.
	p, err := r.Start(l.spec(`(trap '' INT TERM HUP; while :; do read -r x; done) & echo ready; wait`))
	if err != nil {
		t.Fatal(err)
	}
	out := bufio.NewReader(p.Stdout())
	if line, _ := out.ReadString('\n'); line != "ready\n" {
		t.Fatalf("got %q", line)
	}
	p.Kill()
	select {
	case <-p.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("process did not end after Kill")
	}
	eof := make(chan struct{})
	go func() { io.Copy(io.Discard, out); close(eof) }()
	select {
	case <-eof:
	case <-time.After(10 * time.Second):
		t.Fatal("stdout still open after Kill: a descendant survived")
	}
	exit, _ := p.Wait()
	if exit.Signal == "" {
		t.Errorf("expected death by signal, got %v", exit)
	}
	p.Kill() // idempotent
}

func TestSandboxKill(t *testing.T)  { testKill(t, newRunner(t, config.Sandbox{})) }
func TestDisabledKill(t *testing.T) { testKill(t, newRunner(t, config.Sandbox{Disabled: true})) }

func testPTY(t *testing.T, r *Runner) {
	l := newLayout(t)
	spec := l.spec(`[ -t 0 ] && [ -t 1 ] && echo is-a-tty; read -r line; echo "got:$line"`)
	spec.PTY = &Winsize{Cols: 100, Rows: 30}
	p, err := r.Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Kill()
	if p.Stdin() != nil || p.Stdout() != nil {
		t.Error("a PTY process must not expose pipes")
	}
	if err := p.Resize(120, 40); err != nil {
		t.Errorf("resize: %v", err)
	}
	fmt.Fprint(p.TTY(), "hello\r")
	var got strings.Builder
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 4096)
		for {
			n, err := p.TTY().Read(buf)
			got.Write(buf[:n])
			if err != nil {
				return
			}
		}
	}()
	exit, _ := p.Wait()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		p.Kill()
		<-done
	}
	if exit.Code != 0 || !strings.Contains(got.String(), "is-a-tty") || !strings.Contains(got.String(), "got:hello") {
		t.Errorf("exit %v, terminal output %q", exit, got.String())
	}
}

func TestSandboxPTY(t *testing.T)  { testPTY(t, newRunner(t, config.Sandbox{})) }
func TestDisabledPTY(t *testing.T) { testPTY(t, newRunner(t, config.Sandbox{Disabled: true})) }

func testLimits(t *testing.T, disabled bool) {
	const mem = 256 << 20
	r := newRunner(t, config.Sandbox{Disabled: disabled, MemoryMax: mem, CPUQuota: 0.5})
	t.Log(r.Limits())
	if r.cg.mode == cgMissing {
		t.Skip("no way to set cgroup limits on this host: " + r.Limits())
	}
	l := newLayout(t)
	p, err := r.Start(l.spec(`echo ready; read -r x`))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Kill()
	if line, _ := bufio.NewReader(p.Stdout()).ReadString('\n'); line != "ready\n" {
		t.Fatalf("got %q", line)
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", p.cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	dir, err := cgroupDir(string(b))
	if err != nil {
		t.Fatal(err)
	}
	t.Log("cgroup:", dir)
	if strings.Contains(r.Limits(), "enforced by") && strings.Contains(strings.SplitN(r.Limits(), "NOT", 2)[0], "memory") {
		got, _ := os.ReadFile(filepath.Join(dir, "memory.max"))
		if strings.TrimSpace(string(got)) != strconv.Itoa(mem) {
			t.Errorf("memory.max = %q, want %d", got, mem)
		}
	}
	if strings.Contains(strings.SplitN(r.Limits(), "NOT", 2)[0], "cpu") {
		got, _ := os.ReadFile(filepath.Join(dir, "cpu.max"))
		if strings.TrimSpace(string(got)) != "50000 100000" {
			t.Errorf("cpu.max = %q, want 50000 100000", got)
		}
	}
	p.Stdin().Close()
	p.Wait()
}

func TestSandboxLimits(t *testing.T)  { testLimits(t, false) }
func TestDisabledLimits(t *testing.T) { testLimits(t, true) }

// TestDelegatedCgroup runs the delegated-cgroup path the way a system service
// with Delegate=yes would see it, by re-executing this test binary inside a
// delegated transient scope.
func TestDelegatedCgroup(t *testing.T) {
	if os.Getenv("GALACTUS_TEST_DELEGATED") == "1" {
		c := &cgroups{cfg: config.Sandbox{MemoryMax: 128 << 20, CPUQuota: 1.5}, log: testLogger(t)}
		detail, err := c.setupDelegated()
		if err != nil {
			fmt.Println("DELEGATED-UNAVAILABLE:", err)
			return
		}
		c.mode, c.detail = cgDelegated, detail
		r := &Runner{cfg: config.Sandbox{Disabled: true}, log: c.log, cg: c}
		l := newLayout(t)
		p, err := r.Start(l.spec(`cat /proc/self/cgroup; read -r x`))
		if err != nil {
			t.Fatal(err)
		}
		line, _ := bufio.NewReader(p.Stdout()).ReadString('\n')
		dir, err := cgroupDir(line)
		if err != nil {
			t.Fatal(err)
		}
		mem, _ := os.ReadFile(filepath.Join(dir, "memory.max"))
		cpu, _ := os.ReadFile(filepath.Join(dir, "cpu.max"))
		p.Stdin().Close()
		p.Wait()
		_, statErr := os.Stat(dir)
		fmt.Printf("DELEGATED-RESULT: detail=%q dir=%s mem=%s cpu=%s removed=%v\n", detail, filepath.Base(dir),
			strings.TrimSpace(string(mem)), strings.TrimSpace(string(cpu)), errors.Is(statErr, os.ErrNotExist))
		return
	}
	systemdRun, err := exec.LookPath("systemd-run")
	if err != nil {
		t.Skip("no systemd-run")
	}
	cmd := exec.Command(systemdRun, "--user", "--scope", "--quiet", "--collect", "-p", "Delegate=yes", "--",
		os.Args[0], "-test.run", "^TestDelegatedCgroup$", "-test.v")
	cmd.Env = append(os.Environ(), "GALACTUS_TEST_DELEGATED=1")
	out, err := cmd.CombinedOutput()
	t.Logf("child output:\n%s", out)
	if err != nil {
		t.Skipf("cannot start a delegated scope here: %v", err)
	}
	s := string(out)
	if strings.Contains(s, "DELEGATED-UNAVAILABLE") {
		t.Skip("delegation not available in a user scope on this host")
	}
	if !strings.Contains(s, "DELEGATED-RESULT") || !strings.Contains(s, "removed=true") {
		t.Fatal("delegated cgroup run did not complete")
	}
	if strings.Contains(s, `enforced by child cgroups of the service's delegated cgroup: memory`) && !strings.Contains(s, "mem=134217728") {
		t.Error("memory.max not applied")
	}
	if strings.Contains(strings.SplitN(s, "NOT", 2)[0], "cpu") && !strings.Contains(s, "cpu=150000 100000") {
		t.Error("cpu.max not applied")
	}
}

func TestBwrapArgsMountOrder(t *testing.T) {
	l := newLayout(t)
	r := &Runner{cfg: config.Sandbox{ExtraROPaths: []string{filepath.Join(l.root, "data")}}, log: testLogger(t), cg: &cgroups{}}
	spec := l.spec("true")
	args, err := r.bwrapArgs(spec, t.TempDir(), []string{"XDG_RUNTIME_DIR"})
	if err != nil {
		t.Fatal(err)
	}
	idx := func(flag, path string) int {
		for i := 0; i+2 < len(args); i++ {
			if args[i] == flag && args[i+1] == path && args[i+2] == path {
				return i
			}
		}
		return -1
	}
	parent, child := idx("--ro-bind", filepath.Join(l.root, "data")), idx("--bind", l.work)
	if parent < 0 || child < 0 || parent > child {
		t.Errorf("a parent mount must come before the mounts inside it (parent %d, child %d)", parent, child)
	}
	if tmp := idx2(args, "--tmpfs", "/tmp"); tmp < 0 || tmp > child {
		t.Error("the private /tmp must be mounted before binds, or it hides working trees under /tmp")
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"--unshare-all --share-net", "--die-with-parent", "--new-session", "--chdir " + l.work, "--unsetenv XDG_RUNTIME_DIR"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q", want)
		}
	}
	spec.PTY = &Winsize{Cols: 80, Rows: 24}
	args, _ = r.bwrapArgs(spec, t.TempDir(), nil)
	if strings.Contains(strings.Join(args, " "), "--new-session") {
		t.Error("--new-session would take the controlling terminal away from an interactive CLI")
	}
}

func idx2(args []string, flag, path string) int {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == path {
			return i
		}
	}
	return -1
}

func TestVisiblePath(t *testing.T) {
	r := &Runner{cfg: config.Sandbox{ExtraROPaths: []string{"/opt/tools"}}}
	dir := t.TempDir()
	got := r.VisiblePath(strings.Join([]string{dir, "/does/not/exist", "relative", ""}, ":"))
	if got != "" {
		t.Errorf("host-only directories must be dropped, got %q", got)
	}
	if _, err := os.Stat("/nix/store"); err == nil {
		if sh, err := filepath.EvalSymlinks("/bin/sh"); err == nil && strings.HasPrefix(sh, "/nix/store/") {
			bin := filepath.Dir(sh)
			if got := r.VisiblePath(dir + ":" + bin + ":" + bin); got != bin {
				t.Errorf("got %q, want %q", got, bin)
			}
		}
	}
	if got := (&Runner{cfg: config.Sandbox{Disabled: true}}).VisiblePath("/a:/b"); got != "/a:/b" {
		t.Errorf("disabled sandbox must keep PATH, got %q", got)
	}
}
