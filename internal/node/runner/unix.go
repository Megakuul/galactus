//go:build linux || darwin

package runner

import (
	"context"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

// setupStdio wires the command to pipes or to a pseudo-terminal and puts it
// in a session, and with that a process group, of its own so the whole tree
// can be signalled.
func setupStdio(cmd *exec.Cmd, tty bool, cols, rows int) (*stdio, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	if tty {
		ptmx, slave, err := pty.Open()
		if err != nil {
			return nil, err
		}
		size := func(cols, rows int) error {
			return pty.Setsize(ptmx, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})
		}
		size(cols, rows)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
		cmd.SysProcAttr.Setsid = true
		cmd.SysProcAttr.Setctty = true
		var once sync.Once
		return &stdio{
			stdin: ptmx,
			outs:  map[string]io.Reader{"stdout": ptmx},
			tty:   true,
			// Setting the size makes the kernel send SIGWINCH to the
			// foreground process group; a container runtime attached to
			// this terminal passes the new size on to the one inside.
			resize: size,
			// End of input on a terminal is the EOF character, not a close.
			eof:         func() { ptmx.Write([]byte{4}) },
			closeChild:  func() { slave.Close() },
			closeParent: func() { once.Do(func() { ptmx.Close() }) },
		}, nil
	}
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
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	// A session and not only a group: it has no controlling terminal. A job
	// of a helper that was started in a terminal could open that as /dev/tty
	// and, where the kernel still allows it, type into it.
	cmd.SysProcAttr.Setsid = true
	var inOnce, allOnce sync.Once
	closeIn := func() { inOnce.Do(func() { inW.Close() }) }
	return &stdio{
		stdin:      inW,
		outs:       map[string]io.Reader{"stdout": outR, "stderr": errR},
		eof:        closeIn,
		closeChild: func() { inR.Close(); outW.Close(); errW.Close() },
		closeParent: func() {
			closeIn()
			allOnce.Do(func() { outR.Close(); errR.Close() })
		},
	}, nil
}

// killGroup signals the process group led by pid.
func killGroup(pid int, sig syscall.Signal) {
	if pid > 1 {
		syscall.Kill(-pid, sig)
	}
}

func exitCode(cmd *exec.Cmd, waitErr error) int {
	ps := cmd.ProcessState
	if ps == nil {
		return -1
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		// The shell convention for "killed by signal N".
		return 128 + int(ws.Signal())
	}
	return ps.ExitCode()
}

// rusageOf returns CPU seconds and peak resident memory of the command and
// the descendants it waited for.
func rusageOf(cmd *exec.Cmd) (cpu float64, rss uint64) {
	if cmd.ProcessState == nil {
		return 0, 0
	}
	ru, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage)
	if !ok || ru == nil {
		return 0, 0
	}
	cpu = time.Duration(ru.Utime.Nano() + ru.Stime.Nano()).Seconds()
	return cpu, maxRSSBytes(ru)
}

// softCtl limits a native process group without kernel support: CPU by
// stopping and continuing the group in a duty cycle (the cpulimit
// technique), memory only by watching and reporting. It is what macOS gets,
// and Linux when neither cgroups nor systemd are usable.
type softCtl struct {
	note func(string)

	mu      sync.Mutex
	pid     int
	cores   float64
	mem     uint64
	paused  bool
	peak    uint64
	overMem bool
	stop    chan struct{}
	done    chan struct{}
}

func newSoftCtl(cores float64, mem uint64, note func(string)) *softCtl {
	return &softCtl{cores: cores, mem: mem, note: note, stop: make(chan struct{}), done: make(chan struct{})}
}

func (c *softCtl) started(pid int) {
	c.mu.Lock()
	c.pid = pid
	c.mu.Unlock()
	softStarted(pid)
	go c.loop()
}

func (c *softCtl) setLimits(cores float64, memHigh, memMax uint64) error {
	c.mu.Lock()
	c.cores, c.mem = cores, memMax
	if memHigh != 0 {
		c.mem = memHigh
	}
	c.mu.Unlock()
	return nil
}

func (c *softCtl) stats() (usage, bool) {
	c.mu.Lock()
	pid := c.pid
	c.mu.Unlock()
	if pid == 0 {
		return usage{}, false
	}
	cpu, rss, ok := groupUsage(pid)
	if !ok {
		return usage{}, false
	}
	c.mu.Lock()
	if rss > c.peak {
		c.peak = rss
	}
	u := usage{cpuSeconds: cpu, memCurrent: rss, memPeak: c.peak}
	c.mu.Unlock()
	return u, true
}

func (c *softCtl) freeze(on bool) error {
	c.mu.Lock()
	c.paused = on
	pid := c.pid
	c.mu.Unlock()
	if on {
		killGroup(pid, syscall.SIGSTOP)
	} else {
		killGroup(pid, syscall.SIGCONT)
	}
	return nil
}

func (c *softCtl) signal(kill bool) {
	c.mu.Lock()
	pid := c.pid
	c.mu.Unlock()
	if kill {
		killGroup(pid, syscall.SIGKILL)
		return
	}
	killGroup(pid, syscall.SIGTERM)
	// A stopped process only sees the signal once it continues.
	killGroup(pid, syscall.SIGCONT)
}

func (c *softCtl) dial(ctx context.Context, port int) (io.ReadWriteCloser, error) {
	c.mu.Lock()
	pid := c.pid
	c.mu.Unlock()
	return dialJobPort(groupPids(pid), port)
}

func (c *softCtl) close() {
	select {
	case <-c.stop:
	default:
		close(c.stop)
	}
	c.mu.Lock()
	started := c.pid != 0
	c.mu.Unlock()
	if started {
		<-c.done
	}
}

func (c *softCtl) loop() {
	defer close(c.done)
	const period = 100 * time.Millisecond
	const measureEvery = 5
	runFrac := 1.0
	stopped := false
	var lastCPU float64
	lastT := time.Now()
	haveLast := false
	sleep := func(d time.Duration) bool {
		if d <= 0 {
			return true
		}
		select {
		case <-c.stop:
			return false
		case <-time.After(d):
			return true
		}
	}
	for i := 0; ; i++ {
		c.mu.Lock()
		pid, cores, mem, paused := c.pid, c.cores, c.mem, c.paused
		c.mu.Unlock()
		if paused {
			stopped = true
			if !sleep(period) {
				return
			}
			continue
		}
		if runFrac < 1 {
			killGroup(pid, syscall.SIGCONT)
			if !sleep(time.Duration(float64(period) * runFrac)) {
				killGroup(pid, syscall.SIGCONT)
				return
			}
			c.mu.Lock()
			paused = c.paused
			c.mu.Unlock()
			killGroup(pid, syscall.SIGSTOP)
			stopped = true
			if !sleep(time.Duration(float64(period) * (1 - runFrac))) {
				killGroup(pid, syscall.SIGCONT)
				return
			}
		} else {
			if stopped {
				killGroup(pid, syscall.SIGCONT)
				stopped = false
			}
			if !sleep(period) {
				return
			}
		}
		if i%measureEvery != measureEvery-1 {
			continue
		}
		cpu, rss, ok := groupUsage(pid)
		now := time.Now()
		if !ok {
			continue
		}
		if haveLast && cores > 0 {
			used := (cpu - lastCPU) / now.Sub(lastT).Seconds()
			if used > 0 {
				// What the group would use if it ran all the time.
				demand := used / runFrac
				runFrac = cores / demand
			} else {
				runFrac = 1
			}
			if runFrac > 1 {
				runFrac = 1
			}
			if runFrac < 0.02 {
				runFrac = 0.02
			}
		}
		lastCPU, lastT, haveLast = cpu, now, true
		c.mu.Lock()
		if rss > c.peak {
			c.peak = rss
		}
		over := mem > 0 && rss > mem
		report := over && !c.overMem
		c.overMem = over
		c.mu.Unlock()
		if report && c.note != nil {
			c.note("the job uses " + human(rss) + ", more than its " + human(mem) + " limit; this node cannot enforce memory limits, so nothing was stopped")
		}
	}
}

// softLauncher runs jobs as plain child processes.
type softLauncher struct {
	notes []string
}

func (l *softLauncher) info() Info {
	return Info{Isolation: "none", HardLimits: false, Limiter: "soft (duty-cycle CPU throttling, memory reported only)", Notes: l.notes}
}

func (l *softLauncher) rusage() bool { return true }

func (l *softLauncher) prepare(ls launchSpec) (*exec.Cmd, control, error) {
	cmd, err := nativeCommand(ls)
	if err != nil {
		return nil, nil, err
	}
	return cmd, newSoftCtl(ls.lim.cores, ls.lim.mem, ls.note), nil
}

func diskSpace(dir string) (free, total uint64, ok bool) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, 0, false
	}
	return st.Bavail * uint64(st.Bsize), st.Blocks * uint64(st.Bsize), true
}
