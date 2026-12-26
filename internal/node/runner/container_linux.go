package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// How jobs see the host from inside a container
//
// By default a job's root filesystem is not an image. It is an empty
// skeleton directory onto which the host's own system directories are
// mounted read-only (/usr, /bin, /lib*, /etc, /nix, and on NixOS
// /run/current-system and /run/opengl-driver). Reasons:
//
//   - The GPU userspace drivers must match the host's kernel driver; the
//     host's own are the only ones guaranteed to.
//   - Nothing has to be pulled, so a job starts in a few hundred ms.
//   - A project without a flake still finds the host's toolchain.
//
// What the job cannot see is the user's home and everything else outside its
// workspace; what it cannot write is anything but the workspace, its
// persistent per-workspace home, and its scratch directories. That matches
// decision D3: guard against accidents and prompt injection, not against a
// hostile agent. Config.Image switches to an ordinary OCI image.
//
// # Using the host's nix from a rootless container
//
// /nix is bind-mounted. With a multi-user installation (the daemon socket
// exists) the mount is read-only and NIX_REMOTE=daemon is set: the client
// in the container then never opens the store database and sends every
// build and store write to the host's nix-daemon over
// /nix/var/nix/daemon-socket/socket. A read-only bind mount does not stop
// connect(2) on a socket, and the daemon identifies the peer by the kernel's
// SO_PEERCRED, which reports the real host uid because --userns=keep-id maps
// the user to itself; so the daemon applies the same trust it applies to the
// user outside. With a single-user installation there is no daemon: /nix is
// mounted read-write and nix works on the store directly, again as the same
// uid. The workspace and the persistent home are mounted at the same paths
// as on the host, so paths nix records (the flake source, GC roots under
// the home) mean the same thing on both sides.
var hostSystemDirs = []string{
	"/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/usr", "/etc", "/opt",
	"/run/current-system", "/run/opengl-driver", "/run/opengl-driver-32",
}

type containerLauncher struct {
	cfg     *Config
	rt      string // binary
	rtName  string // podman or docker
	version string
	rootfs  string
	hard    bool
	notes   []string
	uid     int
	strong  bool // see strong_linux.go
}

func (l *containerLauncher) docker() bool { return l.rtName == "docker" }

func (l *containerLauncher) info() Info {
	return Info{
		Isolation:   IsolatedContainer,
		HardLimits:  l.hard,
		ContainerRT: l.rtName + " " + l.version,
		Limiter:     "rootless " + l.rtName + " (cgroup v2)",
		Notes:       l.notes,
	}
}

func (l *containerLauncher) rusage() bool { return false }

func detectContainer(cfg *Config) (*containerLauncher, error) {
	if cfg.Runtime == RuntimeBubblewrap {
		return nil, errors.New("the helper was started with --runtime " + RuntimeBubblewrap)
	}
	candidates := []string{"podman", "docker"}
	if cfg.Runtime != "" {
		candidates = []string{cfg.Runtime}
	} else if _, err := exec.LookPath("podman"); err != nil && cfg.BundledRuntime != "" {
		candidates[0] = cfg.BundledRuntime
	}
	var errs []error
	for _, c := range candidates {
		l, err := tryRuntime(cfg, c)
		if err == nil {
			return l, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", filepath.Base(c), err))
	}
	return nil, errors.Join(errs...)
}

// rtOutput returns what the runtime prints on stdout. Its warnings are not
// part of that: podman prints some the first time a user runs it.
func rtOutput(timeout time.Duration, rt string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, rt, args...)
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	s := strings.TrimSpace(stdout.String())
	if err != nil {
		said := strings.TrimSpace(s + "\n" + stderr.String())
		if len(said) > 400 {
			said = said[len(said)-400:]
		}
		return s, fmt.Errorf("%v: %s", err, said)
	}
	return s, nil
}

func tryRuntime(cfg *Config, name string) (*containerLauncher, error) {
	rt, err := exec.LookPath(name)
	if err != nil {
		return nil, errNotInstalled
	}
	l := &containerLauncher{cfg: cfg, rt: rt, rtName: "podman", uid: os.Getuid()}
	if strings.Contains(filepath.Base(rt), "docker") {
		l.rtName = "docker"
	}
	// Generous: found too slow, the machine would go without isolation until
	// the next start, and the first start after booting reads it all from disk.
	ver, err := rtOutput(30*time.Second, rt, "--version")
	if err != nil {
		return nil, err
	}
	if f := strings.Fields(ver); len(f) >= 3 {
		l.version = strings.TrimSuffix(f[2], ",")
	}
	if l.docker() {
		// Docker cannot run from a directory, and a rootful daemon would
		// run jobs as root on the host's files.
		opts, err := rtOutput(15*time.Second, rt, "info", "--format", "{{.SecurityOptions}}")
		if err != nil {
			return nil, err
		}
		if !strings.Contains(opts, "rootless") {
			return nil, errNotRootless
		}
		if cfg.Image == "" {
			return nil, errors.New("docker needs an image (Config.Image); only podman can run jobs on the host's system directories")
		}
	} else if l.uid != 0 {
		out, err := rtOutput(time.Minute, rt, "info", "--format", "json")
		if err != nil {
			return nil, err
		}
		var info struct {
			Host struct {
				Security struct {
					Rootless bool `json:"rootless"`
				} `json:"security"`
			} `json:"host"`
		}
		if json.Unmarshal([]byte(out), &info) != nil || !info.Host.Security.Rootless {
			return nil, errNotRootless
		}
	}
	if cfg.Image == "" {
		l.rootfs = filepath.Join(cfg.WorkRoot, ".rootfs")
		if err := buildSkeleton(l.rootfs, hostSystemDirs); err != nil {
			return nil, err
		}
	}
	// Prove it with a real container: with limits,
	// then with less, to find out what this machine supports.
	var firstErr error
	for _, hard := range []bool{true, false} {
		l.hard = hard
		err := l.trial()
		if err == nil {
			if !hard {
				l.notes = append(l.notes, "containers work but the runtime could not apply cgroup limits ("+firstErr.Error()+"): jobs are isolated, their core and memory limits are not enforced")
				_, _, dn := delegationNotes(userControllers())
				l.notes = append(l.notes, dn...)
			}
			l.removeStale()
			return l, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return nil, fmt.Errorf("trial container failed: %w", firstErr)
}

// trial runs a container the way a job's is run.
func (l *containerLauncher) trial() error {
	dir, err := os.MkdirTemp(l.cfg.WorkRoot, ".trial-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	for _, d := range []string{"tree", "home", "run/tmp", "run/xdg"} {
		os.MkdirAll(filepath.Join(dir, d), 0o700)
	}
	ls := launchSpec{jobID: "trial", env: map[string]string{},
		tree: filepath.Join(dir, "tree"), dir: filepath.Join(dir, "tree"), home: filepath.Join(dir, "home"), runDir: filepath.Join(dir, "run"),
		lim: alloc{cores: 1, mem: 256 << 20}}
	ls.argv = l.strongArgv(ls, []string{helperInContainer, helperOK})
	args, env, _ := l.runArgs(ls, "galactus-trial-"+randSuffix())
	if err := prepareRun(ls, env); err != nil {
		return err
	}
	out, err := rtOutput(60*time.Second, l.rt, args...)
	if err != nil {
		return err
	}
	if !strings.Contains(out, "ok") {
		return fmt.Errorf("unexpected output %q", out)
	}
	return nil
}

// buildSkeleton prepares the root directory for host-backed containers.
// Top-level symlinks of the host (/bin -> usr/bin on merged-usr systems)
// are mirrored, because a symlink cannot be a mount point; the runtime
// creates the directories for the real mounts itself.
func buildSkeleton(root string, dirs []string) error {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	if err := linkSystemDirs(root, "/", dirs); err != nil {
		return err
	}
	// What the runtime mounts on by default; created here so that they
	// belong to the user (see ensureMountpoint).
	for _, d := range []string{"proc", "sys", "dev", "run", "tmp", "var/tmp", "nix"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			return err
		}
	}
	// The helper is bind-mounted onto this file.
	f, err := os.OpenFile(filepath.Join(root, helperInContainer), os.O_CREATE|os.O_RDONLY, 0o755)
	if err != nil {
		return err
	}
	return f.Close()
}

var skeletonMu sync.Mutex

// linkSystemDirs gives the root directory of containers the links the host
// has at its top level (/bin -> usr/bin), and removes those it no longer has.
// It runs again before every job: an update of the system can turn such a
// directory into a link, or back, while the helper keeps running (NixOS did
// with /bin), and a job would find an empty directory there.
func linkSystemDirs(root, host string, dirs []string) error {
	skeletonMu.Lock()
	defer skeletonMu.Unlock()
	for _, d := range dirs {
		if strings.Count(d, "/") != 1 {
			continue
		}
		dst := filepath.Join(root, d)
		cur, _ := os.Readlink(dst)
		target, err := os.Readlink(filepath.Join(host, d))
		switch {
		case err != nil && cur != "":
			// A directory is created there when it is mounted.
			if err := os.Remove(dst); err != nil {
				return err
			}
		case err == nil && cur != target:
			if err := os.RemoveAll(dst); err != nil {
				return err
			}
			if err := os.Symlink(target, dst); err != nil {
				return err
			}
		}
	}
	return nil
}

func isDir(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.IsDir()
}

// hostMount returns what to mount at the system directory d, "" for nothing.
// A symlink at the top level is part of the skeleton. Below it, as with
// NixOS's /run/current-system and /run/opengl-driver, the container has
// nothing that could hold the link, so what it points to is mounted.
func hostMount(d string) string {
	if isDir(d) {
		return d
	}
	if strings.Count(d, "/") == 1 {
		return ""
	}
	real, err := filepath.EvalSymlinks(d)
	if err != nil || !isDir(real) || strings.Contains(real, ":") {
		return ""
	}
	return real
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// hostPath filters the helper's PATH down to what exists inside a
// host-backed container.
func hostPath() string {
	var keep []string
	seen := map[string]bool{}
	add := func(d string) {
		if d == "" || seen[d] {
			return
		}
		for _, root := range append([]string{"/nix"}, hostSystemDirs...) {
			if d == root || strings.HasPrefix(d, root+"/") {
				seen[d] = true
				keep = append(keep, d)
				return
			}
		}
	}
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		add(d)
	}
	for _, d := range []string{"/run/current-system/sw/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
		if isDir(d) {
			add(d)
		}
	}
	return strings.Join(keep, ":")
}

// displayAccess returns the mounts and environment that let a job reach the
// user's display server.
func displayAccess(uid int) (mounts []string, env map[string]string, found bool) {
	env = map[string]string{}
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if rt == "" {
		rt = fmt.Sprintf("/run/user/%d", uid)
	}
	inner := fmt.Sprintf("/run/user/%d", uid)
	wl := os.Getenv("WAYLAND_DISPLAY")
	if wl == "" {
		if m, _ := filepath.Glob(filepath.Join(rt, "wayland-[0-9]")); len(m) > 0 {
			wl = filepath.Base(m[0])
		}
	}
	if wl != "" {
		sock := wl
		if !filepath.IsAbs(sock) {
			sock = filepath.Join(rt, wl)
		}
		if exists(sock) {
			name := filepath.Base(sock)
			mounts = append(mounts, sock+":"+inner+"/"+name)
			env["WAYLAND_DISPLAY"] = name
			found = true
		}
	}
	if d := os.Getenv("DISPLAY"); d != "" && isDir("/tmp/.X11-unix") {
		mounts = append(mounts, "/tmp/.X11-unix:/tmp/.X11-unix:ro")
		env["DISPLAY"] = d
		if xa := os.Getenv("XAUTHORITY"); xa != "" && exists(xa) {
			mounts = append(mounts, xa+":"+inner+"/.Xauthority:ro")
			env["XAUTHORITY"] = inner + "/.Xauthority"
		}
		found = true
	}
	return mounts, env, found
}

// kfdDevice is the compute side of AMD's driver: ROCm (HIP, PyTorch) opens it
// beside the card's node in /dev/dri. Graphics, Vulkan and Mesa's OpenCL do
// without. Strongly isolated jobs do not get it: it is one more large door
// into the kernel.
const kfdDevice = "/dev/kfd"

func usableKFD() bool {
	return exists(kfdDevice) && unix.Access(kfdDevice, unix.R_OK|unix.W_OK) == nil
}

// noRender says why the card of this machine draws nothing for a job, "" if
// it can: a server's management chip has a screen but computes nothing.
func noRender() string {
	if nodes, _ := filepath.Glob("/dev/dri/renderD*"); len(nodes) > 0 || exists("/dev/nvidiactl") {
		return ""
	}
	if isDir("/dev/dri") {
		return "the job asked for a GPU, but this machine's graphics can only show a picture: everything is drawn by the processor"
	}
	return "the job asked for a GPU but this node has no /dev/dri and no NVIDIA devices"
}

// nvidiaCDI reports whether the NVIDIA container toolkit has generated a
// CDI specification, the supported way to hand NVIDIA GPUs to rootless
// containers.
func nvidiaCDI() bool {
	for _, dir := range []string{"/etc/cdi", "/var/run/cdi", "/run/cdi"} {
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err == nil && strings.Contains(string(b), "nvidia.com/gpu") {
				return true
			}
		}
	}
	return false
}

// volumes are the places of the host a job sees, "source:target" with ":ro"
// where it may only read. Bubblewrap mounts the same ones.
func (l *containerLauncher) volumes(ls launchSpec) []string {
	var out []string
	if l.rootfs != "" {
		for _, d := range l.systemDirs() {
			if src := hostMount(d); src != "" {
				out = append(out, src+":"+d+":ro")
			}
		}
		if l.strong {
			out = append(out, etcVolumes()...)
		}
	}
	if isDir("/nix") {
		if exists(nixDaemonSocket) {
			out = append(out, "/nix:/nix:ro")
		} else {
			out = append(out, "/nix:/nix")
		}
	}
	out = append(out,
		// Same paths inside as outside, so anything that records an absolute
		// path (nix GC roots, build caches, error messages) stays valid.
		ls.tree+":"+ls.tree,
		ls.home+":"+ls.home,
		ls.runDir+":"+ls.runDir,
		// Scratch space on disk: a tmpfs /tmp would count against the job's
		// memory limit.
		filepath.Join(ls.runDir, "tmp")+":/tmp",
		filepath.Join(ls.runDir, "xdg")+":"+l.runtimeDir())
	for _, d := range ls.readOnly {
		out = append(out, d+":"+d+":ro")
	}
	for _, s := range ls.sockets {
		out = append(out, s+":"+s)
	}
	return append(out, l.cfg.HelperPath+":"+helperInContainer+":ro")
}

func (l *containerLauncher) runtimeDir() string { return fmt.Sprintf("/run/user/%d", l.uid) }

// environ is a job's whole environment: nothing else of the helper's own
// reaches it.
func (l *containerLauncher) environ(ls launchSpec) map[string]string {
	env := map[string]string{
		"HOME":            ls.home,
		"XDG_RUNTIME_DIR": l.runtimeDir(),
		"TMPDIR":          "/tmp",
	}
	// A node behind a proxy reaches the network only through it; native
	// jobs inherit these from the helper, containers get them here.
	for _, k := range []string{"USER", "LOGNAME", "LANG", "LC_ALL", "TZ", "SSL_CERT_FILE", "NIX_SSL_CERT_FILE", "NIX_PATH",
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "no_proxy", "all_proxy"} {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	if ls.tty {
		env["TERM"] = "xterm-256color"
		if t := os.Getenv("TERM"); t != "" && t != "dumb" {
			env["TERM"] = t
		}
	}
	if l.rootfs != "" {
		env["PATH"] = hostPath()
	}
	if exists(nixDaemonSocket) {
		env["NIX_REMOTE"] = "daemon"
	}
	for k, v := range ls.env {
		env[k] = v
	}
	return env
}

// runArgs builds the runtime command line for a job and returns the job's
// environment, which prepareRun hands over apart from it: every user of the
// machine can read the command lines of others, and it may hold secrets.
func (l *containerLauncher) runArgs(ls launchSpec, name string) (args []string, env map[string]string, notes []string) {
	// --rm removes the container when it ends. The label lets a later
	// helper find containers that outlived the one that started them.
	a := []string{"run", "--rm", "--name", name, "--label", helperLabel + "=" + strconv.Itoa(os.Getpid()), "-i", "--read-only", "--security-opt", "label=disable", "--oom-score-adj", jobOOMScore}
	if l.strong {
		// NET_ADMIN over the container's own network, for strongMain, which
		// drops it before the job's first program runs.
		a = append(a, "--cap-drop", "all", "--cap-add", "NET_ADMIN", "--security-opt", "no-new-privileges")
	}
	if l.strong && l.hard {
		a = append(a, "--pids-limit", strongPids)
	} else {
		a = append(a, "--pids-limit", "-1")
	}
	if ls.tty {
		a = append(a, "-t")
	}
	if !l.docker() {
		// The user is the same person inside and outside: files in the
		// workspace keep their owner and the nix daemon sees the real uid.
		a = append(a, "--userns=keep-id", "--conmon-pidfile", filepath.Join(controlDir(ls.runDir), conmonPidFile))
	} else {
		a = append(a, "--tmpfs", "/run")
	}
	if l.hard {
		a = append(a, "--cpus", strconv.FormatFloat(ls.lim.cores, 'f', 3, 64), "--memory", strconv.FormatUint(ls.lim.mem, 10))
	}
	if l.cfg.Network != "" {
		a = append(a, "--network", l.cfg.Network)
	}
	vol := func(spec string) {
		a = append(a, "-v", spec)
		if f := strings.Split(spec, ":"); len(f) >= 2 {
			l.ensureMountpoint(ls, f[0], f[1])
		}
	}
	env = l.environ(ls)
	for _, v := range l.volumes(ls) {
		vol(v)
	}

	if ls.gpu {
		if l.strong {
			// The other nodes control the screens.
			nodes, _ := filepath.Glob("/dev/dri/renderD*")
			for _, d := range nodes {
				a = append(a, "--device", d)
			}
		} else if isDir("/dev/dri") {
			a = append(a, "--device", "/dev/dri")
			if usableKFD() {
				a = append(a, "--device", kfdDevice)
			}
		}
		switch {
		case nvidiaCDI() && !l.docker():
			a = append(a, "--device", "nvidia.com/gpu=all")
		case exists("/dev/nvidiactl"):
			// Without CDI the device nodes are passed as they are; the
			// host-backed root already carries the matching libraries.
			devs, _ := filepath.Glob("/dev/nvidia*")
			for _, d := range devs {
				if !isDir(d) {
					a = append(a, "--device", d)
				}
			}
			if l.rootfs == "" {
				notes = append(notes, "NVIDIA GPU passed without CDI into an image: the image must bring matching driver libraries (configure nvidia-ctk cdi generate)")
			}
		}
		if why := noRender(); why != "" {
			notes = append(notes, why)
		}
	}
	if ls.kvm {
		if exists(kvmDevice) {
			a = append(a, "--device", kvmDevice)
		} else {
			notes = append(notes, noKVM)
		}
	}
	if (ls.gpu || ls.kvm) && !l.docker() {
		// Device nodes are guarded by the video, render and kvm groups,
		// which the user has on the host but would lose in the namespace.
		a = append(a, "--group-add", "keep-groups")
	}
	if ls.display {
		mounts, denv, ok := displayAccess(l.uid)
		if !ok {
			notes = append(notes, "the job asked for a display but no Wayland or X11 server is reachable from the helper")
		}
		for _, m := range mounts {
			vol(m)
		}
		for k, v := range denv {
			env[k] = v
		}
	}
	for k, v := range ls.env {
		env[k] = v
	}
	a = append(a, "-w", ls.dir)
	if l.rootfs != "" {
		a = append(a, "--rootfs", l.rootfs)
	} else {
		a = append(a, l.cfg.Image)
	}
	a = append(a, helperInContainer, helperEnv, filepath.Join(ls.runDir, envFileName), "--")
	return append(a, ls.argv...), env, notes
}

// controlDir is where the runtime writes what the helper acts on: next to
// the job's run directory, not in it, or a job could name any process of the
// user as its own. No job ID starts with a dot.
func controlDir(runDir string) string {
	return filepath.Join(filepath.Dir(runDir), ".control-"+filepath.Base(runDir))
}

// prepareRun makes what the runtime's command line refers to.
func prepareRun(ls launchSpec, env map[string]string) error {
	ctl := controlDir(ls.runDir)
	if err := os.RemoveAll(ctl); err != nil {
		return err
	}
	if err := os.Mkdir(ctl, 0o700); err != nil {
		return err
	}
	err := writeEnv(filepath.Join(ls.runDir, envFileName), env)
	if err != nil {
		os.RemoveAll(ctl)
	}
	return err
}

func (l *containerLauncher) prepare(ls launchSpec) (*exec.Cmd, control, error) {
	name := "galactus-" + ls.jobID + "-" + randSuffix()
	// The helper is the container's first process: it reaps orphans,
	// forwards signals, and records the job's exact usage when it ends.
	ls.argv = append([]string{helperInContainer, helperInit, filepath.Join(ls.runDir, usageFileName), "--"}, ls.argv...)
	ls.argv = l.strongArgv(ls, ls.argv)
	if l.rootfs != "" {
		if err := linkSystemDirs(l.rootfs, "/", l.systemDirs()); err != nil {
			return nil, nil, fmt.Errorf("the root directory of job containers: %w", err)
		}
	}
	args, env, notes := l.runArgs(ls, name)
	if err := prepareRun(ls, env); err != nil {
		return nil, nil, err
	}
	if ls.note != nil {
		for _, n := range notes {
			ls.note(n)
		}
	}
	cmd := exec.Command(l.rt, args...)
	cmd.Dir = ls.dir
	return cmd, &containerCtl{l: l, name: name, dir: controlDir(ls.runDir), resolved: make(chan struct{})}, nil
}

type containerCtl struct {
	l    *containerLauncher
	name string
	dir  string // see controlDir

	mu       sync.Mutex
	client   int
	scope    cgroupDir // the container's cgroup
	inner    cgroupDir // the sub-cgroup holding its processes, if any
	resolved chan struct{}
	closed   bool
}

func (c *containerCtl) started(pid int) {
	c.mu.Lock()
	c.client = pid
	c.mu.Unlock()
	go func() {
		defer close(c.resolved)
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			c.mu.Lock()
			closed := c.closed
			c.mu.Unlock()
			if closed {
				return
			}
			pid := c.initPID()
			if pid > 0 {
				if dir, ok := cgroupOf(pid); ok {
					c.mu.Lock()
					c.scope = cgroupDir(dir)
					// crun puts the processes in a "container" child of
					// the scope that carries the limits.
					if filepath.Base(dir) == "container" {
						c.scope, c.inner = cgroupDir(filepath.Dir(dir)), cgroupDir(dir)
					}
					c.mu.Unlock()
				}
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
}

func (c *containerCtl) dirs(wait time.Duration) (scope, inner cgroupDir, ok bool) {
	select {
	case <-c.resolved:
	case <-time.After(wait):
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.scope, c.inner, c.scope != ""
}

func (c *containerCtl) cgroupPath() string {
	d, _, _ := c.dirs(10 * time.Second)
	return string(d)
}

func (c *containerCtl) setLimits(cores float64, memHigh, memMax uint64) error {
	scope, inner, ok := c.dirs(10 * time.Second)
	if !c.l.hard {
		return nil
	}
	args := []string{"update", "--cpus", strconv.FormatFloat(cores, 'f', 3, 64)}
	if memMax > 0 {
		args = append(args, "--memory", strconv.FormatUint(memMax, 10))
		if c.l.docker() {
			args = append(args, "--memory-swap", "-1")
		}
	}
	_, err := rtOutput(15*time.Second, c.l.rt, append(args, c.name)...)
	if !ok {
		if err != nil {
			return fmt.Errorf("%s update: %w", c.l.rtName, err)
		}
		return nil
	}
	if err != nil {
		// Some runtime versions cannot update a running container (podman
		// 6.2 rejects every update of a container without a healthcheck).
		// The cgroup belongs to the user, so write the limits directly.
		werr := scope.setLimits(cores, memHigh, memMax)
		if inner != "" {
			inner.write("cpu.max", cpuMaxValue(cores))
			inner.write("memory.max", memValue(memMax))
		}
		if werr != nil {
			return fmt.Errorf("%s update: %v; direct cgroup write: %w", c.l.rtName, err, werr)
		}
		return nil
	}
	// The runtimes have no notion of memory.high; set it next to theirs.
	return scope.write("memory.high", memValue(memHigh))
}

func (c *containerCtl) held() (uint64, bool) {
	scope, _, ok := c.dirs(0)
	if !ok {
		return 0, false
	}
	return scope.held()
}

func (c *containerCtl) stats() (usage, bool) {
	scope, _, ok := c.dirs(0)
	if !ok {
		return usage{}, false
	}
	return scope.stats()
}

func (c *containerCtl) freeze(on bool) error {
	verb := "unpause"
	if on {
		verb = "pause"
	}
	if _, err := rtOutput(15*time.Second, c.l.rt, verb, c.name); err != nil {
		if scope, _, ok := c.dirs(time.Second); ok {
			return scope.freeze(on)
		}
		return err
	}
	return nil
}

func (c *containerCtl) signal(kill bool) {
	sig := "TERM"
	if kill {
		sig = "KILL"
	}
	if _, err := rtOutput(15*time.Second, c.l.rt, "kill", "--signal", sig, c.name); err != nil && kill {
		if scope, _, ok := c.dirs(0); ok {
			scope.signal(true)
		}
	}
}

// close makes sure the container is gone; --rm has normally done it already,
// this covers a runtime client that died first.
func (c *containerCtl) close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()

	rtOutput(15*time.Second, c.l.rt, "rm", "--force", "--ignore", c.name)
	os.RemoveAll(c.dir)
}

// dial reaches a port inside the container's network namespace by running
// the helper's relay in it and speaking over its stdio.
func (c *containerCtl) dial(ctx context.Context, port int) (io.ReadWriteCloser, error) {
	_, inner, ok := c.dirs(10 * time.Second)
	if ok && c.l.cfg.Network == "host" {
		// On the host's network the container has no loopback of its
		// own: the same rule as for a native job applies.
		return dialJobPort(inner.pids(), port)
	}
	if !ok {
		return nil, errors.New("the job's container is not running")
	}
	cmd := exec.Command(c.l.rt, "exec", "-i", c.name, helperInContainer, helperTunnel, strconv.Itoa(port))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	conn := &execConn{cmd: cmd, w: stdin, r: bufio.NewReader(stdout)}
	// The relay reports whether it reached the port before relaying.
	type res struct {
		line string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		line, err := conn.r.ReadString('\n')
		ch <- res{line, err}
	}()
	select {
	case r := <-ch:
		line := strings.TrimSpace(r.line)
		if line == "ok" {
			return conn, nil
		}
		conn.Close()
		if line == "" {
			line = "the relay in the container did not start"
		}
		return nil, errors.New(strings.TrimPrefix(line, "err: "))
	case <-ctx.Done():
		conn.Close()
		return nil, ctx.Err()
	case <-time.After(20 * time.Second):
		conn.Close()
		return nil, errors.New("timed out reaching the port inside the container")
	}
}

type execConn struct {
	cmd  *exec.Cmd
	w    io.WriteCloser
	r    *bufio.Reader
	once sync.Once
}

func (e *execConn) Read(p []byte) (int, error)  { return e.r.Read(p) }
func (e *execConn) Write(p []byte) (int, error) { return e.w.Write(p) }
func (e *execConn) Close() error {
	e.once.Do(func() {
		e.w.Close()
		e.cmd.Process.Kill()
		go e.cmd.Wait()
	})
	return nil
}

const helperLabel = "galactus.helper"

// ensureMountpoint creates the place a volume is mounted on, as the user.
// Left to the runtime, missing mount points are created by the container's
// root, which is a subordinate uid on the host: the user could then not
// delete those directories from the workspace or the skeleton again.
func (l *containerLauncher) ensureMountpoint(ls launchSpec, src, dest string) {
	inner := fmt.Sprintf("/run/user/%d", l.uid)
	var base, rel string
	switch {
	case strings.HasPrefix(dest, inner+"/"):
		base, rel = filepath.Join(ls.runDir, "xdg"), dest[len(inner)+1:]
	case strings.HasPrefix(dest, "/tmp/"):
		base, rel = filepath.Join(ls.runDir, "tmp"), dest[len("/tmp/"):]
	case dest == "/tmp" || strings.HasPrefix(dest, "/run/") || strings.HasPrefix(dest, "/dev/") || l.rootfs == "":
		// On a tmpfs or in an image's own layer: gone with the container.
		return
	default:
		for _, d := range l.systemDirs() {
			if strings.HasPrefix(dest, d+"/") {
				return // inside a read-only host mount; must exist already
			}
		}
		base, rel = l.rootfs, strings.TrimPrefix(dest, "/")
	}
	target := filepath.Join(base, rel)
	if fi, err := os.Stat(src); err == nil && !fi.IsDir() {
		os.MkdirAll(filepath.Dir(target), 0o755)
		if f, err := os.OpenFile(target, os.O_CREATE|os.O_RDONLY, 0o644); err == nil {
			f.Close()
		}
		return
	}
	os.MkdirAll(target, 0o755)
}

// removeStale deletes job containers left by a helper that is gone.
func (l *containerLauncher) removeStale() {
	out, err := rtOutput(20*time.Second, l.rt, "ps", "-a", "--filter", "label="+helperLabel, "--format", `{{.Names}} {{index .Labels "`+helperLabel+`"}}`)
	if err != nil {
		return
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		pid, err := strconv.Atoi(f[1])
		if err != nil || pid == os.Getpid() {
			continue
		}
		if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); err == nil {
			continue // another helper is alive and owns it
		}
		rtOutput(20*time.Second, l.rt, "rm", "--force", "--ignore", f[0])
	}
}

const conmonPidFile = "conmon.pid"

// initPID finds the host pid of the container's first process. With podman
// it is the child of the monitor process whose pid podman writes to a file,
// which costs a look at /proc; asking the runtime instead would start a
// process per poll and slow the very container start being waited for.
func (c *containerCtl) initPID() int {
	if c.l.docker() {
		out, err := rtOutput(5*time.Second, c.l.rt, "inspect", "--format", "{{.State.Pid}}", c.name)
		if pid, _ := strconv.Atoi(out); err == nil {
			return pid
		}
		return 0
	}
	conmon, err := strconv.Atoi(readTrim(filepath.Join(c.dir, conmonPidFile)))
	if err != nil || conmon <= 0 {
		return 0
	}
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		if ch := e.Name()[0]; ch < '0' || ch > '9' {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		i := strings.LastIndexByte(string(b), ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(string(b[i+1:]))
		if len(f) > 1 && f[1] == strconv.Itoa(conmon) {
			pid, _ := strconv.Atoi(e.Name())
			// Before the runtime has moved it, the child is still in
			// the monitor's cgroup; wait for the container's own.
			mon, _ := cgroupOf(conmon)
			if dir, ok := cgroupOf(pid); ok && dir != mon {
				return pid
			}
		}
	}
	return 0
}

var (
	errNotInstalled = errors.New("not installed")
	errNotRootless  = errors.New("installed, but not running rootless")
)

// containerNotes says why jobs do not run in containers, for the capability
// report: a runtime that is present but unusable needs an explanation, or
// the node's owner sees "podman 5.x" next to "isolation: none".
func containerNotes(err error) []string {
	var notes []string
	missing := 0
	parts := []error{err}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		parts = j.Unwrap()
	}
	for _, e := range parts {
		name, _, _ := strings.Cut(e.Error(), ":")
		switch {
		case errors.Is(e, errNotInstalled):
			missing++
		case errors.Is(e, errNotRootless) && name == "docker":
			notes = append(notes, "docker is installed but its daemon runs as root: jobs would run as root on this machine's files, so it is not used. Set up rootless docker (dockerd-rootless-setuptool.sh install) and pass --image, or install podman")
		case errors.Is(e, errNotRootless):
			notes = append(notes, name+" is installed but does not run rootless for this user: jobs are not isolated. Rootless podman needs subordinate ids (as root: usermod --add-subuids 100000-165535 --add-subgids 100000-165535 "+os.Getenv("USER")+") and newuidmap/newgidmap")
		default:
			notes = append(notes, "a container runtime is installed but cannot run jobs, so they are not isolated: "+e.Error())
		}
	}
	if missing == len(parts) {
		notes = append(notes, "no container runtime (podman, or rootless docker) is installed: jobs run as this user without isolation")
	}
	return notes
}
