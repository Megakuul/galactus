package runner

// Which processes belong to a job, and what they use. macOS has nothing that
// holds a tree of processes together, and a process group is easily left:
// everything that starts a session of its own (browsers under test, daemons)
// was neither counted nor stopped and stayed behind when its job ended. So the
// processes are followed instead: the group and the session of the job's
// first process, their children and children's children, everything seen to
// belong before, and orphans whose environment names the job's directory.
//
// It takes system calls only and starts no program: when a job eats the
// Mac's memory or its process table, starting ps is what no longer works.

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// softEnforces: the watcher of a soft-limited job ends it above its memory
// limit, because nothing else on macOS does.
const softEnforces = true

type procTree struct {
	leader int
	marker []byte // what the environment of its processes contains

	mu      sync.Mutex
	members map[int]*member // alive at the last look
	asked   map[int]int64   // orphans that turned out to be somebody else's
	gone    float64         // CPU seconds of those that ended
}

type member struct {
	start int64 // with the PID, what identifies a process
	cpu   float64
}

func newProcTree(leader int, dir string) *procTree {
	t := &procTree{leader: leader, members: map[int]*member{}, asked: map[int]int64{}}
	if dir != "" {
		t.marker = []byte(jobDirVar + "=" + dir + "\x00")
	}
	return t
}

func startOf(p *unix.KinfoProc) int64 {
	return p.Proc.P_starttime.Sec*1e6 + int64(p.Proc.P_starttime.Usec)
}

const zombie = 5 // SZOMB in sys/proc.h

// look finds the job's processes of this moment.
func (t *procTree) look() bool {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := map[int]*member{}
	take := func(p *unix.KinfoProc) {
		pid, start := int(p.Proc.P_pid), startOf(p)
		if m := t.members[pid]; m != nil && m.start == start {
			now[pid] = m
		} else {
			now[pid] = &member{start: start}
		}
	}
	var rest []*unix.KinfoProc
	for i := range procs {
		p := &procs[i]
		pid, start := int(p.Proc.P_pid), startOf(p)
		if p.Proc.P_stat == zombie || pid == os.Getpid() {
			continue
		}
		if m := t.members[pid]; pid == t.leader || int(p.Eproc.Pgid) == t.leader || m != nil && m.start == start {
			take(p)
			continue
		}
		if sid, err := unix.Getsid(pid); err == nil && sid == t.leader {
			take(p)
			continue
		}
		if p.Eproc.Ppid == 1 && t.marker != nil && t.asked[pid] != start {
			if bytes.Contains(environment(pid), t.marker) {
				take(p)
				continue
			}
			// A process that has not become its program yet still has its
			// parent's environment, so one answer is enough.
			t.asked[pid] = start
		}
		rest = append(rest, p)
	}
	for more := true; more; {
		more = false
		left := rest[:0]
		for _, p := range rest {
			if now[int(p.Eproc.Ppid)] != nil {
				take(p)
				more = true
			} else {
				left = append(left, p)
			}
		}
		rest = left
	}
	for pid, m := range t.members {
		if now[pid] != m {
			t.gone += m.cpu
		}
	}
	t.members = now
	return true
}

// usage also answers when nobody is left: what they used still counts.
func (t *procTree) usage() (cpu float64, mem uint64, ok bool) {
	if !t.look() {
		return 0, 0, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for pid, m := range t.members {
		if c, footprint, ok := usageOf(pid); ok {
			m.cpu = c
			mem += footprint
		}
		cpu += m.cpu
	}
	return cpu + t.gone, mem, true
}

func (t *procTree) pids() []int {
	t.look()
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]int, 0, len(t.members))
	for pid := range t.members {
		out = append(out, pid)
	}
	return out
}

func (t *procTree) count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.members)
}

// signal reaches the group and those known outside of it. SIGKILL looks again
// until nobody is left, because what is being ended can still start more.
func (t *procTree) signal(sig syscall.Signal) {
	killGroup(t.leader, sig)
	if sig != syscall.SIGKILL {
		t.mu.Lock()
		defer t.mu.Unlock()
		for pid := range t.members {
			syscall.Kill(pid, sig)
		}
		return
	}
	for range 50 {
		left := t.pids()
		if len(left) == 0 {
			return
		}
		for _, pid := range left {
			syscall.Kill(pid, sig)
		}
		killGroup(t.leader, sig)
		time.Sleep(10 * time.Millisecond)
	}
}

// maxJobProcs is how many processes a job may have: a user has a fixed number
// on macOS, and when they are used up no program starts any more, not even
// the one that would end the job.
func maxJobProcs() int {
	n, err := unix.SysctlUint32("kern.maxprocperuid")
	if err != nil || n == 0 {
		return 0
	}
	return int(n) * 2 / 3
}

// usageOf asks the kernel for a process's CPU time and its footprint: the
// figure Activity Monitor shows and macOS itself goes by. Unlike the resident
// size it includes what was compressed or swapped out, which is where a job
// that takes too much ends up.
func usageOf(pid int) (cpu float64, footprint uint64, ok bool) {
	const pidRUsage, flavorV2 = 9, 2 // PROC_INFO_CALL_PIDRUSAGE, RUSAGE_INFO_V2
	var info struct {                // struct rusage_info_v2, sys/resource.h
		UUID                                            [16]byte
		User, System                                    uint64
		IdleWakeups, Wakeups, PageIns, Wired, Resident  uint64
		Footprint, Start, Exit                          uint64
		CUser, CSystem, CIdle, CWake, CPageIns, Elapsed uint64
		Read, Written                                   uint64
	}
	_, _, errno := unix.Syscall6(unix.SYS_PROC_INFO, pidRUsage, uintptr(pid), flavorV2, 0, uintptr(unsafe.Pointer(&info)), 0)
	if errno != 0 {
		return 0, 0, false
	}
	return float64(info.User+info.System) / ticksPerSecond(), info.Footprint, true
}

// ticksPerSecond is the unit of those times: 24 MHz on Apple silicon,
// nanoseconds on Intel.
var ticksPerSecond = sync.OnceValue(func() float64 {
	if hz, err := unix.SysctlUint64("hw.tbfrequency"); err == nil && hz > 0 {
		return float64(hz)
	}
	return 1e9
})

// environment returns the arguments and the environment a process was
// started with, nil where macOS does not tell.
func environment(pid int) []byte {
	b, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(b) < 4 {
		return nil
	}
	// The number of arguments, the program, padding, the arguments, the
	// environment. An argument may name a job's directory in a program that
	// is not the job's (an editor), so only the environment counts.
	argc := int(binary.LittleEndian.Uint32(b))
	b = b[4:]
	i := bytes.IndexByte(b, 0)
	if i < 0 {
		return nil
	}
	b = bytes.TrimLeft(b[i:], "\x00")
	for ; argc > 0; argc-- {
		if i = bytes.IndexByte(b, 0); i < 0 {
			return nil
		}
		b = b[i+1:]
	}
	return b
}

// endLeftovers ends what jobs of an earlier helper left running. Those jobs
// are over: they end with their helper. See EndLeftovers for who may call it.
func endLeftovers(workRoot string, logf func(string, ...any)) {
	root, err := filepath.Abs(workRoot)
	if err != nil {
		return
	}
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		return
	}
	for i := range procs {
		p := &procs[i]
		pid := int(p.Proc.P_pid)
		if p.Proc.P_stat == zombie || pid == os.Getpid() || !ofAJob(environment(pid), root) {
			continue
		}
		logf("ending process %d (%s), which an earlier job left running", pid, unix.ByteSliceToString(p.Proc.P_comm[:]))
		syscall.Kill(pid, syscall.SIGKILL)
	}
}

// ofAJob: the environment is that of a job under root. Helpers from before the
// mark only left the temporary directory there.
func ofAJob(env []byte, root string) bool {
	for _, kv := range bytes.Split(env, []byte{0}) {
		for _, name := range []string{jobDirVar, "TMPDIR"} {
			dir, ok := bytes.CutPrefix(kv, []byte(name+"="+root+"/"))
			if ok && bytes.Contains(dir, []byte("/run/")) {
				return true
			}
		}
	}
	return false
}
