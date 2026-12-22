package runner

// Written from the lsof and ps manual pages; not run on a real Mac.

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// jobListens asks lsof which processes listen on the port. lsof ships with
// macOS; without it the question cannot be answered and the caller refuses.
func jobListens(pids []int, port int) (bool, error) {
	lsof, err := exec.LookPath("lsof")
	if err != nil {
		if _, err2 := exec.LookPath("/usr/sbin/lsof"); err2 != nil {
			return false, errors.New("lsof not found")
		}
		lsof = "/usr/sbin/lsof"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// -F p prints one "p<pid>" line per process; lsof exits 1 when nothing
	// matches, which is an answer, not a failure.
	out, _ := exec.CommandContext(ctx, lsof, "-nP", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-F", "p").Output()
	if ctx.Err() != nil {
		return false, errors.New("lsof timed out")
	}
	mine := map[int]bool{}
	for _, p := range pids {
		mine[p] = true
	}
	for _, line := range strings.Split(string(out), "\n") {
		if rest, ok := strings.CutPrefix(line, "p"); ok {
			if pid, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil && mine[pid] {
				return true, nil
			}
		}
	}
	return false, nil
}

func groupPids(leader int) []int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/ps", "-A", "-o", "pid=,ppid=,pgid=,sess=").Output()
	if err != nil {
		return nil
	}
	var rows []procRow
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		var r procRow
		r.pid, _ = strconv.Atoi(f[0])
		r.ppid, _ = strconv.Atoi(f[1])
		r.pgid, _ = strconv.Atoi(f[2])
		if len(f) > 3 {
			r.sid, _ = strconv.Atoi(f[3])
		}
		rows = append(rows, r)
	}
	return treeOf(leader, rows)
}
