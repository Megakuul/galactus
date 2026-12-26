//go:build linux

package sandbox

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/megakuul/galactus/internal/config"
)

const cgroupRoot = "/sys/fs/cgroup"

type cgroupMode int

const (
	cgNone       cgroupMode = iota // no limits configured
	cgSystemdRun                   // transient scope under the user's systemd manager
	cgDelegated                    // child cgroups of galactusd's own delegated cgroup
	cgMissing                      // limits configured but not enforceable here
)

// cgroups applies cfg.CPUQuota and cfg.MemoryMax to session processes.
type cgroups struct {
	cfg        config.Sandbox
	log        *slog.Logger
	mode       cgroupMode
	systemdRun string
	base       string // cgDelegated: directory session cgroups are created in
	detail     string
}

func newCgroups(cfg config.Sandbox, log *slog.Logger) *cgroups {
	c := &cgroups{cfg: cfg, log: log}
	if cfg.CPUQuota <= 0 && cfg.MemoryMax == 0 {
		c.detail = "no CPU or memory limit configured"
		return c
	}
	var reasons []string
	if detail, err := c.probeSystemdRun(); err == nil {
		c.mode, c.detail = cgSystemdRun, detail
		return c
	} else {
		reasons = append(reasons, "systemd-run --user --scope: "+err.Error())
	}
	if detail, err := c.setupDelegated(); err == nil {
		c.mode, c.detail = cgDelegated, detail
		return c
	} else {
		reasons = append(reasons, "delegated cgroup: "+err.Error())
	}
	c.mode = cgMissing
	c.detail = "CPU and memory limits are NOT enforced (" + strings.Join(reasons, "; ") + ")"
	log.Warn("sandbox: " + c.detail)
	return c
}

func (c *cgroups) describe() string {
	if c.mode != cgSystemdRun && c.mode != cgDelegated {
		return c.detail
	}
	var most []string
	if c.cfg.MemoryMax > 0 {
		most = append(most, fmt.Sprintf("%d MiB of memory", c.cfg.MemoryMax>>20))
	}
	if c.cfg.CPUQuota > 0 {
		most = append(most, fmt.Sprintf("%g CPU cores", c.cfg.CPUQuota))
	}
	return c.detail + " (at most " + strings.Join(most, " and ") + ")"
}

// sessionWeight is a session's share of the processors when they are short;
// galactusd has the usual 100. So the console answers however many sessions
// compile something here.
const sessionWeight = 20

func (c *cgroups) properties() []string {
	var p []string
	if c.cfg.MemoryMax > 0 {
		p = append(p, "-p", "MemoryMax="+strconv.FormatUint(c.cfg.MemoryMax, 10))
	}
	if c.cfg.CPUQuota > 0 {
		p = append(p, "-p", fmt.Sprintf("CPUQuota=%d%%", int(c.cfg.CPUQuota*100+0.5)), "-p", "CPUWeight="+strconv.Itoa(sessionWeight))
	}
	return p
}

func randSuffix() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// busEnv are the variables systemd-run needs to reach the user manager.
var busEnv = []string{"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"}

type envAdditions struct {
	added []string // KEY=VALUE entries to add for systemd-run
	names []string // their names, to be removed again for the command
}

// prefix returns the argv to put in front of the command so it runs in its
// own limited scope, or nil.
func (c *cgroups) prefix(name string, env []string) ([]string, envAdditions) {
	if c.mode != cgSystemdRun {
		return nil, envAdditions{}
	}
	var add envAdditions
	for _, k := range busEnv {
		present := false
		for _, kv := range env {
			if strings.HasPrefix(kv, k+"=") {
				present = true
			}
		}
		if v, ok := os.LookupEnv(k); ok && !present {
			add.added = append(add.added, k+"="+v)
			add.names = append(add.names, k)
		}
	}
	argv := []string{c.systemdRun, "--user", "--scope", "--quiet", "--collect",
		"--unit=galactus-" + sanitizeName(name) + "-" + randSuffix()}
	argv = append(argv, c.properties()...)
	return append(argv, "--"), add
}

// probeSystemdRun starts a throwaway scope with the configured limits and
// checks that the kernel really has them, because systemd accepts properties
// for controllers that are not delegated to the user manager and then
// silently does nothing.
func (c *cgroups) probeSystemdRun() (string, error) {
	path, err := exec.LookPath("systemd-run")
	if err != nil {
		return "", errors.New("systemd-run not found")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	args := []string{"--user", "--scope", "--quiet", "--collect", "--unit=galactus-probe-" + randSuffix()}
	args = append(args, c.properties()...)
	args = append(args, "--", "/bin/sh", "-c", "cat /proc/self/cgroup; read _")
	cmd := exec.CommandContext(ctx, path, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return "", err
	}
	defer func() {
		stdin.Close()
		_ = cmd.Wait()
	}()
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("%s", strings.TrimSpace(firstNonEmpty(stderr.String(), err.Error())))
	}
	dir, err := cgroupDir(line)
	if err != nil {
		return "", err
	}
	var enforced, missing []string
	if c.cfg.MemoryMax > 0 {
		if limited(filepath.Join(dir, "memory.max")) {
			enforced = append(enforced, "memory")
		} else {
			missing = append(missing, "memory")
		}
	}
	if c.cfg.CPUQuota > 0 {
		if limited(filepath.Join(dir, "cpu.max")) {
			enforced = append(enforced, "cpu")
		} else {
			missing = append(missing, "cpu")
		}
	}
	if len(enforced) == 0 {
		return "", fmt.Errorf("the user manager has no %s controller delegated", strings.Join(missing, " or "))
	}
	c.systemdRun = path
	detail := "limits enforced by a systemd user scope per process: " + strings.Join(enforced, ", ")
	if len(missing) > 0 {
		detail += "; NOT enforced (controller not delegated to the user manager): " + strings.Join(missing, ", ")
		c.log.Warn("sandbox: " + detail)
	}
	return detail, nil
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// cgroupDir maps a /proc/<pid>/cgroup line of the unified hierarchy to its
// directory.
func cgroupDir(procLine string) (string, error) {
	for _, line := range strings.Split(procLine, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "0::"); ok {
			return filepath.Join(cgroupRoot, rest), nil
		}
	}
	return "", errors.New("no cgroup v2 (unified hierarchy) entry")
}

func limited(file string) bool {
	b, err := os.ReadFile(file)
	if err != nil {
		return false
	}
	return !strings.HasPrefix(strings.TrimSpace(string(b)), "max")
}

// setupDelegated prepares galactusd's own cgroup for per-session children.
// It only touches a cgroup systemd marked as delegated to us (Delegate=yes
// on the service), never one that merely happens to be writable.
func (c *cgroups) setupDelegated() (string, error) {
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", err
	}
	own, err := cgroupDir(string(b))
	if err != nil {
		return "", err
	}
	var base string
	switch {
	case markedDelegated(filepath.Dir(own)):
		// DelegateSubgroup= already put us in a leaf below the delegated cgroup.
		base = filepath.Dir(own)
	case delegated(own):
		// cgroup v2 forbids processes in a cgroup that distributes
		// controllers to children, so galactusd moves itself into a leaf.
		procs, err := os.ReadFile(filepath.Join(own, "cgroup.procs"))
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(string(procs)) != strconv.Itoa(os.Getpid()) {
			return "", errors.New("other processes share galactusd's cgroup")
		}
		leaf := filepath.Join(own, "supervisor")
		if err := os.Mkdir(leaf, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(leaf, "cgroup.procs"), []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
			return "", fmt.Errorf("move into %s: %w", leaf, err)
		}
		base = own
	default:
		return "", errors.New("galactusd's cgroup is not delegated (set Delegate=yes on the service)")
	}
	var enforced, missing []string
	want := map[string]bool{"memory": c.cfg.MemoryMax > 0, "cpu": c.cfg.CPUQuota > 0}
	for _, ctrl := range []string{"memory", "cpu"} {
		if !want[ctrl] {
			continue
		}
		if err := os.WriteFile(filepath.Join(base, "cgroup.subtree_control"), []byte("+"+ctrl), 0o644); err != nil {
			missing = append(missing, ctrl)
		} else {
			enforced = append(enforced, ctrl)
		}
	}
	if len(enforced) == 0 {
		return "", fmt.Errorf("cannot enable the %s controller in %s", strings.Join(missing, " or "), base)
	}
	c.base = base
	detail := "limits enforced by child cgroups of the service's delegated cgroup: " + strings.Join(enforced, ", ")
	if len(missing) > 0 {
		detail += "; NOT enforced (controller unavailable): " + strings.Join(missing, ", ")
		c.log.Warn("sandbox: " + detail)
	}
	return detail, nil
}

// delegated reports whether the cgroup was handed to us to manage. The system
// manager marks delegated cgroups with an xattr. The user manager does not
// (observed with systemd 262), but it also never chowns a cgroup to anyone,
// so for a non-root galactusd owning the directory is only possible through
// Delegate=yes with User=, or inside its own user manager's subtree. Root
// owns every cgroup, so for root only the xattr counts.
func delegated(dir string) bool {
	if markedDelegated(dir) {
		return true
	}
	var st syscall.Stat_t
	if err := syscall.Stat(dir, &st); err != nil {
		return false
	}
	return os.Geteuid() != 0 && int(st.Uid) == os.Geteuid()
}

// markedDelegated reports whether systemd put its delegation mark on the cgroup.
func markedDelegated(dir string) bool {
	buf := make([]byte, 8)
	for _, attr := range []string{"user.delegate", "trusted.delegate"} {
		if n, err := syscall.Getxattr(dir, attr, buf); err == nil && n == 1 && buf[0] == '1' {
			return true
		}
	}
	return false
}

// attach creates the cgroup for one process in delegated mode and returns a
// directory descriptor the process is cloned into, plus its release function.
// In the other modes it returns a nil release function.
func (c *cgroups) attach(name string) (int, func(), error) {
	if c.mode != cgDelegated {
		return 0, nil, nil
	}
	dir := filepath.Join(c.base, "session-"+sanitizeName(name)+"-"+randSuffix())
	if err := os.Mkdir(dir, 0o755); err != nil {
		return 0, nil, err
	}
	remove := func() {
		// The kernel refuses while exiting processes are still accounted.
		for i := 0; i < 50; i++ {
			if err := os.Remove(dir); err == nil || errors.Is(err, os.ErrNotExist) {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		c.log.Warn("sandbox: could not remove cgroup", "dir", dir)
	}
	// Errors writing a limit mean that controller is not enabled here, which
	// setupDelegated has already reported.
	if c.cfg.MemoryMax > 0 {
		_ = os.WriteFile(filepath.Join(dir, "memory.max"), []byte(strconv.FormatUint(c.cfg.MemoryMax, 10)), 0o644)
	}
	if c.cfg.CPUQuota > 0 {
		const period = 100000
		_ = os.WriteFile(filepath.Join(dir, "cpu.max"), []byte(fmt.Sprintf("%d %d", int(c.cfg.CPUQuota*period), period)), 0o644)
		_ = os.WriteFile(filepath.Join(dir, "cpu.weight"), []byte(strconv.Itoa(sessionWeight)), 0o644)
	}
	f, err := os.Open(dir)
	if err != nil {
		remove()
		return 0, nil, err
	}
	return int(f.Fd()), func() { f.Close(); remove() }, nil
}
