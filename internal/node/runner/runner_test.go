package runner

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// The test binary doubles as the helper binary (shim, tunnel relay).
func TestMain(m *testing.M) {
	// The race detector makes a process linger a second at exit, which
	// would be charged to every job that runs through the helper.
	os.Setenv("GORACE", "atexit_sleep_ms=0")
	MaybeHelper()
	code := m.Run()
	removeEmptyTestSlices()
	os.Exit(code)
}

type recorder struct {
	mu     sync.Mutex
	out    map[string]*bytes.Buffer // job/stream
	states map[string][]proto.JobStateUpdate
	exits  map[string]proto.JobExit
	exitCh chan string
	slow   time.Duration
}

func newRecorder() *recorder {
	return &recorder{out: map[string]*bytes.Buffer{}, states: map[string][]proto.JobStateUpdate{}, exits: map[string]proto.JobExit{}, exitCh: make(chan string, 64)}
}

func (r *recorder) JobState(id string, u proto.JobStateUpdate) {
	r.mu.Lock()
	r.states[id] = append(r.states[id], u)
	r.mu.Unlock()
}

func (r *recorder) JobOutput(id string, o proto.JobOutput) {
	if r.slow > 0 {
		time.Sleep(r.slow)
	}
	r.mu.Lock()
	k := id + "/" + o.Stream
	if r.out[k] == nil {
		r.out[k] = &bytes.Buffer{}
	}
	r.out[k].Write(o.Data)
	r.mu.Unlock()
}

func (r *recorder) JobExit(id string, e proto.JobExit) {
	r.mu.Lock()
	r.exits[id] = e
	r.mu.Unlock()
	r.exitCh <- id
}

func (r *recorder) output(id, stream string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if b := r.out[id+"/"+stream]; b != nil {
		return b.String()
	}
	return ""
}

func (r *recorder) stateLog(id string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var s []string
	for _, u := range r.states[id] {
		s = append(s, string(u.Phase)+":"+u.Detail)
	}
	return strings.Join(s, " | ")
}

func (r *recorder) phases(id string) []proto.JobPhase {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []proto.JobPhase
	for _, u := range r.states[id] {
		if len(out) == 0 || out[len(out)-1] != u.Phase {
			out = append(out, u.Phase)
		}
	}
	return out
}

func (r *recorder) wait(t testing.TB, id string, d time.Duration) proto.JobExit {
	t.Helper()
	deadline := time.After(d)
	for {
		r.mu.Lock()
		e, ok := r.exits[id]
		r.mu.Unlock()
		if ok {
			return e
		}
		select {
		case <-r.exitCh:
		case <-deadline:
			t.Fatalf("job %s did not exit within %v; states: %s; stdout: %q; stderr: %q", id, d, r.stateLog(id), r.output(id, "stdout"), r.output(id, "stderr"))
		}
	}
}

func waitFor(t testing.TB, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func newRunner(t testing.TB, cfg Config) *Runner {
	t.Helper()
	if cfg.WorkRoot == "" {
		cfg.WorkRoot = t.TempDir()
	}
	if cfg.KillGrace == 0 {
		cfg.KillGrace = 500 * time.Millisecond
	}
	if cfg.SampleInterval == 0 {
		cfg.SampleInterval = 100 * time.Millisecond
	}
	cfg.Logf = t.Logf
	r, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		r.Shutdown(ctx)
	})
	return r
}

func skipWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
}

func sh(id, script string) proto.JobSpec {
	return proto.JobSpec{JobID: id, WorkspaceID: "ws", Argv: []string{"sh", "-c", script}, Toolchain: proto.ToolchainNone}
}

// nativeConfigs are the ways of running a native job that work on this machine.
func nativeConfigs(t *testing.T) map[string]Config {
	out := map[string]Config{"soft": {Mode: "native", Limiter: "soft"}}
	if runtime.GOOS == "linux" {
		for _, lim := range []string{"scope", "cgroup"} {
			cfg := Config{Mode: "native", Limiter: lim, WorkRoot: t.TempDir()}
			if _, err := detectLaunchers(&Config{Mode: "native", Limiter: lim, WorkRoot: cfg.WorkRoot, HelperPath: os.Args[0]}); err == nil {
				out[lim] = cfg
			} else {
				t.Logf("limiter %s not usable here: %v", lim, err)
			}
		}
	}
	return out
}

func TestNativeEndToEnd(t *testing.T) {
	skipWindows(t)
	for name, cfg := range nativeConfigs(t) {
		t.Run(name, func(t *testing.T) {
			r := newRunner(t, cfg)
			t.Logf("runner: %+v", r.Info())
			if r.Info().Isolation != "none" {
				t.Fatalf("isolation %q", r.Info().Isolation)
			}
			rec := newRecorder()
			tree, _ := r.WorkspaceDir("ws")
			os.MkdirAll(filepath.Join(tree, "sub"), 0o755)
			os.WriteFile(filepath.Join(tree, "sub", "file.txt"), []byte("content\n"), 0o644)

			spec := sh("j1", `echo "out $GREETING"; echo err >&2; cat file.txt; pwd; read line; echo "got $line"; exit 7`)
			spec.Dir = "sub"
			spec.Env = map[string]string{"GREETING": "hello"}
			if err := r.Start(spec, rec); err != nil {
				t.Fatal(err)
			}
			if err := r.Stdin("j1", proto.JobInput{Data: []byte("typed\n")}); err != nil {
				t.Fatal(err)
			}
			e := rec.wait(t, "j1", 20*time.Second)
			if e.ExitCode != 7 || e.Error != "" {
				t.Fatalf("exit %+v", e)
			}
			out := rec.output("j1", "stdout")
			for _, want := range []string{"out hello\n", "content\n", filepath.Join(tree, "sub") + "\n", "got typed\n"} {
				if !strings.Contains(out, want) {
					t.Errorf("stdout %q lacks %q", out, want)
				}
			}
			if rec.output("j1", "stderr") != "err\n" {
				t.Errorf("stderr %q", rec.output("j1", "stderr"))
			}
			if e.WallSeconds <= 0 {
				t.Errorf("wall %v", e.WallSeconds)
			}
			if p := rec.phases("j1"); len(p) != 1 || p[0] != proto.PhaseRunning {
				t.Errorf("phases %v", p)
			}
			// Nothing may be left of the job's scratch directory.
			if ents, _ := os.ReadDir(filepath.Join(filepath.Dir(tree), "run")); len(ents) != 0 {
				t.Errorf("run dir not cleaned: %v", ents)
			}
		})
	}
}

func TestUsageAccounting(t *testing.T) {
	skipWindows(t)
	for name, cfg := range nativeConfigs(t) {
		t.Run(name, func(t *testing.T) {
			r := newRunner(t, cfg)
			rec := newRecorder()
			// Burn CPU for a moment and hold ~40 MiB.
			spec := sh("burn", `x=$(head -c 40000000 /dev/zero | tr '\0' 'a'); i=0; while [ $i -lt 300000 ]; do i=$((i+1)); done; echo done ${#x}`)
			if err := r.Start(spec, rec); err != nil {
				t.Fatal(err)
			}
			e := rec.wait(t, "burn", 60*time.Second)
			if e.ExitCode != 0 {
				t.Fatalf("exit %+v stderr %q", e, rec.output("burn", "stderr"))
			}
			t.Logf("exit: %+v", e)
			if e.CPUSeconds <= 0.01 || e.CPUSeconds > e.WallSeconds*float64(runtime.NumCPU()) {
				t.Errorf("cpu seconds %v (wall %v)", e.CPUSeconds, e.WallSeconds)
			}
			if e.PeakMemoryBytes < 30<<20 || e.PeakMemoryBytes > 2<<30 {
				t.Errorf("peak memory %d", e.PeakMemoryBytes)
			}
		})
	}
}

func TestOutputOrderAndBackpressure(t *testing.T) {
	skipWindows(t)
	r := newRunner(t, Config{Mode: "native", Limiter: "soft"})
	rec := newRecorder()
	rec.slow = 2 * time.Millisecond // a slow consumer must not lose or reorder data
	if err := r.Start(sh("big", `i=0; while [ $i -lt 20000 ]; do echo "line $i padding padding padding padding padding"; i=$((i+1)); done`), rec); err != nil {
		t.Fatal(err)
	}
	e := rec.wait(t, "big", 120*time.Second)
	if e.ExitCode != 0 {
		t.Fatalf("%+v", e)
	}
	lines := strings.Split(strings.TrimSuffix(rec.output("big", "stdout"), "\n"), "\n")
	if len(lines) != 20000 {
		t.Fatalf("%d lines", len(lines))
	}
	for i, l := range lines {
		if !strings.HasPrefix(l, "line "+strconv.Itoa(i)+" ") {
			t.Fatalf("line %d is %q", i, l)
		}
	}
}

func TestCancelKillsWholeTree(t *testing.T) {
	skipWindows(t)
	for name, cfg := range nativeConfigs(t) {
		t.Run(name, func(t *testing.T) {
			r := newRunner(t, cfg)
			rec := newRecorder()
			marker := filepath.Join(t.TempDir(), "pids")
			// A child and a grandchild that ignore SIGTERM.
			spec := sh("tree", fmt.Sprintf(`(trap "" TERM; sh -c 'trap "" TERM; echo $$ >> "$0"; sleep 300' '%s' & echo $$ >> '%s'; sleep 300) & echo started; wait`, marker, marker))
			if err := r.Start(spec, rec); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 10*time.Second, "children", func() bool {
				b, _ := os.ReadFile(marker)
				return len(strings.Fields(string(b))) >= 2
			})
			start := time.Now()
			r.Cancel("tree")
			e := rec.wait(t, "tree", 20*time.Second)
			if e.Reason != ReasonCancelled || e.Error != "" || e.ExitCode == 0 {
				t.Errorf("exit %+v", e)
			}
			if d := time.Since(start); d > 10*time.Second {
				t.Errorf("cancel took %v", d)
			}
			b, _ := os.ReadFile(marker)
			for _, f := range strings.Fields(string(b)) {
				pid, _ := strconv.Atoi(f)
				waitFor(t, 5*time.Second, "pid "+f+" to die", func() bool { return !alive(pid) })
			}
		})
	}
}

func alive(pid int) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		p, err := os.FindProcess(pid)
		if err != nil {
			return false
		}
		return p.Signal(syscall.Signal(0)) == nil && runtime.GOOS != "linux"
	}
	// A zombie is dead for our purposes.
	i := strings.LastIndexByte(string(b), ')')
	return i < 0 || !strings.HasPrefix(strings.TrimSpace(string(b[i+1:])), "Z")
}

func TestTimeout(t *testing.T) {
	skipWindows(t)
	r := newRunner(t, Config{Mode: "native", Limiter: "soft"})
	rec := newRecorder()
	spec := sh("slow", `echo before; sleep 60; echo after`)
	spec.TimeoutSec = 1
	start := time.Now()
	if err := r.Start(spec, rec); err != nil {
		t.Fatal(err)
	}
	e := rec.wait(t, "slow", 20*time.Second)
	if e.ExitCode != 124 || e.Reason != ReasonTimeout || e.Error != "" {
		t.Fatalf("%+v", e)
	}
	if d := time.Since(start); d < time.Second || d > 8*time.Second {
		t.Errorf("took %v", d)
	}
	if out := rec.output("slow", "stdout"); out != "before\n" {
		t.Errorf("stdout %q", out)
	}
}

func TestTTY(t *testing.T) {
	skipWindows(t)
	r := newRunner(t, Config{Mode: "native", Limiter: "soft"})
	rec := newRecorder()
	spec := sh("tty", `if [ -t 0 ] && [ -t 1 ] && [ -t 2 ]; then echo is-a-tty; fi; stty size; read l; echo "line=$l"`)
	spec.TTY = true
	if err := r.Start(spec, rec); err != nil {
		t.Fatal(err)
	}
	r.Stdin("tty", proto.JobInput{Data: []byte("hi\n")})
	e := rec.wait(t, "tty", 20*time.Second)
	out := rec.output("tty", "stdout")
	if e.ExitCode != 0 || !strings.Contains(out, "is-a-tty") || !strings.Contains(out, "40 120") || !strings.Contains(out, "line=hi") {
		t.Fatalf("%+v %q", e, out)
	}
}

func TestStdinEOF(t *testing.T) {
	skipWindows(t)
	r := newRunner(t, Config{Mode: "native", Limiter: "soft"})
	rec := newRecorder()
	if err := r.Start(sh("cat", `cat; echo end`), rec); err != nil {
		t.Fatal(err)
	}
	r.Stdin("cat", proto.JobInput{Data: []byte("a\nb\n")})
	r.Stdin("cat", proto.JobInput{EOF: true})
	e := rec.wait(t, "cat", 20*time.Second)
	if e.ExitCode != 0 || rec.output("cat", "stdout") != "a\nb\nend\n" {
		t.Fatalf("%+v %q", e, rec.output("cat", "stdout"))
	}
	if err := r.Stdin("nope", proto.JobInput{}); err == nil {
		t.Fatal("stdin for unknown job accepted")
	}
}

func TestRejectsBadSpecs(t *testing.T) {
	r := newRunner(t, Config{Mode: "native"})
	rec := newRecorder()
	bad := []proto.JobSpec{
		{JobID: "", WorkspaceID: "ws", Argv: []string{"true"}},
		{JobID: "a/b", WorkspaceID: "ws", Argv: []string{"true"}},
		{JobID: "ok", WorkspaceID: "../x", Argv: []string{"true"}},
		{JobID: "ok", WorkspaceID: "..", Argv: []string{"true"}},
		{JobID: "ok", WorkspaceID: "ws", Argv: nil},
		{JobID: "ok", WorkspaceID: "ws", Argv: []string{"true"}, Dir: "../outside"},
		{JobID: "ok", WorkspaceID: "ws", Argv: []string{"true"}, Dir: "/etc"},
	}
	for _, s := range bad {
		if err := r.Start(s, rec); err == nil {
			t.Errorf("accepted %+v", s)
		}
	}
	// Problems found later are reported as a failed job, not swallowed.
	for id, s := range map[string]proto.JobSpec{
		"nocmd": {JobID: "nocmd", WorkspaceID: "ws", Argv: []string{"galactus-no-such-command"}, Toolchain: proto.ToolchainNone},
		"nodir": {JobID: "nodir", WorkspaceID: "ws", Argv: []string{"true"}, Dir: "missing", Toolchain: proto.ToolchainNone},
		"nonix": {JobID: "nonix", WorkspaceID: "ws", Argv: []string{"true"}, Toolchain: proto.ToolchainNix},
		"badtc": {JobID: "badtc", WorkspaceID: "ws", Argv: []string{"true"}, Toolchain: "conda"},
	} {
		if err := r.Start(s, rec); err != nil {
			t.Fatal(err)
		}
		e := rec.wait(t, id, 20*time.Second)
		if e.Error == "" || e.ExitCode != -1 || e.Reason != ReasonStartFailed {
			t.Errorf("%s: %+v", id, e)
		}
	}
}

func TestSyncHookAndPhases(t *testing.T) {
	skipWindows(t)
	var calls int
	cfg := Config{Mode: "native", Limiter: "soft", Sync: func(ctx context.Context, ws, job, dir string) ([]string, error) {
		calls++
		if ws == "broken" {
			return nil, fmt.Errorf("control plane unreachable")
		}
		return []string{"synced.txt"}, os.WriteFile(filepath.Join(dir, "synced.txt"), []byte("from sync\n"), 0o644)
	}}
	r := newRunner(t, cfg)
	rec := newRecorder()
	if err := r.Start(sh("s1", "cat synced.txt"), rec); err != nil {
		t.Fatal(err)
	}
	e := rec.wait(t, "s1", 20*time.Second)
	if e.ExitCode != 0 || rec.output("s1", "stdout") != "from sync\n" {
		t.Fatalf("%+v", e)
	}
	if p := rec.phases("s1"); len(p) != 2 || p[0] != proto.PhaseSyncing || p[1] != proto.PhaseRunning {
		t.Fatalf("phases %v", p)
	}
	spec := sh("s2", "true")
	spec.WorkspaceID = "broken"
	r.Start(spec, rec)
	e = rec.wait(t, "s2", 20*time.Second)
	if !strings.Contains(e.Error, "control plane unreachable") {
		t.Fatalf("%+v", e)
	}
}

func TestShare(t *testing.T) {
	near := func(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }
	cases := []struct {
		total float64
		req   []float64
		want  []float64
	}{
		{8, nil, []float64{}},
		{8, []float64{0}, []float64{8}},
		{8, []float64{0, 0}, []float64{4, 4}},
		{8, []float64{2}, []float64{2}},       // a request is a cap, not a floor to exceed
		{8, []float64{2, 0}, []float64{2, 6}}, // the rest goes to the job without a request
		{8, []float64{2, 3, 0}, []float64{2, 3, 3}},
		{8, []float64{6, 6}, []float64{4, 4}}, // requests that do not fit shrink proportionally
		{8, []float64{12, 4}, []float64{6, 2}},
		{8, []float64{8, 0}, []float64{7, 1}}, // a greedy request leaves the guaranteed quarter share
		{8, []float64{16, 0, 0}, []float64{8 - 4.0/3, 2.0 / 3, 2.0 / 3}},
	}
	for _, c := range cases {
		got := share(c.total, c.req)
		if len(got) != len(c.want) {
			t.Fatalf("%v: got %v", c.req, got)
		}
		var sum float64
		for i := range got {
			sum += got[i]
			if !near(got[i], c.want[i]) {
				t.Errorf("share(%v, %v) = %v, want %v", c.total, c.req, got, c.want)
				break
			}
		}
		if sum > c.total+1e-9 {
			t.Errorf("share(%v, %v) hands out %v", c.total, c.req, sum)
		}
	}
	// Defaults: half the threads, half the memory.
	b := budget(proto.Limits{}, 16, 32<<30)
	if b.cores != 8 || b.mem != 16<<30 {
		t.Fatalf("%+v", b)
	}
	b = budget(proto.Limits{Cores: 64, MemoryBytes: 1 << 40}, 16, 32<<30)
	if b.cores != 15 || b.mem != 32<<30-(32<<30)/10 {
		t.Fatalf("limits above the machine not capped: %+v", b)
	}
	b = budget(proto.Limits{Cores: 1.5, MemoryBytes: 1 << 30}, 16, 32<<30)
	if b.cores != 1.5 || b.mem != 1<<30 {
		t.Fatalf("%+v", b)
	}
}

func TestPauseHoldsNewJobs(t *testing.T) {
	skipWindows(t)
	r := newRunner(t, Config{Mode: "native", Limiter: "soft"})
	rec := newRecorder()
	r.SetLimits(proto.Limits{Paused: true})
	if err := r.Start(sh("held", "echo ran"), rec); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	if out := rec.output("held", "stdout"); out != "" {
		t.Fatalf("job ran while paused: %q", out)
	}
	if !strings.Contains(rec.stateLog("held"), "paused") {
		t.Fatalf("no paused notice: %s", rec.stateLog("held"))
	}
	r.SetLimits(proto.Limits{})
	e := rec.wait(t, "held", 20*time.Second)
	if e.ExitCode != 0 || rec.output("held", "stdout") != "ran\n" {
		t.Fatalf("%+v", e)
	}
	// Cancelling a held job works too.
	r.SetLimits(proto.Limits{Paused: true})
	r.Start(sh("held2", "echo ran"), rec)
	time.Sleep(100 * time.Millisecond)
	r.Cancel("held2")
	if e := rec.wait(t, "held2", 20*time.Second); e.Reason != ReasonCancelled {
		t.Fatalf("%+v", e)
	}
}

func TestPauseFreezesRunningJobs(t *testing.T) {
	skipWindows(t)
	for name, cfg := range nativeConfigs(t) {
		t.Run(name, func(t *testing.T) {
			r := newRunner(t, cfg)
			rec := newRecorder()
			if err := r.Start(sh("tick", `i=0; while [ $i -lt 2000 ]; do echo $i; i=$((i+1)); sleep 0.02; done`), rec); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 10*time.Second, "output", func() bool { return len(rec.output("tick", "stdout")) > 10 })
			r.SetLimits(proto.Limits{Paused: true})
			time.Sleep(300 * time.Millisecond)
			frozenAt := len(rec.output("tick", "stdout"))
			time.Sleep(700 * time.Millisecond)
			if n := len(rec.output("tick", "stdout")); n != frozenAt {
				t.Fatalf("job produced %d bytes while frozen", n-frozenAt)
			}
			if !strings.Contains(rec.stateLog("tick"), "frozen") {
				t.Errorf("no frozen notice: %s", rec.stateLog("tick"))
			}
			r.SetLimits(proto.Limits{Paused: false})
			waitFor(t, 10*time.Second, "output after resume", func() bool { return len(rec.output("tick", "stdout")) > frozenAt })
			// A frozen job can still be cancelled.
			r.SetLimits(proto.Limits{Paused: true})
			time.Sleep(200 * time.Millisecond)
			r.Cancel("tick")
			if e := rec.wait(t, "tick", 20*time.Second); e.Reason != ReasonCancelled {
				t.Fatalf("%+v", e)
			}
		})
	}
}

func TestSoftCPUThrottle(t *testing.T) {
	skipWindows(t)
	r := newRunner(t, Config{Mode: "native", Limiter: "soft", Threads: 4, MemoryBytes: 8 << 30})
	rec := newRecorder()
	r.SetLimits(proto.Limits{Cores: 0.3, MemoryBytes: 1 << 30})
	if err := r.Start(sh("spin", `while :; do :; done`), rec); err != nil {
		t.Fatal(err)
	}
	// Let the controller settle, then measure over a window.
	time.Sleep(2 * time.Second)
	c0, _, ok := jobUsage(r, "spin")
	if !ok {
		t.Fatal("no usage")
	}
	t0 := time.Now()
	time.Sleep(3 * time.Second)
	c1, _, _ := jobUsage(r, "spin")
	rate := (c1 - c0) / time.Since(t0).Seconds()
	t.Logf("unlimited spin loop held to %.2f cores (limit 0.30)", rate)
	if rate > 0.55 || rate < 0.1 {
		t.Errorf("rate %.2f cores, want about 0.3", rate)
	}
	r.Cancel("spin")
	rec.wait(t, "spin", 20*time.Second)
}

func jobUsage(r *Runner, id string) (cpu float64, mem uint64, ok bool) {
	r.mu.Lock()
	j := r.jobs[id]
	r.mu.Unlock()
	if j == nil {
		return 0, 0, false
	}
	j.mu.Lock()
	ctl := j.ctl
	j.mu.Unlock()
	if ctl == nil {
		return 0, 0, false
	}
	u, ok := ctl.stats()
	return u.cpuSeconds, u.memCurrent, ok
}

func TestTunnelNative(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("cannot listen on loopback")
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	// The node's own loopback: only with the owner's consent.
	if _, err := newRunner(t, Config{Mode: "native"}).Dial(context.Background(), "", ln.Addr().(*net.TCPAddr).Port); err == nil || !strings.Contains(err.Error(), FlagLocalTunnels) {
		t.Fatalf("a tunnel to the node's localhost without the owner's consent: %v", err)
	}
	r := newRunner(t, Config{Mode: "native", Policy: func() Policy { return Policy{AllowLocalTunnels: true} }})
	conn, err := r.Dial(context.Background(), "", ln.Addr().(*net.TCPAddr).Port)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write([]byte("ping"))
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("%q %v", buf, err)
	}
	if _, err := r.Dial(context.Background(), "", 1); err == nil {
		t.Fatal("dial to closed port succeeded")
	}
	if _, err := r.Dial(context.Background(), "nojob", 80); err == nil {
		t.Fatal("dial into unknown job succeeded")
	}
	if _, err := r.Dial(context.Background(), "", 70000); err == nil {
		t.Fatal("invalid port accepted")
	}
}

func TestShutdownKillsJobs(t *testing.T) {
	skipWindows(t)
	r := newRunner(t, Config{Mode: "native", Limiter: "soft"})
	rec := newRecorder()
	for i := range 3 {
		if err := r.Start(sh(fmt.Sprint("sleep", i), "sleep 300"), rec); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, 10*time.Second, "jobs to run", func() bool { _, _, n := r.Usage(); return n == 3 })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	start := time.Now()
	r.Shutdown(ctx)
	if ctx.Err() != nil {
		t.Fatal("shutdown did not finish")
	}
	for i := range 3 {
		e := rec.wait(t, fmt.Sprint("sleep", i), time.Second)
		if e.Reason != ReasonShutdown {
			t.Errorf("%+v", e)
		}
	}
	t.Logf("shutdown of 3 jobs took %v", time.Since(start))
	if err := r.Start(sh("late", "true"), rec); err == nil {
		t.Fatal("job accepted after shutdown")
	}
}

func TestFlakeShadow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hard links and symlinks")
	}
	root := t.TempDir()
	tree := filepath.Join(root, "tree")
	os.MkdirAll(filepath.Join(tree, "src"), 0o755)
	os.MkdirAll(filepath.Join(tree, "target"), 0o755)
	os.WriteFile(filepath.Join(tree, "flake.nix"), []byte("{}"), 0o644)
	os.WriteFile(filepath.Join(tree, "src", "main.rs"), []byte("fn main(){}"), 0o644)
	os.WriteFile(filepath.Join(tree, "target", "huge.o"), []byte("build output"), 0o644)
	os.Symlink("src/main.rs", filepath.Join(tree, "link"))
	r := &Runner{}
	shadow, err := r.flakeShadow(tree, []string{"flake.nix", "src/main.rs", "link"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(shadow, "target")); err == nil {
		t.Fatal("build output leaked into the flake source")
	}
	a, _ := os.Stat(filepath.Join(tree, "src", "main.rs"))
	b, err := os.Stat(filepath.Join(shadow, "src", "main.rs"))
	if err != nil || !os.SameFile(a, b) {
		t.Fatal("source not hard-linked")
	}
	if l, _ := os.Readlink(filepath.Join(shadow, "link")); l != "src/main.rs" {
		t.Fatalf("symlink %q", l)
	}
	// A sync replaces a file by rename: the shadow must follow, and files
	// dropped from the manifest must go.
	os.WriteFile(filepath.Join(tree, "src", "new.rs"), []byte("v2"), 0o644)
	os.Rename(filepath.Join(tree, "src", "new.rs"), filepath.Join(tree, "src", "main.rs"))
	shadow, err = r.flakeShadow(tree, []string{"flake.nix", "src/main.rs"})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(shadow, "src", "main.rs")); string(b) != "v2" {
		t.Fatalf("stale shadow: %q", b)
	}
	if _, err := os.Lstat(filepath.Join(shadow, "link")); err == nil {
		t.Fatal("dropped file kept")
	}
	if got := shadowFlakeDir(tree, shadow, filepath.Join(tree, "src")); got != filepath.Join(shadow, "src") {
		t.Fatal(got)
	}
	if s, _ := r.flakeShadow(tree, nil); s != tree {
		t.Fatal("unknown file list must use the tree itself")
	}
}

// TestCloseIfIdle: an update must never slip in between a job and its start.
func TestCloseIfIdle(t *testing.T) {
	skipWindows(t)
	r := newRunner(t, Config{Mode: "native", Limiter: "soft", Threads: 2, MemoryBytes: 1 << 30})
	rec := newRecorder()
	if err := r.Start(sh("a", "sleep 100"), rec); err != nil {
		t.Fatal(err)
	}
	if r.CloseIfIdle() {
		t.Fatal("closed with a job")
	}
	r.Cancel("a")
	rec.wait(t, "a", 20*time.Second)
	waitFor(t, 5*time.Second, "an idle runner to close", r.CloseIfIdle)
	if err := r.Start(sh("b", "true"), rec); err == nil {
		t.Fatal("a closed runner took a job")
	}
}
