package winvm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

var (
	// ErrNotCreated: the state directory holds no VM yet.
	ErrNotCreated = errors.New("winvm: VM has not been created")
	// ErrExists: Create was called for a VM that already has a disk.
	ErrExists = errors.New("winvm: VM already exists")
	// ErrRunning: the operation needs the VM to be stopped.
	ErrRunning = errors.New("winvm: VM is running")
	// ErrNotRunning: the operation needs a running VM.
	ErrNotRunning = errors.New("winvm: VM is not running")
	// ErrNeedsRestart: the requested size is above what the VM was started
	// with. Change the configuration and restart the VM.
	ErrNeedsRestart = errors.New("winvm: change needs a restart of the VM")
	// ErrGuestUnresponsive: the guest did not give memory back in time. The
	// balloon driver is missing or the guest needs the memory.
	ErrGuestUnresponsive = errors.New("winvm: guest did not release the memory")
)

// Phase is how far the guest's installation has come.
type Phase string

const (
	// PhaseCreated: disk and config drive exist, the VM has never booted.
	PhaseCreated Phase = "created"
	// PhaseInstalling: Windows Setup or the first-boot script is running,
	// or was interrupted.
	PhaseInstalling Phase = "installing"
	// PhaseInstalled: the first-boot script reported that the helper is
	// installed and enrolled. Installation media are detached from now on.
	PhaseInstalled Phase = "installed"
)

// state is what the package remembers about a VM between calls.
type state struct {
	Phase    Phase  `json:"phase"`
	Password string `json:"password"`
}

// Status is a snapshot of a VM.
type Status struct {
	Phase   Phase `json:"phase"`
	Running bool  `json:"running"`
	PID     int   `json:"pid,omitempty"`
	// RunState is QEMU's own state ("running", "paused", ...).
	RunState string `json:"run_state,omitempty"`
	// CPUs is the number of vCPUs plugged in right now.
	CPUs int `json:"cpus,omitempty"`
	// MemoryBytes is what the balloon currently leaves to the guest.
	MemoryBytes uint64 `json:"memory_bytes,omitempty"`
	// Unit is the systemd unit QEMU runs in, empty without systemd.
	Unit string `json:"unit,omitempty"`
	// GuestLog holds the progress lines the first-boot script sent, e.g.
	// "firstboot-start", "enrolled", "firstboot-failed <reason>".
	GuestLog []string `json:"guest_log,omitempty"`
}

// VM manages one Windows guest. Its methods may be called from several
// processes; a lock file in the state directory serialises them.
type VM struct {
	cfg Config

	// How long Start keeps pressing a key on the very first boot, and how
	// long it waits for QEMU's monitor. Variables so tests need not wait.
	bootKeyWindow time.Duration
	startTimeout  time.Duration
}

// New validates the configuration. It does not touch the file system.
func New(cfg Config) (*VM, error) {
	c, err := cfg.withDefaults()
	if err != nil {
		return nil, fmt.Errorf("winvm: invalid configuration:\n%w", err)
	}
	return &VM{cfg: c, bootKeyWindow: 25 * time.Second, startTimeout: 20 * time.Second}, nil
}

// Config returns the configuration with defaults applied.
func (v *VM) Config() Config { return v.cfg }

func (v *VM) loadState() (state, error) {
	var s state
	b, err := os.ReadFile(v.cfg.path(fileState))
	if errors.Is(err, fs.ErrNotExist) {
		return s, ErrNotCreated
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("winvm: %s: %w", v.cfg.path(fileState), err)
	}
	return s, nil
}

func (v *VM) saveState(s state) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := v.cfg.path(fileState + ".tmp")
	// The file holds the guest account's password.
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, v.cfg.path(fileState))
}

// Create prepares the state directory: an empty disk, a private copy of the
// firmware variables and the config drive. Nothing is started.
func (v *VM) Create(ctx context.Context) error {
	c := v.cfg
	if err := c.validateForInstall(); err != nil {
		return fmt.Errorf("winvm: cannot create VM:\n%w", err)
	}
	if err := os.MkdirAll(c.StateDir, 0o700); err != nil {
		return err
	}
	unlock, err := lockDir(c.StateDir)
	if err != nil {
		return err
	}
	defer unlock()

	if _, err := os.Stat(c.path(fileState)); err == nil {
		return ErrExists
	}

	st := state{Phase: PhaseCreated, Password: c.Guest.Password}
	if st.Password == "" {
		if st.Password, err = generatePassword(); err != nil {
			return err
		}
	}
	c.Guest.Password = st.Password

	if err := copyFile(c.OVMFVars, c.path(fileVars)); err != nil {
		return fmt.Errorf("winvm: copy firmware variables: %w", err)
	}
	os.Remove(c.path(fileDisk))
	if _, err := run(ctx, "qemu-img", "create", "-q", "-f", "qcow2", c.path(fileDisk), strconv.FormatUint(c.DiskBytes, 10)); err != nil {
		return fmt.Errorf("winvm: create disk: %w", err)
	}
	if err := buildConfigDrive(ctx, c, c.path(fileConfigISO)); err != nil {
		return fmt.Errorf("winvm: %w", err)
	}
	// Written last: its presence is what marks the VM as created.
	return v.saveState(st)
}

// Start boots the VM and returns once QEMU answers on its monitor. On the
// very first boot it also presses a key for a while, see pressBootKey.
func (v *VM) Start(ctx context.Context) error {
	c := v.cfg
	unlock, err := lockDir(c.StateDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotCreated
		}
		return err
	}
	defer unlock()

	st, err := v.loadState()
	if err != nil {
		return err
	}
	if pid := v.runningPID(); pid != 0 {
		return ErrRunning
	}
	if c.Accel == AccelKVM {
		if err := checkKVM(); err != nil {
			return err
		}
	}
	useSystemd := c.Cgroup == CgroupSystemd
	if useSystemd {
		if err := checkCgroupControllers(); err != nil {
			return err
		}
	}
	withMedia := st.Phase != PhaseInstalled
	if withMedia {
		if _, err := os.Stat(c.InstallISO); err != nil {
			return fmt.Errorf("winvm: the installation is not finished and needs the Windows ISO: %w", err)
		}
		if _, err := os.Stat(c.path(fileConfigISO)); err != nil {
			return fmt.Errorf("winvm: config drive: %w", err)
		}
	}
	for _, f := range []string{fileQMP, fileVNC, filePID, fileTPMSock, fileTPMPID} {
		os.Remove(c.path(f))
	}

	if c.TPM {
		if err := v.startTPM(ctx, useSystemd); err != nil {
			return err
		}
	}

	args := qemuArgs(c, macFor(c.Name), withMedia, !useSystemd)
	if useSystemd {
		qemu, err := lookPath("qemu-system-x86_64")
		if err != nil {
			return err
		}
		props := cgroupProps(float64(c.CPUs), c.MemoryBytes)
		if c.TPM {
			props = append(props, "After="+c.tpmUnit())
		}
		sr := systemdRunArgs(userManager(), c.unit(), "Galactus Windows VM "+c.Name, c.path(fileQEMULog), props, append([]string{qemu}, args...))
		if _, err := run(ctx, "systemd-run", sr...); err != nil {
			v.stopTPM(ctx)
			return fmt.Errorf("winvm: start QEMU: %w", err)
		}
	} else if _, err := run(ctx, "qemu-system-x86_64", args...); err != nil {
		v.stopTPM(ctx)
		return fmt.Errorf("winvm: start QEMU: %w", err)
	}

	q, err := v.waitQMP(ctx, useSystemd)
	if err != nil {
		v.kill(ctx)
		return err
	}
	defer q.Close()

	if st.Phase == PhaseCreated {
		st.Phase = PhaseInstalling
		if err := v.saveState(st); err != nil {
			return err
		}
		v.pressBootKey(ctx, q)
	}
	return nil
}

// pressBootKey answers "Press any key to boot from CD or DVD", which the
// Windows installation medium shows for a few seconds under UEFI and which
// would otherwise end the unattended installation before it starts. It is
// only done on the first boot: later boots must not start Setup again.
func (v *VM) pressBootKey(ctx context.Context, q *QMP) {
	deadline := time.After(v.bootKeyWindow)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		// Failures are not fatal: the owner can still press the key over VNC.
		_ = q.SendKey(ctx, "ret")
		select {
		case <-deadline:
			return
		case <-ctx.Done():
			return
		case <-q.Done():
			return
		case <-tick.C:
		}
	}
}

func (v *VM) startTPM(ctx context.Context, useSystemd bool) error {
	c := v.cfg
	if err := os.MkdirAll(c.path(dirTPM), 0o700); err != nil {
		return err
	}
	if useSystemd {
		swtpm, err := lookPath("swtpm")
		if err != nil {
			return err
		}
		sr := systemdRunArgs(userManager(), c.tpmUnit(), "TPM of Galactus Windows VM "+c.Name, c.path(fileTPMLog), nil, append([]string{swtpm}, swtpmArgs(c, false)...))
		if _, err := run(ctx, "systemd-run", sr...); err != nil {
			return fmt.Errorf("winvm: start swtpm: %w", err)
		}
	} else if _, err := run(ctx, "swtpm", swtpmArgs(c, true)...); err != nil {
		return fmt.Errorf("winvm: start swtpm: %w", err)
	}
	// QEMU connects once at start and fails if the socket is not there yet.
	deadline := time.Now().Add(v.startTimeout)
	for {
		if _, err := os.Stat(c.path(fileTPMSock)); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			v.stopTPM(ctx)
			return fmt.Errorf("winvm: swtpm did not come up, see %s", c.path(fileTPMLog))
		}
		if err := sleep(ctx, 50*time.Millisecond); err != nil {
			return err
		}
	}
}

// stopTPM ends the TPM emulator in case QEMU never connected to it;
// otherwise it exits on its own when QEMU does.
func (v *VM) stopTPM(ctx context.Context) {
	c := v.cfg
	if !c.TPM {
		return
	}
	if c.Cgroup == CgroupSystemd {
		_, _ = run(ctx, "systemctl", v.systemctl("stop", c.tpmUnit())...)
		return
	}
	if pid := readPID(c.path(fileTPMPID)); pid != 0 && pidCommandContains(pid, c.StateDir) {
		_ = killPID(pid)
	}
}

// waitQMP waits for QEMU's monitor and gives up early when QEMU has died.
func (v *VM) waitQMP(ctx context.Context, useSystemd bool) (*QMP, error) {
	c := v.cfg
	deadline := time.Now().Add(v.startTimeout)
	for {
		q, err := DialQMP(ctx, c.path(fileQMP))
		if err == nil {
			return q, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		dead := false
		if useSystemd {
			out, _ := run(ctx, "systemctl", v.systemctl("is-active", c.unit())...)
			s := strings.TrimSpace(string(out))
			dead = s != "active" && s != "activating"
		}
		if dead || time.Now().After(deadline) {
			return nil, fmt.Errorf("winvm: QEMU did not start: %s", tail(c.path(fileQEMULog), 5))
		}
		if err := sleep(ctx, 100*time.Millisecond); err != nil {
			return nil, err
		}
	}
}

// Stop shuts the guest down through the power button and waits up to grace
// for it to comply. After that QEMU is told to quit, and killed if even
// that fails. A grace of zero skips the polite part.
func (v *VM) Stop(ctx context.Context, grace time.Duration) error {
	c := v.cfg
	unlock, err := lockDir(c.StateDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotCreated
		}
		return err
	}
	defer unlock()
	return v.stop(ctx, grace)
}

func (v *VM) stop(ctx context.Context, grace time.Duration) error {
	c := v.cfg
	if v.runningPID() == 0 {
		v.cleanup(ctx)
		return nil
	}
	q, err := DialQMP(ctx, c.path(fileQMP))
	if err == nil {
		defer q.Close()
		if grace > 0 {
			exited := v.powerdown(ctx, q, grace)
			if !exited && ctx.Err() != nil {
				return ctx.Err()
			}
		}
		_ = q.Quit(ctx)
		select {
		case <-q.Done():
		case <-time.After(5 * time.Second):
		case <-ctx.Done():
		}
	}
	// The monitor is gone or QEMU ignored it; make sure the process is too.
	deadline := time.Now().Add(5 * time.Second)
	for v.runningPID() != 0 {
		if time.Now().After(deadline) {
			v.kill(ctx)
			break
		}
		if err := sleep(ctx, 50*time.Millisecond); err != nil {
			return err
		}
	}
	for i := 0; v.runningPID() != 0; i++ {
		if i > 100 {
			return fmt.Errorf("winvm: QEMU (pid %d) does not exit", v.runningPID())
		}
		if err := sleep(ctx, 50*time.Millisecond); err != nil {
			return err
		}
	}
	v.cleanup(ctx)
	return nil
}

// powerdown reports whether QEMU exited within grace.
func (v *VM) powerdown(ctx context.Context, q *QMP, grace time.Duration) bool {
	timeout := time.After(grace)
	// Windows ignores the button while it is still booting or while the
	// display is powered down, so it is pressed again every few seconds.
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		if err := q.Powerdown(ctx); err != nil {
			select {
			case <-q.Done():
				return true
			default:
			}
		}
		select {
		case <-q.Done():
			return true
		case <-timeout:
			return false
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
}

// kill ends QEMU without asking it.
func (v *VM) kill(ctx context.Context) {
	c := v.cfg
	if c.Cgroup == CgroupSystemd {
		_, _ = run(ctx, "systemctl", v.systemctl("kill", "--signal=KILL", c.unit())...)
	}
	if pid := v.runningPID(); pid != 0 {
		_ = killPID(pid)
	}
}

// cleanup removes what a stopped VM leaves behind.
func (v *VM) cleanup(ctx context.Context) {
	c := v.cfg
	v.stopTPM(ctx)
	if c.Cgroup == CgroupSystemd {
		// Clears a unit that ended in failure so the name is free again.
		_, _ = run(ctx, "systemctl", v.systemctl("reset-failed", c.unit(), c.tpmUnit())...)
	}
	for _, f := range []string{fileQMP, fileVNC, filePID, fileTPMSock, fileTPMPID} {
		os.Remove(c.path(f))
	}
}

// runningPID returns QEMU's process ID, or 0 when it is not running. The
// command line is compared so a recycled PID is not mistaken for the VM.
func (v *VM) runningPID() int {
	pid := readPID(v.cfg.path(filePID))
	if pid == 0 || !pidCommandContains(pid, v.cfg.path(filePID)) {
		return 0
	}
	return pid
}

// Status reports the state of the VM and moves it to PhaseInstalled once
// the guest has reported that its first boot is complete.
func (v *VM) Status(ctx context.Context) (Status, error) {
	c := v.cfg
	st, err := v.loadState()
	if err != nil {
		return Status{}, err
	}
	s := Status{Phase: st.Phase, GuestLog: guestLog(c.path(fileSerial))}

	if st.Phase == PhaseInstalling {
		for _, l := range s.GuestLog {
			if l == "firstboot-done" {
				unlock, err := lockDir(c.StateDir)
				if err != nil {
					return s, err
				}
				st.Phase = PhaseInstalled
				err = v.saveState(st)
				// The config drive carried the enrolment token and the
				// account password. It is not attached again, so drop it.
				os.Remove(c.path(fileConfigISO))
				unlock()
				if err != nil {
					return s, err
				}
				s.Phase = st.Phase
				break
			}
		}
	}

	s.PID = v.runningPID()
	if s.PID == 0 {
		return s, nil
	}
	s.Running = true
	if c.Cgroup == CgroupSystemd {
		s.Unit = c.unit()
	}
	q, err := DialQMP(ctx, c.path(fileQMP))
	if err != nil {
		// Running but not answering: report what is known.
		return s, nil
	}
	defer q.Close()
	s.RunState, _ = q.RunState(ctx)
	s.CPUs, _ = q.CPUCount(ctx)
	s.MemoryBytes, _ = q.BalloonActual(ctx)
	return s, nil
}

// Destroy stops the VM without grace and deletes everything Create and the
// VM itself put into the state directory. Files it does not know are left
// alone, and the directory is only removed when it ends up empty.
func (v *VM) Destroy(ctx context.Context) error {
	c := v.cfg
	unlock, err := lockDir(c.StateDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := v.stop(ctx, 0); err != nil {
		unlock()
		return err
	}
	for _, f := range []string{fileDisk, fileVars, fileConfigISO, fileConfigISO + ".tmp", fileState, fileState + ".tmp", fileSerial, fileQEMULog, fileTPMLog} {
		os.Remove(c.path(f))
	}
	os.RemoveAll(c.path(dirTPM))
	if stale, _ := os.ReadDir(c.StateDir); stale != nil {
		for _, e := range stale {
			if e.IsDir() && strings.HasPrefix(e.Name(), "config-drive-") {
				os.RemoveAll(c.path(e.Name()))
			}
		}
	}
	unlock()
	os.Remove(c.path(fileLock))
	os.Remove(c.StateDir)
	return nil
}

// SetCPUs changes the VM's share of cores while it runs. The cgroup quota
// is what enforces it. vCPUs are added when the share grows beyond the
// number the guest has, up to max_cpus; they are never removed, because
// Windows does not support giving a CPU back. A lowered share therefore
// leaves the guest with more vCPUs than cores to run them on.
func (v *VM) SetCPUs(ctx context.Context, cores float64) error {
	c := v.cfg
	if cores <= 0 || cores > float64(c.MaxCPUs) {
		if cores > float64(c.MaxCPUs) {
			return fmt.Errorf("%w: %.2f cores requested, the VM was started with max_cpus=%d", ErrNeedsRestart, cores, c.MaxCPUs)
		}
		return fmt.Errorf("winvm: cores must be positive, got %v", cores)
	}
	if v.runningPID() == 0 {
		return ErrNotRunning
	}
	q, err := DialQMP(ctx, c.path(fileQMP))
	if err != nil {
		return fmt.Errorf("winvm: %w", err)
	}
	defer q.Close()

	have, err := q.CPUCount(ctx)
	if err != nil {
		return err
	}
	for want := int(math.Ceil(cores)); have < want; have++ {
		if err := q.AddCPU(ctx); err != nil {
			return fmt.Errorf("winvm: add vCPU: %w", err)
		}
	}
	return v.setProperty(ctx, cgroupProps(cores, 0)[0])
}

// SetMemory changes the VM's share of memory while it runs, by asking the
// guest's balloon driver to give memory back or take it again. The cgroup
// limit follows only after the guest has complied: lowering it first would
// get QEMU killed. wait bounds how long the guest gets to release memory;
// when it does not, the previous share stays in force and
// ErrGuestUnresponsive is returned.
func (v *VM) SetMemory(ctx context.Context, bytes uint64, wait time.Duration) error {
	c := v.cfg
	if bytes > c.MemoryBytes {
		return fmt.Errorf("%w: %d bytes requested, the guest has %d", ErrNeedsRestart, bytes, c.MemoryBytes)
	}
	if bytes < 1<<30 {
		return fmt.Errorf("winvm: a Windows guest needs at least 1 GiB, got %d bytes", bytes)
	}
	if v.runningPID() == 0 {
		return ErrNotRunning
	}
	q, err := DialQMP(ctx, c.path(fileQMP))
	if err != nil {
		return fmt.Errorf("winvm: %w", err)
	}
	defer q.Close()
	return v.balloonTo(ctx, q, bytes, wait)
}

// balloonTo is SetMemory on an open monitor connection.
func (v *VM) balloonTo(ctx context.Context, q *QMP, bytes uint64, wait time.Duration) error {
	before, err := q.BalloonActual(ctx)
	if err != nil {
		return err
	}
	if bytes >= before {
		// Growing: make room first, the guest takes it at its own pace.
		if err := v.setProperty(ctx, cgroupProps(0, bytes)[1]); err != nil {
			return err
		}
		return q.SetBalloon(ctx, bytes)
	}

	if err := q.SetBalloon(ctx, bytes); err != nil {
		return err
	}
	deadline := time.Now().Add(wait)
	for {
		actual, err := q.BalloonActual(ctx)
		if err != nil {
			return err
		}
		if actual <= bytes {
			return v.setProperty(ctx, cgroupProps(0, bytes)[1])
		}
		if time.Now().After(deadline) {
			// Take the request back so the guest's state matches the
			// share that is still in force.
			_ = q.SetBalloon(ctx, before)
			return fmt.Errorf("%w: asked for %d bytes, guest still holds %d", ErrGuestUnresponsive, bytes, actual)
		}
		if err := sleep(ctx, 200*time.Millisecond); err != nil {
			return err
		}
	}
}

// setProperty changes a resource property of the running unit. --runtime
// keeps the change out of persistent configuration: the unit is transient.
func (v *VM) setProperty(ctx context.Context, prop string) error {
	if v.cfg.Cgroup != CgroupSystemd {
		return nil
	}
	if _, err := run(ctx, "systemctl", v.systemctl("set-property", "--runtime", v.cfg.unit(), prop)...); err != nil {
		return fmt.Errorf("winvm: %w", err)
	}
	return nil
}

func (v *VM) systemctl(args ...string) []string {
	if userManager() {
		return append([]string{"--user"}, args...)
	}
	return args
}

// userManager reports whether units go to the per-user systemd instance.
// Root has none worth using and talks to the system manager.
func userManager() bool { return os.Geteuid() != 0 }

// guestLog extracts the first-boot script's progress lines from the serial
// log.
func guestLog(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if _, msg, ok := strings.Cut(sc.Text(), serialMarker+" "); ok {
			out = append(out, strings.TrimSpace(msg))
		}
	}
	return out
}

func readPID(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid
}

// tail returns the last n lines of a log for use in an error message.
func tail(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(b))) == 0 {
		return "no output in " + path
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "; ")
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
