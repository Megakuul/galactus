//go:build linux

package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/megakuul/galactus/internal/config"
)

// systemDirs are the host directories that hold programs and libraries. They
// are visible read-only. On NixOS only /nix/store matters; the others make
// the sandbox work on conventional distributions.
var systemDirs = []string{"/nix/store", "/usr", "/bin", "/sbin", "/lib", "/lib64", "/lib32"}

// etcEntries is the part of /etc a process needs for name resolution, TLS and
// running dynamically linked programs. Everything else in /etc stays hidden.
var etcEntries = []string{
	"resolv.conf", "hosts", "nsswitch.conf", "protocols", "services",
	"ssl", "pki", "ca-certificates", "ca-certificates.conf",
	"static", // NixOS: most of /etc is symlinks into /etc/static
	"localtime", "zoneinfo",
	"ld.so.cache", "ld.so.conf", "ld.so.conf.d", "alternatives",
	"nix",
}

const tmpfsHome = "/home/agent"

// nixDaemonDir holds the socket of the host's nix daemon. Bound read-only it
// lets `nix build` and `nix develop` inside the sandbox hand their store
// writes to the daemon; the store itself stays read-only. Only with
// GALACTUS_SANDBOX_NIX=on.
const nixDaemonDir = "/nix/var/nix/daemon-socket"

type Runner struct {
	cfg   config.Sandbox
	log   *slog.Logger
	bwrap string
	cg    *cgroups
	// pathOverride is GALACTUS_SANDBOX_PATH; nix tells whether the nix
	// daemon socket is exposed; self is this executable, which doubles as
	// the forwarder inside sandboxes with egress filtering.
	pathOverride string
	nix          bool
	self         string
}

// New checks that the sandbox can work on this host. With cfg.Disabled it
// never fails because of bubblewrap.
func New(cfg config.Sandbox, log *slog.Logger) (*Runner, error) {
	if log == nil {
		log = slog.Default()
	}
	r := &Runner{cfg: cfg, log: log, pathOverride: os.Getenv("GALACTUS_SANDBOX_PATH")}
	if self, err := os.Executable(); err == nil {
		r.self = evalOr(self)
	}
	// Opt-in: builds asked of the daemon run outside the session's cgroup
	// and fetch with the host's network, whatever the egress mode says.
	switch v := os.Getenv("GALACTUS_SANDBOX_NIX"); v {
	case "", "off":
	case "on":
		if fi, err := os.Stat(filepath.Join(nixDaemonDir, "socket")); err == nil && fi.Mode()&os.ModeSocket != 0 {
			r.nix = true
			log.Warn("sandbox: sessions can reach the host's nix daemon (GALACTUS_SANDBOX_NIX=on): their builds are not bound by the session's CPU, memory or network limits")
		} else {
			log.Warn("sandbox: GALACTUS_SANDBOX_NIX=on, but this host has no nix daemon socket")
		}
	default:
		return nil, fmt.Errorf("sandbox: GALACTUS_SANDBOX_NIX=%q: want \"on\" or \"off\"", v)
	}
	if cfg.Disabled {
		log.Warn("sandbox disabled: agent CLIs run with galactusd's full file system access")
	} else {
		path, err := exec.LookPath("bwrap")
		if err != nil {
			return nil, fmt.Errorf("%w: bwrap not found on PATH", ErrUnavailable)
		}
		if path, err = filepath.Abs(path); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		// bwrap itself is the one program certain to exist inside this probe.
		out, err := exec.CommandContext(ctx, path, "--unshare-all", "--ro-bind", "/", "/", "--", path, "--version").CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("%w: %v: %s", ErrUnavailable, err, strings.TrimSpace(string(out)))
		}
		r.bwrap = path
	}
	r.cg = newCgroups(cfg, log)
	return r, nil
}

// Limits describes how CPU and memory caps are enforced, for logs and events.
func (r *Runner) Limits() string { return r.cg.describe() }

// Path is the PATH of processes in the sandbox: GALACTUS_SANDBOX_PATH if
// set, otherwise galactusd's own PATH, reduced to what is visible inside.
// On NixOS that is the `path` of the systemd service.
func (r *Runner) Path() string {
	p := r.pathOverride
	if p == "" {
		p = os.Getenv("PATH")
	}
	return r.VisiblePath(p)
}

// MissingTools lists the programs of Toolbox that Path does not provide.
func (r *Runner) MissingTools() []string {
	var missing []string
	dirs := filepath.SplitList(r.Path())
next:
	for _, tool := range Toolbox {
		for _, dir := range dirs {
			if fi, err := os.Stat(filepath.Join(dir, tool)); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
				continue next
			}
		}
		if tool == "nix" && !r.nix {
			continue // without the daemon socket nix could not build anyway
		}
		missing = append(missing, tool)
	}
	return missing
}

// NixDaemon reports whether sandboxes can reach the host's nix daemon.
func (r *Runner) NixDaemon() bool { return r.nix }

func evalOr(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return p
}

// VisiblePath rewrites a host PATH for use inside the sandbox: entries are
// resolved through symlinks (NixOS profiles are symlinks into the store) and
// dropped if they are not visible inside.
func (r *Runner) VisiblePath(hostPath string) string {
	if r.cfg.Disabled {
		return hostPath
	}
	var out []string
	seen := map[string]bool{}
	for _, dir := range filepath.SplitList(hostPath) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil {
			continue
		}
		if r.visible(resolved) && !seen[resolved] {
			seen[resolved] = true
			out = append(out, resolved)
		}
	}
	return strings.Join(out, string(filepath.ListSeparator))
}

func (r *Runner) visible(p string) bool {
	return under(p, systemDirs) || under(p, r.cfg.ExtraROPaths)
}

func under(p string, roots []string) bool {
	for _, root := range roots {
		if root == "" {
			continue
		}
		if p == root || strings.HasPrefix(p, strings.TrimSuffix(root, "/")+"/") {
			return true
		}
	}
	return false
}

type mount struct {
	path string
	rw   bool
}

// bwrapArgs builds the bubblewrap command line (without the program name and
// without the command to run). runDir is a private host directory holding
// generated files; unsetEnv are variables to drop before the command runs.
func (r *Runner) bwrapArgs(spec Spec, runDir string, unsetEnv []string) ([]string, error) {
	args := []string{"--unshare-all"}
	if spec.Egress == nil && !spec.NoNetwork {
		args = append(args, "--share-net")
	}
	args = append(args,
		"--die-with-parent",
		"--hostname", "galactus",
		"--dev", "/dev",
		"--proc", "/proc",
		"--tmpfs", "/tmp",
		"--tmpfs", "/var/tmp",
		"--tmpfs", "/run",
		"--dir", "/home",
	)
	if spec.PTY == nil {
		// Without a terminal of its own the process must not be able to push
		// input into anyone else's (TIOCSTI). On a PTY the terminal is the
		// session's own and the CLI needs it as controlling terminal.
		args = append(args, "--new-session")
	}
	for _, dir := range systemDirs {
		a, err := mirror(dir, dir)
		if err != nil {
			return nil, err
		}
		args = append(args, a...)
	}
	// NixOS keeps the system profile behind this symlink; PATH entries and
	// /bin/sh style shebang targets resolve through it.
	if a, err := mirror("/run/current-system", "/run/current-system"); err == nil {
		args = append(args, a...)
	}
	for _, name := range etcEntries {
		a, err := mirror(filepath.Join("/etc", name), filepath.Join("/etc", name))
		if err != nil {
			return nil, err
		}
		args = append(args, a...)
	}

	home := spec.Home
	if home == "" {
		home = tmpfsHome
		args = append(args, "--tmpfs", home)
	}
	uid, gid := os.Getuid(), os.Getgid()
	// A synthetic passwd: the host's would point tools that ignore $HOME at
	// a home directory that does not exist in here, and leaks user names.
	passwd := fmt.Sprintf("root:x:0:0:root:/root:/bin/sh\nagent:x:%d:%d:Galactus agent:%s:/bin/sh\nnobody:x:65534:65534:nobody:/:/bin/false\n", uid, gid, home)
	group := fmt.Sprintf("root:x:0:\nagent:x:%d:\nnogroup:x:65534:\n", gid)
	for name, content := range map[string]string{"passwd": passwd, "group": group} {
		f := filepath.Join(runDir, name)
		if err := os.WriteFile(f, []byte(content), 0o644); err != nil {
			return nil, err
		}
	}
	args = append(args,
		"--ro-bind", filepath.Join(runDir, "passwd"), "/etc/passwd",
		"--ro-bind", filepath.Join(runDir, "group"), "/etc/group",
	)

	var mounts []mount
	for _, p := range r.cfg.ExtraROPaths {
		if p != "" {
			mounts = append(mounts, mount{filepath.Clean(p), false})
		}
	}
	for _, p := range spec.RO {
		mounts = append(mounts, mount{p, false})
	}
	if r.nix {
		// Read-only is enough to connect to the socket.
		mounts = append(mounts, mount{nixDaemonDir, false})
	}
	if spec.Egress != nil {
		mounts = append(mounts, mount{spec.Egress.ProxySocket, false})
		if r.self != "" && !r.visible(r.self) {
			mounts = append(mounts, mount{r.self, false})
		}
	}
	for _, p := range append([]string{spec.Home, spec.WorkDir, spec.ConfigDir, spec.SocketPath}, spec.RW...) {
		if p != "" {
			mounts = append(mounts, mount{p, !(spec.ReadOnly && p == spec.WorkDir)})
		}
	}
	// Parents before children, so a nested mount is not hidden by its parent.
	sort.SliceStable(mounts, func(i, j int) bool {
		di, dj := strings.Count(mounts[i].path, "/"), strings.Count(mounts[j].path, "/")
		if di != dj {
			return di < dj
		}
		return mounts[i].path < mounts[j].path
	})
	seen := map[string]bool{}
	for _, m := range mounts {
		if seen[m.path] {
			continue
		}
		seen[m.path] = true
		if _, err := os.Stat(m.path); err != nil {
			return nil, fmt.Errorf("sandbox: cannot expose %s: %w", m.path, err)
		}
		if m.rw {
			args = append(args, "--bind", m.path, m.path)
		} else {
			args = append(args, "--ro-bind", m.path, m.path)
		}
	}
	for _, b := range spec.Binds {
		args = append(args, "--bind", b.Source, b.Target)
	}
	args = append(args, "--chdir", spec.WorkDir)
	for _, k := range unsetEnv {
		args = append(args, "--unsetenv", k)
	}
	return args, nil
}

// mirror exposes host path src at dst read-only, if it exists. A symlink is
// recreated as a symlink when its target is itself visible, so that relative
// links inside (and paths recorded by the host, like PATH entries) keep
// working; otherwise the file it points to is bound in its place.
func mirror(src, dst string) ([]string, error) {
	fi, err := os.Lstat(src)
	if err != nil {
		return nil, nil // not on this distribution
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return []string{"--ro-bind", src, dst}, nil
	}
	target, err := os.Readlink(src)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(src)
	if err != nil {
		return nil, nil // dangling
	}
	abs := target
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(filepath.Dir(src), target)
	}
	if under(resolved, systemDirs) && (under(abs, systemDirs) || strings.HasPrefix(abs, "/etc/static/")) {
		return []string{"--symlink", target, dst}, nil
	}
	return []string{"--ro-bind", resolved, dst}, nil
}

// spawn runs f on one OS thread that lives as long as galactusd. Children ask
// the kernel to kill them when their parent dies (bwrap --die-with-parent,
// Pdeathsig), and for the kernel "parent" is the thread that forked: a child
// started from an ordinary goroutine can be killed when the Go runtime
// retires that thread.
var (
	spawnOnce sync.Once
	spawnCh   chan func()
)

func spawn(f func() error) error {
	spawnOnce.Do(func() {
		spawnCh = make(chan func())
		go func() {
			runtime.LockOSThread()
			for fn := range spawnCh {
				fn()
			}
		}()
	})
	done := make(chan error, 1)
	spawnCh <- func() { done <- f() }
	return <-done
}

// oomScore raises how readily the kernel ends a session's processes, from 0
// (like any other) to 1000 (always first).
const oomScore = "500"

type Process struct {
	r       *Runner
	cmd     *exec.Cmd
	wrapped bool // running under bwrap: the command is a grandchild
	stdin   *os.File
	stdout  *os.File
	stderr  *os.File
	tty     *os.File
	done    chan struct{}
	exit    Exit
	cleanup []func()
}

// Start launches the command. The process is not tied to any context: a
// session outlives the request that started it. The caller must eventually
// Kill or Wait.
func (r *Runner) Start(spec Spec) (*Process, error) {
	if err := spec.validate(); err != nil {
		return nil, err
	}
	p := &Process{r: r, done: make(chan struct{}), wrapped: !r.cfg.Disabled}
	ok := false
	defer func() {
		if !ok {
			p.runCleanup()
		}
	}()

	env := append([]string(nil), spec.Env...)
	argv := spec.Argv
	scope, unset := r.cg.prefix(spec.Name, env)
	// systemd-run needs to find the user manager; those variables are taken
	// out again before the agent sees them.
	env = append(env, unset.added...)

	if r.cfg.Disabled && spec.Egress != nil {
		r.log.Warn("sandbox: egress filtering was asked for, but the sandbox is disabled; the process has the host's network", "session", spec.Name)
	}
	if r.cfg.Disabled {
		home := spec.Home
		if home == "" {
			dir, err := os.MkdirTemp("", "galactus-home-")
			if err != nil {
				return nil, err
			}
			p.cleanup = append(p.cleanup, func() { os.RemoveAll(dir) })
			home = dir
		}
		env = append(env, "HOME="+home)
	} else {
		runDir, err := os.MkdirTemp("", "galactus-sandbox-")
		if err != nil {
			return nil, err
		}
		p.cleanup = append(p.cleanup, func() { os.RemoveAll(runDir) })
		args, err := r.bwrapArgs(spec, runDir, unset.names)
		if err != nil {
			return nil, err
		}
		home := spec.Home
		if home == "" {
			home = tmpfsHome
		}
		env = append(env, "HOME="+home)
		if r.nix && !hasEnv(env, "NIX_REMOTE") {
			// The store is read-only in here; everything goes through the
			// daemon.
			env = append(env, "NIX_REMOTE=daemon")
		}
		if spec.Egress != nil {
			if r.self == "" {
				return nil, errors.New("sandbox: egress filtering needs the path of this executable, which could not be determined")
			}
			env = addGitConfig(append(env, egressEnv()...), "http.proxy", "http://"+EgressAddr)
			argv = append([]string{r.self, netfwdArg, "exec", EgressAddr, spec.Egress.ProxySocket, "--"}, argv...)
		}
		argv = append(append([]string{r.bwrap}, args...), append([]string{"--"}, argv...)...)
	}
	argv = append(scope, argv...)

	cmd := &exec.Cmd{Path: argv[0], Args: argv, Env: env, Dir: spec.WorkDir}
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if spec.PTY != nil {
		cmd.SysProcAttr.Setsid = true
		cmd.SysProcAttr.Setctty = true
	}
	if fd, release, err := r.cg.attach(spec.Name); err != nil {
		r.log.Warn("sandbox: cgroup limits not applied to this process", "session", spec.Name, "err", err)
	} else if release != nil {
		cmd.SysProcAttr.UseCgroupFD = true
		cmd.SysProcAttr.CgroupFD = fd
		p.cleanup = append(p.cleanup, release)
	}
	p.cmd = cmd

	var childEnds []*os.File
	closeChildEnds := func() {
		for _, f := range childEnds {
			f.Close()
		}
	}
	if spec.PTY != nil {
		err := spawn(func() error {
			f, err := pty.StartWithAttrs(cmd, &pty.Winsize{Cols: uint16(spec.PTY.Cols), Rows: uint16(spec.PTY.Rows)}, cmd.SysProcAttr)
			p.tty = f
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("sandbox: start %s on a pty: %w", spec.Argv[0], err)
		}
	} else {
		// Own pipes instead of exec's: Cmd.Wait closes its pipes as soon as
		// the process exits, which loses output still in flight.
		inR, inW, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		outR, outW, err := os.Pipe()
		if err != nil {
			inR.Close()
			inW.Close()
			return nil, err
		}
		errR, errW, err := os.Pipe()
		if err != nil {
			inR.Close()
			inW.Close()
			outR.Close()
			outW.Close()
			return nil, err
		}
		childEnds = []*os.File{inR, outW, errW}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
		cmd.SysProcAttr.Setpgid = true
		if err := spawn(cmd.Start); err != nil {
			closeChildEnds()
			inW.Close()
			outR.Close()
			errR.Close()
			return nil, fmt.Errorf("sandbox: start %s: %w", spec.Argv[0], err)
		}
		closeChildEnds()
		p.stdin, p.stdout, p.stderr = inW, outR, errR
	}
	if r.cfg.Disabled && r.self != "" {
		// The command leads its own process group in both branches above
		// (Setsid or Setpgid).
		if stop, err := startReaper(r.self, cmd.Process.Pid); err != nil {
			r.log.Warn("sandbox: no watchdog for this unsandboxed process; what it starts may outlive galactusd", "session", spec.Name, "err", err)
		} else {
			p.cleanup = append(p.cleanup, stop)
		}
	}
	// Short of memory, the kernel ends something of a session first and not
	// galactusd or the proxy. What the process starts from here inherits it.
	_ = os.WriteFile(fmt.Sprintf("/proc/%d/oom_score_adj", cmd.Process.Pid), []byte(oomScore), 0o644)
	ok = true
	go p.wait()
	return p, nil
}

func (p *Process) wait() {
	err := p.cmd.Wait()
	p.exit = Exit{}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, isWS := ee.Sys().(syscall.WaitStatus); isWS && ws.Signaled() {
			p.exit = Exit{Code: -1, Signal: ws.Signal().String()}
		} else {
			p.exit = Exit{Code: ee.ExitCode()}
		}
	} else if err != nil {
		p.exit = Exit{Code: -1, Signal: err.Error()}
	}
	// Whatever the command left running in its process group would keep the
	// output pipes open. Under bwrap the PID namespace is already gone.
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	p.runCleanup()
	close(p.done)
}

func (p *Process) runCleanup() {
	for i := len(p.cleanup) - 1; i >= 0; i-- {
		p.cleanup[i]()
	}
	p.cleanup = nil
}

// Stdin, Stdout and Stderr are nil for a PTY process. Stdout and Stderr reach
// EOF when the process and everything it started has ended.
func (p *Process) Stdin() io.WriteCloser {
	if p.stdin == nil {
		return nil
	}
	return p.stdin
}

func (p *Process) Stdout() io.Reader {
	if p.stdout == nil {
		return nil
	}
	return p.stdout
}

func (p *Process) Stderr() io.Reader {
	if p.stderr == nil {
		return nil
	}
	return p.stderr
}

// TTY is the terminal side of the PTY, nil for a piped process. Reads fail
// once the process has ended.
func (p *Process) TTY() io.ReadWriter {
	if p.tty == nil {
		return nil
	}
	return p.tty
}

func (p *Process) Resize(cols, rows int) error {
	if p.tty == nil {
		return errors.New("sandbox: process has no terminal")
	}
	return pty.Setsize(p.tty, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
}

// Done is closed when the process has ended.
func (p *Process) Done() <-chan struct{} { return p.done }

// Wait blocks until the process has ended.
func (p *Process) Wait() (Exit, error) {
	<-p.done
	return p.exit, nil
}

// Interrupt sends SIGINT to the command, the way Ctrl-C would.
func (p *Process) Interrupt() error { return p.signal(syscall.SIGINT) }

// Terminate sends SIGTERM to the command.
func (p *Process) Terminate() error { return p.signal(syscall.SIGTERM) }

// Kill ends the process and everything it started, immediately.
func (p *Process) Kill() {
	select {
	case <-p.done:
		return
	default:
	}
	pid := p.cmd.Process.Pid
	// bwrap's children die with it (--die-with-parent plus the PID
	// namespace), so killing the outer process is enough in both modes.
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = syscall.Kill(pid, syscall.SIGKILL)
	if p.tty != nil {
		p.tty.Close()
	}
}

func (p *Process) signal(sig syscall.Signal) error {
	select {
	case <-p.done:
		return ErrNotRunning
	default:
	}
	pid := p.cmd.Process.Pid
	if !p.wrapped {
		return syscall.Kill(pid, sig)
	}
	// bwrap does not forward signals, and signalling bwrap itself would take
	// the whole sandbox down ungracefully. The command is the child of
	// bwrap's in-namespace init, which is the child of the bwrap we started.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if init, err := onlyChild(pid); err == nil {
			if target, err := onlyChild(init); err == nil {
				return syscall.Kill(target, sig)
			}
		}
		select {
		case <-p.done:
			return ErrNotRunning
		default:
		}
		if time.Now().After(deadline) {
			return errors.New("sandbox: the command inside the sandbox could not be located")
		}
		time.Sleep(20 * time.Millisecond) // sandbox still setting up
	}
}

// onlyChild returns the single child process of pid.
func onlyChild(pid int) (int, error) {
	kids, err := children(pid)
	if err != nil {
		return 0, err
	}
	if len(kids) != 1 {
		return 0, fmt.Errorf("process %d has %d children", pid, len(kids))
	}
	return kids[0], nil
}

func children(pid int) ([]int, error) {
	// Needs CONFIG_PROC_CHILDREN, which distribution kernels enable.
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/children", pid, pid))
	if err == nil {
		var out []int
		for _, f := range bytes.Fields(b) {
			if n, err := strconv.Atoi(string(f)); err == nil {
				out = append(out, n)
			}
		}
		return out, nil
	}
	if _, statErr := os.Stat(fmt.Sprintf("/proc/%d", pid)); statErr != nil {
		return nil, statErr
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var out []int
	for _, e := range entries {
		n, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		// "pid (comm) state ppid ..."; comm may contain spaces and parens.
		i := bytes.LastIndexByte(stat, ')')
		if i < 0 {
			continue
		}
		fields := bytes.Fields(stat[i+1:])
		if len(fields) >= 2 {
			if ppid, err := strconv.Atoi(string(fields[1])); err == nil && ppid == pid {
				out = append(out, n)
			}
		}
	}
	return out, nil
}

// Visible reports whether a host path can be seen inside every sandbox
// without being listed in a Spec: it lies in a system directory or one of
// cfg.ExtraROPaths. With the sandbox disabled everything is visible.
func (r *Runner) Visible(path string) bool {
	return r.cfg.Disabled || r.visible(path)
}

// Enabled reports whether processes really are confined.
func (r *Runner) Enabled() bool { return !r.cfg.Disabled }

func hasEnv(env []string, key string) bool {
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			return true
		}
	}
	return false
}

// SSHRefusal is what git prints instead of trying ssh in a sandbox with a
// private network: the connection could only time out.
const SSHRefusal = "galactus: ssh does not work inside a session: the network of a session is an HTTP(S) proxy. Use an https:// remote; pushes and pull requests go through galactus ship."

// addGitConfig adds a git setting to those env carries already.
func addGitConfig(env []string, key, value string) []string {
	n := 0
	env = slices.DeleteFunc(env, func(kv string) bool {
		v, ok := strings.CutPrefix(kv, "GIT_CONFIG_COUNT=")
		if ok {
			n, _ = strconv.Atoi(v)
		}
		return ok
	})
	i := strconv.Itoa(n)
	return append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(n+1), "GIT_CONFIG_KEY_"+i+"="+key, "GIT_CONFIG_VALUE_"+i+"="+value)
}

// egressEnv points the programs in a sandbox with a private network at the
// forwarder. Both spellings are set because tools disagree on which they
// read (curl, pip, cargo, go, npm and nix read one or the other);
// NODE_USE_ENV_PROXY makes Node's built-in fetch honour them. git reads the
// variables too; http.proxy is set as well (addGitConfig) so that a repository's own
// config cannot say otherwise by accident, and its ssh transport is
// replaced by a command that says why it cannot work.
func egressEnv() []string {
	proxy := "http://" + EgressAddr
	return []string{
		"HTTP_PROXY=" + proxy, "HTTPS_PROXY=" + proxy, "ALL_PROXY=" + proxy,
		"http_proxy=" + proxy, "https_proxy=" + proxy, "all_proxy=" + proxy,
		"NO_PROXY=localhost,127.0.0.1,::1", "no_proxy=localhost,127.0.0.1,::1",
		"NODE_USE_ENV_PROXY=1",
		"npm_config_proxy=" + proxy, "npm_config_https_proxy=" + proxy,
		"GIT_SSH_COMMAND=/bin/sh -c 'echo \"" + SSHRefusal + "\" >&2; exit 1' galactus-ssh",
	}
}
