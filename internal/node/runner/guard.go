package runner

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// The guard keeps the machine alive when its memory runs out all the same:
// the limits hold each job, but not the programs of the machine's user, nor
// nix builds, which run in the nix daemon. Between the reserve
// (proto.Reserve) and half of it the scheduler only sends no new jobs. Below
// half of it for guardPatience, or below a quarter at once, the guard ends
// the job that holds the most memory. Nothing milder frees any: a frozen or
// squeezed job keeps what it has.
const guardPatience = 3 * time.Second

// AvailableMemory is what programs can still get without swapping; false
// where the system does not tell.
func (r *Runner) AvailableMemory() (uint64, bool) { return r.cfg.FreeMemory() }

// DiskLow reports whether the disk with the workspaces is too full for
// another job.
func (r *Runner) DiskLow() bool {
	free, total, ok := diskSpace(r.cfg.WorkRoot)
	return ok && free < proto.DiskReserve(total)/2
}

// DiskMissing is how much has to be freed on the disk that holds root until
// its reserve is free again.
func DiskMissing(root string) uint64 {
	free, total, ok := diskSpace(root)
	if keep := proto.DiskReserve(total); ok && free < keep {
		return keep - free
	}
	return 0
}

// guard is the state between two looks at the memory. Only the sampler
// uses it.
type guard struct {
	lowSince time.Time
	ending   *job // told to end, its memory is not back yet
}

func (g *guard) check(r *Runner, now time.Time) {
	if g.ending != nil {
		select {
		case <-g.ending.done:
			g.ending, g.lowSince = nil, time.Time{}
		default:
			return
		}
	}
	avail, ok := r.AvailableMemory()
	_, keep := proto.Reserve(r.cfg.Threads, r.cfg.MemoryBytes)
	if !ok || avail >= keep/2 {
		g.lowSince = time.Time{}
		return
	}
	if g.lowSince.IsZero() {
		g.lowSince = now
	}
	if avail >= keep/4 && now.Sub(g.lowSince) < guardPatience {
		return
	}
	j, held := heaviest(r.runningJobs(), keep/8)
	if j == nil {
		return // not the jobs' doing: ending one would not help
	}
	r.cfg.Logf("job %s: ended, it holds %s and the machine has only %s left", j.spec.JobID, human(held), human(avail))
	j.note(fmt.Sprintf("ended to keep the machine running: only %s of its memory was left and this job held %s", human(avail), human(held)))
	j.mu.Lock()
	ctl := j.ctl
	j.held = held
	j.mu.Unlock()
	j.stop(stopped{ReasonLowMemory})
	if ctl != nil {
		ctl.signal(true) // no grace: the machine may not last that long
	}
	g.ending = j
}

// heaviest picks the job whose end helps most: the one holding the most
// memory, if that is at least least. Jobs that run again by themselves go
// before detached ones, which do not. If no job holds enough it is the last one
// that has nix build something, because the daemon stops a build when the one
// who asked for it is gone.
func heaviest(jobs []*job, least uint64) (*job, uint64) {
	var best, builder *job
	var most uint64
	var builderSince time.Time
	for _, j := range jobs {
		j.mu.Lock()
		ctl, held, phase, since := j.ctl, j.last.memCurrent, j.phase, j.since
		j.mu.Unlock()
		if h, ok := ctl.(interface{ held() (uint64, bool) }); ok {
			if n, ok := h.held(); ok {
				held = n
			}
		}
		if held >= least && (best == nil || (best.spec.Detach && !j.spec.Detach) || (best.spec.Detach == j.spec.Detach && held > most)) {
			best, most = j, held
		}
		builds := phase == proto.PhasePreparing || filepath.Base(j.spec.Argv[0]) == "nix"
		if builds && (builder == nil || since.After(builderSince)) {
			builder, builderSince = j, since
		}
	}
	if best == nil && builder != nil {
		builder.mu.Lock()
		defer builder.mu.Unlock()
		return builder, builder.last.memCurrent
	}
	return best, most
}
