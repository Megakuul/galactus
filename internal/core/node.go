package core

// Granted is what jobs may use of the node. Unset limits fall back to the
// helper's own default of half the threads and half the memory (see
// proto.Limits), so the control plane and the node agree.
func (n Node) Granted() (cores float64, mem uint64) {
	cores, mem = n.Limits.Cores, n.Limits.MemoryBytes
	if cores == 0 {
		cores = float64(n.Capabilities.CPU.Threads) / 2
	}
	if mem == 0 {
		mem = n.Capabilities.MemoryBytes / 2
	}
	return cores, mem
}

// Idle is how much of that neither jobs nor the other programs on the machine
// use, by the node's last report.
func (n Node) Idle() (cores float64, mem uint64) {
	cores, mem = n.Granted()
	free := func(of, used uint64) uint64 { return of - min(of, used) }
	return n.Load.FreeThreads(n.Capabilities.CPU, cores),
		min(free(mem, n.Load.JobMemoryBytes), free(n.Capabilities.MemoryBytes, n.Load.MemoryUsedBytes))
}
