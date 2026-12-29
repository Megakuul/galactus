//go:build linux

package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// clockTicks is USER_HZ, which is 100 on every architecture Linux has here.
const clockTicks = 100

type procInfo struct {
	pid, ppid, pgid int
	start           uint64
	cpu             uint64 // ticks, with those of children that have ended
}

// Processes is one look at /proc, to be asked about several Processes.
type Processes struct {
	byPID map[int]procInfo
	kids  map[int][]int
}

// Look reads the process table.
func Look() (*Processes, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	l := &Processes{byPID: map[int]procInfo{}, kids: map[int][]int{}}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if p, ok := readProc(pid); ok {
			l.byPID[pid] = p
			l.kids[p.ppid] = append(l.kids[p.ppid], pid)
		}
	}
	return l, nil
}

func readProc(pid int) (procInfo, bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return procInfo{}, false
	}
	// "pid (comm) state ppid pgrp ..."; comm may contain spaces and parens.
	f := bytes.Fields(b[bytes.LastIndexByte(b, ')')+1:])
	if len(f) < 20 {
		return procInfo{}, false
	}
	n := func(i int) uint64 {
		v, _ := strconv.ParseUint(string(f[i]), 10, 64)
		return v
	}
	return procInfo{pid: pid, ppid: int(n(1)), pgid: int(n(2)), cpu: n(11) + n(12) + n(13) + n(14), start: n(19)}, true
}

// tree is pid and everything below it.
func (l *Processes) tree(pid int) []int {
	out := []int{pid}
	for i := 0; i < len(out); i++ {
		out = append(out, l.kids[out[i]]...)
	}
	return out
}

func privateMemory(pid int) uint64 {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	var kib uint64
	for line := range strings.Lines(string(b)) {
		if k, v, ok := strings.Cut(line, ":"); ok && (k == "RssAnon" || k == "VmSwap") {
			n, _ := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(v), " kB"), 10, 64)
			kib += n
		}
	}
	return kib << 10
}

// written is what a process and its children that have ended wrote.
func written(pid int) (n uint64) {
	b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/io", pid))
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "write_bytes: "); ok {
			n, _ = strconv.ParseUint(strings.TrimSpace(v), 10, 64)
		}
	}
	return n
}

// Usage says what the process and everything it started take.
func (p *Process) Usage(l *Processes) Usage {
	var u Usage
	select {
	case <-p.done:
		return u
	default:
	}
	root := p.cmd.Process.Pid
	mem := map[int]uint64{}
	for _, pid := range l.tree(root) {
		mem[pid] = privateMemory(pid)
		u.MemoryBytes += mem[pid]
		u.WrittenBytes += written(pid)
	}
	program, above := root, []int{root}
	if p.wrapped {
		// bwrap, its init in the namespace, the program. What outlives its
		// parent in there becomes a child of the init.
		for range 2 {
			kids := l.kids[program]
			if len(kids) == 0 {
				return u // still setting up
			}
			first := kids[0]
			for _, k := range kids {
				if l.byPID[k].start < l.byPID[first].start || l.byPID[k].start == l.byPID[first].start && k < first {
					first = k
				}
			}
			program = first
			above = append(above, first)
		}
	}
	own := l.byPID[program].pgid
	var walk func(pid int)
	walk = func(pid int) {
		for _, k := range l.kids[pid] {
			switch {
			case k == program || containsInt(above, k):
			case l.byPID[k].pgid == own:
				walk(k)
			default:
				u.Commands = append(u.Commands, l.command(k, mem))
			}
		}
	}
	walk(program)
	if p.wrapped {
		walk(above[1])
	}
	return u
}

func containsInt(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func (l *Processes) command(pid int, mem map[int]uint64) Command {
	c := Command{Key: fmt.Sprintf("%d/%d", pid, l.byPID[pid].start)}
	var ticks uint64
	for _, t := range l.tree(pid) {
		p := l.byPID[t]
		ticks += p.cpu
		c.MemoryBytes += mem[t]
		c.pids = append(c.pids, pidStart{t, p.start})
		if c.Name == "" {
			c.Name = commandName(t)
		}
	}
	if c.Name == "" {
		c.Name = "a shell command"
	}
	c.CPU = time.Duration(ticks) * time.Second / clockTicks
	return c
}

// subcommands are the tools whose first argument says what they do.
var subcommands = map[string]bool{"go": true, "cargo": true, "nix": true, "npm": true, "pnpm": true, "yarn": true, "bun": true,
	"gradle": true, "mvn": true, "dotnet": true, "just": true, "make": true, "docker": true, "podman": true, "git": true, "deno": true, "zig": true}

// wrappers only start something else.
var wrappers = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "env": true, "timeout": true, "time": true, "nice": true, "nohup": true, "setsid": true, "xargs": true}

// commandName names a process, "" for one that only started another.
func commandName(pid int) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return ""
	}
	argv := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
	name := plain(filepath.Base(argv[0]))
	if name == "" || wrappers[name] {
		return ""
	}
	if subcommands[name] {
		for _, a := range argv[1:] {
			if strings.HasPrefix(a, "-") {
				continue
			}
			if a = plain(a); a != "" {
				name += " " + a
			}
			break
		}
	}
	return name
}

// plain keeps what looks like the name of a program or subcommand.
func plain(s string) string {
	s = strings.TrimPrefix(s, "-") // a login shell
	if len(s) > 32 {
		return ""
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.:+", r)) {
			return ""
		}
	}
	return s
}

// Stop ends a command of the process with everything it started, after
// writing why to its standard error, where whoever ran it reads it.
func (p *Process) Stop(c Command, why string) error {
	if len(c.pids) == 0 {
		return errors.New("sandbox: nothing to stop")
	}
	tell(c.pids[0], why)
	alive := func(sig syscall.Signal) (n int) {
		for _, t := range c.pids {
			// The number may belong to another process by now.
			if now, ok := readProc(t.pid); ok && now.start == t.start && syscall.Kill(t.pid, sig) == nil {
				n++
			}
		}
		return n
	}
	if alive(syscall.SIGTERM) == 0 {
		return ErrNotRunning
	}
	go func() {
		time.Sleep(3 * time.Second)
		alive(syscall.SIGKILL)
	}()
	return nil
}

// tell appends a line to what the process has as its standard error. It
// cannot block: not on a pipe nobody reads, nor on opening a named one.
func tell(t pidStart, line string) {
	if now, ok := readProc(t.pid); !ok || now.start != t.start {
		return
	}
	fd, err := syscall.Open(fmt.Sprintf("/proc/%d/fd/2", t.pid), syscall.O_WRONLY|syscall.O_APPEND|syscall.O_NONBLOCK|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return
	}
	defer syscall.Close(fd)
	_, _ = syscall.Write(fd, []byte("\n"+line+"\n"))
}
