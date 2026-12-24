package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

func init() {
	// A tiny TCP echo server the tests run as a job inside containers,
	// where no particular tool can be assumed.
	if len(os.Args) == 3 && os.Args[1] == "__test-echo" {
		ln, err := net.Listen("tcp", "127.0.0.1:"+os.Args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("listening")
		for {
			c, err := ln.Accept()
			if err != nil {
				os.Exit(0)
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}
}

// hardConfigs are the kernel-enforced ways of running jobs that work here.
func hardConfigs(t *testing.T) map[string]Config {
	out := map[string]Config{}
	for name, cfg := range nativeConfigs(t) {
		if name != "soft" {
			out[name] = cfg
		}
	}
	root := t.TempDir()
	if _, err := detectContainer(&Config{WorkRoot: root, HelperPath: os.Args[0]}); err == nil {
		out["container"] = Config{Mode: "container", WorkRoot: root}
	} else {
		t.Logf("containers not usable here: %v", err)
	}
	if cfg, ok := bwrapConfig(t); ok {
		out["bubblewrap"] = cfg
	}
	return out
}

func cgroupFile(t *testing.T, r *Runner, id, file string) string {
	t.Helper()
	var dir string
	waitFor(t, 15*time.Second, "cgroup of "+id, func() bool {
		r.mu.Lock()
		j := r.jobs[id]
		r.mu.Unlock()
		if j == nil {
			return false
		}
		j.mu.Lock()
		ctl := j.ctl
		j.mu.Unlock()
		p, ok := ctl.(interface{ cgroupPath() string })
		if !ok || ctl == nil {
			return false
		}
		dir = p.cgroupPath()
		if dir != "" && file == "cgroup.events" {
			// The runtime freezes the child cgroup that holds the processes.
			if _, err := os.Stat(filepath.Join(dir, "container")); err == nil {
				dir = filepath.Join(dir, "container")
			}
		}
		return dir != ""
	})
	return readTrim(filepath.Join(dir, file))
}

func expectFile(t *testing.T, r *Runner, id, file, want string) {
	t.Helper()
	var got string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if got = cgroupFile(t, r, id, file); got == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("job %s: %s = %q, want %q", id, file, got, want)
}

// TestLiveLimits is requirement R7.3: limits change on running jobs without
// restarting them, verified in the kernel's own files.
func TestLiveLimits(t *testing.T) {
	configs := hardConfigs(t)
	if len(configs) == 0 {
		t.Skip("no kernel-enforced limiter usable on this machine")
	}
	for name, cfg := range configs {
		t.Run(name, func(t *testing.T) {
			cfg.Threads, cfg.MemoryBytes = 8, 8<<30
			r := newRunner(t, cfg)
			if !r.Info().HardLimits {
				t.Skipf("limits are not enforced by the kernel here: %+v", r.Info())
			}
			rec := newRecorder()
			r.SetLimits(proto.Limits{Cores: 2, MemoryBytes: 1 << 30})
			if err := r.Start(sh("a", "echo up; sleep 300"), rec); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 30*time.Second, "job a", func() bool { return rec.output("a", "stdout") == "up\n" })
			expectFile(t, r, "a", "cpu.max", "200000 100000")
			expectFile(t, r, "a", "memory.max", fmt.Sprint(1<<30))

			// The user turns the node down while the job runs.
			r.SetLimits(proto.Limits{Cores: 1.5, MemoryBytes: 512 << 20})
			expectFile(t, r, "a", "cpu.max", "150000 100000")
			expectFile(t, r, "a", "memory.max", fmt.Sprint(512<<20))
			expectFile(t, r, "a", "memory.high", "max")

			// A second job asks for half a core: the first one gives it up.
			b := sh("b", "echo up; sleep 300")
			b.Cores, b.MemoryBytes = 0.5, 128<<20
			if err := r.Start(b, rec); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 30*time.Second, "job b", func() bool { return rec.output("b", "stdout") == "up\n" })
			expectFile(t, r, "b", "cpu.max", "50000 100000")
			expectFile(t, r, "b", "memory.max", fmt.Sprint(128<<20))
			expectFile(t, r, "a", "cpu.max", "100000 100000")
			expectFile(t, r, "a", "memory.max", fmt.Sprint(384<<20))

			// And gets it back when the second job is gone.
			r.Cancel("b")
			rec.wait(t, "b", 20*time.Second)
			expectFile(t, r, "a", "cpu.max", "150000 100000")
			expectFile(t, r, "a", "memory.max", fmt.Sprint(512<<20))

			// No limits from the control plane: half the machine.
			r.SetLimits(proto.Limits{})
			expectFile(t, r, "a", "cpu.max", "400000 100000")
			expectFile(t, r, "a", "memory.max", fmt.Sprint(4<<30))

			// Paused: frozen in the kernel, thawed on resume.
			r.SetLimits(proto.Limits{Paused: true})
			waitFor(t, 10*time.Second, "freeze", func() bool {
				return strings.Contains(cgroupFile(t, r, "a", "cgroup.events"), "frozen 1")
			})
			r.SetLimits(proto.Limits{})
			waitFor(t, 10*time.Second, "thaw", func() bool {
				return strings.Contains(cgroupFile(t, r, "a", "cgroup.events"), "frozen 0")
			})

			// All of that without restarting the job.
			if _, exited := rec.exits["a"]; exited {
				t.Fatal("job a exited during limit changes")
			}
			if out := rec.output("a", "stdout"); out != "up\n" {
				t.Fatalf("job a was restarted: %q", out)
			}
			cores, mem, n := r.Usage()
			if n != 1 || mem == 0 {
				t.Errorf("usage: %v cores, %d bytes, %d jobs", cores, mem, n)
			}
			r.Cancel("a")
			rec.wait(t, "a", 20*time.Second)
		})
	}
}

// TestMemoryLoweredBelowUsage: taking memory away from a job that is using
// it must not silently kill it.
func TestMemoryLoweredBelowUsage(t *testing.T) {
	configs := hardConfigs(t)
	if len(configs) == 0 {
		t.Skip("no kernel-enforced limiter usable on this machine")
	}
	for name, cfg := range configs {
		t.Run(name, func(t *testing.T) {
			cfg.Threads, cfg.MemoryBytes = 8, 8<<30
			r := newRunner(t, cfg)
			if !r.Info().HardLimits {
				t.Skip("limits are not enforced by the kernel here")
			}
			rec := newRecorder()
			r.SetLimits(proto.Limits{Cores: 2, MemoryBytes: 1 << 30})
			// tail holds roughly 150 MB until its input ends. A shell variable
			// of that size takes minutes to fill on an emulated machine.
			if err := r.Start(sh("hog", `(head -c 150000000 /dev/zero; echo held >&2; sleep 300) | tail -c 150000000`), rec); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 60*time.Second, "allocation", func() bool { return strings.Contains(rec.output("hog", "stderr"), "held") })
			waitFor(t, 10*time.Second, "usage sample", func() bool { _, mem, _ := r.Usage(); return mem > 64<<20 })

			// On a machine short of memory the kernel may already be
			// swapping the idle job out, so the new limit is set relative
			// to what the job holds at this moment.
			// Read from the kernel now: the sampled figure may date from the
			// middle of the allocation, when the shell held twice as much.
			_, held, _ := jobUsage(r, "hog")
			lowered := max(held/2, 32<<20)
			lowered -= lowered % 4096
			r.SetLimits(proto.Limits{Cores: 2, MemoryBytes: lowered})
			waitFor(t, 10*time.Second, "notice; states: "+rec.stateLog("hog"), func() bool { return strings.Contains(rec.stateLog("hog"), "not killing it") })
			// Pressure first: the reclaim threshold is the new limit while
			// the hard limit is still the old one, or, if the kernel has
			// already squeezed the job under the limit, the hard limit is
			// in place and the job was told.
			var high, max, log string
			sawPressure := false
			waitFor(t, 60*time.Second, "pressure or settled limit", func() bool {
				high, max = cgroupFile(t, r, "hog", "memory.high"), cgroupFile(t, r, "hog", "memory.max")
				log = rec.stateLog("hog")
				pending := high == fmt.Sprint(lowered) && max == fmt.Sprint(1<<30)
				sawPressure = sawPressure || pending
				settled := max == fmt.Sprint(lowered) && high == "max" && strings.Contains(log, "hard limit is now in force")
				return pending || settled
			})
			t.Logf("memory.high=%s memory.max=%s (pressure phase observed: %v)", high, max, sawPressure)
			t.Logf("states: %s", log)
			time.Sleep(1500 * time.Millisecond)
			if e, exited := rec.exits["hog"]; exited {
				t.Fatalf("the job was killed by the limit change: %+v", e)
			}
			if ev := cgroupFile(t, r, "hog", "memory.events"); !strings.Contains(ev, "oom_kill 0") {
				t.Fatalf("memory.events: %s", ev)
			}
			r.Cancel("hog")
			rec.wait(t, "hog", 20*time.Second)
		})
	}
}

// TestOOMIsReported: a job that outgrows its limit is killed by the kernel,
// and the exit says so instead of looking like an ordinary failure.
func TestOOMIsReported(t *testing.T) {
	configs := hardConfigs(t)
	for name, cfg := range configs {
		t.Run(name, func(t *testing.T) {
			cfg.Threads, cfg.MemoryBytes = 8, 8<<30
			r := newRunner(t, cfg)
			if !r.Info().HardLimits {
				t.Skip("limits are not enforced by the kernel here")
			}
			rec := newRecorder()
			spec := sh("oom", `x=$(head -c 400000000 /dev/zero | tr '\0' a); echo survived ${#x}`)
			spec.MemoryBytes = 48 << 20
			if err := r.Start(spec, rec); err != nil {
				t.Fatal(err)
			}
			e := rec.wait(t, "oom", 120*time.Second)
			t.Logf("exit: %+v", e)
			if strings.Contains(rec.output("oom", "stdout"), "survived") {
				// With plenty of swap the kernel may push the job through.
				t.Skip("the kernel swapped instead of killing")
			}
			if e.ExitCode == 0 || e.Reason != ReasonOOM || !strings.Contains(rec.stateLog("oom"), "out of memory") {
				t.Fatalf("%+v", e)
			}
		})
	}
}

func containerRunner(t *testing.T) *Runner {
	t.Helper()
	root := t.TempDir()
	if _, err := detectContainer(&Config{WorkRoot: root, HelperPath: os.Args[0]}); err != nil {
		t.Skipf("no working rootless container runtime: %v", err)
	}
	return newRunner(t, Config{Mode: "container", WorkRoot: root, Threads: 8, MemoryBytes: 8 << 30})
}

// bwrapConfig runs jobs in bubblewrap also where podman works.
func bwrapConfig(t *testing.T) (Config, bool) {
	root := t.TempDir()
	if _, err := detectBwrap(&Config{WorkRoot: root, HelperPath: os.Args[0]}); err != nil {
		t.Logf("bubblewrap not usable here: %v", err)
		return Config{}, false
	}
	return Config{Mode: "container", Runtime: RuntimeBubblewrap, WorkRoot: root, Threads: 8, MemoryBytes: 8 << 30}, true
}

// inContainers runs a test in podman and in bubblewrap, which have to look
// the same to a job.
func inContainers(t *testing.T, test func(*testing.T, *Runner)) {
	t.Run("podman", func(t *testing.T) { test(t, containerRunner(t)) })
	t.Run("bubblewrap", func(t *testing.T) { test(t, bwrapRunner(t)) })
}

func bwrapRunner(t *testing.T) *Runner {
	t.Helper()
	cfg, ok := bwrapConfig(t)
	if !ok {
		t.Skip("no bubblewrap with enforced limits here")
	}
	return newRunner(t, cfg)
}

func TestContainerEndToEnd(t *testing.T) { inContainers(t, containerEndToEnd) }

func containerEndToEnd(t *testing.T, r *Runner) {
	info := r.Info()
	t.Logf("runner: %+v", info)
	if info.Isolation != "container" || info.ContainerRT == "" {
		t.Fatalf("%+v", info)
	}
	rec := newRecorder()
	tree, _ := r.WorkspaceDir("ws")
	os.MkdirAll(tree, 0o755)
	os.WriteFile(filepath.Join(tree, "input.txt"), []byte("from host\n"), 0o644)
	hostHome, _ := os.UserHomeDir()

	script := `
echo "uid=$(id -u)"
cat input.txt
echo written > output.txt
echo "$GREETING" >&2
if [ -e "` + hostHome + `/.ssh" ] || [ -e "` + hostHome + `/.config" ]; then echo HOST-HOME-VISIBLE; fi
if touch /etc/galactus-test 2>/dev/null || touch /usr/galactus-test 2>/dev/null; then echo SYSTEM-WRITABLE; fi
echo cached > "$HOME/cache-file"
echo "home=$HOME pwd=$(pwd)"
echo tmp > /tmp/x && echo tmp-ok
read line; echo "got $line"
exit 3`
	spec := sh("c1", script)
	spec.Env = map[string]string{"GREETING": "hello"}
	if err := r.Start(spec, rec); err != nil {
		t.Fatal(err)
	}
	r.Stdin("c1", proto.JobInput{Data: []byte("typed\n")})
	e := rec.wait(t, "c1", 60*time.Second)
	out := rec.output("c1", "stdout")
	t.Logf("exit %+v\nstdout:\n%s", e, out)
	if e.ExitCode != 3 || e.Error != "" {
		t.Fatalf("exit %+v; stderr %q", e, rec.output("c1", "stderr"))
	}
	for _, want := range []string{fmt.Sprintf("uid=%d\n", os.Getuid()), "from host\n", "pwd=" + tree + "\n", "tmp-ok\n", "got typed\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q", want)
		}
	}
	for _, bad := range []string{"HOST-HOME-VISIBLE", "SYSTEM-WRITABLE"} {
		if strings.Contains(out, bad) {
			t.Errorf("isolation: %s", bad)
		}
	}
	if rec.output("c1", "stderr") != "hello\n" {
		t.Errorf("stderr %q", rec.output("c1", "stderr"))
	}
	// The workspace is shared read-write and files keep the user as owner.
	b, err := os.ReadFile(filepath.Join(tree, "output.txt"))
	if err != nil || string(b) != "written\n" {
		t.Fatalf("output.txt: %q %v", b, err)
	}
	if err := os.Remove(filepath.Join(tree, "output.txt")); err != nil {
		t.Errorf("file created in the container is not ours: %v", err)
	}
	if e.PeakMemoryBytes == 0 || e.CPUSeconds <= 0 || e.WallSeconds <= 0 {
		t.Errorf("usage of a short container job is missing: %+v", e)
	}

	// The home survives between jobs of a workspace (build caches).
	if err := r.Start(sh("c2", `cat "$HOME/cache-file"; [ -e /tmp/x ] && echo TMP-SHARED; true`), rec); err != nil {
		t.Fatal(err)
	}
	e = rec.wait(t, "c2", 60*time.Second)
	if e.ExitCode != 0 || rec.output("c2", "stdout") != "cached\n" {
		t.Fatalf("second job: %+v %q %q", e, rec.output("c2", "stdout"), rec.output("c2", "stderr"))
	}

	// The host's nix store and daemon are usable from inside.
	if _, err := exec.LookPath("nix"); err == nil {
		spec := proto.JobSpec{JobID: "c3", WorkspaceID: "ws", Toolchain: proto.ToolchainNone,
			Argv: []string{r.nix, "--extra-experimental-features", "nix-command", "store", "info"}}
		if err := r.Start(spec, rec); err != nil {
			t.Fatal(err)
		}
		e = rec.wait(t, "c3", 60*time.Second)
		all := rec.output("c3", "stdout") + rec.output("c3", "stderr")
		t.Logf("nix store info in container: %s", strings.ReplaceAll(strings.TrimSpace(all), "\n", "; "))
		if e.ExitCode != 0 {
			t.Errorf("nix cannot reach the host store: %+v", e)
		}
	}
}

func TestContainerTTYAndGPU(t *testing.T) { inContainers(t, containerTTYAndGPU) }

func containerTTYAndGPU(t *testing.T, r *Runner) {
	rec := newRecorder()
	spec := sh("t1", `[ -t 0 ] && [ -t 1 ] && echo is-a-tty; echo "TERM=$TERM"`)
	spec.TTY = true
	if err := r.Start(spec, rec); err != nil {
		t.Fatal(err)
	}
	e := rec.wait(t, "t1", 60*time.Second)
	if out := rec.output("t1", "stdout"); e.ExitCode != 0 || !strings.Contains(out, "is-a-tty") || !strings.Contains(out, "TERM=") {
		t.Fatalf("%+v %q", e, out)
	}

	nodes, _ := filepath.Glob("/dev/dri/renderD*")
	if len(nodes) == 0 {
		t.Log("no render node on this machine: GPU passthrough not tested")
	} else {
		// Without the flag the device must be absent; with it, usable.
		spec := sh("g0", `[ -e `+nodes[0]+` ] && echo present || echo absent`)
		r.Start(spec, rec)
		rec.wait(t, "g0", 60*time.Second)
		if out := rec.output("g0", "stdout"); out != "absent\n" {
			t.Errorf("render node without GPU flag: %q", out)
		}
		spec = sh("g1", `[ -r `+nodes[0]+` ] && [ -w `+nodes[0]+` ] && echo usable; ls /sys/class/drm | head -3`)
		spec.GPU = true
		r.Start(spec, rec)
		e := rec.wait(t, "g1", 60*time.Second)
		if out := rec.output("g1", "stdout"); !strings.Contains(out, "usable") {
			t.Errorf("render node not usable in the container: %+v %q %q", e, out, rec.output("g1", "stderr"))
		}
	}

	if f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0); err != nil {
		t.Log("no usable /dev/kvm on this machine: KVM passthrough not tested")
	} else {
		f.Close()
		const probe = `[ -e /dev/kvm ] && echo present || echo absent; (exec 3<>/dev/kvm) 2>/dev/null && echo usable`
		r.Start(sh("k0", probe), rec)
		rec.wait(t, "k0", 60*time.Second)
		if out := rec.output("k0", "stdout"); out != "absent\n" {
			t.Errorf("/dev/kvm without the KVM flag: %q", out)
		}
		spec := sh("k1", probe)
		spec.KVM = true
		r.Start(spec, rec)
		e := rec.wait(t, "k1", 60*time.Second)
		if out := rec.output("k1", "stdout"); out != "present\nusable\n" {
			t.Errorf("/dev/kvm in the container: %+v %q %q", e, out, rec.output("k1", "stderr"))
		}
		t.Log("KVM passthrough tested")
	}

	if _, _, ok := displayAccess(os.Getuid()); !ok {
		t.Log("no display server reachable: display passthrough not tested")
	} else {
		spec := sh("d1", `if [ -n "$WAYLAND_DISPLAY" ]; then [ -S "$XDG_RUNTIME_DIR/$WAYLAND_DISPLAY" ] && echo wayland-socket; fi; if [ -n "$DISPLAY" ]; then ls /tmp/.X11-unix | head -1; fi`)
		spec.Display = true
		// Not without the owner's word.
		spec.JobID = "d0"
		r.Start(spec, rec)
		if e := rec.wait(t, "d0", 60*time.Second); e.Reason != ReasonStartFailed || !strings.Contains(e.Error, FlagDisplay) {
			t.Fatalf("a job got the real display without the owner's consent: %+v", e)
		}
		r.cfg.Policy = func() Policy { return Policy{AllowDisplay: true} }
		spec.JobID = "d1"
		r.Start(spec, rec)
		e := rec.wait(t, "d1", 60*time.Second)
		out := rec.output("d1", "stdout")
		t.Logf("display in container: %q", out)
		if e.ExitCode != 0 || strings.TrimSpace(out) == "" {
			t.Errorf("display not reachable: %+v %q", e, rec.output("d1", "stderr"))
		}
	}
}

func TestContainerCancelPauseTunnel(t *testing.T) { inContainers(t, containerCancelPauseTunnel) }

func containerCancelPauseTunnel(t *testing.T, r *Runner) {
	rec := newRecorder()
	spec := proto.JobSpec{JobID: "srv", WorkspaceID: "ws", Toolchain: proto.ToolchainNone, Detach: true,
		Argv: []string{helperInContainer, "__test-echo", "7654"}}
	if err := r.Start(spec, rec); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 60*time.Second, "server", func() bool { return strings.Contains(rec.output("srv", "stdout"), "listening") })

	// The port is inside the job's network namespace, not on the host.
	if c, err := net.DialTimeout("tcp", "127.0.0.1:7654", time.Second); err == nil {
		c.Close()
		t.Log("port 7654 is also open on the host; cannot show the namespace is private")
	}
	conn, err := r.Dial(context.Background(), "srv", 7654)
	if err != nil {
		t.Fatalf("tunnel: %v", err)
	}
	fmt.Fprintf(conn, "through the tunnel\n")
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || line != "through the tunnel\n" {
		t.Fatalf("%q %v", line, err)
	}
	conn.Close()
	if _, err := r.Dial(context.Background(), "srv", 7655); err == nil {
		t.Fatal("tunnel to a closed port reported success")
	} else {
		t.Logf("closed port: %v", err)
	}

	// Pause freezes the container; resume thaws it.
	r.SetLimits(proto.Limits{Paused: true})
	waitFor(t, 15*time.Second, "freeze", func() bool { return strings.Contains(cgroupFile(t, r, "srv", "cgroup.events"), "frozen 1") })
	r.SetLimits(proto.Limits{})
	waitFor(t, 15*time.Second, "thaw", func() bool { return strings.Contains(cgroupFile(t, r, "srv", "cgroup.events"), "frozen 0") })

	// Cancel removes the container and everything in it.
	start := time.Now()
	r.Cancel("srv")
	e := rec.wait(t, "srv", 30*time.Second)
	t.Logf("cancel took %v: %+v", time.Since(start), e)
	if e.Reason != ReasonCancelled {
		t.Errorf("%+v", e)
	}
	l, ok := r.launchers.auto.(*containerLauncher)
	if !ok {
		if left, _ := filepath.Glob(filepath.Join(r.cfg.WorkRoot, ".bwrap", "*")); len(left) > 0 {
			t.Errorf("left behind: %v", left)
		}
		return
	}
	out, _ := exec.Command(l.rt, "ps", "-a", "--format", "{{.Names}}").Output()
	if strings.Contains(string(out), "galactus-srv-") {
		t.Errorf("container left behind: %s", out)
	}
}

// nixFlakeDir writes a workspace with a flake whose devShell sets a marker
// variable, reusing the nixpkgs revision this repository is locked to so
// that no network is needed where the repository's own dev shell works.
func nixFlakeDir(t *testing.T, tree string) []string {
	t.Helper()
	if _, err := exec.LookPath("nix"); err != nil {
		t.Skip("nix not installed")
	}
	lock, err := os.ReadFile("../../../flake.lock")
	if err != nil {
		t.Skipf("no flake.lock to borrow nixpkgs from: %v", err)
	}
	lock = onlyNixpkgs(t, lock)
	flake := `{
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  outputs = { self, nixpkgs }:
    let systems = [ "x86_64-linux" "aarch64-linux" "x86_64-darwin" "aarch64-darwin" ];
    in {
      devShells = nixpkgs.lib.genAttrs systems (s: {
        default = nixpkgs.legacyPackages.${s}.mkShell { GALACTUS_MARKER = "from-the-flake"; };
      });
    };
}
`
	os.MkdirAll(filepath.Join(tree, "target"), 0o755)
	os.WriteFile(filepath.Join(tree, "flake.nix"), []byte(flake), 0o644)
	os.WriteFile(filepath.Join(tree, "flake.lock"), lock, 0o644)
	os.WriteFile(filepath.Join(tree, "target", "output.bin"), make([]byte, 1<<20), 0o644)
	// Skip unless the flake evaluates without network.
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	sys := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH] + "-" + runtime.GOOS
	probe := filepath.Join(t.TempDir(), "probe")
	os.MkdirAll(probe, 0o755)
	os.WriteFile(filepath.Join(probe, "flake.nix"), []byte(flake), 0o644)
	os.WriteFile(filepath.Join(probe, "flake.lock"), lock, 0o644)
	out, err := exec.CommandContext(ctx, "nix", "--extra-experimental-features", "nix-command flakes", "build", "--offline", "--no-link",
		probe+"#devShells."+sys+".default.inputDerivation").CombinedOutput()
	if err != nil {
		t.Skipf("the test flake does not build offline here: %v: %s", err, lastLines(string(out), 3))
	}
	return []string{"flake.nix", "flake.lock"}
}

// onlyNixpkgs drops every other input from a lock file: with inputs the test
// flake does not have, nix wants to rewrite the lock, which it cannot in a
// container and which changes the key of the cached environment.
func onlyNixpkgs(t *testing.T, lock []byte) []byte {
	t.Helper()
	var l struct {
		Nodes   map[string]json.RawMessage `json:"nodes"`
		Root    string                     `json:"root"`
		Version int                        `json:"version"`
	}
	if err := json.Unmarshal(lock, &l); err != nil {
		t.Fatal(err)
	}
	var root struct {
		Inputs map[string]json.RawMessage `json:"inputs"`
	}
	if err := json.Unmarshal(l.Nodes[l.Root], &root); err != nil {
		t.Fatal(err)
	}
	var node string
	if err := json.Unmarshal(root.Inputs["nixpkgs"], &node); err != nil {
		t.Fatal(err)
	}
	l.Nodes = map[string]json.RawMessage{
		"nixpkgs": l.Nodes[node],
		"root":    json.RawMessage(`{"inputs":{"nixpkgs":"nixpkgs"}}`),
	}
	l.Root = "root"
	out, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(out, '\n')
}

func lastLines(s string, n int) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, " / ")
}

// TestNixDevelop is requirement R8.1: with a flake in the workspace the
// command runs inside its devShell, natively and in a container using the
// host's store and daemon, and the job reports "preparing" while nix works.
func TestNixDevelop(t *testing.T) {
	modes := map[string]Config{"native": {Mode: "native", Limiter: "soft"}}
	root := t.TempDir()
	if _, err := detectContainer(&Config{WorkRoot: root, HelperPath: os.Args[0]}); err == nil {
		modes["container"] = Config{Mode: "container", WorkRoot: root}
	}
	if cfg, ok := bwrapConfig(t); ok {
		modes["bubblewrap"] = cfg
	}
	for name, cfg := range modes {
		t.Run(name, func(t *testing.T) {
			var files []string
			cfg.Sync = func(ctx context.Context, ws, job, dir string) ([]string, error) { return files, nil }
			r := newRunner(t, cfg)
			tree, _ := r.WorkspaceDir("ws")
			os.MkdirAll(tree, 0o755)
			files = nixFlakeDir(t, tree)
			rec := newRecorder()

			spec := proto.JobSpec{JobID: "n1", WorkspaceID: "ws", Argv: []string{"sh", "-c", `echo "marker=$GALACTUS_MARKER"; pwd`}}
			start := time.Now()
			if err := r.Start(spec, rec); err != nil {
				t.Fatal(err)
			}
			e := rec.wait(t, "n1", 300*time.Second)
			t.Logf("first run %v, exit %+v, phases %v", time.Since(start), e, rec.phases("n1"))
			if e.ExitCode != 0 {
				t.Fatalf("stderr: %s", lastLines(rec.output("n1", "stderr"), 15))
			}
			out := rec.output("n1", "stdout")
			if !strings.Contains(out, "marker=from-the-flake\n") || !strings.Contains(out, tree+"\n") {
				t.Fatalf("stdout %q", out)
			}
			p := rec.phases("n1")
			if len(p) != 3 || p[0] != proto.PhaseSyncing || p[1] != proto.PhasePreparing || p[2] != proto.PhaseRunning {
				t.Fatalf("phases %v", p)
			}
			// Only the manifest's files were shown to nix, not the build output.
			shadow := filepath.Join(filepath.Dir(tree), "flake-src")
			if _, err := os.Stat(filepath.Join(shadow, "target")); err == nil {
				t.Error("build output was part of the flake source")
			}
			if _, err := os.Stat(filepath.Join(shadow, "flake.nix")); err != nil {
				t.Error("no flake source shadow")
			}

			// What every job cost before the environment was cached: one
			// `nix develop` with a warm evaluation cache.
			devStart := time.Now()
			scratch := "TMPDIR=" + t.TempDir() // nix leaves a nix-shell.* directory per start
			dev := exec.Command("nix", "--extra-experimental-features", "nix-command flakes", "develop", shadow, "--command", "true")
			dev.Env = append(os.Environ(), scratch)
			if out, err := dev.CombinedOutput(); err != nil {
				t.Logf("nix develop for comparison failed: %v: %s", err, lastLines(string(out), 3))
			}
			develop := time.Since(devStart)

			// Second run: the environment comes from the cache, so there
			// is nothing to prepare.
			spec.JobID = "n2"
			start = time.Now()
			r.Start(spec, rec)
			e = rec.wait(t, "n2", 300*time.Second)
			second := time.Since(start)
			if e.ExitCode != 0 || !strings.Contains(rec.output("n2", "stdout"), "marker=from-the-flake\n") {
				t.Fatalf("%+v: %s", e, rec.output("n2", "stderr"))
			}
			if p := rec.phases("n2"); len(p) != 2 || p[0] != proto.PhaseSyncing || p[1] != proto.PhaseRunning {
				t.Fatalf("a cached environment must not be prepared again: phases %v", p)
			}
			// How long the environment itself takes, without the job around it.
			cache := filepath.Join(filepath.Dir(tree), "home", ".cache", "galactus-nix-env")
			script, shell := nixEnvCached(cache, nixEnvKey(r.nix, tree, tree, files))
			if shell == "" {
				t.Fatal("no cached environment after two runs")
			}
			envStart := time.Now()
			src := exec.Command(shell, "--norc", "--noprofile", "-c", `source "$1"; exec true`, "x", script)
			src.Env = append(os.Environ(), scratch)
			if out, err := src.CombinedOutput(); err != nil {
				t.Fatalf("sourcing the cached environment: %v: %s", err, out)
			}
			t.Logf("dev environment start: `nix develop -c true` %v, cached script %v; a repeat job runs %v and takes %v from start to exit",
				develop.Round(time.Millisecond), time.Since(envStart).Round(time.Millisecond), time.Duration(e.WallSeconds*float64(time.Second)).Round(time.Millisecond), second.Round(time.Millisecond))

			// The profile next to the script is a garbage collector root.
			target, err := filepath.EvalSymlinks(filepath.Join(cache, "profile"))
			if err != nil || !strings.HasPrefix(target, "/nix/store/") {
				t.Fatalf("profile link: %v %v", target, err)
			}
			if out, err := exec.Command("nix-store", "--query", "--roots", target).CombinedOutput(); err != nil || !strings.Contains(string(out), cache) {
				t.Errorf("the environment is not protected from garbage collection: %v: %s", err, out)
			}

			// A changed flake invalidates the cache; an unchanged one with
			// other files edited does not.
			os.WriteFile(filepath.Join(tree, "main.c"), []byte("int main(){}"), 0o644)
			spec.JobID = "n2b"
			r.Start(spec, rec)
			rec.wait(t, "n2b", 300*time.Second)
			if p := rec.phases("n2b"); len(p) != 2 {
				t.Fatalf("editing a source file must not rebuild the environment: %v", p)
			}
			flake, _ := os.ReadFile(filepath.Join(tree, "flake.nix"))
			os.WriteFile(filepath.Join(tree, "flake.nix"), bytes.Replace(flake, []byte("from-the-flake"), []byte("from-the-new-flake"), 1), 0o644)
			spec.JobID = "n2c"
			r.Start(spec, rec)
			e = rec.wait(t, "n2c", 300*time.Second)
			if p := rec.phases("n2c"); e.ExitCode != 0 || len(p) != 3 || p[1] != proto.PhasePreparing || !strings.Contains(rec.output("n2c", "stdout"), "marker=from-the-new-flake\n") {
				t.Fatalf("changed flake: exit %+v, phases %v, stdout %q, stderr %s", e, p, rec.output("n2c", "stdout"), lastLines(rec.output("n2c", "stderr"), 5))
			}
			if gens, _ := filepath.Glob(filepath.Join(cache, "profile-*-link")); len(gens) != 1 {
				t.Errorf("old profile generations keep their store paths alive: %v", gens)
			}
			// And a job can ask for a fresh evaluation.
			spec.JobID, spec.Env = "n2d", map[string]string{EnvNixFresh: "1"}
			r.Start(spec, rec)
			rec.wait(t, "n2d", 300*time.Second)
			if p := rec.phases("n2d"); len(p) != 3 {
				t.Fatalf("%s=1 did not evaluate again: %v", EnvNixFresh, p)
			}

			// Toolchain none never wraps, even with a flake present.
			spec = sh("n3", `echo "marker=[$GALACTUS_MARKER]"`)
			r.Start(spec, rec)
			rec.wait(t, "n3", 60*time.Second)
			if out := rec.output("n3", "stdout"); out != "marker=[]\n" {
				t.Fatalf("toolchain none: %q", out)
			}
		})
	}
}

// TestGuardEndsJobHere runs guardEndsJob with every way to run jobs that works
// on this machine.
func TestGuardEndsJobHere(t *testing.T) {
	configs := hardConfigs(t)
	configs["soft"] = Config{Mode: "native", Limiter: "soft"}
	for name, cfg := range configs {
		t.Run(name, func(t *testing.T) {
			if out := guardEndsJob(t, cfg, "cat /proc/self/oom_score_adj"); !strings.HasPrefix(out, jobOOMScore+"\n") {
				t.Errorf("oom_score_adj of the job: %q", out)
			}
		})
	}
}
