package nodes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func TestHelloWelcomeAndPresence(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	if err := r.svc.SetLimits(context.Background(), n.id, proto.Limits{Cores: 3, MemoryBytes: 2 << 30}); err != nil {
		t.Fatal(err)
	}
	caps := testCaps()
	caps.GPUs = []proto.GPU{{Vendor: "amd", Model: "RX", VRAMBytes: 8 << 30, APIs: map[string]string{"vulkan": "1.3"}}}
	n.connect(caps)

	if n.welcome.NodeID != n.id || n.welcome.Limits.Cores != 3 || n.welcome.Limits.MemoryBytes != 2<<30 {
		t.Fatalf("welcome = %+v", n.welcome)
	}
	got, _ := r.svc.Get(context.Background(), n.id)
	if !got.Online || got.Capabilities.GPUs[0].Model != "RX" || got.LastSeen.IsZero() || got.HelperVersion != "test-1.2" {
		t.Fatalf("node after hello: %+v", got)
	}
	// Capabilities are persisted, the live flag is not.
	eventually(t, func() bool {
		st, _ := r.store.GetNode(context.Background(), n.id)
		return st.Capabilities.CPU.Threads == 8 && !st.Online && st.HelperVersion == "test-1.2"
	})

	// Load is kept in memory and published, but not written per message.
	eventually(t, func() bool { return len(r.bus.nodes(n.id)) > 0 })
	r.store.mu.Lock()
	writes := r.store.putNodes
	r.store.mu.Unlock()
	for i := 1; i <= 50; i++ {
		n.send(proto.MsgLoad, "", proto.Load{Time: time.Now(), CPUPercent: float64(i), RunningJobs: i, OnBattery: true})
	}
	eventually(t, func() bool {
		got, _ := r.svc.Get(context.Background(), n.id)
		return got.Load.RunningJobs == 50 && got.Load.OnBattery
	})
	r.store.mu.Lock()
	after := r.store.putNodes
	stored := r.store.nodes[n.id]
	r.store.mu.Unlock()
	if after != writes {
		t.Fatalf("50 load messages caused %d node writes", after-writes)
	}
	if stored.Load.RunningJobs != 0 {
		t.Fatal("live load was written to the store")
	}
	eventually(t, func() bool {
		pub := r.bus.nodes(n.id)
		last := pub[len(pub)-1]
		return last.Load.RunningJobs == 50 && last.Online
	})

	// Going away is noticed and published.
	n.ws.Close(websocket.StatusNormalClosure, "bye")
	eventually(t, func() bool {
		got, _ := r.svc.Get(context.Background(), n.id)
		return !got.Online
	})
	// Published right after the state flips, so poll for it.
	eventually(t, func() bool {
		pub := r.bus.nodes(n.id)
		return !pub[len(pub)-1].Online
	})
	list, _ := r.svc.List(context.Background())
	if len(list) != 1 || list[0].Online {
		t.Fatalf("List = %+v", list)
	}
}

func TestLastSeenPersistedThrottled(t *testing.T) {
	r := newRig(t, func(s *Service) { s.lastSeenEvery = 30 * time.Millisecond })
	n := r.enrol("laptop")
	n.connect(testCaps())
	first, _ := r.store.GetNode(context.Background(), n.id)
	time.Sleep(60 * time.Millisecond)
	n.send(proto.MsgLoad, "", proto.Load{})
	eventually(t, func() bool {
		st, _ := r.store.GetNode(context.Background(), n.id)
		return st.LastSeen.After(first.LastSeen)
	})
}

func TestProtocolVersionMismatch(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	err := n.tryConnect(testCaps(), proto.Version+1)
	var ce websocket.CloseError
	if !errors.As(err, &ce) || !strings.Contains(ce.Reason, "protocol version") {
		t.Fatalf("got %v, want a close naming the protocol version", err)
	}
	if got, _ := r.svc.Get(context.Background(), n.id); got.Online {
		t.Fatal("node with wrong protocol version is online")
	}
}

func TestFirstMessageMustBeHello(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	ws, err := n.dial()
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	n.ws = ws
	n.send(proto.MsgLoad, "", proto.Load{})
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("got %v, want policy violation", err)
	}
}

func TestHelloTimeout(t *testing.T) {
	r := newRig(t, func(s *Service) { s.helloTimeout = 50 * time.Millisecond })
	n := r.enrol("laptop")
	ws, err := n.dial()
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if _, _, err := ws.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("silent connection was not closed: %v", err)
	}
}

func TestSecondConnectionReplacesFirst(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	jobID := n.expectStart().JobID
	firstMsgs := n.msgs
	first := n.ws

	second := &fakeNode{t: t, r: r, id: n.id, name: n.name, cert: n.cert}
	caps := testCaps()
	caps.Hostname = "second"
	// The helper had the job (it said so) before it was restarted.
	n.send(proto.MsgJobState, jobID, proto.JobStateUpdate{Phase: proto.PhaseSyncing})
	eventually(t, func() bool { return h.Job().State == core.JobSyncing })
	second.connect(caps)

	// The first connection is closed by the control plane ...
	n.msgs = firstMsgs
	n.expectClosed()
	n.wmu.Lock()
	closeErr := n.closeErr
	n.wmu.Unlock()
	if !strings.Contains(closeErr.Error(), "replaced") {
		t.Fatalf("first connection closed with %v, want the reason", closeErr)
	}
	_ = first
	// ... its job, which the new hello did not list, is given up after a
	// short while, and the node stays online on the new connection.
	if exit := waitExit(t, h); !strings.Contains(exit.Error, "reconnected without this job") || exit.Reason != "node_lost" {
		t.Fatalf("exit error %q", exit.Error)
	}
	got, _ := r.svc.Get(context.Background(), n.id)
	if !got.Online || got.Capabilities.Hostname != "second" {
		t.Fatalf("node after replace: online=%v host=%q", got.Online, got.Capabilities.Hostname)
	}
	// The new connection is the one jobs go to.
	h2 := r.run(basicReq())
	spec := second.expectStart()
	// If the helper still reports on the lost job, it is told to stop it.
	second.send(proto.MsgJobOutput, h.Job().ID, proto.JobOutput{Stream: "stdout", Data: []byte("zombie")})
	if env := second.expect(proto.MsgJobCancel); env.ID != h.Job().ID {
		t.Fatalf("cancel for %q, want the orphaned job", env.ID)
	}
	second.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, h2)
}

func TestPingTimeoutMarksOffline(t *testing.T) {
	r := newRig(t, func(s *Service) {
		s.pingInterval = 30 * time.Millisecond
		s.pingTimeout = 100 * time.Millisecond
		s.ReconnectGrace = 100 * time.Millisecond
	})
	n := r.enrol("laptop")

	// A node that reads answers pings and stays online.
	n.connect(testCaps())
	time.Sleep(300 * time.Millisecond)
	if got, _ := r.svc.Get(context.Background(), n.id); !got.Online {
		t.Fatal("responsive node was dropped")
	}
	n.ws.CloseNow()
	eventually(t, func() bool {
		got, _ := r.svc.Get(context.Background(), n.id)
		return !got.Online
	})

	// A node that stops reading cannot answer pings: after hello it goes deaf.
	ws, err := n.dial()
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	n.ws = ws
	n.send(proto.MsgHello, "", proto.Hello{Protocol: proto.Version, Capabilities: testCaps()})
	eventually(t, func() bool {
		got, _ := r.svc.Get(context.Background(), n.id)
		return got.Online
	})
	h := r.run(basicReq())
	exit := waitExit(t, h)
	if !strings.Contains(exit.Error, "disconnected") {
		t.Fatalf("exit error %q", exit.Error)
	}
	if got, _ := r.svc.Get(context.Background(), n.id); got.Online {
		t.Fatal("deaf node still online")
	}
}

func TestLimitsPush(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	if n.welcome.Limits != (proto.Limits{}) {
		t.Fatalf("fresh node has limits %+v", n.welcome.Limits)
	}

	want := proto.Limits{Cores: 2.5, MemoryBytes: 4 << 30, Paused: true}
	if err := r.svc.SetLimits(context.Background(), n.id, want); err != nil {
		t.Fatal(err)
	}
	var got proto.Limits
	if err := json.Unmarshal(n.expect(proto.MsgLimits).Payload, &got); err != nil || got != want {
		t.Fatalf("pushed limits %+v (%v), want %+v", got, err, want)
	}
	if st, _ := r.store.GetNode(context.Background(), n.id); st.Limits != want {
		t.Fatalf("stored limits %+v", st.Limits)
	}
	pub := r.bus.nodes(n.id)
	if pub[len(pub)-1].Limits != want {
		t.Fatal("limits change was not published")
	}

	// Offline nodes take the change with their next welcome, also after a restart.
	n.ws.CloseNow()
	eventually(t, func() bool {
		got, _ := r.svc.Get(context.Background(), n.id)
		return !got.Online
	})
	want.Paused = false
	if err := r.svc.SetLimits(context.Background(), n.id, want); err != nil {
		t.Fatal(err)
	}
	r.svc.Close()
	r2 := newRigOn(t, r.store, nil)
	n.r = r2
	n.connect(testCaps())
	if n.welcome.Limits != want {
		t.Fatalf("welcome limits %+v, want %+v", n.welcome.Limits, want)
	}

	if err := r2.svc.SetLimits(context.Background(), "nope", want); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown node: %v", err)
	}
	if err := r2.svc.SetLimits(context.Background(), n.id, proto.Limits{Cores: -1}); err == nil {
		t.Fatal("negative cores accepted")
	}
}

func TestJobLifecycle(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	caps := testCaps()
	caps.GPUs = []proto.GPU{{Vendor: "nvidia", VRAMBytes: 8 << 30, APIs: map[string]string{"cuda": "12"}}}
	caps.Displays = []string{"x11"}
	caps.KVM, caps.KVMJobs = true, true
	n.connect(caps)

	req := core.JobRequest{
		ProjectID: "p1", SessionID: "s1", Dir: "/work/p1", Subdir: "sub",
		Argv: []string{"cargo", "test"}, Env: map[string]string{"A": "b"},
		Needs:     core.JobNeeds{GPUAPIs: []string{"cuda"}, Display: true, KVM: true, Cores: 2, MemoryBytes: 1 << 30},
		Toolchain: proto.ToolchainNix, TimeoutSec: 60, TTY: true,
	}
	h := r.run(req)
	spec := n.expectStart()
	want := proto.JobSpec{
		JobID: h.Job().ID, WorkspaceID: workspaceID(req), Argv: req.Argv, Dir: "sub", Env: req.Env,
		Toolchain: proto.ToolchainNix, Cores: 2, MemoryBytes: 1 << 30, GPU: true, Display: true, KVM: true, TimeoutSec: 60, TTY: true,
	}
	if fmt.Sprintf("%+v", spec) != fmt.Sprintf("%+v", want) {
		t.Fatalf("spec\n got %+v\nwant %+v", spec, want)
	}
	if j := h.Job(); j.NodeID != n.id || j.State != core.JobQueued || j.ProjectID != "p1" || j.SessionID != "s1" || j.Detach {
		t.Fatalf("job after start: %+v", j)
	}

	id := spec.JobID
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseSyncing, Detail: "12 files"})
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhasePreparing})
	n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	eventually(t, func() bool { return h.Job().State == core.JobRunning })
	n.send(proto.MsgJobOutput, id, proto.JobOutput{Stream: "stdout", Data: []byte("hello ")})
	n.send(proto.MsgJobOutput, id, proto.JobOutput{Stream: "stderr", Data: []byte("warn")})
	n.send(proto.MsgJobOutput, id, proto.JobOutput{Stream: "stdout", Data: []byte("world")})

	if err := h.Stdin([]byte("input"), false); err != nil {
		t.Fatal(err)
	}
	if err := h.Stdin(nil, true); err != nil {
		t.Fatal(err)
	}
	var in proto.JobInput
	env := n.expect(proto.MsgJobStdin)
	json.Unmarshal(env.Payload, &in)
	if env.ID != id || string(in.Data) != "input" || in.EOF {
		t.Fatalf("stdin message: %s %+v", env.ID, in)
	}
	json.Unmarshal(n.expect(proto.MsgJobStdin).Payload, &in)
	if !in.EOF {
		t.Fatal("stdin EOF not delivered")
	}

	n.send(proto.MsgJobExit, id, proto.JobExit{ExitCode: 3, PeakMemoryBytes: 123, WallSeconds: 1.5})

	msgs := drain(t, h)
	var got []string
	for _, m := range msgs {
		switch {
		case m.State != nil:
			got = append(got, "state:"+string(m.State.Phase)+m.State.Detail)
		case m.Output != nil:
			got = append(got, m.Output.Stream+":"+string(m.Output.Data))
		case m.Exit != nil:
			got = append(got, fmt.Sprintf("exit:%d", m.Exit.ExitCode))
		}
	}
	wantSeq := "state:syncing12 files|state:preparing|state:running|stdout:hello |stderr:warn|stdout:world|exit:3"
	if strings.Join(got, "|") != wantSeq {
		t.Fatalf("messages\n got %s\nwant %s", strings.Join(got, "|"), wantSeq)
	}
	exit := waitExit(t, h)
	if exit.ExitCode != 3 || exit.PeakMemoryBytes != 123 {
		t.Fatalf("exit %+v", exit)
	}

	// A non-zero exit code is a job that ran: done, not failed.
	j := h.Job()
	if j.State != core.JobDone || j.Exit == nil || j.Exit.ExitCode != 3 || j.EndedAt.IsZero() {
		t.Fatalf("final job %+v", j)
	}
	listed, err := r.svc.Jobs(context.Background(), "s1")
	if err != nil || len(listed) != 1 || listed[0].State != core.JobDone || listed[0].Exit.ExitCode != 3 {
		t.Fatalf("Jobs: %+v, %v", listed, err)
	}
	if other, _ := r.svc.Jobs(context.Background(), "other"); len(other) != 0 {
		t.Fatalf("Jobs of another session: %+v", other)
	}
	states := r.bus.jobStates(id)
	wantStates := []core.JobState{core.JobQueued, core.JobSyncing, core.JobPreparing, core.JobRunning, core.JobDone}
	// The first record is published twice at most (queued, then queued with its node).
	var dedup []core.JobState
	for _, s := range states {
		if len(dedup) == 0 || dedup[len(dedup)-1] != s {
			dedup = append(dedup, s)
		}
	}
	if fmt.Sprint(dedup) != fmt.Sprint(wantStates) {
		t.Fatalf("published states %v, want %v", dedup, wantStates)
	}

	// Canceling a job that has ended is a no-op, not an error.
	if err := r.svc.CancelJob(context.Background(), id); err != nil {
		t.Fatalf("CancelJob on ended job: %v", err)
	}
	if got, err := r.svc.GetJob(context.Background(), id); err != nil || got.State != core.JobDone || got.Exit == nil || got.Exit.ExitCode != 3 {
		t.Fatalf("GetJob on ended job: %+v, %v", got, err)
	}
	if err := h.Stdin([]byte("x"), false); err == nil {
		t.Fatal("Stdin on ended job succeeded")
	}
	if err := h.Cancel(); err != nil {
		t.Fatalf("Cancel on ended job: %v", err)
	}
}

func TestJobCouldNotRun(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	spec := n.expectStart()
	n.send(proto.MsgJobExit, spec.JobID, proto.JobExit{ExitCode: -1, Error: "nix develop failed"})
	if exit := waitExit(t, h); exit.Error != "nix develop failed" {
		t.Fatalf("exit %+v", exit)
	}
	if st := h.Job().State; st != core.JobFailed {
		t.Fatalf("state %q, want failed", st)
	}
}

func TestOutputOrdering(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())

	// Two jobs interleaved on one connection, read slower than they are written.
	h1 := r.run(basicReq())
	s1 := n.expectStart()
	h2 := r.run(basicReq())
	s2 := n.expectStart()
	const chunks = 3000
	go func() {
		for i := 0; i < chunks; i++ {
			n.send(proto.MsgJobOutput, s1.JobID, proto.JobOutput{Stream: "stdout", Data: []byte(fmt.Sprintf("a%05d", i))})
			n.send(proto.MsgJobOutput, s2.JobID, proto.JobOutput{Stream: "stdout", Data: []byte(fmt.Sprintf("b%05d", i))})
		}
		n.send(proto.MsgJobExit, s1.JobID, proto.JobExit{})
		n.send(proto.MsgJobExit, s2.JobID, proto.JobExit{})
	}()
	check := func(h core.JobHandle, prefix string) {
		i := 0
		for m := range h.Output() {
			if m.Output != nil {
				if want := fmt.Sprintf("%s%05d", prefix, i); string(m.Output.Data) != want {
					t.Errorf("chunk %d is %q, want %q", i, m.Output.Data, want)
					return
				}
				i++
				continue
			}
			if m.Exit == nil {
				t.Errorf("unexpected message %+v", m)
			}
		}
		if i != chunks {
			t.Errorf("%s: got %d chunks, want %d", prefix, i, chunks)
		}
	}
	done := make(chan struct{})
	go func() { check(h2, "b"); close(done) }()
	check(h1, "a")
	<-done
}

func TestMsgQueueBounded(t *testing.T) {
	out := func(s string) core.JobMessage {
		return core.JobMessage{Output: &proto.JobOutput{Stream: "stdout", Data: []byte(s)}}
	}
	q := newMsgQueue(10, time.Minute)
	st := proto.JobStateUpdate{Phase: proto.PhaseRunning}
	q.put(core.JobMessage{State: &st}, 0, 0)
	q.put(out("aaaa"), 4, 0)
	q.put(out("bbbb"), 4, 0)
	// Over the limit with nobody reading: waits once, then drops the oldest output.
	start := time.Now()
	q.put(out("cccc"), 4, 40*time.Millisecond)
	if d := time.Since(start); d < 30*time.Millisecond {
		t.Fatalf("put did not wait for the reader (%s)", d)
	}
	// Already overflowing: no second wait.
	start = time.Now()
	q.put(out("dddd"), 4, time.Second)
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("put waited again while overflowing (%s)", d)
	}
	// A chunk larger than the whole buffer is still accepted when it is alone.
	q.put(out(strings.Repeat("e", 50)), 50, 0)
	exit := proto.JobExit{ExitCode: 7}
	q.put(core.JobMessage{Exit: &exit}, 0, 0)
	q.close()
	q.put(out("late"), 4, 0) // ignored after close

	go q.pump()
	var got []string
	for m := range q.out {
		switch {
		case m.State != nil:
			got = append(got, "state")
		case m.Exit != nil:
			got = append(got, "exit")
		case strings.Contains(string(m.Output.Data), "dropped"):
			if m.Output.Stream != "stderr" || !strings.Contains(string(m.Output.Data), "16 bytes") {
				t.Fatalf("drop marker: %q", m.Output.Data)
			}
			got = append(got, "marker")
		default:
			got = append(got, string(m.Output.Data[:1]))
		}
	}
	// State and exit survive, the dropped stretch is announced where it was.
	if want := "marker state e exit"; strings.Join(got, " ") != want {
		t.Fatalf("got %q, want %q", strings.Join(got, " "), want)
	}
}

func TestMsgQueueWaitsForReader(t *testing.T) {
	q := newMsgQueue(4, time.Minute)
	go q.pump()
	// A reader that keeps up, slowly: nothing may be dropped.
	go func() {
		for i := 0; i < 200; i++ {
			q.put(core.JobMessage{Output: &proto.JobOutput{Data: []byte{byte(i)}}}, 4, 5*time.Second)
		}
		q.close()
	}()
	i := 0
	for m := range q.out {
		if len(m.Output.Data) != 1 || m.Output.Data[0] != byte(i) {
			t.Fatalf("message %d: %q", i, m.Output.Data)
		}
		i++
		if i%20 == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	if i != 200 {
		t.Fatalf("got %d messages", i)
	}
}

// An undrained handle must not stall the node's connection: other jobs on
// the same node keep flowing and the job still ends.
func TestUndrainedJobDoesNotBlockHub(t *testing.T) {
	r := newRig(t, func(s *Service) {
		s.outputBufferBytes = 1024
		s.stallWait = 10 * time.Millisecond
	})
	n := r.enrol("laptop")
	n.connect(testCaps())
	lazy := r.run(basicReq())
	ls := n.expectStart()
	busy := r.run(basicReq())
	bs := n.expectStart()

	chunk := make([]byte, 512)
	for i := 0; i < 200; i++ {
		n.send(proto.MsgJobOutput, ls.JobID, proto.JobOutput{Stream: "stdout", Data: chunk})
	}
	n.send(proto.MsgJobOutput, bs.JobID, proto.JobOutput{Stream: "stdout", Data: []byte("still alive")})
	n.send(proto.MsgJobExit, bs.JobID, proto.JobExit{})
	n.send(proto.MsgJobExit, ls.JobID, proto.JobExit{ExitCode: 9})

	msgs := drain(t, busy)
	if len(msgs) != 2 || string(msgs[0].Output.Data) != "still alive" {
		t.Fatalf("busy job messages: %+v", msgs)
	}
	if exit := waitExit(t, lazy); exit.ExitCode != 9 {
		t.Fatalf("lazy exit %+v", exit)
	}
	// Reading late still yields a marker for what was lost, and the exit last.
	late := drain(t, lazy)
	if late[len(late)-1].Exit == nil {
		t.Fatal("exit is not the last message")
	}
	marker := false
	for _, m := range late {
		if m.Output != nil && strings.Contains(string(m.Output.Data), "dropped") {
			marker = true
		}
	}
	if !marker {
		t.Fatal("dropped output was not announced")
	}
}

func TestCancel(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())

	t.Run("handle", func(t *testing.T) {
		h := r.run(basicReq())
		spec := n.expectStart()
		if err := h.Cancel(); err != nil {
			t.Fatal(err)
		}
		if env := n.expect(proto.MsgJobCancel); env.ID != spec.JobID {
			t.Fatalf("cancel for %q", env.ID)
		}
		// Still open until the node confirms.
		if st := h.Job().State; st == core.JobCanceled {
			t.Fatal("job ended before the node confirmed")
		}
		n.send(proto.MsgJobExit, spec.JobID, proto.JobExit{ExitCode: 137})
		if exit := waitExit(t, h); exit.ExitCode != 137 {
			t.Fatalf("exit %+v", exit)
		}
		if st := h.Job().State; st != core.JobCanceled {
			t.Fatalf("state %q, want canceled", st)
		}
		if got := r.store.job(spec.JobID).State; got != core.JobCanceled {
			t.Fatalf("stored state %q", got)
		}
	})

	t.Run("by id, detached", func(t *testing.T) {
		req := basicReq()
		req.Detach = true
		h := r.run(req)
		spec := n.expectStart()
		if !spec.Detach || !h.Job().Detach {
			t.Fatal("detach flag not passed on")
		}
		n.send(proto.MsgJobState, spec.JobID, proto.JobStateUpdate{Phase: proto.PhaseRunning})
		// The caller walks away; the job stays tracked and visible.
		eventually(t, func() bool {
			jobs, _ := r.svc.Jobs(context.Background(), "s1")
			for _, j := range jobs {
				if j.ID == spec.JobID && j.State == core.JobRunning && j.NodeID == n.id {
					return true
				}
			}
			return false
		})
		if err := r.svc.CancelJob(context.Background(), spec.JobID); err != nil {
			t.Fatal(err)
		}
		n.expect(proto.MsgJobCancel)
		n.send(proto.MsgJobExit, spec.JobID, proto.JobExit{ExitCode: -1})
		waitExit(t, h)
		if st := h.Job().State; st != core.JobCanceled {
			t.Fatalf("state %q", st)
		}
	})

	t.Run("node never confirms", func(t *testing.T) {
		h := r.run(basicReq())
		spec := n.expectStart()
		h.Cancel()
		h.Cancel() // idempotent: one cancel on the wire
		n.expect(proto.MsgJobCancel)
		exit := waitExit(t, h)
		if !strings.Contains(exit.Error, "did not confirm") || h.Job().State != core.JobCanceled {
			t.Fatalf("exit %+v state %q", exit, h.Job().State)
		}
		// The slot is free again.
		if got := r.store.job(spec.JobID).State; got != core.JobCanceled {
			t.Fatalf("stored state %q", got)
		}
	})

	t.Run("unknown id", func(t *testing.T) {
		if err := r.svc.CancelJob(context.Background(), "nope"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("got %v", err)
		}
	})
}

// A node that goes away and does not come back within the grace period: the
// job waits, visibly, and then fails with reason node_lost.
func TestDisconnectGraceExpiry(t *testing.T) {
	r := newRig(t, func(s *Service) { s.ReconnectGrace = 300 * time.Millisecond })
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	spec := n.expectStart()
	n.send(proto.MsgJobState, spec.JobID, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	n.out(spec.JobID, 1, "partial")
	eventually(t, func() bool { return h.Job().State == core.JobRunning })

	lostAt := time.Now()
	n.drop() // the machine went to sleep

	// Not failed at once: still running, with the condition told to the
	// handle and the job published again.
	if j := h.Job(); j.State != core.JobRunning || j.Exit != nil {
		t.Fatalf("job right after the disconnect: %+v", j)
	}
	// Input is held back for the node (see TestInputHeldWhileNodeAway).
	if err := h.Stdin([]byte("x"), false); err != nil {
		t.Fatalf("Stdin while the node is away: %v", err)
	}
	if j := h.Job(); j.Detail != detailLost {
		t.Fatalf("detail while waiting: %q", j.Detail)
	}
	if got, err := r.svc.GetJob(context.Background(), spec.JobID); err != nil || got.State != core.JobRunning {
		t.Fatalf("GetJob while waiting: %+v, %v", got, err)
	}

	exit := waitExit(t, h)
	if waited := time.Since(lostAt); waited < 250*time.Millisecond {
		t.Fatalf("job failed %s after the disconnect, before the grace period of 300ms", waited)
	}
	if exit.ExitCode != -1 || exit.Reason != "node_lost" ||
		!strings.Contains(exit.Error, `node "laptop" disconnected`) || !strings.Contains(exit.Error, "did not reconnect within 300ms") {
		t.Fatalf("exit %+v", exit)
	}
	got := collect(t, h.Output())
	want := "state:running|stdout:partial|notice:node lost, waiting for it to reconnect|exit:node_lost"
	if strings.Join(got, "|") != want {
		t.Fatalf("messages\n got %s\nwant %s", strings.Join(got, "|"), want)
	}
	j := h.Job()
	if j.State != core.JobFailed || j.EndedAt.IsZero() {
		t.Fatalf("job %+v", j)
	}
	if got := r.store.job(spec.JobID); got.State != core.JobFailed || got.Exit == nil || got.Exit.Reason != "node_lost" {
		t.Fatalf("stored job %+v", got)
	}
	// running (state), running (published again when lost), failed.
	states := r.bus.jobStates(spec.JobID)
	if k := len(states); k < 3 || states[k-1] != core.JobFailed || states[k-2] != core.JobRunning || states[k-3] != core.JobRunning {
		t.Fatalf("published states %v", states)
	}

	// The helper comes back too late with the job: it is told to stop it.
	back := n.reconnect(spec.JobID)
	if env := back.expect(proto.MsgJobCancel); env.ID != spec.JobID {
		t.Fatalf("cancel for %q, want the job that was given up", env.ID)
	}
}

func TestRunValidation(t *testing.T) {
	r := newRig(t, nil)
	for name, req := range map[string]core.JobRequest{
		"no argv":        {Dir: "/w"},
		"no dir":         {Argv: []string{"x"}},
		"negative cores": {Dir: "/w", Argv: []string{"x"}, Needs: core.JobNeeds{Cores: -1}},
		"negative time":  {Dir: "/w", Argv: []string{"x"}, TimeoutSec: -1},
	} {
		if _, err := r.svc.Run(context.Background(), req); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("%s: got %v, want an error wrapping ErrInvalid", name, err)
		}
	}
	if err := r.svc.SetLimits(context.Background(), "x", proto.Limits{Cores: -1}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("negative core limit: %v", err)
	}
	if _, err := r.svc.NewEnrolToken(context.Background(), 0); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("zero ttl: %v", err)
	}
}

func TestRunNoCapacity(t *testing.T) {
	r := newRig(t, nil)

	_, err := r.svc.Run(context.Background(), basicReq())
	if !errors.Is(err, core.ErrNoCapacity) || !strings.Contains(err.Error(), "no nodes are enrolled") {
		t.Fatalf("no nodes: %v", err)
	}

	n := r.enrol("laptop")
	n.connect(testCaps())
	req := basicReq()
	req.Needs = core.JobNeeds{OS: "windows", GPU: true}
	_, err = r.svc.Run(context.Background(), req)
	if !errors.Is(err, core.ErrNoCapacity) {
		t.Fatalf("got %v", err)
	}
	for _, want := range []string{"- laptop: ", "os is linux, job needs windows", "has no GPU"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error lacks %q:\n%v", want, err)
		}
	}
	// A refused request leaves no job behind.
	if jobs, _ := r.svc.Jobs(context.Background(), ""); len(jobs) != 0 {
		t.Fatalf("refused request created jobs: %+v", jobs)
	}

	// The user's limit, not the hardware, decides.
	req = basicReq()
	req.Needs = core.JobNeeds{Cores: 6}
	if _, err := r.svc.Run(context.Background(), req); !errors.Is(err, core.ErrNoCapacity) ||
		!strings.Contains(err.Error(), "only 4 may be used here (default limit of half its threads") {
		t.Fatalf("6 cores on a node with default limits: %v", err)
	}
	r.svc.SetLimits(context.Background(), n.id, proto.Limits{Cores: 6})
	n.expect(proto.MsgLimits)
	h := r.run(req)
	spec := n.expectStart()
	n.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, h)
}

func TestQueueing(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	r.svc.SetLimits(context.Background(), n.id, proto.Limits{Cores: 2})
	n.expect(proto.MsgLimits)

	req := basicReq()
	req.Needs.Cores = 2
	h1 := r.run(req)
	s1 := n.expectStart()

	// The node is full: the second job waits, visibly queued.
	second := r.runAsync(context.Background(), req)
	third := r.runAsync(context.Background(), req)
	eventually(t, func() bool {
		jobs, _ := r.svc.Jobs(context.Background(), "s1")
		queued := 0
		for _, j := range jobs {
			if j.State == core.JobQueued && j.NodeID == "" {
				queued++
			}
		}
		return queued == 2
	})
	n.noMessage(50 * time.Millisecond)
	select {
	case res := <-second:
		t.Fatalf("Run returned while the node was full: %v", res.err)
	default:
	}

	// Finishing the first frees the node for exactly one more.
	n.send(proto.MsgJobExit, s1.JobID, proto.JobExit{})
	waitExit(t, h1)
	s2 := n.expectStart()
	n.noMessage(50 * time.Millisecond)
	n.send(proto.MsgJobExit, s2.JobID, proto.JobExit{})
	s3 := n.expectStart()
	n.send(proto.MsgJobExit, s3.JobID, proto.JobExit{})
	for _, ch := range []<-chan runResult{second, third} {
		select {
		case res := <-ch:
			if res.err != nil {
				t.Fatal(res.err)
			}
			waitExit(t, res.h)
		case <-time.After(wait):
			t.Fatal("queued Run did not return")
		}
	}
}

func TestQueueUntilNodeComesOnline(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	n.ws.CloseNow()
	eventually(t, func() bool {
		got, _ := r.svc.Get(context.Background(), n.id)
		return !got.Online
	})

	// The node is known and fits, it is just away: wait instead of failing.
	res := r.runAsync(context.Background(), basicReq())
	select {
	case got := <-res:
		t.Fatalf("Run returned with the node offline: %v", got.err)
	case <-time.After(100 * time.Millisecond):
	}
	n.connect(testCaps())
	spec := n.expectStart()
	got := <-res
	if got.err != nil {
		t.Fatal(got.err)
	}
	n.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, got.h)
}

func TestQueuePausedNodeAndResume(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	r.svc.SetLimits(context.Background(), n.id, proto.Limits{Paused: true})
	n.expect(proto.MsgLimits)

	res := r.runAsync(context.Background(), basicReq())
	n.noMessage(100 * time.Millisecond)
	r.svc.SetLimits(context.Background(), n.id, proto.Limits{})
	n.expect(proto.MsgLimits)
	spec := n.expectStart()
	got := <-res
	if got.err != nil {
		t.Fatal(got.err)
	}
	n.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, got.h)
}

func TestQueueRespectsContext(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	r.svc.SetLimits(context.Background(), n.id, proto.Limits{Paused: true})
	n.expect(proto.MsgLimits)

	ctx, cancel := context.WithCancel(context.Background())
	res := r.runAsync(ctx, basicReq())
	var id string
	eventually(t, func() bool {
		jobs, _ := r.svc.Jobs(context.Background(), "s1")
		if len(jobs) == 1 {
			id = jobs[0].ID
		}
		return len(jobs) == 1
	})
	cancel()
	select {
	case got := <-res:
		if !errors.Is(got.err, context.Canceled) {
			t.Fatalf("got %v", got.err)
		}
	case <-time.After(wait):
		t.Fatal("Run ignored its context")
	}
	if got := r.store.job(id).State; got != core.JobCanceled {
		t.Fatalf("stored state %q", got)
	}
	// Nothing is left in the queue to start later.
	r.svc.SetLimits(context.Background(), n.id, proto.Limits{})
	n.expect(proto.MsgLimits)
	n.noMessage(100 * time.Millisecond)
}

func TestCancelQueuedJob(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	r.svc.SetLimits(context.Background(), n.id, proto.Limits{Paused: true})
	n.expect(proto.MsgLimits)

	res := r.runAsync(context.Background(), basicReq())
	var id string
	eventually(t, func() bool {
		jobs, _ := r.svc.Jobs(context.Background(), "s1")
		if len(jobs) == 1 {
			id = jobs[0].ID
		}
		return len(jobs) == 1
	})
	if err := r.svc.CancelJob(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if got := <-res; !errors.Is(got.err, ErrJobCanceled) {
		t.Fatalf("got %v", got.err)
	}
	if got := r.store.job(id).State; got != core.JobCanceled {
		t.Fatalf("stored state %q", got)
	}
}

// A queued job whose only possible node is removed can never run: it fails
// with the same explanation a new request would get.
func TestQueuedJobFailsWhenNodeRemoved(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	r.svc.SetLimits(context.Background(), n.id, proto.Limits{Paused: true})
	n.expect(proto.MsgLimits)

	res := r.runAsync(context.Background(), basicReq())
	eventually(t, func() bool {
		jobs, _ := r.svc.Jobs(context.Background(), "s1")
		return len(jobs) == 1
	})
	if err := r.svc.Remove(context.Background(), n.id); err != nil {
		t.Fatal(err)
	}
	got := <-res
	if !errors.Is(got.err, core.ErrNoCapacity) || !strings.Contains(got.err.Error(), "no nodes are enrolled") {
		t.Fatalf("got %v", got.err)
	}
}

func TestPlacementPrefersBetterNode(t *testing.T) {
	r := newRig(t, nil)
	small := r.enrol("small")
	big := r.enrol("big")
	small.connect(testCaps())
	caps := testCaps()
	caps.CPU.Threads = 32
	big.connect(caps)

	h := r.run(basicReq())
	spec := big.expectStart()
	big.send(proto.MsgJobState, spec.JobID, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	big.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, h)

	// On battery the big machine is the second choice ...
	big.send(proto.MsgLoad, "", proto.Load{OnBattery: true})
	eventually(t, func() bool {
		got, _ := r.svc.Get(context.Background(), big.id)
		return got.Load.OnBattery
	})
	h = r.run(basicReq())
	spec = small.expectStart()
	small.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, h)

	// ... and a pin overrides the preference.
	req := basicReq()
	req.Needs.Node = "big"
	h = r.run(req)
	spec = big.expectStart()
	big.send(proto.MsgJobExit, spec.JobID, proto.JobExit{})
	waitExit(t, h)
}

func TestStaleJobsClosedOnStart(t *testing.T) {
	store := newMemStore()
	store.PutJob(context.Background(), core.Job{ID: "old-running", SessionID: "s", State: core.JobRunning})
	store.PutJob(context.Background(), core.Job{ID: "old-done", SessionID: "s", State: core.JobDone})
	newRigOn(t, store, nil)
	if j := store.job("old-running"); j.State != core.JobFailed || j.Exit == nil || !strings.Contains(j.Exit.Error, "restarted") {
		t.Fatalf("stale job: %+v", j)
	}
	if j := store.job("old-done"); j.State != core.JobDone {
		t.Fatalf("finished job was touched: %+v", j)
	}
}

func TestCloseFailsOpenJobs(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	h := r.run(basicReq())
	n.expectStart()
	r.svc.Close()
	if exit := waitExit(t, h); !strings.Contains(exit.Error, "shutting down") {
		t.Fatalf("exit %+v", exit)
	}
	n.expectClosed()
	if _, err := r.svc.Run(context.Background(), basicReq()); err == nil {
		t.Fatal("Run on a closed service succeeded")
	}
}

// Several sessions queue jobs at once on a node that runs one at a time: the
// session that queued most does not make the others wait for all of its jobs.
func TestQueueIsFairAcrossSessions(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	r.svc.SetLimits(context.Background(), n.id, proto.Limits{Cores: 1})
	n.expect(proto.MsgLimits)

	req := func(session string) core.JobRequest {
		q := basicReq()
		q.SessionID = session
		return q
	}
	first := r.run(req("x"))
	running := n.expectStart().JobID

	var results []<-chan runResult
	for i, session := range []string{"a", "a", "a", "b", "c"} {
		results = append(results, r.runAsync(context.Background(), req(session)))
		// Queue them in a known order.
		eventually(t, func() bool {
			jobs, _ := r.svc.Jobs(context.Background(), "")
			return len(jobs) == i+2
		})
	}
	n.noMessage(50 * time.Millisecond)

	var order []string
	for range results {
		n.send(proto.MsgJobExit, running, proto.JobExit{})
		spec := n.expectStart()
		j, err := r.svc.GetJob(context.Background(), spec.JobID)
		if err != nil {
			t.Fatal(err)
		}
		order = append(order, j.SessionID)
		running = spec.JobID
	}
	n.send(proto.MsgJobExit, running, proto.JobExit{})
	if got := strings.Join(order, " "); got != "a b c a a" {
		t.Fatalf("sessions were served in the order %q, want %q", got, "a b c a a")
	}
	waitExit(t, first)
	for _, ch := range results {
		res := <-ch
		if res.err != nil {
			t.Fatal(res.err)
		}
		waitExit(t, res.h)
	}
}

// The user lowers a node's limits below what its running jobs were promised:
// that is published, the jobs keep running (the helper squeezes them), and
// the queue is looked at again.
func TestLimitsLoweredBelowRunningJobs(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	n.connect(testCaps())
	r.svc.SetLimits(context.Background(), n.id, proto.Limits{Cores: 4})
	n.expect(proto.MsgLimits)

	two := basicReq()
	two.Needs.Cores = 2
	h1 := r.run(two)
	s1 := n.expectStart()
	h2 := r.run(two)
	s2 := n.expectStart()
	for _, id := range []string{s1.JobID, s2.JobID} {
		n.send(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.PhaseRunning})
	}
	// Two more wait: one that still fits the lowered limit, one that will not.
	waitsTwo := r.runAsync(context.Background(), two)
	three := basicReq()
	three.Needs.Cores = 3
	waitsThree := r.runAsync(context.Background(), three)
	eventually(t, func() bool {
		jobs, _ := r.svc.Jobs(context.Background(), "s1")
		return len(jobs) == 4 && h1.Job().State == core.JobRunning && h2.Job().State == core.JobRunning
	})

	lowered := proto.Limits{Cores: 2}
	if err := r.svc.SetLimits(context.Background(), n.id, lowered); err != nil {
		t.Fatal(err)
	}
	// The helper gets the limits and nothing else: no cancel.
	var got proto.Limits
	json.Unmarshal(n.expect(proto.MsgLimits).Payload, &got)
	if got != lowered {
		t.Fatalf("pushed limits %+v", got)
	}
	n.noMessage(100 * time.Millisecond)
	pub := r.bus.nodes(n.id)
	if last := pub[len(pub)-1]; last.Limits != lowered || !last.Online {
		t.Fatalf("published node after lowering: %+v", last)
	}
	for _, h := range []core.JobHandle{h1, h2} {
		if j := h.Job(); j.State != core.JobRunning || j.Exit != nil {
			t.Fatalf("running job after lowering: %+v", j)
		}
	}

	// The queue was re-evaluated: the job that can never fit any more is
	// told so, with the new limit in the explanation ...
	select {
	case res := <-waitsThree:
		if !errors.Is(res.err, core.ErrNoCapacity) || !strings.Contains(res.err.Error(), "job needs 3 cores, but only 2 may be used here (limit set by the user") {
			t.Fatalf("job over the new limit: %v", res.err)
		}
	case <-time.After(wait):
		t.Fatal("queued job over the new limit was not re-evaluated")
	}
	// ... and the other keeps waiting until the node is back under its limit:
	// one job ending is not enough (2 of 2 cores are still in use).
	n.send(proto.MsgJobExit, s1.JobID, proto.JobExit{})
	waitExit(t, h1)
	n.noMessage(100 * time.Millisecond)
	n.send(proto.MsgJobExit, s2.JobID, proto.JobExit{})
	waitExit(t, h2)
	s3 := n.expectStart()
	res := <-waitsTwo
	if res.err != nil {
		t.Fatal(res.err)
	}
	n.send(proto.MsgJobExit, s3.JobID, proto.JobExit{})
	waitExit(t, res.h)
}
