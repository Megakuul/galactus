package runner

import "github.com/megakuul/galactus/internal/proto"

// alloc is what one job may use.
type alloc struct {
	cores float64
	mem   uint64
}

const (
	minCores = 0.05
	minMem   = 32 << 20
)

// budget resolves the node limits: where the control plane has set nothing
// the helper grants half the threads and half the memory (proto.Limits).
func budget(l proto.Limits, threads int, totalMem uint64) alloc {
	b := alloc{cores: l.Cores, mem: l.MemoryBytes}
	if b.cores <= 0 {
		b.cores = float64(threads) / 2
	}
	if b.cores > float64(threads) {
		b.cores = float64(threads)
	}
	if b.cores < minCores {
		b.cores = minCores
	}
	if b.mem == 0 {
		b.mem = totalMem / 2
	}
	if totalMem > 0 && b.mem > totalMem {
		b.mem = totalMem
	}
	if b.mem < minMem {
		b.mem = minMem
	}
	return b
}

// share divides total among jobs. req[i] > 0 is an explicit request, 0 means
// "whatever is free".
//
// Requests are honoured first. Jobs without a request split what the
// requests leave, and are guaranteed a quarter of an equal share each so
// that one greedy request cannot starve them; requests are scaled down
// proportionally only when they do not fit beside that guarantee.
func share(total float64, req []float64) []float64 {
	n := len(req)
	out := make([]float64, n)
	if n == 0 {
		return out
	}
	var sumReq float64
	free := 0
	for _, r := range req {
		if r > 0 {
			sumReq += r
		} else {
			free++
		}
	}
	reserve := total / float64(n) / 4 * float64(free)
	scale := 1.0
	if avail := total - reserve; sumReq > avail {
		scale = avail / sumReq
	}
	var used float64
	for i, r := range req {
		if r > 0 {
			out[i] = r * scale
			used += out[i]
		}
	}
	if free > 0 {
		each := (total - used) / float64(free)
		for i, r := range req {
			if r <= 0 {
				out[i] = each
			}
		}
	}
	return out
}

// allocate applies share to cores and memory and enforces the minimums below
// which a job cannot make progress at all.
func allocate(b alloc, reqs []alloc) []alloc {
	cr := make([]float64, len(reqs))
	mr := make([]float64, len(reqs))
	for i, r := range reqs {
		cr[i], mr[i] = r.cores, float64(r.mem)
	}
	cs, ms := share(b.cores, cr), share(float64(b.mem), mr)
	out := make([]alloc, len(reqs))
	for i := range reqs {
		out[i] = alloc{cores: cs[i], mem: uint64(ms[i])}
		if out[i].cores < minCores {
			out[i].cores = minCores
		}
		if out[i].mem < minMem {
			out[i].mem = minMem
		}
	}
	return out
}
