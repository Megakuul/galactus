//go:build linux || darwin

package runner

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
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
// technique), memory by watching: on macOS (softEnforces) a job above its
// limit is ended, on Linux, where this is the last resort, it is reported.
type softCtl struct {
	note func(string)
	dir  string // the job's own, see newProcTree

	mu      sync.Mutex
	pid     int
	tree    *procTree
	kills   uint64 // times the memory limit ended the job
	cores   float64
	mem     uint64
	paused  bool
	peak    uint64
	overMem bool
	stop    chan struct{}
	done    chan struct{}
}

func newSoftCtl(cores float64, mem uint64, dir string, note func(string)) *softCtl {
	return &softCtl{dir: dir, cores: cores, mem: mem, note: note, stop: make(chan struct{}), done: make(chan struct{})}
}

func (c *softCtl) started(pid int) {
	c.mu.Lock()
	c.pid, c.tree = pid, newProcTree(pid, c.dir)
	c.mu.Unlock()
	softStarted(pid)
	go c.loop()
}

func (c *softCtl) setLimits(cores float64, memHigh, memMax uint64) error {
	c.mu.Lock()
	// Nothing can squeeze a job here, so memHigh has no meaning; the old
	// memMax stays until the job fits (applyLimit).
	c.cores, c.mem = cores, memMax
	c.mu.Unlock()
	return nil
}

func (c *softCtl) stats() (usage, bool) {
	c.mu.Lock()
	tree := c.tree
	c.mu.Unlock()
	if tree == nil {
		return usage{}, false
	}
	cpu, rss, ok := tree.usage()
	if !ok {
		return usage{}, false
	}
	c.mu.Lock()
	if rss > c.peak {
		c.peak = rss
	}
	u := usage{cpuSeconds: cpu, memCurrent: rss, memPeak: c.peak, oomKills: c.kills}
	c.mu.Unlock()
	return u, true
}

func (c *softCtl) freeze(on bool) error {
	c.mu.Lock()
	c.paused = on
	tree := c.tree
	c.mu.Unlock()
	switch {
	case tree == nil:
	case on:
		tree.signal(syscall.SIGSTOP)
	default:
		tree.signal(syscall.SIGCONT)
	}
	return nil
}

func (c *softCtl) signal(kill bool) {
	c.mu.Lock()
	tree := c.tree
	c.mu.Unlock()
	if tree == nil {
		return
	}
	if kill {
		tree.signal(syscall.SIGKILL)
		return
	}
	tree.signal(syscall.SIGTERM)
	// A stopped process only sees the signal once it continues.
	tree.signal(syscall.SIGCONT)
}

func (c *softCtl) dial(ctx context.Context, port int) (io.ReadWriteCloser, error) {
	c.mu.Lock()
	tree := c.tree
	c.mu.Unlock()
	if tree == nil {
		return nil, errors.New("the job has not started")
	}
	return dialJobPort(tree.pids(), port)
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
		tree, cores, mem, paused := c.tree, c.cores, c.mem, c.paused
		c.mu.Unlock()
		if paused {
			stopped = true
			if !sleep(period) {
				return
			}
			continue
		}
		if runFrac < 1 {
			tree.signal(syscall.SIGCONT)
			if !sleep(time.Duration(float64(period) * runFrac)) {
				tree.signal(syscall.SIGCONT)
				return
			}
			c.mu.Lock()
			paused = c.paused
			c.mu.Unlock()
			tree.signal(syscall.SIGSTOP)
			stopped = true
			if !sleep(time.Duration(float64(period) * (1 - runFrac))) {
				tree.signal(syscall.SIGCONT)
				return
			}
		} else {
			if stopped {
				tree.signal(syscall.SIGCONT)
				stopped = false
			}
			if !sleep(period) {
				return
			}
		}
		if softEnforces && c.enforce(tree, mem) {
			return
		}
		if i%measureEvery != measureEvery-1 {
			continue
		}
		cpu, rss, ok := tree.usage()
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
		over := !softEnforces && mem > 0 && rss > mem
		report := over && !c.overMem
		c.overMem = over
		c.mu.Unlock()
		if report && c.note != nil {
			c.note("the job uses " + human(rss) + ", more than its " + human(mem) + " limit; this node cannot enforce memory limits, so nothing was stopped")
		}
	}
}

// enforce ends a job that holds more memory than its limit or takes the
// user's processes, and reports whether it did. It looks every time the loop
// comes round, about ten times a second: a fast machine fills gigabytes in one.
// A job a little above its limit gets a second look, so that what it gives
// back at once (a compiler that ends while the next one starts) does not count.
func (c *softCtl) enforce(tree *procTree, mem uint64) bool {
	_, held, ok := tree.usage()
	if !ok {
		return false
	}
	c.mu.Lock()
	c.peak = max(c.peak, held)
	over := mem > 0 && held > mem
	end := over && (c.overMem || held > mem+mem/8)
	c.overMem = over
	if end {
		c.kills++
	}
	c.mu.Unlock()
	why := ""
	if n, most := tree.count(), maxJobProcs(); end {
		why = "the job held " + human(held) + ", more than its " + human(mem) + " limit"
	} else if most > 0 && n > most {
		why = "the job had " + strconv.Itoa(n) + " processes running, so many that nothing else could have started on this machine"
	}
	if why == "" {
		return false
	}
	tree.signal(syscall.SIGKILL)
	if c.note != nil {
		c.note(why + ": it was ended")
	}
	return true
}

// jobDirVar marks the processes of a job in their environment, which they keep
// wherever they go (newProcTree).
const jobDirVar = "GALACTUS_JOB_DIR"

// softLauncher runs jobs as plain child processes.
type softLauncher struct {
	notes []string
}

func (l *softLauncher) info() Info {
	return Info{Isolation: "none", EndsAtLimit: softEnforces, Limiter: softLimiter, Notes: l.notes}
}

func (l *softLauncher) rusage() bool { return true }

func (l *softLauncher) prepare(ls launchSpec) (*exec.Cmd, control, error) {
	cmd, err := nativeCommand(ls)
	if err != nil {
		return nil, nil, err
	}
	cmd.Env = append(cmd.Env, jobDirVar+"="+ls.runDir)
	return cmd, newSoftCtl(ls.lim.cores, ls.lim.mem, ls.runDir, ls.note), nil
}

func diskSpace(dir string) (free, total uint64, ok bool) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, 0, false
	}
	return st.Bavail * uint64(st.Bsize), st.Blocks * uint64(st.Bsize), true
}
