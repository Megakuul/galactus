package runner

import (
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

func guarded(t *testing.T, free *uint64) *Runner {
	t.Helper()
	// Reserve: 2 GiB. Jobs count from an eighth of it, 256 MiB.
	return &Runner{jobs: map[string]*job{}, cfg: Config{Threads: 16, MemoryBytes: 20 << 30, Logf: t.Logf,
		FreeMemory: func() (uint64, bool) { return *free, true }}}
}

type nullSink struct{}

func (nullSink) JobState(string, proto.JobStateUpdate) {}
func (nullSink) JobOutput(string, proto.JobOutput)     {}
func (nullSink) JobExit(string, proto.JobExit)         {}

func (r *Runner) addHolding(id string, held uint64, mut func(*job)) *job {
	j := &job{spec: proto.JobSpec{JobID: id, Argv: []string{"make"}}, sink: nullSink{}, running: true, done: make(chan struct{}), phase: proto.PhaseRunning}
	j.stop = func(error) {} // the guard notes what the job held before
	j.last.memCurrent = held
	if mut != nil {
		mut(j)
	}
	r.jobs[id] = j
	return j
}

func TestGuard(t *testing.T) {
	const mib, gib = 1 << 20, 1 << 30
	now := time.Now()
	free := uint64(3 * gib)
	r := guarded(t, &free)
	small, big := r.addHolding("small", 400*mib, nil), r.addHolding("big", 2*gib, nil)
	server := r.addHolding("server", 6*gib, func(j *job) { j.spec.Detach = true })
	ended := func(j *job) bool { return j.held > 0 }

	var g guard
	g.check(r, now)
	free = 1500 * mib // under the reserve: only no new jobs
	g.check(r, now)
	g.check(r, now.Add(time.Minute))
	if ended(small) || ended(big) || ended(server) {
		t.Fatal("ended a job although the machine still has room")
	}
	free = 900 * mib
	g.check(r, now)
	g.check(r, now.Add(time.Second))
	free = 3 * gib // a short dip
	g.check(r, now.Add(2*time.Second))
	free = 900 * mib
	g.check(r, now.Add(4*time.Second))
	if ended(big) {
		t.Fatal("ended a job for a short dip")
	}
	g.check(r, now.Add(7*time.Second))
	if !ended(big) || ended(small) || ended(server) {
		t.Fatal("must end the biggest job that runs again by itself")
	}
	if big.held != 2*gib {
		t.Fatalf("held %d", big.held)
	}
	// One at a time: its memory is not back yet.
	free = 100 * mib
	g.check(r, now.Add(20*time.Second))
	if ended(small) || ended(server) {
		t.Fatal("ended a second job before the first was gone")
	}
	close(big.done)
	delete(r.jobs, "big")
	g.check(r, now.Add(21*time.Second)) // nearly nothing left: at once
	if !ended(small) {
		t.Fatal("did not act at once")
	}
}

func TestGuardLeavesBystanders(t *testing.T) {
	const mib = 1 << 20
	free := uint64(10 * mib)
	r := guarded(t, &free)
	r.addHolding("a", 50*mib, nil)
	if j, _ := heaviest(r.runningJobs(), 256*mib); j != nil {
		t.Fatal("a job that holds next to nothing must stay")
	}
	b := r.addHolding("b", 50*mib, func(j *job) { j.spec.Argv = []string{"nix", "build"} })
	if j, _ := heaviest(r.runningJobs(), 256*mib); j != b {
		t.Fatal("what the nix daemon builds for a job must count as the job's")
	}
}
