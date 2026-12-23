package probe

import (
	"os"
	"runtime"

	"github.com/megakuul/galactus/internal/proto"
)

// Machine says what this machine is: names, processor and memory. Unlike
// Collect it starts no programs and leaves everything else out.
func Machine() proto.Capabilities {
	c := proto.Capabilities{OS: runtime.GOOS, Arch: runtime.GOARCH, OSVersion: linuxOSVersion(), Kernel: readTrim("/proc/sys/kernel/osrelease")}
	c.Hostname, _ = os.Hostname()
	linuxCPU(&c)
	mi := meminfo()
	c.MemoryBytes, c.SwapBytes = mi["MemTotal"], mi["SwapTotal"]
	return c
}

// Swap returns how much of the swap space is in use.
func Swap() (used uint64) {
	mi := meminfo()
	return mi["SwapTotal"] - min(mi["SwapFree"], mi["SwapTotal"])
}
