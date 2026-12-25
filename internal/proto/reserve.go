package proto

// Reserve is what a node always keeps for its own system, whatever the user
// grants: a sixteenth of the threads, at least one, and a tenth of the memory,
// between 1 and 4 GiB. A small machine keeps no more than a quarter of either.
// Without it a grant of the whole machine lets jobs starve the system that
// runs them. The console has the same rule in lib/reserve.js.
func Reserve(threads int, memory uint64) (cores float64, mem uint64) {
	const gib = 1 << 30
	t := float64(threads)
	return min(max(t/16, 1), t/4), min(max(memory/10, gib), 4*gib, memory/4)
}

// Usable is the most jobs can be granted on a machine: all but Reserve.
func Usable(threads int, memory uint64) (cores float64, mem uint64) {
	cores, mem = Reserve(threads, memory)
	return float64(threads) - cores, memory - mem
}

// Granted resolves the limits on a machine of this size: half of it where
// nothing is set, and never more than Usable. A size of zero is unknown and
// caps nothing.
func (l Limits) Granted(threads int, memory uint64) (cores float64, mem uint64) {
	cores, mem = l.Cores, l.MemoryBytes
	mostCores, mostMem := Usable(threads, memory)
	if cores <= 0 {
		cores = float64(threads) / 2
	} else if threads > 0 {
		cores = min(cores, mostCores)
	}
	if mem == 0 {
		mem = memory / 2
	} else if memory > 0 {
		mem = min(mem, mostMem)
	}
	return cores, mem
}

// DiskReserve is how much of the disk that holds the workspaces stays free:
// a twentieth, at most 10 GiB. Below it the helper removes dev environments and
// workspaces nobody uses; below half of it the node gets no new jobs (Load.DiskLow).
func DiskReserve(total uint64) uint64 { return min(total/20, 10<<30) }
