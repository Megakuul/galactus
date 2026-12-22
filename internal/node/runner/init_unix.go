//go:build linux || darwin

package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// initMain runs argv as a child and stays in front of it:
//
//	__init <usage-file> -- argv...
//
// As the first process of a container it does what an init must (reap
// orphans, pass signals on, since PID 1 gets no default signal handling).
// In a container or a systemd scope it also reads the cgroup's accounting
// the moment the command ends: both disappear together with their last
// process, so nobody outside can read the totals afterwards.
func initMain(args []string) int {
	if len(args) < 3 || args[1] != "--" {
		fmt.Fprintln(os.Stderr, "galactus-node: bad init invocation")
		return 125
	}
	usageFile, argv := args[0], args[2:]
	path, err := exec.LookPath(argv[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "galactus-node: %s: command not found\n", argv[0])
		return 127
	}
	sigs := make(chan os.Signal, 16)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGUSR1, syscall.SIGUSR2)
	proc, err := os.StartProcess(path, argv, &os.ProcAttr{Files: []*os.File{os.Stdin, os.Stdout, os.Stderr}})
	if err != nil {
		fmt.Fprintf(os.Stderr, "galactus-node: exec %s: %v\n", path, err)
		return 126
	}
	go func() {
		for s := range sigs {
			proc.Signal(s)
		}
	}()
	code := 0
	for {
		var ws syscall.WaitStatus
		// -1: also collect orphans that were re-parented to us.
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			code = 1
			break
		}
		if pid != proc.Pid {
			continue
		}
		if ws.Signaled() {
			code = 128 + int(ws.Signal())
		} else {
			code = ws.ExitStatus()
		}
		break
	}
	writeUsage(usageFile)
	return code
}

func writeUsage(file string) {
	u, ok := ownCgroupUsage()
	if !ok {
		return
	}
	b, _ := json.Marshal(u)
	tmp := file + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, file)
	}
}

// ownCgroupUsage reads the accounting of the cgroup this process is in.
func ownCgroupUsage() (usageRecord, bool) {
	var u usageRecord
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return u, false
	}
	dir := ""
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, "0::"); ok {
			dir = filepath.Join("/sys/fs/cgroup", strings.TrimSpace(rest))
		}
	}
	if dir == "" {
		return u, false
	}
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		return strings.TrimSpace(string(b))
	}
	peak := read("memory.peak")
	if peak == "" {
		return u, false
	}
	u.MemPeak, _ = strconv.ParseUint(peak, 10, 64)
	for _, line := range strings.Split(read("cpu.stat"), "\n") {
		if v, ok := strings.CutPrefix(line, "usage_usec "); ok {
			usec, _ := strconv.ParseUint(v, 10, 64)
			u.CPUSeconds = float64(usec) / 1e6
		}
	}
	for _, line := range strings.Split(read("memory.events"), "\n") {
		if v, ok := strings.CutPrefix(line, "oom_kill "); ok {
			u.OOMKills, _ = strconv.ParseUint(v, 10, 64)
		}
	}
	return u, true
}
