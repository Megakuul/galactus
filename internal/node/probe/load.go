package probe

import (
	"context"
	"runtime"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// Sampler produces proto.Load. CPU usage is the average since the previous
// Sample call, so the first call reports zero.
type Sampler struct {
	mu                  sync.Mutex
	prevBusy, prevTotal uint64
	have                bool
	// fdinfo holds the previous DRM client counters of the GPUs whose
	// utilisation is derived from them (Linux).
	fdinfo fdinfoSampler
}

func NewSampler() *Sampler { return &Sampler{} }

// Sample fills the machine-wide part of the load report. The job fields
// (JobCores, JobMemoryBytes, RunningJobs) belong to the runner.
func (s *Sampler) Sample(ctx context.Context) proto.Load {
	l := proto.Load{Time: time.Now().UTC()}
	s.mu.Lock()
	defer s.mu.Unlock()
	platformLoad(ctx, s, &l)
	if l.CPUPercent < 0 {
		l.CPUPercent = 0
	}
	if l.CPUPercent > 100 {
		l.CPUPercent = 100
	}
	return l
}

// cpuDelta turns cumulative busy and total CPU time into a percentage since
// the previous call.
func (s *Sampler) cpuDelta(busy, total uint64) float64 {
	pb, pt, have := s.prevBusy, s.prevTotal, s.have
	s.prevBusy, s.prevTotal, s.have = busy, total, true
	if !have || total <= pt || busy < pb {
		return 0
	}
	return 100 * float64(busy-pb) / float64(total-pt)
}

func runtimeThreads() int { return runtime.NumCPU() }
