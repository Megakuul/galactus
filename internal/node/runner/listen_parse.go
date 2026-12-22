package runner

import (
	"strconv"
	"strings"
)

// netstatListeners returns the PIDs that `netstat -ano` shows listening on
// the TCP port. Lines look like
//
//	TCP    127.0.0.1:8080    0.0.0.0:0    LISTENING    1234
//	TCP    [::]:8080         [::]:0       LISTENING    1234
//
// It is kept apart from the Windows code so that it is tested everywhere.
func netstatListeners(out string, port int) []int {
	var pids []int
	suffix := ":" + strconv.Itoa(port)
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 5 || f[0] != "TCP" || f[3] != "LISTENING" || !strings.HasSuffix(f[1], suffix) {
			continue
		}
		if pid, err := strconv.Atoi(f[4]); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}
