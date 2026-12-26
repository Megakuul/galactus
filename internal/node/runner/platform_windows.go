package runner

// Windows runs jobs natively inside a Job Object, which enforces a CPU rate
// and a commit limit on the whole process tree and can be updated while the
// job runs. Written from Microsoft's documentation of job objects; it
// cross-compiles but has not run on Windows.

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modKernel32                = windows.NewLazySystemDLL("kernel32.dll")
	modNtdll                   = windows.NewLazySystemDLL("ntdll.dll")
	procGlobalMemoryStatusEx   = modKernel32.NewProc("GlobalMemoryStatusEx")
	procK32GetProcessMemInfo   = modKernel32.NewProc("K32GetProcessMemoryInfo")
	procNtSuspendProcess       = modNtdll.NewProc("NtSuspendProcess")
	procNtResumeProcess        = modNtdll.NewProc("NtResumeProcess")
	jobObjectBasicAccounting   = int32(1)
	jobObjectBasicProcessList  = int32(3)
	jobObjectCPURateControl    = uint32(15)
	cpuRateControlEnable       = uint32(0x1)
	cpuRateControlHardCap      = uint32(0x4)
	processSuspendResume       = uint32(0x0800)
	createSuspended            = uint32(0x00000004)
	createNoWindow             = uint32(0x08000000)
	createNewProcessGroup      = uint32(0x00000200)
	jobObjectLimitJobMemory    = uint32(0x00000200)
	jobObjectLimitKillOnClose  = uint32(0x00002000)
	jobObjectExtendedLimitInfo = uint32(9)
)

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

func systemMemory() uint64 {
	var m memoryStatusEx
	m.Length = uint32(unsafe.Sizeof(m))
	if r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m))); r == 0 {
		return 0
	}
	return m.TotalPhys
}

func availableMemory() (uint64, bool) {
	var m memoryStatusEx
	m.Length = uint32(unsafe.Sizeof(m))
	r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m)))
	// Windows refuses memory once the page file cannot back it, even while
	// some is free.
	return min(m.AvailPhys, m.AvailPageFile), r != 0
}

// sacrificeFirst: Windows ends nothing by itself, it refuses memory.
func sacrificeFirst(int) {}

func diskSpace(dir string) (free, total uint64, ok bool) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0, false
	}
	err = windows.GetDiskFreeSpaceEx(p, &free, &total, nil)
	return free, total, err == nil
}

// setupStdio wires the command to pipes. ConPTY is not implemented, so a
// TTY request falls back to pipes and the caller tells the job's owner.
func setupStdio(cmd *exec.Cmd, tty bool, cols, rows int) (*stdio, error) {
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

func exitCode(cmd *exec.Cmd, waitErr error) int {
	if cmd.ProcessState == nil {
		return -1
	}
	return cmd.ProcessState.ExitCode()
}

func rusageOf(cmd *exec.Cmd) (cpu float64, rss uint64) {
	if cmd.ProcessState == nil {
		return 0, 0
	}
	return (cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()).Seconds(), 0
}

func detectLaunchers(cfg *Config) (*launchers, error) {
	if cfg.Mode == "container" {
		return nil, errors.New("container mode is not available on Windows (decision D5: jobs run natively)")
	}
	l := &jobObjectLauncher{}
	return &launchers{none: always(l), auto: l, standard: never("%s", l.info().WhyNotIsolated()), strong: never("%w", errStrongLinuxOnly)}, nil
}

type jobObjectLauncher struct{}

func (l *jobObjectLauncher) info() Info {
	return Info{Isolation: "none", HardLimits: true, Limiter: "job object (CPU rate hard cap, job memory limit)"}
}

func (l *jobObjectLauncher) rusage() bool { return true }

func (l *jobObjectLauncher) prepare(ls launchSpec) (*exec.Cmd, control, error) {
	cmd, err := nativeCommand(ls)
	if err != nil {
		return nil, nil, err
	}
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, nil, err
	}
	c := &jobObjectCtl{job: h, note: ls.note}
	c.listen()
	if err := c.setLimits(ls.lim.cores, 0, ls.lim.mem); err != nil {
		c.close()
		return nil, nil, err
	}
	// Suspended until it is inside the job object, so it cannot start
	// children that would escape the limits.
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createSuspended | createNoWindow | createNewProcessGroup}
	return cmd, c, nil
}

type jobObjectCtl struct {
	job  windows.Handle
	port windows.Handle // where Windows tells about the job, 0 if it does not
	full uint64         // times it was refused memory at its limit
	note func(string)
	mu   sync.Mutex
	proc windows.Handle
}

// listen asks Windows to queue what happens to the job. At its memory limit
// Windows ends nothing, it refuses more memory, and most programs then fail
// with an error of their own; only the queue tells that this was the reason.
func (c *jobObjectCtl) listen() {
	port, err := windows.CreateIoCompletionPort(windows.InvalidHandle, 0, 0, 1)
	if err != nil {
		return
	}
	assoc := struct{ Key, Port uintptr }{uintptr(c.job), uintptr(port)}
	if _, err := windows.SetInformationJobObject(c.job, windows.JobObjectAssociateCompletionPortInformation, uintptr(unsafe.Pointer(&assoc)), uint32(unsafe.Sizeof(assoc))); err != nil {
		windows.CloseHandle(port)
		return
	}
	c.port = port
}

// refused counts the queued messages about the memory limit.
func (c *jobObjectCtl) refused() uint64 {
	const jobMemoryLimit = 10 // JOB_OBJECT_MSG_JOB_MEMORY_LIMIT
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.port != 0 {
		var message uint32
		var key uintptr
		var pid *windows.Overlapped // not a pointer here, a process ID
		if err := windows.GetQueuedCompletionStatus(c.port, &message, &key, &pid, 0); err != nil {
			break
		}
		if message == jobMemoryLimit {
			c.full++
		}
	}
	return c.full
}

func (c *jobObjectCtl) started(pid int) {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|processSuspendResume|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		if c.note != nil {
			c.note("could not open the job's process: limits are not enforced: " + err.Error())
		}
		return
	}
	c.mu.Lock()
	c.proc = h
	c.mu.Unlock()
	if err := windows.AssignProcessToJobObject(c.job, h); err != nil && c.note != nil {
		c.note("could not place the job in a job object: limits are not enforced: " + err.Error())
	}
	procNtResumeProcess.Call(uintptr(h))
}

type cpuRateControlInfo struct {
	ControlFlags uint32
	CPURate      uint32
}

func (c *jobObjectCtl) setLimits(cores float64, memHigh, memMax uint64) error {
	// CpuRate is in hundredths of a percent of all processors together.
	rate := uint32(cores / float64(runtime.NumCPU()) * 10000)
	if rate < 1 {
		rate = 1
	}
	info := cpuRateControlInfo{ControlFlags: cpuRateControlEnable | cpuRateControlHardCap, CPURate: rate}
	if cores <= 0 || rate >= 10000 {
		info = cpuRateControlInfo{}
	}
	var errs []error
	if _, err := windows.SetInformationJobObject(c.job, jobObjectCPURateControl, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		errs = append(errs, err)
	}
	var ext windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	ext.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnClose
	// A job object has no reclaim threshold; the commit limit is the only
	// memory control. Lowering it below current use does not kill anything:
	// further allocations in the job fail until usage drops.
	if memMax > 0 {
		ext.BasicLimitInformation.LimitFlags |= jobObjectLimitJobMemory
		ext.JobMemoryLimit = uintptr(memMax)
	}
	if _, err := windows.SetInformationJobObject(c.job, jobObjectExtendedLimitInfo, uintptr(unsafe.Pointer(&ext)), uint32(unsafe.Sizeof(ext))); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

type basicAccountingInfo struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

type processMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

func (c *jobObjectCtl) pids() []uint32 {
	const max = 1024
	var list struct {
		Assigned uint32
		InList   uint32
		IDs      [max]uintptr
	}
	if err := windows.QueryInformationJobObject(c.job, jobObjectBasicProcessList, uintptr(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)), nil); err != nil && list.InList == 0 {
		return nil
	}
	n := int(list.InList)
	if n > max {
		n = max
	}
	out := make([]uint32, n)
	for i := 0; i < n; i++ {
		out[i] = uint32(list.IDs[i])
	}
	return out
}

func (c *jobObjectCtl) stats() (usage, bool) {
	var u usage
	var acct basicAccountingInfo
	if err := windows.QueryInformationJobObject(c.job, jobObjectBasicAccounting, uintptr(unsafe.Pointer(&acct)), uint32(unsafe.Sizeof(acct)), nil); err != nil {
		return u, false
	}
	// Times are in 100 ns units.
	u.cpuSeconds = float64(acct.TotalUserTime+acct.TotalKernelTime) / 1e7
	var ext windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if err := windows.QueryInformationJobObject(c.job, int32(jobObjectExtendedLimitInfo), uintptr(unsafe.Pointer(&ext)), uint32(unsafe.Sizeof(ext)), nil); err == nil {
		u.memPeak = uint64(ext.PeakJobMemoryUsed)
	}
	u.oomKills = c.refused()
	for _, pid := range c.pids() {
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			continue
		}
		var pmc processMemoryCounters
		pmc.CB = uint32(unsafe.Sizeof(pmc))
		if r, _, _ := procK32GetProcessMemInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB)); r != 0 {
			// Commit charge is what the job memory limit counts.
			u.memCurrent += uint64(pmc.PagefileUsage)
		}
		windows.CloseHandle(h)
	}
	return u, true
}

func (c *jobObjectCtl) freeze(on bool) error {
	proc := procNtResumeProcess
	if on {
		proc = procNtSuspendProcess
	}
	var firstErr error
	for _, pid := range c.pids() {
		h, err := windows.OpenProcess(processSuspendResume, false, pid)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		proc.Call(uintptr(h))
		windows.CloseHandle(h)
	}
	return firstErr
}

func (c *jobObjectCtl) signal(kill bool) {
	if !kill {
		// Jobs have no console of their own to receive Ctrl+Break on, so
		// there is no polite request; the kill follows after the grace.
		return
	}
	windows.TerminateJobObject(c.job, 1)
}

func (c *jobObjectCtl) dial(ctx context.Context, port int) (io.ReadWriteCloser, error) {
	var pids []int
	for _, p := range c.pids() {
		pids = append(pids, int(p))
	}
	return dialJobPort(pids, port)
}

func (c *jobObjectCtl) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.proc != 0 {
		windows.CloseHandle(c.proc)
		c.proc = 0
	}
	if c.port != 0 {
		windows.CloseHandle(c.port)
		c.port = 0
	}
	if c.job != 0 {
		// KILL_ON_JOB_CLOSE ends whatever is left.
		windows.CloseHandle(c.job)
		c.job = 0
	}
}

// endLeftovers: a job object ends with the helper, and all in it.
func endLeftovers(string, func(string, ...any)) {}
