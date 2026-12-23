//go:build !linux

package probe

import (
	"os"
	"runtime"

	"github.com/megakuul/galactus/internal/proto"
)

// Machine says what this machine is, on Linux with processor and memory.
func Machine() proto.Capabilities {
	c := proto.Capabilities{OS: runtime.GOOS, Arch: runtime.GOARCH}
	c.Hostname, _ = os.Hostname()
	return c
}

// Swap returns how much of the swap space is in use; only known on Linux.
func Swap() uint64 { return 0 }
