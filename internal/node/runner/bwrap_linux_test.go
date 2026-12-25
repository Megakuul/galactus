package runner

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// TestBwrapWalls: what a job in bubblewrap must not reach, each probe next to
// something of the same kind that it must.
func TestBwrapWalls(t *testing.T) {
	r := bwrapRunner(t)
	info := r.Info()
	t.Logf("%+v", info)
	if info.Isolation != IsolatedContainer || !strings.HasPrefix(info.ContainerRT, "bubblewrap ") || !info.HardLimits {
		t.Fatalf("%+v", info)
	}
	// A service on the machine's localhost, and one in the abstract
	// namespace, which has no file to hide.
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	abstract, err := net.Listen("unix", "@galactus-test-"+strconv.Itoa(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	defer abstract.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	// What the helper keeps next to the workspaces.
	secret := filepath.Join(r.cfg.WorkRoot, "secret")
	os.WriteFile(secret, []byte("x"), 0o600)

	rec := newRecorder()
	script := fmt.Sprintf(`
for a in 127.0.0.1 169.254.1.1 $(ip -4 route show default 2>/dev/null | cut -d' ' -f3); do
  timeout 5 bash -c "exec 3<>/dev/tcp/$a/%d" 2>/dev/null && echo "REACHED $a"
done
grep -c galactus-test /proc/net/unix
[ -e %s ] && echo SECRET
ls -d /proc/[0-9]* | wc -l
grep -E '^(CapEff|CapBnd|NoNewPrivs):' /proc/self/status
echo x > /x 2>/dev/null && echo ROOT-WRITABLE
echo x > /sys/fs/cgroup/memory.max 2>/dev/null && echo LIMIT-WRITABLE
echo "max $(cat /sys/fs/cgroup/memory.max)"
echo "env $PROBE"
grep ^nameserver /etc/resolv.conf
timeout 20 getent hosts cache.nixos.org >/dev/null && echo DNS
cat /proc/keys | wc -l
hostname 2>/dev/null || cat /proc/sys/kernel/hostname
echo "score $(cat /proc/self/oom_score_adj)"
`, port, secret)
	spec := sh("w", script)
	spec.MemoryBytes = 256 << 20
	// Would run in every program outside the sandbox that inherits it.
	spec.Env = map[string]string{"PROBE": "a b\nc", "LD_PRELOAD": "/galactus-test-none.so"}
	if err := r.Start(spec, rec); err != nil {
		t.Fatal(err)
	}
	e := rec.wait(t, "w", time.Minute)
	out, errOut := rec.output("w", "stdout"), rec.output("w", "stderr")
	t.Logf("%+v\n%s\n%s", e, out, lastLines(errOut, 5))
	for _, bad := range []string{"REACHED", "SECRET", "ROOT-WRITABLE", "LIMIT-WRITABLE"} {
		if strings.Contains(out, bad) {
			t.Errorf("isolation: %s", bad)
		}
	}
	for _, want := range []string{"CapEff:\t0000000000000000\n", "NoNewPrivs:\t1\n", "max 268435456\n", "env a b\nc\n", "nameserver " + jobDNS + "\n", "score " + jobOOMScore + "\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q", want)
		}
	}
	if _, err := net.LookupHost("cache.nixos.org"); err == nil && !strings.Contains(out, "DNS\n") {
		t.Error("no name resolution in the sandbox")
	}
}

// TestBwrapOutsideEnvironment: no program of a job that is outside its walls
// has anything of the job's environment, or it could be told what to load.
func TestBwrapOutsideEnvironment(t *testing.T) {
	r := bwrapRunner(t)
	rec := newRecorder()
	spec := sh("e", "echo up; sleep 100")
	spec.Env = map[string]string{"JOBMARK": "1"}
	if err := r.Start(spec, rec); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Minute, "the job", func() bool { return rec.output("e", "stdout") == "up\n" })
	r.mu.Lock()
	cg := r.jobs["e"].ctl.(*bwrapCtl).cgroupPath()
	r.mu.Unlock()
	self, _ := os.Readlink("/proc/self/ns/mnt")
	outside, inside := 0, 0
	for _, pid := range cgroupDir(cg).pids() {
		p := "/proc/" + strconv.Itoa(pid)
		env, _ := os.ReadFile(p + "/environ")
		cmdline, _ := os.ReadFile(p + "/cmdline")
		ns, _ := os.Readlink(p + "/ns/mnt")
		marked := strings.Contains(string(env), "JOBMARK") || strings.Contains(string(cmdline), "JOBMARK")
		if ns == self || strings.Contains(string(cmdline), "pasta") {
			outside++
			if marked {
				t.Errorf("outside the sandbox, with the job's environment: %q", cmdline)
			}
		} else if marked {
			inside++
		}
	}
	if outside < 2 || inside < 1 {
		t.Errorf("%d programs outside, %d inside: the test saw nothing", outside, inside)
	}
	// Everything is gone after a cancel, the network's program included.
	pids := cgroupDir(cg).pids()
	r.Cancel("e")
	rec.wait(t, "e", 30*time.Second)
	waitFor(t, 5*time.Second, "all programs to end", func() bool {
		for _, p := range pids {
			if alive(p) {
				return false
			}
		}
		return true
	})
}

// TestBwrapRefusesStrong: there is no weaker substitute for a level that is
// out of reach.
func TestBwrapRefusesStrong(t *testing.T) {
	r := bwrapRunner(t)
	if why := r.Info().Unavailable[proto.IsolationStrong]; !strings.Contains(why, "strong isolation needs podman") {
		t.Fatalf("strong isolation: %q", why)
	}
	r.SetIsolation(proto.IsolationStrong)
	rec := newRecorder()
	err := r.Start(sh("s", "echo ran"), rec)
	if err == nil {
		e := rec.wait(t, "s", 30*time.Second)
		if e.Reason != ReasonStartFailed || !strings.Contains(e.Error, "strong isolation needs podman") {
			t.Fatalf("%+v", e)
		}
	}
	if out := rec.output("s", "stdout"); out != "" {
		t.Fatalf("the job ran: %q", out)
	}
}

// TestBwrapRefusals: without a network of its own or enforced limits a job is
// not isolated to the standard level, so bubblewrap is not used.
func TestBwrapRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		cfg  Config
		want string
	}{
		"image":   {Config{Image: "x"}, "container images"},
		"network": {Config{Network: "host"}, "network of its own"},
		"limits":  {Config{Limiter: "soft"}, "would not enforce"},
	} {
		c.cfg.WorkRoot, c.cfg.HelperPath, c.cfg.Runtime = t.TempDir(), os.Args[0], RuntimeBubblewrap
		if _, err := detectBwrap(&c.cfg); err == nil || !strings.Contains(err.Error(), c.want) && os.Getuid() != 0 {
			t.Errorf("%s: %v", name, err)
		}
		c.cfg.Mode = "container"
		if _, err := detectLaunchers(&c.cfg); err == nil {
			t.Errorf("%s: containers promised", name)
		}
	}
}

// TestContainerDisplay: a job sees the socket of its own display at its path, can
// write to it, and sees nothing else of the directory it is in.
func TestContainerDisplay(t *testing.T) { inContainers(t, containerDisplay) }

func containerDisplay(t *testing.T, r *Runner) {
	dir := t.TempDir()
	var closed atomic.Bool
	for _, name := range []string{"wayland-1", "sway-ipc.sock"} {
		ln, err := net.Listen("unix", filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
	}
	r.cfg.VirtualDisplay = func(_ context.Context, jobID string, _ func(string)) (*JobDisplay, error) {
		sock := filepath.Join(dir, "wayland-1")
		return &JobDisplay{Env: map[string]string{"WAYLAND_DISPLAY": sock}, Mounts: []string{sock}, Close: func() { closed.Store(true) }}, nil
	}
	rec := newRecorder()
	spec := sh("d", `[ -S "$WAYLAND_DISPLAY" ] && [ -w "$WAYLAND_DISPLAY" ] && echo SOCKET; ls "$(dirname "$WAYLAND_DISPLAY")"`)
	spec.Display = true
	if err := r.Start(spec, rec); err != nil {
		t.Fatal(err)
	}
	e := rec.wait(t, "d", time.Minute)
	if out := rec.output("d", "stdout"); out != "SOCKET\nwayland-1\n" {
		t.Errorf("%+v %q %q", e, out, rec.output("d", "stderr"))
	}
	if !closed.Load() {
		t.Error("the display outlived its job")
	}
	// Asking for the real one is another matter.
	spec.JobID, spec.RealDisplay = "r", true
	r.Start(spec, rec)
	if e := rec.wait(t, "r", time.Minute); e.Reason != ReasonStartFailed || !strings.Contains(e.Error, FlagDisplay) {
		t.Errorf("the real display without its owner's word: %+v", e)
	}
}
