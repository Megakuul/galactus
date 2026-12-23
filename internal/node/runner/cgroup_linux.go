package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const cgroupRoot = "/sys/fs/cgroup"

func randSuffix() string {
	var b [4]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func readTrim(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// cgroupOf returns the cgroup v2 directory of a process.
func cgroupOf(pid int) (string, bool) {
	for _, line := range strings.Split(readTrim(fmt.Sprintf("/proc/%d/cgroup", pid)), "\n") {
		if rest, ok := strings.CutPrefix(line, "0::"); ok {
			return filepath.Join(cgroupRoot, rest), true
		}
	}
	return "", false
}

func memValue(v uint64) string {
	if v == 0 {
		return "max"
	}
	return strconv.FormatUint(v, 10)
}

func cpuMaxValue(cores float64) string {
	if cores <= 0 {
		return "max 100000"
	}
	quota := int64(cores * 100000)
	if quota < 1000 {
		quota = 1000 // the kernel's minimum quota is 1ms
	}
	return fmt.Sprintf("%d 100000", quota)
}

// cgroupDir reads and writes the control files of one cgroup.
type cgroupDir string

func (d cgroupDir) write(file, value string) error {
	return os.WriteFile(filepath.Join(string(d), file), []byte(value), 0o644)
}

func (d cgroupDir) setLimits(cores float64, memHigh, memMax uint64) error {
	var errs []error
	if err := d.write("cpu.max", cpuMaxValue(cores)); err != nil {
		errs = append(errs, err)
	}
	// Swap is capped at the same size as memory, as the container runtimes
	// do: a job at its limit may swap a little, but cannot turn the user's
	// disk into its memory. Not every kernel accounts swap; errors ignored.
	d.write("memory.swap.max", memValue(memMax))
	// Raise before lowering: memory.high above memory.max is harmless, but
	// the order keeps a momentary state from being tighter than intended.
	if err := d.write("memory.max", memValue(memMax)); err != nil {
		errs = append(errs, err)
	}
	if err := d.write("memory.high", memValue(memHigh)); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (d cgroupDir) stats() (usage, bool) {
	var u usage
	cur := readTrim(filepath.Join(string(d), "memory.current"))
	if cur == "" {
		return u, false
	}
	u.memCurrent, _ = strconv.ParseUint(cur, 10, 64)
	u.memPeak, _ = strconv.ParseUint(readTrim(filepath.Join(string(d), "memory.peak")), 10, 64)
	for _, line := range strings.Split(readTrim(filepath.Join(string(d), "cpu.stat")), "\n") {
		if v, ok := strings.CutPrefix(line, "usage_usec "); ok {
			usec, _ := strconv.ParseUint(v, 10, 64)
			u.cpuSeconds = float64(usec) / 1e6
		}
	}
	for _, line := range strings.Split(readTrim(filepath.Join(string(d), "memory.events")), "\n") {
		if v, ok := strings.CutPrefix(line, "oom_kill "); ok {
			u.oomKills, _ = strconv.ParseUint(v, 10, 64)
		}
	}
	return u, true
}

func (d cgroupDir) freeze(on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	return d.write("cgroup.freeze", v)
}

// held is the memory the kernel cannot take back from the cgroup without
// swapping: memory.current also counts the page cache.
func (d cgroupDir) held() (n uint64, ok bool) {
	for _, line := range strings.Split(readTrim(filepath.Join(string(d), "memory.stat")), "\n") {
		k, v, _ := strings.Cut(line, " ")
		if k == "anon" || k == "shmem" {
			b, _ := strconv.ParseUint(v, 10, 64)
			n, ok = n+b, true
		}
	}
	return n, ok
}

// pids lists the processes in the cgroup and its children.
func (d cgroupDir) pids() []int {
	var out []int
	filepath.WalkDir(string(d), func(p string, e os.DirEntry, err error) error {
		if err != nil || !e.IsDir() {
			return nil
		}
		for _, f := range strings.Fields(readTrim(filepath.Join(p, "cgroup.procs"))) {
			if n, err := strconv.Atoi(f); err == nil {
				out = append(out, n)
			}
		}
		return nil
	})
	return out
}

func (d cgroupDir) signal(kill bool) {
	if kill {
		// cgroup.kill takes the whole subtree atomically, forks included.
		if d.write("cgroup.kill", "1") == nil {
			return
		}
	}
	sig := syscall.SIGTERM
	if kill {
		sig = syscall.SIGKILL
	}
	for _, pid := range d.pids() {
		syscall.Kill(pid, sig)
	}
}

// delegated is a cgroup subtree the helper owns: systemd started it with
// Delegate=yes, or a container runtime gave it a writable cgroup.
type delegated struct {
	root     string
	cpu, mem bool
}

// setupDelegated claims the helper's own cgroup if it was delegated to it.
// The helper moves itself into a leaf, as cgroup v2 only lets a cgroup hand
// controllers to children when it has no processes of its own.
func setupDelegated() (*delegated, error) {
	self, ok := cgroupOf(os.Getpid())
	if !ok {
		return nil, errors.New("not on cgroup v2")
	}
	// A previous setup in this process, or a unit using DelegateSubgroup.
	root := self
	if filepath.Base(self) == "galactus-helper" {
		root = filepath.Dir(self)
	} else {
		// systemd marks delegated cgroups; anything else is not ours to
		// rearrange even if the files happen to be writable.
		if !isDelegated(self) {
			return nil, errors.New("the helper's cgroup is not delegated to it (run it as a systemd unit with Delegate=yes)")
		}
		leaf := filepath.Join(self, "galactus-helper")
		if err := os.Mkdir(leaf, 0o755); err != nil && !os.IsExist(err) {
			return nil, err
		}
		for _, pid := range strings.Fields(readTrim(filepath.Join(self, "cgroup.procs"))) {
			if err := os.WriteFile(filepath.Join(leaf, "cgroup.procs"), []byte(pid), 0o644); err != nil {
				return nil, fmt.Errorf("move helper into its leaf cgroup: %w", err)
			}
		}
	}
	d := &delegated{root: root}
	avail := " " + readTrim(filepath.Join(root, "cgroup.controllers")) + " "
	for _, c := range []string{"cpu", "memory", "pids"} {
		if !strings.Contains(avail, " "+c+" ") {
			continue
		}
		if err := os.WriteFile(filepath.Join(root, "cgroup.subtree_control"), []byte("+"+c), 0o644); err != nil {
			continue
		}
		switch c {
		case "cpu":
			d.cpu = true
		case "memory":
			d.mem = true
		}
	}
	if !d.mem && !d.cpu {
		return nil, errors.New("neither the cpu nor the memory controller is delegated")
	}
	return d, nil
}

// cgroupLauncher starts native jobs directly inside their own child cgroup.
type cgroupLauncher struct {
	d *delegated
	// notes say why a stronger launcher (containers) could not be used.
	notes []string
}

func (l *cgroupLauncher) info() Info {
	i := Info{Isolation: "none", HardLimits: l.d.cpu && l.d.mem, Limiter: "delegated cgroup " + l.d.root, Notes: slices.Clone(l.notes)}
	if !l.d.cpu {
		i.Notes = append(i.Notes, "cpu controller not delegated: core limits are not enforced")
	}
	if !l.d.mem {
		i.Notes = append(i.Notes, "memory controller not delegated: memory limits are not enforced")
	}
	return i
}

func (l *cgroupLauncher) rusage() bool { return true }

func (l *cgroupLauncher) prepare(ls launchSpec) (*exec.Cmd, control, error) {
	cmd, err := nativeCommand(ls)
	if err != nil {
		return nil, nil, err
	}
	dir := filepath.Join(l.d.root, "job-"+ls.jobID+"-"+randSuffix())
	if err := os.Mkdir(dir, 0o755); err != nil {
		return nil, nil, fmt.Errorf("create job cgroup: %w", err)
	}
	cg := cgroupDir(dir)
	if err := cg.setLimits(ls.lim.cores, 0, ls.lim.mem); err != nil && l.d.cpu && l.d.mem {
		os.Remove(dir)
		return nil, nil, fmt.Errorf("set job limits: %w", err)
	}
	fd, err := unix.Open(dir, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		os.Remove(dir)
		return nil, nil, err
	}
	// clone3 with CLONE_INTO_CGROUP: the job is in its cgroup from its
	// first instruction, with no window in which it could fork outside.
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: fd}
	return cmd, &cgroupCtl{cg: cg, own: true, fd: fd}, nil
}

// cgroupCtl controls a job through its cgroup directory.
type cgroupCtl struct {
	cg  cgroupDir
	own bool // we created the directory and remove it afterwards
	fd  int

	mu  sync.Mutex
	pid int
}

func (c *cgroupCtl) started(pid int) {
	c.mu.Lock()
	c.pid = pid
	c.mu.Unlock()
	if c.fd > 0 {
		unix.Close(c.fd)
		c.fd = 0
	}
}

func (c *cgroupCtl) setLimits(cores float64, memHigh, memMax uint64) error {
	return c.cg.setLimits(cores, memHigh, memMax)
}
func (c *cgroupCtl) stats() (usage, bool) { return c.cg.stats() }
func (c *cgroupCtl) held() (uint64, bool) { return c.cg.held() }
func (c *cgroupCtl) freeze(on bool) error { return c.cg.freeze(on) }
func (c *cgroupCtl) signal(kill bool)     { c.cg.signal(kill) }
func (c *cgroupCtl) cgroupPath() string   { return string(c.cg) }

func (c *cgroupCtl) dial(ctx context.Context, port int) (io.ReadWriteCloser, error) {
	return dialJobPort(c.cg.pids(), port)
}

func (c *cgroupCtl) close() {
	if c.fd > 0 {
		unix.Close(c.fd)
		c.fd = 0
	}
	if !c.own {
		return
	}
	// The directory can only go once the kernel has reaped every member.
	for i := 0; i < 50; i++ {
		if err := os.Remove(string(c.cg)); err == nil || os.IsNotExist(err) {
			return
		}
		c.cg.signal(true)
		time.Sleep(20 * time.Millisecond)
	}
}

// scopeLauncher wraps native jobs in a transient systemd scope of the
// user's service manager, which owns the cgroup and applies the limits.
type scopeLauncher struct {
	systemdRun, systemctl string
	helper                string
	hard                  bool
	notes                 []string
}

func (l *scopeLauncher) info() Info {
	return Info{Isolation: "none", HardLimits: l.hard, Limiter: "systemd transient scope (user manager)", Notes: l.notes}
}

func (l *scopeLauncher) rusage() bool { return true }

func quotaValue(cores float64) string {
	if cores <= 0 {
		return ""
	}
	return strconv.FormatFloat(cores*100, 'f', 2, 64) + "%"
}

func systemdMem(v uint64) string {
	if v == 0 {
		return "infinity"
	}
	return strconv.FormatUint(v, 10)
}

func (l *scopeLauncher) prepare(ls launchSpec) (*exec.Cmd, control, error) {
	inner, err := nativeCommand(ls)
	if err != nil {
		return nil, nil, err
	}
	unit := "galactus-job-" + ls.jobID + "-" + randSuffix() + ".scope"
	// --expand-environment=no: systemd-run would otherwise substitute
	// $VAR and ${VAR} in the job's own arguments. The helper in front
	// records the scope's usage before the scope disappears with it.
	args := []string{"systemd-run", "--user", "--scope", "--quiet", "--collect", "--expand-environment=no", "--unit=" + unit, "--slice=galactus-jobs.slice",
		"-p", "CPUQuota=" + quotaValue(ls.lim.cores), "-p", "MemoryMax=" + systemdMem(ls.lim.mem), "-p", "MemorySwapMax=" + systemdMem(ls.lim.mem), "--",
		l.helper, helperInit, filepath.Join(ls.runDir, usageFileName), "--", inner.Path}
	args = append(args, ls.argv[1:]...)
	cmd := &exec.Cmd{Path: l.systemdRun, Args: args, Dir: inner.Dir, Env: inner.Env}
	return cmd, &scopeCtl{unit: unit, systemctl: l.systemctl, resolved: make(chan struct{})}, nil
}

type scopeCtl struct {
	unit, systemctl string

	mu       sync.Mutex
	pid      int
	cg       cgroupDir
	resolved chan struct{}
}

func (c *scopeCtl) started(pid int) {
	c.mu.Lock()
	c.pid = pid
	c.mu.Unlock()
	// systemd-run registers the scope, is moved into it by systemd, and
	// only then execs the command; watch for the move.
	go func() {
		defer close(c.resolved)
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			dir, ok := cgroupOf(pid)
			if !ok {
				return // the process is gone
			}
			if filepath.Base(dir) == c.unit {
				c.mu.Lock()
				c.cg = cgroupDir(dir)
				c.mu.Unlock()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
}

func (c *scopeCtl) dir(wait time.Duration) (cgroupDir, bool) {
	select {
	case <-c.resolved:
	case <-time.After(wait):
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cg, c.cg != ""
}

func (c *scopeCtl) cgroupPath() string {
	d, _ := c.dir(5 * time.Second)
	return string(d)
}

func (c *scopeCtl) setLimits(cores float64, memHigh, memMax uint64) error {
	d, ok := c.dir(5 * time.Second)
	if !ok {
		return errors.New("the job's scope is not registered with systemd")
	}
	// CPU and the hard limit go through systemd rather than the cgroup
	// files: the service manager rewrites the files from its own idea of
	// the unit whenever it reloads.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, c.systemctl, "--user", "set-property", "--runtime", c.unit,
		"CPUQuota="+quotaValue(cores), "MemoryMax="+systemdMem(memMax), "MemorySwapMax="+systemdMem(memMax)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl set-property: %v: %s", err, strings.TrimSpace(string(out)))
	}
	// memory.high is written here, not by systemd: lowering it below the
	// current usage blocks the writer while the kernel reclaims, and the
	// writer must not be the user's service manager, which would stop
	// serving the whole session for that long.
	return d.write("memory.high", memValue(memHigh))
}

func (c *scopeCtl) stats() (usage, bool) {
	d, ok := c.dir(0)
	if !ok {
		return usage{}, false
	}
	return d.stats()
}

func (c *scopeCtl) held() (uint64, bool) {
	d, ok := c.dir(0)
	if !ok {
		return 0, false
	}
	return d.held()
}

func (c *scopeCtl) freeze(on bool) error {
	d, ok := c.dir(5 * time.Second)
	if !ok {
		return errors.New("the job's scope is not registered with systemd")
	}
	return d.freeze(on)
}

func (c *scopeCtl) signal(kill bool) {
	c.mu.Lock()
	pid := c.pid
	c.mu.Unlock()
	if d, ok := c.dir(0); ok {
		d.signal(kill)
		return
	}
	sig := syscall.SIGTERM
	if kill {
		sig = syscall.SIGKILL
	}
	killGroup(pid, sig)
}

func (c *scopeCtl) dial(ctx context.Context, port int) (io.ReadWriteCloser, error) {
	d, ok := c.dir(time.Second)
	if !ok {
		return nil, errors.New("the job's scope is not running")
	}
	return dialJobPort(d.pids(), port)
}

func (c *scopeCtl) close() {}

// isDelegated reports whether the cgroup at dir was handed to this process
// to manage.
func isDelegated(dir string) bool {
	if unix.Access(filepath.Join(dir, "cgroup.subtree_control"), unix.W_OK) != nil {
		return false
	}
	// systemd marks delegated cgroups with an extended attribute where the
	// kernel and its own privileges allow.
	buf := make([]byte, 8)
	if n, err := unix.Getxattr(dir, "user.delegate", buf); err == nil && strings.TrimSpace(string(buf[:n])) == "1" {
		return true
	}
	// The root of a cgroup namespace (the helper inside a container) is
	// the container's own to manage.
	// (The machine's real root cgroup has no cgroup.events file and is
	// never touched.)
	if _, err := os.Stat(filepath.Join(dir, "cgroup.events")); err != nil {
		return false
	}
	if dir == cgroupRoot {
		return true
	}
	// Otherwise ask the service manager that owns the unit.
	unit := filepath.Base(dir)
	if !strings.HasSuffix(unit, ".service") && !strings.HasSuffix(unit, ".scope") {
		return false
	}
	systemctl, err := exec.LookPath("systemctl")
	if err != nil {
		return false
	}
	args := []string{"show", "--property=Delegate", "--value", unit}
	if strings.Contains(dir, "/user@") {
		args = append([]string{"--user"}, args...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, systemctl, args...).Output()
	return err == nil && strings.TrimSpace(string(out)) == "yes"
}

// delegationFix is the exact remedy for controllers systemd does not hand
// to user sessions by default (it delegates memory and pids only).
const delegationFix = `as root: mkdir -p /etc/systemd/system/user@.service.d && ` +
	`printf '[Service]\nDelegate=cpu cpuset io memory pids\n' > /etc/systemd/system/user@.service.d/delegate.conf && ` +
	`systemctl daemon-reload; then log out and in again ` +
	`(NixOS: systemd.services."user@".serviceConfig.Delegate = "cpu cpuset io memory pids";)`

// userControllers lists the cgroup controllers delegated to the user's
// systemd manager, which is what rootless containers and user scopes get.
func userControllers() string {
	uid := os.Getuid()
	return readTrim(filepath.Join(cgroupRoot, fmt.Sprintf("user.slice/user-%d.slice/user@%d.service/cgroup.controllers", uid, uid)))
}

// delegationNotes explains, for a list of delegated controllers, which
// limits cannot be enforced and how to change that.
func delegationNotes(controllers string) (cpu, mem bool, notes []string) {
	c := " " + controllers + " "
	cpu, mem = strings.Contains(c, " cpu "), strings.Contains(c, " memory ")
	if !cpu {
		notes = append(notes, "the cpu cgroup controller is not delegated to this user's systemd manager, so core limits cannot be enforced by the kernel. Fix, "+delegationFix)
	}
	if !mem {
		notes = append(notes, "the memory cgroup controller is not delegated to this user's systemd manager, so memory limits cannot be enforced by the kernel. Fix, "+delegationFix)
	}
	return cpu, mem, notes
}
