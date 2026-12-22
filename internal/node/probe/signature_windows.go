package probe

import (
	"strconv"

	"golang.org/x/sys/windows"
)

// Written from Microsoft's documentation like the rest of the Windows
// probe; it has not run on Windows.
//
// Beyond the tools on PATH this covers what two system calls tell: whether
// there is a battery, and the session, which decides if a desktop is
// reachable. Graphics adapters and their drivers are only known to the
// PowerShell inventory that Collect runs, which is far too slow for a
// signature; a driver update therefore shows up at the next full probe.
func platformSignature(h hostFS, add func(key string, values ...string)) {
	has, _ := powerStatus()
	add("battery", strconv.FormatBool(has))
	var session uint32
	if windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session) == nil {
		add("session", strconv.FormatUint(uint64(session), 10))
	}
}
