package runner

// Bubblewrap: the container of machines without a working podman.
//
// Podman needs newuidmap (setuid, from the distribution) and subordinate ids
// (from root). Bubblewrap needs neither, only that the kernel lets ordinary
// users create user namespaces, so the helper carries it along, together
// with pasta, which gives a network namespace a way out without any
// privilege (podman uses it for the same). A job gets
//
//   - the same view of the machine's files as in a podman container
//     (containerLauncher.volumes), user, process, IPC and cgroup namespaces
//     of its own, and no capabilities;
//   - a network of its own: the machine's localhost is not reachable, name
//     servers are asked through pasta;
//   - core and memory limits from a cgroup, created the way native jobs get
//     theirs. Where the kernel cannot enforce them bubblewrap is not used.
//
// The parts of a running job, all in its cgroup:
//
//	helper __bwrap <spec>          outside the sandbox, see bwrapMain
//	├─ bwrap ... helper __bwrap-init ... argv    the sandbox
//	└─ pasta <pid>                 its network
//
// Nothing the job's owner sends reaches a program outside of the sandbox:
// its environment would (LD_PRELOAD), so it travels as bubblewrap's
// arguments, through memory.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/megakuul/galactus/internal/node/tools"
)

// RuntimeBubblewrap as Config.Runtime runs jobs in bubblewrap even where
// podman works.
const RuntimeBubblewrap = "bubblewrap"

// jobDNS is the name server a job sees; pasta passes its questions on to the
// machine's own. Link-local, like podman's.
const jobDNS = "169.254.1.1"

type bwrapLauncher struct {
	view    *containerLauncher // what jobs see
	limit   launcher           // a native launcher with enforced limits
	bwrap   string
	pasta   string
	version string
	notes   []string
}

func (l *bwrapLauncher) info() Info {
	return Info{
		Isolation:   IsolatedContainer,
		HardLimits:  true,
		ContainerRT: strings.TrimSpace("bubblewrap " + l.version),
		Limiter:     "bubblewrap, " + l.limit.info().Limiter,
		Notes:       l.notes,
	}
}

func (l *bwrapLauncher) rusage() bool { return true }

// detectBwrap finds out, with a real sandbox, whether bubblewrap can stand in
// for podman here.
func detectBwrap(cfg *Config) (*bwrapLauncher, error) {
	switch {
	case os.Getuid() == 0:
		return nil, errors.New("the helper runs as root, and a job would then read what only root may: run it as an ordinary user")
	case cfg.Image != "":
		return nil, errors.New("it cannot run container images (--image)")
	case cfg.Network != "":
		return nil, fmt.Errorf("it always gives a job a network of its own, and the helper was started with --network %s", cfg.Network)
	}
	native, err := detectNative(cfg, nil)
	if err != nil {
		return nil, err
	}
	if i := native.info(); !i.HardLimits {
		return nil, fmt.Errorf("the kernel would not enforce core and memory limits here: %s", strings.Join(i.Notes, "; "))
	}
	bundled, pasta, err := tools.Install(filepath.Join(cfg.WorkRoot, ".tools"))
	if err != nil && !errors.Is(err, tools.ErrNone) {
		return nil, fmt.Errorf("unpack it: %w", err)
	}
	if pasta == "" {
		if pasta, err = exec.LookPath("pasta"); err != nil {
			return nil, errors.New("pasta, which gives jobs their network, is not installed")
		}
	}
	// The machine's own second: a system can allow user namespaces to
	// particular programs only (AppArmor on Ubuntu).
	own, _ := exec.LookPath("bwrap")
	var errs []error
	for _, bwrap := range []string{bundled, own} {
		if bwrap == "" {
			continue
		}
		l := &bwrapLauncher{
			// The root is a directory in memory, not this one: it only says
			// that jobs run on the machine's own system directories.
			view:  &containerLauncher{cfg: cfg, uid: os.Getuid(), rootfs: "/"},
			limit: native, bwrap: bwrap, pasta: pasta,
		}
		if v, err := rtOutput(15*time.Second, bwrap, "--version"); err == nil {
			l.version = strings.TrimPrefix(v, "bubblewrap ")
		}
		if err := l.trial(); err != nil {
			errs = append(errs, fmt.Errorf("a trial sandbox failed: %w%s", err, usernsHint()))
			continue
		}
		return l, nil
	}
	if len(errs) == 0 {
		return nil, errNotInstalled
	}
	return nil, errors.Join(errs...)
}

// usernsHint names the switch that is off when the kernel forbids what
// bubblewrap is made of.
func usernsHint() string {
	for _, k := range []struct{ file, off string }{
		{"kernel/apparmor_restrict_unprivileged_userns", "1"},
		{"kernel/unprivileged_userns_clone", "0"},
		{"user/max_user_namespaces", "0"},
	} {
		if readTrim("/proc/sys/"+k.file) == k.off {
			return " (this system does not let ordinary users create user namespaces: the setting " + strings.ReplaceAll(k.file, "/", ".") + " is " + k.off + ")"
		}
	}
	return ""
}

func (l *bwrapLauncher) trial() error {
	dir, err := os.MkdirTemp(l.view.cfg.WorkRoot, ".trial-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	ls := launchSpec{jobID: "trial", argv: []string{helperInContainer, helperOK}, env: map[string]string{},
		tree: filepath.Join(dir, "tree"), dir: filepath.Join(dir, "tree"), home: filepath.Join(dir, "home"), runDir: filepath.Join(dir, "run"),
		lim: alloc{cores: 1, mem: 256 << 20}}
	for _, d := range []string{ls.tree, ls.home, filepath.Join(ls.runDir, "tmp"), filepath.Join(ls.runDir, "xdg")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	cmd, ctl, err := l.prepare(ls)
	if err != nil {
		return err
	}
	defer ctl.close()
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	ctl.started(cmd.Process.Pid)
	late := time.AfterFunc(60*time.Second, func() { ctl.signal(true) })
	err = cmd.Wait()
	late.Stop()
	ctl.signal(true)
	if said := strings.TrimSpace(out.String()); err != nil || said != "ok" {
		if len(said) > 400 {
			said = said[len(said)-400:]
		}
		return fmt.Errorf("%v: %s", err, said)
	}
	return nil
}

// bwrapSpec is what bwrapMain is told, in a file it deletes.
type bwrapSpec struct {
	Bwrap   string   `json:"bwrap"`
	Pasta   string   `json:"pasta"`
	Args    []string `json:"args"`
	Command []string `json:"command"`
	// Dir is private to this job and to the outside: the sandbox does not
	// show it.
	Dir string `json:"dir"`
}

const (
	bwrapSpecFile   = "spec.json"
	bwrapTunnelSock = "tunnel.sock"
	bwrapResolv     = "resolv.conf"
	bwrapPastaPid   = "pasta.pid"
)

func (l *bwrapLauncher) prepare(ls launchSpec) (*exec.Cmd, control, error) {
	root := filepath.Join(l.view.cfg.WorkRoot, ".bwrap")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, nil, err
	}
	dir, err := os.MkdirTemp(root, "job-")
	if err != nil {
		return nil, nil, err
	}
	fail := func(err error) (*exec.Cmd, control, error) {
		os.RemoveAll(dir)
		return nil, nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, bwrapResolv), []byte(jobResolvConf()), 0o644); err != nil {
		return fail(err)
	}
	args, notes := l.args(ls, filepath.Join(dir, bwrapResolv))
	if ls.note != nil {
		for _, n := range notes {
			ls.note(n)
		}
	}
	spec, _ := json.Marshal(bwrapSpec{Bwrap: l.bwrap, Pasta: l.pasta, Args: args, Dir: dir,
		Command: append([]string{filepath.Join(ls.runDir, usageFileName), "--"}, ls.argv...)})
	if err := os.WriteFile(filepath.Join(dir, bwrapSpecFile), spec, 0o600); err != nil {
		return fail(err)
	}
	outside := ls
	// Not the job's environment; see the top of this file.
	outside.env = nil
	outside.dir = l.view.cfg.WorkRoot
	outside.argv = []string{l.view.cfg.HelperPath, helperBwrap, filepath.Join(dir, bwrapSpecFile)}
	cmd, ctl, err := l.limit.prepare(outside)
	if err != nil {
		return fail(err)
	}
	return cmd, &bwrapCtl{control: ctl, dir: dir}, nil
}

// jobResolvConf keeps the machine's search domains and options and replaces
// its name servers, which may be on a localhost the job does not have.
func jobResolvConf() string {
	out := "nameserver " + jobDNS + "\n"
	b, _ := os.ReadFile("/etc/resolv.conf")
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) > 1 && (f[0] == "search" || f[0] == "domain" || f[0] == "options") {
			out += line + "\n"
		}
	}
	return out
}

const (
	kvmDevice = "/dev/kvm"
	noKVM     = "the job asked for KVM but this node has no /dev/kvm"
)

// args are bubblewrap's arguments up to the command.
func (l *bwrapLauncher) args(ls launchSpec, resolv string) (a, notes []string) {
	add := func(s ...string) { a = append(a, s...) }
	add("--unshare-all", "--die-with-parent", "--as-pid-1", "--hostname", "galactus",
		"--uid", strconv.Itoa(os.Getuid()), "--gid", strconv.Itoa(os.Getgid()),
		"--proc", "/proc", "--dev", "/dev",
		// Devices and what programs read about the machine; its firmware is
		// nobody's business.
		"--ro-bind", "/sys", "/sys", "--tmpfs", "/sys/firmware",
		"--tmpfs", "/run", "--tmpfs", "/var/tmp")
	// The top-level links of merged-usr systems (/bin -> usr/bin).
	for _, d := range hostSystemDirs {
		if t, err := os.Readlink(d); err == nil && strings.Count(d, "/") == 1 {
			add("--symlink", t, d)
		}
	}
	mount := func(spec string) {
		f := strings.Split(spec, ":")
		kind := "--bind"
		if len(f) == 3 && f[2] == "ro" {
			kind = "--ro-bind"
		}
		if f[1] == "/etc" {
			a = append(a, etcArgs(f[0], resolv)...)
			return
		}
		add(kind, f[0], f[1])
	}
	// Bubblewrap mounts in the order given, so what is mounted inside of
	// another mount comes after it (podman sorts by itself): with a work
	// directory below /tmp the job's /tmp would hide its workspace.
	volumes := l.view.volumes(ls)
	target := func(v string) string { return strings.Split(v, ":")[1] }
	slices.SortStableFunc(volumes, func(a, b string) int { return strings.Compare(target(a), target(b)) })
	for _, v := range volumes {
		mount(v)
	}
	env := l.view.environ(ls)
	if ls.gpu {
		devs, _ := filepath.Glob("/dev/nvidia*")
		if isDir("/dev/dri") {
			devs = append(devs, "/dev/dri")
			if usableKFD() {
				devs = append(devs, kfdDevice)
			}
		}
		if why := noRender(); why != "" {
			notes = append(notes, why)
		}
		for _, d := range devs {
			add("--dev-bind", d, d)
		}
	}
	if ls.kvm {
		if exists(kvmDevice) {
			add("--dev-bind", kvmDevice, kvmDevice)
		} else {
			notes = append(notes, noKVM)
		}
	}
	if ls.display {
		mounts, denv, ok := displayAccess(l.view.uid)
		if !ok {
			notes = append(notes, "the job asked for a display but no Wayland or X11 server is reachable from the helper")
		}
		for _, m := range mounts {
			mount(m)
		}
		for k, v := range denv {
			env[k] = v
		}
		for k, v := range ls.env {
			env[k] = v
		}
	}
	// The root itself, a file system in memory, last: everything above still
	// had to be created in it.
	add("--remount-ro", "/", "--clearenv")
	for k, v := range env {
		add("--setenv", k, v)
	}
	add("--chdir", ls.dir)
	return a, notes
}

// etcArgs show /etc entry by entry, because one of them has to be another
// file: with /etc as a single mount the job's resolv.conf would have to be
// put over the machine's, which is often a link out of it.
func etcArgs(etc, resolv string) []string {
	a := []string{"--dir", "/etc"}
	ents, _ := os.ReadDir(etc)
	for _, e := range ents {
		p := "/etc/" + e.Name()
		switch {
		case e.Name() == "resolv.conf":
		case e.Type()&os.ModeSymlink != 0:
			if t, err := os.Readlink(filepath.Join(etc, e.Name())); err == nil {
				a = append(a, "--symlink", t, p)
			}
		case e.IsDir() || e.Type().IsRegular():
			// "try": a package manager may be at work.
			a = append(a, "--ro-bind-try", filepath.Join(etc, e.Name()), p)
		}
	}
	return append(a, "--ro-bind", resolv, "/etc/resolv.conf")
}

// removeStaleBwrap deletes what a helper that was killed left behind.
func removeStaleBwrap(workRoot string) {
	old, _ := filepath.Glob(filepath.Join(workRoot, ".bwrap", "job-*"))
	for _, d := range old {
		// A second helper with this work directory is refused by the lock on
		// the state directory; `status` and `probe` are quick.
		if fi, err := os.Stat(d); err == nil && time.Since(fi.ModTime()) > 24*time.Hour && !socketAnswers(filepath.Join(d, bwrapTunnelSock)) {
			os.RemoveAll(d)
		}
	}
}

func socketAnswers(p string) bool {
	c, err := dialUnix(context.Background(), p)
	if err == nil {
		c.Close()
	}
	return err == nil
}

// ------------------------------------------------------ outside, the control

type bwrapCtl struct {
	control
	dir string

	mu  sync.Mutex
	pid int
}

func (c *bwrapCtl) started(pid int) {
	c.mu.Lock()
	c.pid = pid
	c.mu.Unlock()
	c.control.started(pid)
}

func (c *bwrapCtl) signal(kill bool) {
	if !kill {
		// Only to bwrapMain, which passes it to the job. Everything in the
		// cgroup would include the job's own walls.
		c.mu.Lock()
		pid := c.pid
		c.mu.Unlock()
		if pid > 0 {
			syscall.Kill(pid, syscall.SIGTERM)
		}
		return
	}
	c.control.signal(true)
}

func (c *bwrapCtl) cgroupPath() string {
	if p, ok := c.control.(interface{ cgroupPath() string }); ok {
		return p.cgroupPath()
	}
	return ""
}

func (c *bwrapCtl) close() {
	c.control.close()
	os.RemoveAll(c.dir)
}

// dial asks the first process of the sandbox, which has the job's localhost.
func (c *bwrapCtl) dial(ctx context.Context, port int) (io.ReadWriteCloser, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	conn, err := dialUnix(ctx, filepath.Join(c.dir, bwrapTunnelSock))
	if err != nil {
		return nil, fmt.Errorf("the job's sandbox is not running: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Now()) })
	fmt.Fprintf(conn, "%d\n", port)
	line, err := readLine(conn)
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err == nil && line != "ok" {
		err = errors.New(strings.TrimPrefix(line, "err: "))
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// readLine reads one line and not a byte more.
func readLine(r io.Reader) (string, error) {
	var line []byte
	b := make([]byte, 1)
	for len(line) < 1024 {
		if _, err := io.ReadFull(r, b); err != nil {
			return "", err
		}
		if b[0] == '\n' {
			return string(line), nil
		}
		line = append(line, b[0])
	}
	return "", errors.New("line too long")
}

// shortPath makes a path that fits into a socket address, whatever its
// length: the directory is named by a descriptor.
func shortPath(p string) (string, func(), error) {
	d, err := os.Open(filepath.Dir(p))
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("/proc/self/fd/%d/%s", d.Fd(), filepath.Base(p)), func() { d.Close() }, nil
}

func dialUnix(ctx context.Context, p string) (net.Conn, error) {
	short, done, err := shortPath(p)
	if err != nil {
		return nil, err
	}
	defer done()
	return (&net.Dialer{}).DialContext(ctx, "unix", short)
}

// --------------------------------------------- outside, next to the sandbox

// bwrapMain starts one sandbox and its network and stays until it ends:
//
//	__bwrap <spec file>
//
// It is in the job's cgroup, but not in the sandbox.
func bwrapMain(args []string) int {
	code, err := runBwrap(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "galactus-node: sandbox: %v\n", err)
		return 125
	}
	return code
}

func runBwrap(args []string) (int, error) {
	if len(args) != 1 {
		return 0, errors.New("bad invocation")
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		return 0, err
	}
	os.Remove(args[0])
	var spec bwrapSpec
	if err := json.Unmarshal(b, &spec); err != nil {
		return 0, err
	}
	// The keyring and the parent-death signal belong to a thread, so all
	// programs are started by this one, which lives as long as the process.
	runtime.LockOSThread()
	os.WriteFile("/proc/self/oom_score_adj", []byte(jobOOMScore), 0o644)
	// The session's kernel keyring is in no namespace. A helper inside a
	// container may not touch keyrings, and neither may its jobs then.
	// (No name, which is not the same as an empty one: a new keyring.)
	if _, err := unix.KeyctlInt(unix.KEYCTL_JOIN_SESSION_KEYRING, 0, 0, 0, 0); err != nil && !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EPERM) {
		return 0, fmt.Errorf("leave the session's keyring: %w", err)
	}
	// Typed at a terminal these go to the whole foreground group. They are
	// the job's; ignored here they are ignored by bwrap as well, which would
	// otherwise end and take the job along.
	signal.Ignore(unix.SIGINT, unix.SIGQUIT)
	term := make(chan os.Signal, 4)
	signal.Notify(term, unix.SIGTERM, unix.SIGHUP)

	tunnel, err := listenUnix(filepath.Join(spec.Dir, bwrapTunnelSock))
	if err != nil {
		return 0, err
	}
	defer tunnel.Close()
	bargs := spec.Args
	if cg, ok := cgroupOf(os.Getpid()); ok && isDir(cg) {
		// What programs ask for how much they may use: with a cgroup
		// namespace the job's own cgroup is the root of all.
		bargs = append(bargs, "--ro-bind", cg, "/sys/fs/cgroup")
	}
	argFile, err := memFile(strings.Join(bargs, "\x00") + "\x00")
	if err != nil {
		return 0, err
	}
	defer argFile.Close()
	infoR, infoW, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	defer infoR.Close()
	goR, goW, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	defer goW.Close()
	bw := exec.Command(spec.Bwrap, append([]string{"--args", "3", "--info-fd", "4", "--block-fd", "5", "--", helperInContainer, helperBwrapInit, "6"}, spec.Command...)...)
	bw.Stdin, bw.Stdout, bw.Stderr = os.Stdin, os.Stdout, os.Stderr
	bw.ExtraFiles = []*os.File{argFile, infoW, goR, tunnel}
	bw.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: unix.SIGKILL}
	if err := bw.Start(); err != nil {
		return 0, err
	}
	infoW.Close()
	goR.Close()
	ended := make(chan error, 1)
	go func() { ended <- bw.Wait() }()

	// bwrap waits with the namespaces made and nothing in them.
	var info struct {
		Pid int `json:"child-pid"`
	}
	if err := json.NewDecoder(bufio.NewReader(infoR)).Decode(&info); err != nil || info.Pid <= 0 {
		// It has said why.
		bw.Process.Kill()
		<-ended
		return 0, errors.New("bubblewrap could not create the sandbox")
	}
	pasta, err := startPasta(spec, info.Pid)
	if err != nil {
		bw.Process.Kill()
		<-ended
		return 0, fmt.Errorf("the job's network: %w", err)
	}
	defer pasta.Process.Kill()
	goW.Write([]byte{1})
	goW.Close()

	for {
		select {
		case <-term:
			// The first process of the sandbox passes it to the command.
			syscall.Kill(info.Pid, unix.SIGTERM)
		case err := <-ended:
			if ee := (*exec.ExitError)(nil); err != nil && !errors.As(err, &ee) {
				return 0, err
			}
			return exitCode(bw, err), nil
		}
	}
}

// startPasta connects the network namespace of a process to the outside and
// returns once it is up.
func startPasta(spec bwrapSpec, pid int) (*exec.Cmd, error) {
	// Only who is in the user namespace the network belongs to may set it up.
	// The sandbox leaves that one for a second as soon as its mounts are done,
	// so its own user namespace is the right one only for a moment.
	proc := "/proc/" + strconv.Itoa(pid)
	netns, err := os.Open(proc + "/ns/net")
	if err != nil {
		return nil, err
	}
	defer netns.Close()
	fd, err := unix.IoctlRetInt(int(netns.Fd()), unix.NS_GET_USERNS)
	if err != nil {
		return nil, fmt.Errorf("the owner of the sandbox's network: %w", err)
	}
	owner := os.NewFile(uintptr(fd), "userns")
	defer owner.Close()
	// Nobody can enter it before the sandbox has written its user mapping,
	// possibly after it was announced. The second one has a mapping only when
	// the first has.
	for end := time.Now().Add(30 * time.Second); readTrim(proc+"/uid_map") == "" || readTrim(proc+"/gid_map") == ""; time.Sleep(time.Millisecond) {
		if !exists(proc) || time.Now().After(end) {
			return nil, errors.New("the sandbox ended before it was set up")
		}
	}
	pidFile := filepath.Join(spec.Dir, bwrapPastaPid)
	var said strings.Builder
	cmd := exec.Command(spec.Pasta, "--foreground", "--quiet", "--config-net", "--pid", pidFile,
		// No port of the machine leads into the job or the other way round,
		// and no address inside stands for the machine's localhost.
		"-t", "none", "-u", "none", "-T", "none", "-U", "none", "--map-host-loopback", "none", "--map-guest-addr", "none",
		"--dns-forward", jobDNS,
		"--userns", fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), owner.Fd()), "--netns", proc+"/ns/net")
	cmd.Stderr = &said
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	timeout := time.After(30 * time.Second)
	for {
		if readTrim(pidFile) != "" {
			return cmd, nil
		}
		select {
		case err := <-ended:
			return nil, fmt.Errorf("pasta: %v: %s", err, strings.TrimSpace(said.String()))
		case <-timeout:
			cmd.Process.Kill()
			return nil, errors.New("pasta does not get ready")
		case <-time.After(2 * time.Millisecond):
		}
	}
}

func listenUnix(p string) (*os.File, error) {
	short, done, err := shortPath(p)
	if err != nil {
		return nil, err
	}
	defer done()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: short, Net: "unix"})
	if err != nil {
		return nil, err
	}
	ln.SetUnlinkOnClose(false)
	defer ln.Close()
	return ln.File()
}

// memFile holds data that is on no disk and on no command line.
func memFile(data string) (*os.File, error) {
	fd, err := unix.MemfdCreate("galactus", unix.MFD_CLOEXEC)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "galactus")
	if _, err = f.WriteString(data); err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// ------------------------------------------------------- inside the sandbox

// bwrapInitMain is the first process inside: the init of initMain, which also
// connects tunnels to the job's ports.
//
//	__bwrap-init <listening socket> <usage file> -- argv...
func bwrapInitMain(args []string) int {
	if len(args) < 1 {
		return 125
	}
	fd, err := strconv.Atoi(args[0])
	if err != nil {
		return 125
	}
	f := os.NewFile(uintptr(fd), "tunnels")
	ln, err := net.FileListener(f)
	f.Close()
	if err != nil {
		fmt.Fprintf(os.Stderr, "galactus-node: sandbox: %v\n", err)
		return 125
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go relayTunnel(c)
		}
	}()
	return initMain(args[1:])
}

func relayTunnel(c net.Conn) {
	defer c.Close()
	line, err := readLine(c)
	if err != nil {
		return
	}
	port, err := strconv.Atoi(line)
	if err != nil {
		return
	}
	to, err := dialLocal(port)
	if err != nil {
		fmt.Fprintf(c, "err: %v\n", err)
		return
	}
	defer to.Close()
	fmt.Fprintln(c, "ok")
	var wg sync.WaitGroup
	for _, way := range [][2]net.Conn{{to, c}, {c, to}} {
		wg.Go(func() {
			io.Copy(way[0], way[1])
			if h, ok := way[0].(interface{ CloseWrite() error }); ok {
				h.CloseWrite()
			}
		})
	}
	wg.Wait()
}
