package core

import "github.com/megakuul/galactus/internal/proto"

// Granted is what jobs may use of the node. The helper resolves the limits the
// same way (see proto.Limits), so the control plane and the node agree.
func (n Node) Granted() (cores float64, mem uint64) {
	return n.Limits.Granted(n.Capabilities.CPU.Threads, n.Capabilities.MemoryBytes)
}

// SpareMemory is what the machine has available beyond the reserve it keeps
// for itself, by its last report. False if it reports nothing.
func (n Node) SpareMemory() (uint64, bool) {
	_, keep := proto.Reserve(n.Capabilities.CPU.Threads, n.Capabilities.MemoryBytes)
	avail := n.Load.MemoryAvailableBytes
	return avail - min(avail, keep), avail > 0
}

// Short is what the machine has too little of right now for one more job that
// reserves mem, whoever uses it up: "memory", "disk space" or "".
func (n Node) Short(mem uint64) string {
	if n.Load.DiskLow {
		return "disk space"
	}
	if spare, ok := n.SpareMemory(); ok && (spare == 0 || spare < mem) {
		return "memory"
	}
	return ""
}

// Idle is how much of the grant neither jobs nor the other programs on the
// machine use, by the node's last report.
func (n Node) Idle() (cores float64, mem uint64) {
	cores, mem = n.Granted()
	free := func(of, used uint64) uint64 { return of - min(of, used) }
	left := free(n.Capabilities.MemoryBytes, n.Load.MemoryUsedBytes)
	if spare, ok := n.SpareMemory(); ok {
		left = spare
	}
	return n.Load.FreeThreads(n.Capabilities.CPU, cores), min(free(mem, n.Load.JobMemoryBytes), left)
}
