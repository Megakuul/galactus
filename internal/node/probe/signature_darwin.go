package probe

import "os"

// Written from Apple's documentation like the rest of the macOS probe; it
// has not run on a real Mac.
//
// A Mac's hardware is fixed and its drivers come with the OS, so beyond the
// tools on PATH only two things change the report: an OS update, and the
// developer tools, without which git, clang and make are stubs that Collect
// leaves out. Both are read without starting a program. Battery state and
// the Aqua session need pmset and launchctl and are not covered.
func platformSignature(h hostFS, add func(key string, values ...string)) {
	add("os", sysctlStr("kern.osproductversion"), sysctlStr("kern.osversion"))
	for _, p := range []string{"/Library/Developer/CommandLineTools/usr/bin", "/Applications/Xcode.app/Contents/Developer"} {
		_, err := os.Stat(p)
		present := "0"
		if err == nil {
			present = "1"
		}
		add("devtools:"+p, present)
	}
}
