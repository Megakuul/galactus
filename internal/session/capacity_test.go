package session

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

const gib = 1 << 30

// withServer runs a test on a server that has available left.
func withServer(t *testing.T, available uint64) (*harness, func(hostState)) {
	t.Helper()
	poll, host := serverPoll, hostNow
	t.Cleanup(func() { serverPoll, hostNow = poll, host })
	var state atomic.Pointer[hostState]
	state.Store(&hostState{total: 4 * gib, available: available})
	serverPoll = 50 * time.Millisecond
	hostNow = func() (hostState, bool) { return *state.Load(), true }
	return newHarness(t, config.Sandbox{Disabled: true}), func(s hostState) { state.Store(&s) }
}

func (h *harness) waits(id string) bool {
	all, err := h.m.List(ctx, "")
	if err != nil {
		h.t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(s core.Session) bool { return s.ID == id })
	return i >= 0 && all[i].WaitsForRoom
}

func (h *harness) waitRoom(id string, want bool) {
	h.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); h.waits(id) != want; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			h.t.Fatalf("waits for room: %v, want %v\n%s", !want, want, h.dump(id))
		}
	}
}

// What does not fit waits, says so, and starts by itself, the user first.
func TestSessionsWaitForRoom(t *testing.T) {
	// Room for one beside the first: 600 MiB each and 256 MiB to spare.
	h, _ := withServer(t, 1500<<20)
	first := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(first.ID, 0, core.EventAssistant, "working")
	idea := h.start(core.StartSession{Prompt: "say:idea", IdeaAuto: true})
	h.waitRoom(idea.ID, true)
	h.waitEvent(idea.ID, 0, core.EventState, "waiting for room")
	if s, _ := h.m.Get(ctx, idea.ID); s.State != core.SessionRunning || !s.WaitsForRoom {
		t.Errorf("%+v", s)
	}
	if why := h.m.Room(); why == "" {
		t.Error("another idea would be started")
	}
	// The spot the idea left is the user's.
	second := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(second.ID, 0, core.EventAssistant, "working")
	third := h.start(core.StartSession{Prompt: "say:third"})
	h.waitRoom(third.ID, true)
	if l := h.m.ServerLoad(ctx); l.Working != 2 || l.Waiting != 2 || l.Carries != 2 || l.Most != 2 || l.Measured {
		t.Errorf("%+v", l)
	}
	if n := h.count(idea.ID, core.EventAssistant, "idea"); n != 0 {
		t.Error("the idea did not wait")
	}
	if err := h.m.Interrupt(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(third.ID, 0, core.EventAssistant, "third")
	if err := h.m.Interrupt(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(idea.ID, 0, core.EventAssistant, "idea")
	h.waitRoom(idea.ID, false)
	h.waitState(idea.ID, core.SessionIdle)
}

func TestInsistingOnRoom(t *testing.T) {
	h, set := withServer(t, 900<<20)
	first := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(first.ID, 0, core.EventAssistant, "working")
	s := h.start(core.StartSession{Prompt: "say:queued"})
	h.waitRoom(s.ID, true)
	// Stopped while it waits: it does not start later after all.
	if err := h.m.Interrupt(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	h.waitState(s.ID, core.SessionFailed)
	if h.waits(s.ID) {
		t.Error("it still waits")
	}
	if err := h.m.SendNow(ctx, s.ID, "say:now"); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(s.ID, 0, core.EventAssistant, "now")

	// Not when the server is about to stand still.
	d := h.start(core.StartSession{Prompt: "say:danger"})
	set(hostState{total: 4 * gib, available: 50 << 20})
	h.waitRoom(d.ID, true)
	if err := h.m.SendNow(ctx, d.ID, "say:danger-now"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if n := h.count(d.ID, core.EventAssistant, "danger-now"); n != 0 {
		t.Error("a turn began although the server had no memory left")
	}
	set(hostState{total: 4 * gib, available: 3 * gib})
	h.waitEvent(d.ID, 0, core.EventAssistant, "danger-now")
}

// One session always works, however little there is.
func TestLoneSessionNeverWaits(t *testing.T) {
	h, _ := withServer(t, 20<<20)
	s := h.start(core.StartSession{Prompt: "say:alone"})
	h.waitEvent(s.ID, 0, core.EventAssistant, "alone")
}

func TestNeedIsMeasured(t *testing.T) {
	c := newCapacity()
	h := hostState{total: 4 * gib, available: 2 * gib}
	if n := c.need(h); n != needDefault {
		t.Errorf("without samples: %d", n)
	}
	for _, mib := range []uint64{300, 310, 290, 320, 1500} {
		c.load.Peaks = append(c.load.Peaks, mib<<20)
	}
	if n := c.need(h); n != 320<<20 {
		t.Errorf("one large turn decides: %d MiB", n>>20)
	}
	c.memory["a"] = 120 << 20
	// 2048 - 256 (reserve) - 200 (a grows) = 1592: four more.
	if n := c.carries(h, []string{"a"}); n != 5 {
		t.Errorf("carries %d", n)
	}
	h.stalled60 = 50
	if n := c.carries(h, []string{"a"}); n != 1 {
		t.Errorf("while it stalls: %d", n)
	}
}

// Heavy work is counted, and stopped before the server runs out of memory.
func TestHeavyWorkOnTheServer(t *testing.T) {
	h, set := withServer(t, 3*gib)
	// Its own process group, like the shell tool of the agents.
	script := filepath.Join(t.TempDir(), "build.sh")
	if err := os.WriteFile(script, []byte("exec 2>&1\nset -m\nsh -c 'x=$(head -c 400000000 /dev/zero | tr \"\\0\" x); sleep 1000' &\nwait $!\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := h.start(core.StartSession{Prompt: "sh:." + "_" + script})
	table := func() uint64 {
		h.m.capacity.mu.Lock()
		defer h.m.capacity.mu.Unlock()
		return h.m.capacity.memory[s.ID]
	}
	for deadline := time.Now().Add(30 * time.Second); table() < 390<<20; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d MiB\n%s", table()>>20, h.dump(s.ID))
		}
	}
	if l := h.m.ServerLoad(ctx); l.Stopped != 0 {
		t.Errorf("stopped without need: %+v", l)
	}
	set(hostState{total: 4 * gib, available: 60 << 20})
	h.waitEvent(s.ID, 0, core.EventState, "stopped a command")
	h.waitState(s.ID, core.SessionIdle) // the agent goes on
	set(hostState{total: 4 * gib, available: 3 * gib})
	l := h.m.ServerLoad(ctx)
	if l.Stopped != 1 || l.Heavy != 1 || len(l.Programs) != 1 {
		t.Errorf("%+v", l)
	}
	if !strings.Contains(h.dump(s.ID), "galactus: this command was stopped") {
		t.Errorf("the agent was not told what to do instead:\n%s", h.dump(s.ID))
	}
}

// A message that waits for room is shown with its text, as one that waits for
// a turn, and can be delivered at once.
func TestWaitingMessageIsShown(t *testing.T) {
	h, set := withServer(t, 3*gib)
	a := h.start(core.StartSession{Prompt: "sleep"})
	h.waitEvent(a.ID, 0, core.EventAssistant, "working")
	set(hostState{total: 4 * gib, available: 300 << 20})
	b := h.start(core.StartSession{Prompt: "say:patience"})
	h.waitRoom(b.ID, true)
	h.waitEvent(b.ID, 0, core.EventState, `"queued"`)
	if q, err := h.m.Queued(ctx, b.ID); err != nil || len(q) != 1 || !strings.Contains(h.dump(b.ID), "patience") {
		t.Fatalf("%+v %v\n%s", q, err, h.dump(b.ID))
	}
	if n := h.count(b.ID, core.EventState, `"queued"`); n != 1 {
		t.Errorf("shown %d times", n)
	}
	if all, _ := h.m.List(ctx, ""); !slices.ContainsFunc(all, func(s core.Session) bool { return s.ID == b.ID && s.State == core.SessionRunning && !s.AtWork() }) {
		t.Error("counts as at work")
	}

	// Taken back and written again: that one is shown as well.
	q, _ := h.m.Queued(ctx, b.ID)
	if err := h.m.CancelQueued(ctx, b.ID, q[0].ID); err != nil {
		t.Fatal(err)
	}
	if h.waits(b.ID) {
		t.Error("waits with nothing to do")
	}
	h.waitState(b.ID, core.SessionIdle)
	if err := h.m.Send(ctx, b.ID, "say:corrected"); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(b.ID, 0, core.EventState, "say:corrected")
	// So is one written behind it.
	if err := h.m.Send(ctx, b.ID, "say:further"); err != nil {
		t.Fatal(err)
	}
	h.waitEvent(b.ID, 0, core.EventState, "say:further")
	h.waitRoom(b.ID, true)
	set(hostState{total: 4 * gib, available: 3 * gib})
	h.waitEvent(b.ID, 0, core.EventAssistant, "further")
	if strings.Contains(h.dump(b.ID), "assistant   {\"text\":\"patience") {
		t.Error("what was taken back was delivered")
	}
}

// One stop at a time: the kernel tells of a stall long after it has ended.
func TestOneStopForOneStall(t *testing.T) {
	now := time.Now()
	stalls := hostState{total: 4 * gib, available: 2 * gib, stalled10: 45}
	full := hostState{total: 4 * gib, available: 60 << 20}
	for _, x := range []struct {
		name string
		h    hostState
		last time.Time
		want bool
	}{
		{"it stalls", stalls, time.Time{}, true},
		{"it still tells of the stall", stalls, now.Add(-5 * time.Second), false},
		{"it goes on stalling", stalls, now.Add(-30 * time.Second), true},
		{"still full", full, now.Add(-5 * time.Second), true},
		{"all is well", hostState{total: 4 * gib, available: 2 * gib}, time.Time{}, false},
	} {
		if got := x.h.stopNow(x.last, now); got != x.want {
			t.Errorf("%s: %v", x.name, got)
		}
	}
}

// A session that only waited was not cut off by a restart: it goes on with
// what waits, and does not do again what it had finished.
func TestRestartWhileWaitingForRoom(t *testing.T) {
	for name, crash := range map[string]bool{"orderly": false, "crash": true} {
		t.Run(name, func(t *testing.T) {
			h, set := withServer(t, 900<<20)
			old := h.start(core.StartSession{Prompt: "say:finished"})
			h.waitState(old.ID, core.SessionIdle)
			busy := h.start(core.StartSession{Prompt: "sleep"})
			h.waitEvent(busy.ID, 0, core.EventAssistant, "working")
			h.send(old.ID, "say:second")
			fresh := h.start(core.StartSession{Prompt: "say:first"})
			h.waitRoom(old.ID, true)
			h.waitRoom(fresh.ID, true)

			if crash {
				h.crash(old.ID)
			} else {
				h.shutdown(h.m)
			}
			set(hostState{total: 4 * gib, available: 3 * gib})
			h.open()
			h.waitEvent(old.ID, 0, core.EventAssistant, "second")
			h.waitEvent(fresh.ID, 0, core.EventAssistant, "first")
			h.waitEvent(busy.ID, 0, core.EventUser, "Galactus was restarted")
			h.waitState(old.ID, core.SessionIdle)
			h.waitState(fresh.ID, core.SessionIdle)
			for _, id := range []string{old.ID, fresh.ID} {
				if n := h.count(id, core.EventUser, "Galactus was restarted"); n != 0 {
					t.Errorf("told %d times to do again what it had finished:\n%s", n, h.dump(id))
				}
			}
			if n := h.count(old.ID, core.EventAssistant, "finished"); n != 1 {
				t.Errorf("the finished request was answered %d times", n)
			}
		})
	}
}

// What is to continue after one restart, and waits when the next one comes, is
// in the queue already.
func TestCutOffWhileItWaits(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:one"})
	h.waitState(s.ID, core.SessionIdle)
	s, _ = h.store.GetSession(ctx, s.ID)
	for name, x := range map[string]struct {
		meta  sessionMeta
		queue string
		want  bool
	}{
		"at work":                {sessionMeta{Turn: "x"}, `[]`, true},
		"at work, more waits":    {sessionMeta{Turn: "x"}, `[{"text":"y"}]`, true},
		"to continue, waits":     {sessionMeta{Turn: "x", OnlyWaited: true}, `[{"text":"go on: x","continues":"x","auto":true}]`, false},
		"behind one of the user": {sessionMeta{Turn: "x", OnlyWaited: true}, `[{"text":"y"},{"text":"go on: x","continues":"x","auto":true}]`, false},
		"only waited":            {sessionMeta{OnlyWaited: true}, `[{"text":"y"}]`, false},
	} {
		if err := h.store.KVPut(ctx, kvNamespace, "queue/"+s.ID, []byte(x.queue)); err != nil {
			t.Fatal(err)
		}
		if _, got := h.m.cutOff(ctx, s, x.meta); got != x.want {
			t.Errorf("%s: cut off %v", name, got)
		}
	}
	_ = h.store.KVPut(ctx, kvNamespace, "queue/"+s.ID, []byte("[]"))
}
