package nodes

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func lastSeq(h core.JobHandle) uint64 {
	j := h.(*job)
	j.omu.Lock()
	defer j.omu.Unlock()
	return j.lastSeq
}

// The connection drops in the middle of a job and the helper comes back with
// the job still running: the job is re-attached, its output continues in
// order, and what the helper sends twice is dropped.
func TestReattachAfterReconnect(t *testing.T) {
	r := newRig(t, func(s *Service) { s.ReconnectGrace = 30 * time.Second })
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	id := n.expectStart().JobID
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	n.out(id, 1, "a")
	n.out(id, 2, "b")
	n.out(id, 3, "c")
	eventually(t, func() bool { return lastSeq(h) == 3 })
	follow, err := r.svc.Output(context.Background(), id, true)
	if err != nil {
		t.Fatal(err)
	}

	n.drop()
	if j := h.Job(); j.State != core.JobRunning || j.Exit != nil {
		t.Fatalf("job while the node is away: %+v", j)
	}

	back := n.reconnect(id)
	// The helper cannot know what arrived, so it resends from its buffer.
	back.out(id, 2, "b")
	back.out(id, 3, "c")
	back.out(id, 4, "d")
	back.out(id, 4, "d")
	back.out(id, 5, "e")
	eventually(t, func() bool { return lastSeq(h) == 5 })
	if j := h.Job(); j.State != core.JobRunning {
		t.Fatalf("job after re-attach: %+v", j)
	}

	// The job is reachable again, on the new connection.
	if err := h.Stdin([]byte("in"), false); err != nil {
		t.Fatalf("Stdin after re-attach: %v", err)
	}
	if env := back.expect(proto.MsgJobStdin); env.ID != id {
		t.Fatalf("stdin for %q", env.ID)
	}
	back.out(id, 6, "f")
	back.send(proto.MsgJobExit, id, proto.JobExit{ExitCode: 0})
	if exit := waitExit(t, h); exit.ExitCode != 0 || exit.Reason != "" || exit.Error != "" {
		t.Fatalf("exit %+v", exit)
	}
	// Nothing else was sent to the helper: in particular no cancel.
	back.noMessage(50 * time.Millisecond)

	want := "state:running|stdout:a|stdout:b|stdout:c|notice:node lost, waiting for it to reconnect|" +
		"notice:node reconnected, the job continues|stdout:d|stdout:e|stdout:f|exit:0"
	if got := strings.Join(collect(t, h.Output()), "|"); got != want {
		t.Fatalf("handle\n got %s\nwant %s", got, want)
	}
	if got := strings.Join(collect(t, follow), "|"); got != want {
		t.Fatalf("follower\n got %s\nwant %s", got, want)
	}
	stored, err := r.svc.Output(context.Background(), id, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(collect(t, stored), "|"); got != want {
		t.Fatalf("stored output\n got %s\nwant %s", got, want)
	}
	if j := h.Job(); j.State != core.JobDone {
		t.Fatalf("final job %+v", j)
	}
	for _, st := range r.bus.jobStates(id) {
		if st == core.JobFailed {
			t.Fatal("a re-attached job was published as failed")
		}
	}
}

// proto does not say that the helper repeats the phase of a re-attached job;
// a job it lists as still running is taken to be running.
func TestReattachedJobIsRunning(t *testing.T) {
	r := newRig(t, func(s *Service) { s.ReconnectGrace = 30 * time.Second })
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	id := n.expectStart().JobID
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseSyncing})
	eventually(t, func() bool { return h.Job().State == core.JobSyncing })
	n.drop()
	if st := h.Job().State; st != core.JobSyncing {
		t.Fatalf("state while away: %q", st)
	}
	back := n.reconnect(id)
	if st := h.Job().State; st != core.JobRunning {
		t.Fatalf("state after re-attach: %q, want running", st)
	}
	// The store is written behind the hub, never by the connection handler.
	eventually(t, func() bool { return r.store.job(id).State == core.JobRunning })
	// What the helper says afterwards still counts.
	back.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhasePreparing})
	eventually(t, func() bool { return h.Job().State == core.JobPreparing })
	back.send(proto.MsgJobExit, id, proto.JobExit{})
	waitExit(t, h)
}

// A job that ended while the node was away is not in the hello's list, but
// its buffered output and its exit follow: that is its end, not "node lost".
func TestReconnectDeliversExitOfEndedJob(t *testing.T) {
	r := newRig(t, func(s *Service) {
		s.ReconnectGrace = 30 * time.Second
		s.ReattachSettle = 5 * time.Second
	})
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	id := n.expectStart().JobID
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	n.out(id, 1, "a")
	eventually(t, func() bool { return lastSeq(h) == 1 })
	n.drop()

	back := n.reconnect() // nothing still running
	back.out(id, 2, "last words")
	back.send(proto.MsgJobExit, id, proto.JobExit{ExitCode: 4})
	if exit := waitExit(t, h); exit.ExitCode != 4 || exit.Reason != "" {
		t.Fatalf("exit %+v, want the job's own", exit)
	}
	if st := h.Job().State; st != core.JobDone {
		t.Fatalf("state %q", st)
	}
	got := strings.Join(collect(t, h.Output()), "|")
	want := "state:running|stdout:a|notice:node lost, waiting for it to reconnect|notice:node reconnected, the job continues|stdout:last words|exit:4"
	if got != want {
		t.Fatalf("messages\n got %s\nwant %s", got, want)
	}
	back.noMessage(50 * time.Millisecond)
}

// The helper was restarted and knows nothing of the job: after a short while
// for its messages to show up, the job is lost.
func TestReconnectWithoutJob(t *testing.T) {
	r := newRig(t, func(s *Service) {
		s.ReconnectGrace = 30 * time.Second
		s.ReattachSettle = 100 * time.Millisecond
	})
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	id := n.expectStart().JobID
	// The helper had the job: it said so. (One it never confirmed would be
	// started again, see TestUnconfirmedJobIsStartedAgain.)
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseSyncing})
	eventually(t, func() bool { return h.Job().State == core.JobSyncing })
	n.drop()
	back := n.reconnect()
	exit := waitExit(t, h)
	if exit.Reason != "node_lost" || !strings.Contains(exit.Error, "reconnected without this job") {
		t.Fatalf("exit %+v", exit)
	}
	if st := h.Job().State; st != core.JobFailed {
		t.Fatalf("state %q", st)
	}
	// The capacity is free again for the next job.
	h2 := r.run(basicReq())
	spec := back.expectStart()
	back.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, h2)
	_ = id
}

// After a restart of galactusd nothing tracks the helper's jobs any more:
// the records are closed at startup and the helper is told to cancel.
func TestRestartCancelsJobsOfReconnectingHelper(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	req := basicReq()
	req.TTY = true // nobody is left at its terminal
	h := r.run(req)
	id := n.expectStart().JobID
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	eventually(t, func() bool { return r.store.job(id).State == core.JobRunning })

	// The process dies without a chance to close its records.
	crashed := r.store.job(id)
	r.svc.Close()
	waitExit(t, h)
	r.store.PutJob(context.Background(), crashed)

	r2 := newRigOn(t, r.store, nil)
	if got := r2.store.job(id); got.State != core.JobFailed || got.Exit == nil || !strings.Contains(got.Exit.Error, "restarted") {
		t.Fatalf("record of the old job after restart: %+v", got)
	}
	if got, err := r2.svc.GetJob(context.Background(), id); err != nil || got.State != core.JobFailed {
		t.Fatalf("GetJob after restart: %+v, %v", got, err)
	}
	n.r = r2
	back := n.reconnect(id, "some-other-old-job")
	var cancelled []string
	for range 2 {
		cancelled = append(cancelled, back.expect(proto.MsgJobCancel).ID)
	}
	if got := strings.Join(cancelled, ","); got != id+",some-other-old-job" {
		t.Fatalf("cancelled %s", got)
	}
	// Still reporting on such a job does not earn a second cancel.
	back.out(id, 9, "zombie")
	back.noMessage(100 * time.Millisecond)
	// The node is usable.
	h2 := r2.run(basicReq())
	spec := back.expectStart()
	back.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, h2)
}

// A cancel issued while the node is away reaches the helper when it is back.
func TestCancelWhileNodeAway(t *testing.T) {
	r := newRig(t, func(s *Service) {
		s.ReconnectGrace = 30 * time.Second
		s.cancelGrace = 30 * time.Second
	})
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	id := n.expectStart().JobID
	n.drop()
	if err := h.Cancel(); err != nil {
		t.Fatalf("Cancel while away: %v", err)
	}
	back := n.reconnect(id)
	if env := back.expect(proto.MsgJobCancel); env.ID != id {
		t.Fatalf("cancel for %q", env.ID)
	}
	back.send(proto.MsgJobExit, id, proto.JobExit{ExitCode: 143, Reason: "cancelled"})
	if exit := waitExit(t, h); exit.Reason != "cancelled" {
		t.Fatalf("exit %+v", exit)
	}
	if st := h.Job().State; st != core.JobCanceled {
		t.Fatalf("state %q", st)
	}
}

func TestOutputGapIsMarked(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	id := n.expectStart().JobID
	n.out(id, 1, "a")
	n.out(id, 4, "d") // the helper's buffer overflowed while it was away
	n.send(proto.MsgJobExit, id, proto.JobExit{})
	got := collect(t, h.Output())
	if len(got) != 4 || got[0] != "stdout:a" || !strings.Contains(got[1], "2 chunks of output from the node are missing") || got[2] != "stdout:d" {
		t.Fatalf("messages %q", got)
	}
}

func TestPhasesNoticesAndExitReasons(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())

	h := r.run(basicReq())
	id := n.expectStart().JobID
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	eventually(t, func() bool { return h.Job().State == core.JobRunning })
	// A notice reaches the handle and leaves the state alone, whatever
	// phase it carries.
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseSyncing, Detail: "memory limit lowered to 2.0 GiB", Notice: true})
	// Held by the node, e.g. because it was paused: queued again.
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseQueued, Detail: "node is paused"})
	eventually(t, func() bool { return h.Job().State == core.JobQueued })
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	n.send(proto.MsgJobExit, id, proto.JobExit{ExitCode: 137, Reason: "oom", PeakMemoryBytes: 1 << 30})
	exit := waitExit(t, h)
	if exit.Reason != "oom" || exit.ExitCode != 137 {
		t.Fatalf("exit %+v", exit)
	}
	want := "state:running|notice:memory limit lowered to 2.0 GiB|state:queued|state:running|exit:oom"
	if got := strings.Join(collect(t, h.Output()), "|"); got != want {
		t.Fatalf("messages\n got %s\nwant %s", got, want)
	}
	var states []core.JobState
	for _, st := range r.bus.jobStates(id) {
		if len(states) == 0 || states[len(states)-1] != st {
			states = append(states, st)
		}
	}
	if got := strings.Join(strs(states), ","); got != "queued,running,queued,running,done" {
		t.Fatalf("published states %s", got)
	}

	for reason, want := range map[string]core.JobState{
		"":             core.JobDone,
		"timeout":      core.JobDone,
		"oom":          core.JobDone,
		"cancelled":    core.JobCanceled,
		"shutdown":     core.JobFailed,
		"start_failed": core.JobFailed,
	} {
		h := r.run(basicReq())
		id := n.expectStart().JobID
		n.send(proto.MsgJobExit, id, proto.JobExit{ExitCode: 1, Reason: reason})
		if exit := waitExit(t, h); exit.Reason != reason {
			t.Fatalf("reason %q came back as %q", reason, exit.Reason)
		}
		if got := h.Job().State; got != want {
			t.Fatalf("exit reason %q: state %q, want %q", reason, got, want)
		}
		if got := r.store.job(id); got.Exit == nil || got.Exit.Reason != reason {
			t.Fatalf("exit reason %q not stored: %+v", reason, got.Exit)
		}
	}
}

func strs[T ~string](in []T) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = string(v)
	}
	return out
}

func TestResize(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())

	req := basicReq()
	req.TTY = true
	h := r.run(req)
	spec := n.expectStart()
	if !spec.TTY || spec.TTYCols != 0 || spec.TTYRows != 0 {
		t.Fatalf("spec %+v: a job starts at the helper's default size", spec)
	}
	// The way other packages reach it.
	rz, ok := h.(interface{ Resize(cols, rows int) error })
	if !ok {
		t.Fatal("handle does not offer Resize")
	}
	if err := rz.Resize(200, 50); err != nil {
		t.Fatal(err)
	}
	env := n.expect(proto.MsgJobResize)
	var size proto.JobResize
	json.Unmarshal(env.Payload, &size)
	if env.ID != spec.JobID || size != (proto.JobResize{Cols: 200, Rows: 50}) {
		t.Fatalf("job.resize %s %+v", env.ID, size)
	}
	if err := rz.Resize(0, 50); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("zero columns: %v", err)
	}
	n.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, h)
	if err := rz.Resize(80, 24); err == nil {
		t.Fatal("Resize on an ended job succeeded")
	}

	plain := r.run(basicReq())
	spec = n.expectStart()
	if err := plain.(interface{ Resize(cols, rows int) error }).Resize(80, 24); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("Resize without a TTY: %v", err)
	}
	n.noMessage(50 * time.Millisecond)
	n.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, plain)
}

func TestCapabilitiesUpdate(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())

	needsKVM := basicReq()
	needsKVM.Needs.KVM = true
	if _, err := r.svc.Run(context.Background(), needsKVM); !errors.Is(err, core.ErrNoCapacity) {
		t.Fatalf("KVM job on a node without KVM: %v", err)
	}

	// A helper from before jobs got /dev/kvm: the machine has it, jobs do not.
	old := testCaps()
	old.KVM = true
	n.send(proto.MsgCapabilities, "", old)
	eventually(t, func() bool {
		_, err := r.svc.Run(context.Background(), needsKVM)
		return errors.Is(err, core.ErrNoCapacity) && strings.Contains(err.Error(), "helper is too old to give jobs KVM")
	})

	caps := testCaps()
	caps.KVM, caps.KVMJobs = true, true
	caps.Notes = []string{"limits are soft: no cgroup delegation"}
	n.send(proto.MsgCapabilities, "", caps)
	eventually(t, func() bool {
		got, _ := r.svc.Get(context.Background(), n.id)
		return got.Capabilities.KVMJobs
	})
	got, _ := r.svc.Get(context.Background(), n.id)
	if len(got.Capabilities.Notes) != 1 || got.Capabilities.Notes[0] != caps.Notes[0] || !got.Online {
		t.Fatalf("node after capabilities: %+v", got)
	}
	eventually(t, func() bool {
		pub := r.bus.nodes(n.id)
		last := pub[len(pub)-1]
		st, _ := r.store.GetNode(context.Background(), n.id)
		return last.Capabilities.KVM && len(last.Capabilities.Notes) == 1 && st.Capabilities.KVM && len(st.Capabilities.Notes) == 1
	})

	// The job fits now; while it waits (node paused) the capability goes
	// away again and the queued job is re-evaluated.
	r.svc.SetLimits(context.Background(), n.id, proto.Limits{Paused: true})
	n.expect(proto.MsgLimits)
	res := r.runAsync(context.Background(), needsKVM)
	eventually(t, func() bool {
		jobs, _ := r.svc.Jobs(context.Background(), "s1")
		return len(jobs) == 1
	})
	n.send(proto.MsgCapabilities, "", testCaps())
	select {
	case out := <-res:
		var nc *core.NoCapacityError
		if !errors.As(out.err, &nc) || !strings.Contains(out.err.Error(), "- laptop: KVM is not usable") {
			t.Fatalf("queued job after the capability went away: %v", out.err)
		}
	case <-time.After(wait):
		t.Fatal("queued job was not re-evaluated")
	}
}

func TestNoCapacityErrorType(t *testing.T) {
	r := newRig(t, nil)
	_, err := r.svc.Run(context.Background(), basicReq())
	var nc *core.NoCapacityError
	if !errors.As(err, &nc) || len(nc.Excluded) != 0 || !errors.Is(err, core.ErrNoCapacity) {
		t.Fatalf("no nodes: %#v", err)
	}
	n := r.enrol("laptop")
	n.connect(testCaps())
	req := basicReq()
	req.Needs = core.JobNeeds{OS: "windows", Cores: 6}
	_, err = r.svc.Run(context.Background(), req)
	if !errors.As(err, &nc) {
		t.Fatalf("got %#v", err)
	}
	if nc.Needs != "os=windows, cores=6" || len(nc.Excluded["laptop"]) != 2 || nc.Excluded["laptop"][0] != "os is linux, job needs windows" {
		t.Fatalf("error fields: %+v", nc)
	}
	want := "no node with the required capabilities is available: job needs os=windows, cores=6\n" +
		"- laptop: os is linux, job needs windows; job needs 6 cores, but only 4 may be used here (default limit of half its threads, the user can raise it; the machine has 8 threads)"
	if err.Error() != want {
		t.Fatalf("text\n got %s\nwant %s", err, want)
	}
	req.Needs = core.JobNeeds{Node: "desktop"}
	_, err = r.svc.Run(context.Background(), req)
	if !errors.As(err, &nc) || !strings.Contains(err.Error(), "job needs node=desktop\n- desktop: there is no node with this name or ID (enrolled nodes: laptop)") {
		t.Fatalf("unknown pinned node: %v", err)
	}
}

func TestRemovePublishesNodeRemoved(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	if err := r.svc.Remove(context.Background(), n.id); err != nil {
		t.Fatal(err)
	}
	if got := r.bus.removed(); len(got) != 1 || got[0] != n.id {
		t.Fatalf("node.removed published: %q", got)
	}
	// Nothing after the removal may bring the node back for listeners.
	n.expectClosed()
	time.Sleep(50 * time.Millisecond)
	r.bus.mu.Lock()
	defer r.bus.mu.Unlock()
	seen := false
	for _, m := range r.bus.msgs {
		if m.Topic == core.TopicNodeRemoved {
			seen = true
			continue
		}
		if node, ok := m.Payload.(core.Node); ok && seen && node.ID == n.id {
			t.Fatalf("node published after its removal: %+v", node)
		}
	}
}

// The helper stops ordinary jobs after its grace period but keeps detached
// ones running for as long as the connection is gone. The control plane
// mirrors that: a detached job is still there when the node returns late.
func TestDetachedJobOutlivesGrace(t *testing.T) {
	r := newRig(t, func(s *Service) { s.ReconnectGrace = 100 * time.Millisecond })
	n := r.enrol("laptop")
	n.connect(testCaps())
	server := basicReq()
	server.Detach = true
	hd := r.run(server)
	detached := n.expectStart().JobID
	ho := r.run(basicReq())
	ordinary := n.expectStart().JobID
	for _, id := range []string{detached, ordinary} {
		n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	}
	eventually(t, func() bool { return hd.Job().State == core.JobRunning && ho.Job().State == core.JobRunning })
	n.out(detached, 1, "listening")
	eventually(t, func() bool { return lastSeq(hd) == 1 })

	n.drop()
	if exit := waitExit(t, ho); exit.Reason != "node_lost" {
		t.Fatalf("ordinary job: %+v", exit)
	}
	time.Sleep(200 * time.Millisecond) // well past the grace period
	if j := hd.Job(); j.State != core.JobRunning || j.Exit != nil {
		t.Fatalf("detached job after the grace period: %+v", j)
	}

	// The helper returns with the detached job only (it stopped the other).
	back := n.reconnect(detached)
	back.out(detached, 2, "request served")
	eventually(t, func() bool { return lastSeq(hd) == 2 })
	back.noMessage(50 * time.Millisecond) // no cancel for it
	if err := r.svc.CancelJob(context.Background(), detached); err != nil {
		t.Fatal(err)
	}
	if env := back.expect(proto.MsgJobCancel); env.ID != detached {
		t.Fatalf("cancel for %q", env.ID)
	}
	back.send(proto.MsgJobExit, detached, proto.JobExit{ExitCode: 143, Reason: "cancelled"})
	waitExit(t, hd)
	want := "state:running|stdout:listening|notice:node lost, waiting for it to reconnect|notice:node reconnected, the job continues|stdout:request served|exit:cancelled"
	if got := strings.Join(collect(t, hd.Output()), "|"); got != want {
		t.Fatalf("detached job\n got %s\nwant %s", got, want)
	}

	// While its node is away a detached job can still be ended by hand.
	h := r.run(server)
	id := back.expectStart().JobID
	back.drop()
	if err := h.Cancel(); err != nil {
		t.Fatal(err)
	}
	if exit := waitExit(t, h); exit.Reason != "cancelled" || h.Job().State != core.JobCanceled {
		t.Fatalf("detached job canceled while its node is away: %+v", exit)
	}
	_ = id
}

// A restart of the control plane: a detached job that runs on a node stays
// open, is re-attached when the node reconnects with it and continues its
// stored output; one that was fed only a part of its input fails.
func TestDetachedJobSurvivesRestart(t *testing.T) {
	store := newMemStore()
	r := newRigOn(t, store, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	req := basicReq()
	req.Detach = true
	h := r.run(req)
	id := n.expectStart().JobID
	plain := r.run(basicReq())
	plainID := n.expectStart().JobID
	for _, j := range []string{id, plainID} {
		n.send(proto.MsgJobState, j, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	}
	if err := plain.Stdin([]byte("the first half"), false); err != nil {
		t.Fatal(err)
	}
	n.expect(proto.MsgJobStdin)
	n.out(id, 1, "a")
	n.out(id, 2, "b")
	eventually(t, func() bool { return lastSeq(h) == 2 && plain.Job().State == core.JobRunning })

	r.svc.Close()
	if rec := store.job(id); rec.State != core.JobRunning || rec.Exit != nil || rec.Detail != detailRestarted {
		t.Fatalf("detached job in the store after Close: %+v", rec)
	}
	if rec := store.job(plainID); rec.State != core.JobFailed || rec.Exit == nil || rec.Exit.Reason != reasonShutdown {
		t.Fatalf("ordinary job in the store after Close: %+v", rec)
	}
	for env := range n.msgs {
		if env.Type == proto.MsgJobCancel {
			t.Fatalf("the helper was told to cancel %s while the control plane shut down", env.ID)
		}
	}

	r2 := newRigOn(t, store, nil)
	if rec, err := r2.svc.GetJob(context.Background(), id); err != nil || rec.State != core.JobRunning || rec.Detail != detailRestarted {
		t.Fatalf("detached job after the restart: %+v, %v", rec, err)
	}
	follow, err := r2.svc.Output(context.Background(), id, true)
	if err != nil {
		t.Fatal(err)
	}
	back := &fakeNode{t: t, r: r2, id: n.id, name: n.name, cert: n.cert, helloJobs: []string{id, plainID}}
	back.connect(testCaps())
	// Only the job nobody tracks any more is canceled.
	if env := back.expect(proto.MsgJobCancel); env.ID != plainID {
		t.Fatalf("cancel for %q, want the ordinary job %q", env.ID, plainID)
	}
	back.out(id, 2, "b") // sent again: the helper cannot know it arrived
	back.out(id, 3, "c")
	eventually(t, func() bool {
		rec, _ := r2.svc.GetJob(context.Background(), id)
		return rec.State == core.JobRunning && rec.Detail == ""
	})
	back.noMessage(50 * time.Millisecond)

	// The user stops it: it ends like any other job.
	if err := r2.svc.CancelJob(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if env := back.expect(proto.MsgJobCancel); env.ID != id {
		t.Fatalf("cancel for %q", env.ID)
	}
	back.send(proto.MsgJobExit, id, proto.JobExit{ExitCode: -1, Reason: reasonCancelled})
	want := "state:running|stdout:a|stdout:b|notice:node reconnected, the job continues|stdout:c|exit:cancelled"
	if got := strings.Join(collect(t, follow), "|"); got != want {
		t.Fatalf("follower across the restart\n got %s\nwant %s", got, want)
	}
	eventually(t, func() bool { return store.job(id).State == core.JobCanceled })
}

// An ordinary job goes on over a restart too, however the control plane went
// down: its output and its exit code are there afterwards, and the command
// learns that nobody will type any more.
func TestJobSurvivesRestart(t *testing.T) {
	for _, crash := range []bool{false, true} {
		store := newMemStore()
		r := newRigOn(t, store, nil)
		n := r.enrol("laptop")
		n.connect(testCaps())
		h := r.run(basicReq())
		id := n.expectStart().JobID
		piped := r.run(basicReq())
		pipedID := n.expectStart().JobID
		if err := piped.Stdin([]byte("all of it"), false); err != nil {
			t.Fatal(err)
		}
		if err := piped.Stdin(nil, true); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			n.expect(proto.MsgJobStdin)
		}
		for _, j := range []string{id, pipedID} {
			n.send(proto.MsgJobState, j, proto.JobStateUpdate{Phase: proto.PhaseRunning})
		}
		n.out(id, 1, "a")
		eventually(t, func() bool { return lastSeq(h) == 1 && store.job(pipedID).State == core.JobRunning })
		before := store.job(id)
		r.svc.Close()
		if crash { // nothing was written on the way down
			before.Detail = ""
			store.PutJob(context.Background(), before)
		}
		if rec := store.job(id); rec.State != core.JobRunning {
			t.Fatalf("crash %v: after Close: %+v", crash, rec)
		}

		r2 := newRigOn(t, store, nil)
		follow, err := r2.svc.Output(context.Background(), id, true)
		if err != nil {
			t.Fatal(err)
		}
		back := &fakeNode{t: t, r: r2, id: n.id, name: n.name, cert: n.cert, helloJobs: []string{id}}
		back.connect(testCaps())
		if env := back.expect(proto.MsgJobStdin); env.ID != id || !strings.Contains(string(env.Payload), `"eof":true`) {
			t.Fatalf("crash %v: input of %q: %s", crash, env.ID, env.Payload)
		}
		// This one ended while the control plane was down.
		back.send(proto.MsgJobExit, pipedID, proto.JobExit{ExitCode: 0})
		back.out(id, 2, "b")
		back.send(proto.MsgJobExit, id, proto.JobExit{ExitCode: 3})
		var out string
		exit := -1
		for m := range follow {
			if m.Output != nil {
				out += string(m.Output.Data)
			}
			if m.Exit != nil {
				exit = m.Exit.ExitCode
			}
		}
		if out != "ab" || exit != 3 {
			t.Errorf("crash %v: output %q, exit %d", crash, out, exit)
		}
		eventually(t, func() bool {
			a, b := store.job(id), store.job(pipedID)
			return a.State == core.JobDone && a.Exit.ExitCode == 3 && b.State == core.JobDone && b.Exit.ExitCode == 0
		})
	}
}

// A machine that does not come back after the restart loses its ordinary jobs
// after the usual wait.
func TestJobLostOverRestart(t *testing.T) {
	store := newMemStore()
	r := newRigOn(t, store, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	r.run(basicReq())
	id := n.expectStart().JobID
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	eventually(t, func() bool { return store.job(id).State == core.JobRunning })
	r.svc.Close()
	old := graceOfRestored
	graceOfRestored = 50 * time.Millisecond
	defer func() { graceOfRestored = old }()
	newRigOn(t, store, nil)
	eventually(t, func() bool {
		rec := store.job(id)
		return rec.State == core.JobFailed && rec.Exit != nil && rec.Exit.Reason == reasonNodeLost
	})
}

// The node comes back after the restart without the detached job: it fails.
func TestDetachedJobLostOverRestart(t *testing.T) {
	store := newMemStore()
	r := newRigOn(t, store, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	req := basicReq()
	req.Detach = true
	h := r.run(req)
	id := n.expectStart().JobID
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	eventually(t, func() bool { return h.Job().State == core.JobRunning })
	r.svc.Close()

	r2 := newRigOn(t, store, nil)
	back := &fakeNode{t: t, r: r2, id: n.id, name: n.name, cert: n.cert}
	back.connect(testCaps())
	eventually(t, func() bool {
		rec := store.job(id)
		return rec.State == core.JobFailed && rec.Exit != nil && rec.Exit.Reason == reasonNodeLost
	})
}
