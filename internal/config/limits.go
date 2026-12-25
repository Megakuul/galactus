package config

import (
	"os"
	"strconv"
	"strings"
)

const gib = 1 << 30

// defaultLimits keep one session from taking the whole server. Sessions
// together may exceed the machine, since they rarely need much at once.
//
// CPU: an eighth of the threads stays for galactusd, a quarter of one at
// least and one at most. Memory: half of the machine. An agent with a small
// build can need 2 GiB, so a small server gives that much, up to three
// quarters of what it has. Memory that is not known (0) is not limited.
func defaultLimits(threads int, memory uint64) (cores float64, memoryMax uint64) {
	n := float64(max(threads, 1))
	cores = n - min(max(n/8, 0.25), 1)
	return cores, max(memory/2, min(2*gib, memory/4*3))
}

// machineMemory reads the size of the memory from /proc/meminfo, 0 if it
// cannot.
func machineMemory(meminfo string) uint64 {
	b, err := os.ReadFile(meminfo)
	if err != nil {
		return 0
	}
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			kib, _ := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(v), " kB"), 10, 64)
			return kib << 10
		}
	}
	return 0
}
