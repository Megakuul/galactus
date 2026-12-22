package runner

import (
	"os"
	"strconv"
	"strings"
)

// listenInodes returns the socket inodes of the TCP sockets listening on
// port in this network namespace, from /proc/net/tcp and tcp6.
func listenInodes(port int) (map[string]bool, error) {
	out := map[string]bool{}
	var firstErr error
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, err := os.ReadFile(f)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		parseProcNetTCP(string(b), port, out)
		firstErr = nil
	}
	return out, firstErr
}

// parseProcNetTCP collects the inodes of listening sockets on port. Lines
// look like
//
//	0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000  0 123456 ...
//
// with the local port in hex, state 0A for LISTEN and the inode tenth.
func parseProcNetTCP(s string, port int, out map[string]bool) {
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 10 || f[3] != "0A" {
			continue
		}
		i := strings.LastIndexByte(f[1], ':')
		if i < 0 {
			continue
		}
		if p, err := strconv.ParseUint(f[1][i+1:], 16, 16); err != nil || int(p) != port {
			continue
		}
		if f[9] != "0" {
			out[f[9]] = true
		}
	}
}

// jobListens reports whether one of the processes holds a socket listening
// on port: the socket's inode must appear among the process's descriptors.
func jobListens(pids []int, port int) (bool, error) {
	inodes, err := listenInodes(port)
	if err != nil {
		return false, err
	}
	if len(inodes) == 0 {
		return false, nil
	}
	for _, pid := range pids {
		dir := "/proc/" + strconv.Itoa(pid) + "/fd"
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			link, err := os.Readlink(dir + "/" + e.Name())
			if err != nil {
				continue
			}
			if ino, ok := strings.CutPrefix(link, "socket:["); ok && inodes[strings.TrimSuffix(ino, "]")] {
				return true, nil
			}
		}
	}
	return false, nil
}

// groupPids lists the processes of the job led by pid, from /proc.
func groupPids(leader int) []int {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var rows []procRow
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		i := strings.LastIndexByte(string(b), ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(string(b[i+1:]))
		if len(f) < 4 {
			continue
		}
		r := procRow{pid: pid}
		r.ppid, _ = strconv.Atoi(f[1])
		r.pgid, _ = strconv.Atoi(f[2])
		r.sid, _ = strconv.Atoi(f[3])
		rows = append(rows, r)
	}
	return treeOf(leader, rows)
}
