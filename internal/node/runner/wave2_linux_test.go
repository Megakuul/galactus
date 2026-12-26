package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// TestDelegationNotes: when limits cannot be enforced the report says which
// controller is missing and the exact way to delegate it.
func TestDelegationNotes(t *testing.T) {
	cpu, mem, notes := delegationNotes("memory pids")
	if cpu || !mem || len(notes) != 1 {
		t.Fatalf("%v %v %v", cpu, mem, notes)
	}
	for _, want := range []string{"cpu cgroup controller is not delegated", "core limits", "/etc/systemd/system/user@.service.d/delegate.conf", "Delegate=cpu cpuset io memory pids", "systemctl daemon-reload", `systemd.services."user@".serviceConfig.Delegate`} {
		if !strings.Contains(notes[0], want) {
			t.Errorf("note lacks %q: %s", want, notes[0])
		}
	}
	if cpu, mem, notes := delegationNotes("cpu io memory pids"); !cpu || !mem || len(notes) != 0 {
		t.Fatalf("all delegated: %v", notes)
	}
	if _, _, notes := delegationNotes(""); len(notes) != 2 {
		t.Fatalf("nothing delegated: %v", notes)
	}
	t.Logf("this machine delegates %q to the user manager", userControllers())
}

// TestRuntimeOutput: podman's warnings must not end up in what is parsed.
func TestRuntimeOutput(t *testing.T) {
	if out, err := rtOutput(10*time.Second, "sh", "-c", `echo 'level=warning' >&2; echo '{"ok":true}'`); err != nil || out != `{"ok":true}` {
		t.Fatalf("%q %v", out, err)
	}
	if _, err := rtOutput(10*time.Second, "sh", "-c", "echo why >&2; exit 3"); err == nil || !strings.Contains(err.Error(), "why") {
		t.Fatalf("a failure without its reason: %v", err)
	}
}

// TestHostMount: NixOS keeps its programs and GPU drivers behind symlinks in
// /run, which a container has to get as directories.
func TestHostMount(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	system, link, broken := filepath.Join(dir, "system"), filepath.Join(dir, "current-system"), filepath.Join(dir, "broken")
	os.Mkdir(system, 0o755)
	os.Symlink(system, link)
	os.Symlink(filepath.Join(dir, "gone"), broken)
	for d, want := range map[string]string{system: system, link: system, broken: "", filepath.Join(dir, "missing"): "", "/missing": ""} {
		if got := hostMount(d); got != want {
			t.Errorf("%s: %q, want %q", d, got, want)
		}
	}
}

func TestContainerNotes(t *testing.T) {
	none := errors.Join(fmt.Errorf("podman: %w", errNotInstalled), fmt.Errorf("docker: %w", errNotInstalled))
	if n := containerNotes(none); len(n) != 1 || !strings.HasPrefix(n[0], "no container runtime") {
		t.Fatalf("%v", n)
	}
	rootful := errors.Join(fmt.Errorf("podman: %w", errNotInstalled), fmt.Errorf("docker: %w", errNotRootless))
	n := containerNotes(rootful)
	if len(n) != 1 || !strings.Contains(n[0], "docker is installed but its daemon runs as root") || !strings.Contains(n[0], "dockerd-rootless-setuptool.sh") {
		t.Fatalf("%v", n)
	}
	n = containerNotes(errors.Join(fmt.Errorf("podman: %w", errNotRootless), fmt.Errorf("docker: %w", errNotInstalled)))
	if len(n) != 1 || !strings.Contains(n[0], "podman is installed but does not run rootless") || !strings.Contains(n[0], "--add-subuids") {
		t.Fatalf("%v", n)
	}
	n = containerNotes(errors.Join(fmt.Errorf("podman: trial container failed: %w", errors.New("boom")), fmt.Errorf("docker: %w", errNotInstalled)))
	if len(n) != 1 || !strings.Contains(n[0], "boom") {
		t.Fatalf("%v", n)
	}
}

// TestContainerResize: the size of the terminal inside a container follows
// the job's spec and a later resize.
func TestContainerResize(t *testing.T) { inContainers(t, containerResize) }

func containerResize(t *testing.T, r *Runner) {
	rec := newRecorder()
	spec := sh("tty", `stty size; trap 'stty size; exit 0' WINCH; while :; do sleep 0.05; done`)
	spec.TTY, spec.TTYCols, spec.TTYRows = true, 90, 20
	if err := r.Start(spec, rec); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 60*time.Second, "initial size; got "+rec.output("tty", "stdout"), func() bool { return strings.Contains(rec.output("tty", "stdout"), "20 90") })
	time.Sleep(300 * time.Millisecond)
	if err := r.Resize("tty", 133, 51); err != nil {
		t.Fatal(err)
	}
	rec.wait(t, "tty", 30*time.Second)
	if !strings.Contains(rec.output("tty", "stdout"), "51 133") {
		t.Fatalf("after resize: %q", rec.output("tty", "stdout"))
	}
}

// containerRunners returns the container runners that work here.
func containerRunners(t *testing.T) map[string]*Runner {
	out := map[string]*Runner{}
	root := t.TempDir()
	if _, err := detectContainer(&Config{WorkRoot: root, HelperPath: os.Args[0]}); err == nil {
		out["container"] = newRunner(t, Config{Mode: "container", WorkRoot: root, Threads: 8, MemoryBytes: 8 << 30})
	}
	if cfg, ok := bwrapConfig(t); ok {
		out["bubblewrap"] = newRunner(t, cfg)
	}
	return out
}

// removeEmptyTestSlices stops the systemd slice the scope limiter puts jobs
// in, when the tests leave it empty: systemd keeps an empty slice (and its
// cgroup) until someone stops it. A slice that still has scopes in it
// belongs to a helper running on this machine and is left alone.
func removeEmptyTestSlices() {
	dir := filepath.Join(cgroupRoot, fmt.Sprintf("user.slice/user-%d.slice/user@%d.service/galactus.slice/galactus-jobs.slice", os.Getuid(), os.Getuid()))
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if e.IsDir() {
			return
		}
	}
	exec.Command("systemctl", "--user", "stop", "galactus-jobs.slice", "galactus.slice").Run()
}

// TestJobTunnelScope: a tunnel into a native job reaches a port the job
// listens on and no other port of the machine, with every native limiter.
func TestJobTunnelScope(t *testing.T) {
	// A service of the machine that is none of the job's business.
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("cannot listen on loopback")
	}
	defer other.Close()
	go func() {
		for {
			c, err := other.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	for name, cfg := range nativeConfigs(t) {
		t.Run(name, func(t *testing.T) {
			r := newRunner(t, cfg)
			rec := newRecorder()
			// A free port for the job to take.
			probe, _ := net.Listen("tcp", "127.0.0.1:0")
			port := probe.Addr().(*net.TCPAddr).Port
			probe.Close()
			// The listener is a grandchild in a process group of its own:
			// still the job's.
			spec := proto.JobSpec{JobID: "srv", WorkspaceID: "ws", Toolchain: proto.ToolchainNone,
				Argv: []string{"sh", "-c", `"$0" __test-echo "$1" & wait`, os.Args[0], strconv.Itoa(port)}}
			if err := r.Start(spec, rec); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 20*time.Second, "the job to listen; stderr "+rec.output("srv", "stderr"), func() bool { return strings.Contains(rec.output("srv", "stdout"), "listening") })
			conn, err := r.Dial(context.Background(), "srv", port)
			if err != nil {
				t.Fatalf("tunnel to the job's own port: %v", err)
			}
			conn.Write([]byte("ping"))
			buf := make([]byte, 4)
			if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
				t.Fatalf("echo through the tunnel: %q %v", buf, err)
			}
			conn.Close()
			_, err = r.Dial(context.Background(), "srv", other.Addr().(*net.TCPAddr).Port)
			if err == nil || !strings.Contains(err.Error(), "no process of the job listens") {
				t.Fatalf("a tunnel into a job reached a port of the machine that is not the job's: %v", err)
			}
			// Port 22 or whatever else: same answer, also when nothing listens.
			if _, err := r.Dial(context.Background(), "srv", 1); err == nil {
				t.Fatal("a dead port was dialled")
			}
			r.Cancel("srv")
			rec.wait(t, "srv", 20*time.Second)
		})
	}
}

func TestListenParsing(t *testing.T) {
	const procNet = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 4242 1 0000000000000000 100 0 0 10 0
   1: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 777 1 0000000000000000 100 0 0 10 0
   2: 0100007F:1F90 0100007F:D431 01 00000000:00000000 00:00000000 00000000  1000        0 5151 1 0000000000000000 20 4 30 10 -1
`
	got := map[string]bool{}
	parseProcNetTCP(procNet, 8080, got)
	if len(got) != 1 || !got["4242"] {
		t.Fatalf("listening inodes for 8080: %v", got)
	}
	got = map[string]bool{}
	parseProcNetTCP(procNet, 22, got)
	if !got["777"] {
		t.Fatalf("listening inodes for 22: %v", got)
	}
	const netstat = "\r\nActive Connections\r\n\r\n  Proto  Local Address          Foreign Address        State           PID\r\n  TCP    0.0.0.0:135            0.0.0.0:0              LISTENING       1108\r\n  TCP    127.0.0.1:8080         0.0.0.0:0              LISTENING       4321\r\n  TCP    127.0.0.1:18080        0.0.0.0:0              LISTENING       9\r\n  TCP    127.0.0.1:50000        127.0.0.1:8080         ESTABLISHED     77\r\n  TCP    [::]:8080              [::]:0                 LISTENING       4322\r\n"
	if pids := netstatListeners(netstat, 8080); len(pids) != 2 || pids[0] != 4321 || pids[1] != 4322 {
		t.Fatalf("netstat listeners: %v", pids)
	}
	rows := []procRow{{pid: 10, ppid: 1, pgid: 10, sid: 10}, {pid: 11, ppid: 10, pgid: 10, sid: 10}, {pid: 12, ppid: 11, pgid: 12, sid: 12}, {pid: 13, ppid: 12, pgid: 12, sid: 12}, {pid: 20, ppid: 1, pgid: 20, sid: 20}}
	if tree := treeOf(10, rows); len(tree) != 4 {
		t.Fatalf("process tree of 10: %v", tree)
	}
}

// TestOwnerCaps: the control plane cannot grant more than the owner's caps.
func TestOwnerCaps(t *testing.T) {
	p := Policy{MaxCores: 2, MaxMemoryBytes: 1 << 30}
	b := p.clamp(budget(proto.Limits{Cores: 64, MemoryBytes: 64 << 30}, 16, 32<<30))
	if b.cores != 2 || b.mem != 1<<30 {
		t.Fatalf("%+v", b)
	}
	if b := p.clamp(budget(proto.Limits{Cores: 1, MemoryBytes: 512 << 20}, 16, 32<<30)); b.cores != 1 || b.mem != 512<<20 {
		t.Fatalf("limits below the caps must stand: %+v", b)
	}
	if b := (Policy{}).clamp(alloc{cores: 16, mem: 32 << 30}); b.cores != 16 {
		t.Fatalf("no caps: %+v", b)
	}
	// Live, on a running job.
	var caps Policy
	r := newRunner(t, Config{Mode: "native", Limiter: "soft", Threads: 8, MemoryBytes: 8 << 30, Policy: func() Policy { return caps }})
	rec := newRecorder()
	r.SetLimits(proto.Limits{Cores: 8, MemoryBytes: 8 << 30})
	r.Start(sh("j", "sleep 100"), rec)
	waitFor(t, 10*time.Second, "running", func() bool { return len(r.runningJobs()) == 1 })
	caps = Policy{MaxCores: 1.5}
	r.PolicyChanged()
	waitFor(t, 10*time.Second, "the cap to reach the job: "+rec.stateLog("j"), func() bool { return strings.Contains(rec.stateLog("j"), "limits now 1.50 cores") })
	r.Cancel("j")
	rec.wait(t, "j", 20*time.Second)
}

// The cgroup launcher is a fallback: `probe` must still say why containers
// could not be used.
func TestCgroupLauncherKeepsFallbackNotes(t *testing.T) {
	l := &cgroupLauncher{d: &delegated{root: "/sys/fs/cgroup/x", cpu: true, mem: true}, notes: []string{"no container runtime: podman not found"}}
	if n := l.info().Notes; len(n) != 1 || !strings.HasPrefix(n[0], "no container runtime") {
		t.Fatalf("notes %q", n)
	}
}

// A container job gets the proxy settings of the helper, in both spellings,
// unless the job sets its own.
func TestContainerProxyEnvironment(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxy.example:3128")
	t.Setenv("no_proxy", "internal.example")
	t.Setenv("ALL_PROXY", "socks5://helper")
	l := &containerLauncher{cfg: &Config{Image: "img"}, rtName: "docker", uid: os.Getuid()}
	args, env, _ := l.runArgs(launchSpec{dir: "/w", runDir: t.TempDir(), env: map[string]string{"ALL_PROXY": "socks5://job"}}, "n")
	for k, want := range map[string]string{"HTTPS_PROXY": "http://proxy.example:3128", "no_proxy": "internal.example", "ALL_PROXY": "socks5://job"} {
		if env[k] != want {
			t.Errorf("%s=%q, want %q", k, env[k], want)
		}
		if strings.Contains(strings.Join(args, "\x00"), want) {
			t.Errorf("%s is on the command line, which every user of the machine can read: %q", k, args)
		}
	}
}
