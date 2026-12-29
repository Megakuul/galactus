package session

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/sandbox"
)

// How many sessions work at once (R6.1), and what they may do to the server
// they run on (R6.3).
//
// Memory is what a server runs out of; processors are shared, and sessions
// weigh less there than galactusd (package sandbox). So it is measured what a
// session at work needs, and a turn begins only when that much is left beside
// what those at work are still going to take. Otherwise its message stays in
// the queue and goes out by itself. Whoever talks to a session goes first,
// and what Galactus started on its own leaves room for one more.
//
// Commands an agent runs on the server instead of on a machine are counted
// when they are heavy. Before the server runs out of memory the largest of
// them is stopped, and told why, so that neither the kernel nor thrashing
// takes everybody down with it.

// serverPoll is how often the server is looked at; 0 switches all of this off.
var serverPoll = 5 * time.Second

// hostNow reads what the server has left. Tests set it before the manager.
var hostNow = readHost

const (
	// needDefault is what a session counts as needing until needSamples have
	// been measured. An agent CLI takes 200 to 600 MiB.
	needDefault = 600 << 20
	needLeast   = 200 << 20
	needSamples = 5
	keepSamples = 60

	// From here a command counts as heavy work.
	heavyCPU    = time.Minute
	heavyMemory = 1 << 30
	// stoppable is the least memory that is worth stopping a command for.
	stoppable = 300 << 20

	// stalledMost is the share of time in which everything waited for memory
	// from which on nothing further begins, in percent over a minute;
	// stalledDanger that, over ten seconds, of a server about to stand still.
	stalledMost   = 15
	stalledDanger = 40
	// busyMost is the share of time in which something waited for a processor
	// from which on no idea starts by itself, in percent over five minutes.
	busyMost = 80

	// delegateWait and userWait bound how long a delegate waits, whose
	// session waits for it, and a user, while there is memory at all.
	delegateWait = time.Minute
	userWait     = 5 * time.Minute

	loadDays = 7
	kvLoad   = "server-load"

	// stallFades is how long the kernel's ten second average still tells of a
	// stall that has ended, with the time a stopped command has to go.
	stallFades = 20 * time.Second
)

// hostState is what the server has left.
type hostState struct {
	total, available uint64
	// Percent of time lost to a shortage: all of it to memory over 10 and 60
	// seconds, some of it to processors over five minutes.
	stalled10, stalled60, busy300 float64
}

func readHost() (hostState, bool) {
	var h hostState
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return h, false
	}
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) >= 2 {
			n, _ := strconv.ParseUint(f[1], 10, 64)
			switch f[0] {
			case "MemTotal:":
				h.total = n << 10
			case "MemAvailable:":
				h.available = n << 10
			}
		}
	}
	h.stalled10, h.stalled60, _ = pressure("/proc/pressure/memory", "full")
	_, _, h.busy300 = pressure("/proc/pressure/cpu", "some")
	return h, h.total > 0 && h.available > 0
}

// pressure reads a file of the kernel's stall information, zeros without it.
func pressure(file, kind string) (avg10, avg60, avg300 float64) {
	b, _ := os.ReadFile(file)
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if len(f) < 4 || f[0] != kind {
			continue
		}
		v := func(s string) float64 {
			_, n, _ := strings.Cut(s, "=")
			x, _ := strconv.ParseFloat(n, 64)
			return x
		}
		return v(f[1]), v(f[2]), v(f[3])
	}
	return 0, 0, 0
}

// reserve stays free for galactusd and what else runs on the server.
func (h hostState) reserve() uint64 { return max(256<<20, h.total/16) }

// danger: the server is about to stand still.
func (h hostState) danger() bool { return h.nearlyFull() || h.stalled10 >= stalledDanger }

// stopNow: a command has to go. What the last stop brought shows in the free
// memory at once, in the stalls only later: nothing is stopped for a stall
// that is over.
func (h hostState) stopNow(last, now time.Time) bool {
	return h.nearlyFull() || h.danger() && now.Sub(last) >= stallFades
}

func (h hostState) nearlyFull() bool { return h.available < max(128<<20, h.total/24) }

// rank says who goes first when there is room for one.
type rank int

const (
	rankInsists  rank = iota // the user said "now"
	rankDelegate             // a session waits for it
	rankUser
	rankContinues // picks up what was cut off
	rankAuto      // nobody asked for it just now
)

type waiter struct {
	run   *run
	rank  rank
	since time.Time
}

// capacity is the manager's record of the server. Its lock is taken before
// that of a run, never while holding one.
type capacity struct {
	mu      sync.Mutex
	host    func() (hostState, bool)
	waiting map[string]waiter
	// entering are the sessions let in whose turn has not begun yet.
	entering map[string]bool
	// memory is what each session takes now, peak the most since its turn
	// began, without its heavy commands.
	memory, peak map[string]uint64
	// wrote is what each session wrote to disks lately: every look counts a
	// tenth less than the next. total is what each process wrote so far.
	wrote     map[string]float64
	total     map[*sandbox.Process]uint64
	procs     map[*sandbox.Process]*run
	heavy     map[string]bool // keys of the commands counted already
	load      loadRecord
	dirty     bool
	stoppedAt time.Time // the last command that was stopped
	jobs      int       // on machines within loadDays
	jobsAt    time.Time
}

// loadRecord is what was measured, stored over restarts.
type loadRecord struct {
	// Peaks are what the latest turns needed at most, oldest first.
	Peaks []uint64  `json:"peaks,omitempty"`
	Days  []loadDay `json:"days,omitempty"`
}

type loadDay struct {
	Day      string         `json:"day"`
	Most     int            `json:"most,omitempty"` // sessions at work at once
	Heavy    int            `json:"heavy,omitempty"`
	Stopped  int            `json:"stopped,omitempty"`
	Programs map[string]int `json:"programs,omitempty"`
}

func newCapacity() *capacity {
	return &capacity{host: hostNow, waiting: map[string]waiter{}, entering: map[string]bool{}, memory: map[string]uint64{},
		peak: map[string]uint64{}, wrote: map[string]float64{}, total: map[*sandbox.Process]uint64{}, procs: map[*sandbox.Process]*run{}, heavy: map[string]bool{}}
}

// today returns the record of the day, and forgets those that are too old.
func (c *capacity) today(now time.Time) *loadDay {
	day := now.UTC().Format(time.DateOnly)
	if n := len(c.load.Days); n == 0 || c.load.Days[n-1].Day != day {
		c.load.Days = append(c.load.Days, loadDay{Day: day})
	}
	first := now.UTC().AddDate(0, 0, 1-loadDays).Format(time.DateOnly)
	c.load.Days = slices.DeleteFunc(c.load.Days, func(d loadDay) bool { return d.Day < first })
	return &c.load.Days[len(c.load.Days)-1]
}

// need is what a session at work takes: what four of five turns got by with.
func (c *capacity) need(h hostState) uint64 {
	n := uint64(needDefault)
	if len(c.load.Peaks) >= needSamples {
		s := slices.Sorted(slices.Values(c.load.Peaks))
		n = s[(len(s)*4-1)/5]
	}
	return max(needLeast, min(n, h.total/2))
}

// free is what is left once those at work have grown to their usual size.
func (c *capacity) free(h hostState, working []string) int64 {
	free := int64(h.available) - int64(h.reserve())
	need := c.need(h)
	for _, id := range working {
		if m := c.memory[id]; m < need {
			free -= int64(need - m)
		}
	}
	return free
}

// carries is how many sessions can work at once with what else runs now.
func (c *capacity) carries(h hostState, working []string) int {
	if h.stalled60 >= stalledMost {
		return max(1, len(working))
	}
	n := len(working)
	free, need := c.free(h, working), int64(c.need(h))
	if free >= 0 {
		n += int(free / need)
	} else {
		n -= int((-free + need - 1) / need)
	}
	return max(1, n)
}

// workingBeside are the sessions at work, without one. Those that wait for
// an answer of the user count: their process keeps its memory.
func (m *Manager) workingBeside(id string) []string {
	m.mu.Lock()
	runs := make([]*run, 0, len(m.runs))
	for _, r := range m.runs {
		runs = append(runs, r)
	}
	m.mu.Unlock()
	var out []string
	for _, r := range runs {
		if r.id == id || !r.isReady() {
			continue
		}
		r.mu.Lock()
		at := r.turn != nil || len(r.tasks) > 0 || r.selfTurn
		r.mu.Unlock()
		if at || m.capacity.entering[r.id] {
			out = append(out, r.id)
		}
	}
	return out
}

func (r *run) isReady() bool {
	select {
	case <-r.ready:
		return r.err == nil
	default:
		return false
	}
}

// admits decides about one session. The caller holds c.mu.
func (m *Manager) admits(w waiter, h hostState, now time.Time) bool {
	c := m.capacity
	working := m.workingBeside(w.run.id)
	if len(working) == 0 {
		return true // waiting would not make it any better
	}
	if h.danger() {
		return false
	}
	waited := now.Sub(w.since)
	if w.rank == rankInsists || w.rank == rankDelegate && waited >= delegateWait {
		return true
	}
	need := int64(c.need(h))
	if w.rank == rankUser && waited >= userWait && int64(h.available)-int64(h.reserve()) >= need {
		return true
	}
	if h.stalled60 >= stalledMost {
		return false
	}
	if w.rank == rankAuto {
		need *= 2 // the user finds room as well
	}
	need -= int64(min(c.memory[w.run.id], uint64(need))) // its process is there already
	return c.free(h, working) >= need
}

// room reports whether the message at the head of the queue may begin a turn
// now. If not, the session is woken when it may. It is asked by the session's
// own goroutine right before next.
func (r *run) room() bool {
	if !r.diskRoom() {
		return false
	}
	if serverPoll <= 0 {
		return true
	}
	c := r.m.capacity
	c.mu.Lock()
	defer c.mu.Unlock()
	r.mu.Lock()
	idle := r.closed || r.attached || len(r.queue) == 0 || (r.hold && !r.moving)
	free := r.moving || r.meta.Pause != nil // the last turn of a session, which ends it
	k := rankUser
	if !idle && !free {
		k = r.rankLocked(r.queue[0])
	}
	r.mu.Unlock()
	if idle || free {
		c.leave(r)
		return true // next knows what to do
	}
	h, ok := c.host()
	if !ok {
		return true
	}
	now := time.Now()
	w, waits := c.waiting[r.id]
	if !waits {
		w = waiter{run: r, since: now}
	}
	w.rank = k
	first := !slices.ContainsFunc(c.inOrder(), func(o waiter) bool {
		return o.run != r && (o.rank < w.rank || o.rank == w.rank && o.since.Before(w.since))
	})
	if (first || k <= rankDelegate) && r.m.admits(w, h, now) {
		c.leave(r)
		c.entering[r.id] = true
		delete(c.peak, r.id)
		n := 1 + len(r.m.workingBeside(r.id))
		if d := c.today(now); n > d.Most {
			d.Most, c.dirty = n, true
		}
		return true
	}
	c.waiting[r.id] = w
	if !waits {
		r.setWaits(true)
		r.note(fmt.Sprintf("waiting for room: the server has none for one more session beside those at work (%d). This one starts by itself as soon as there is.",
			len(r.m.workingBeside(r.id))), map[string]any{"waits_for_room": true})
	}
	r.waitsLongerNote("message queued; it is delivered when the server has room")
	return false
}

// waitsLongerNote records that the session only waits, and says of each
// message that waits with it, also one written meanwhile, that it does.
func (r *run) waitsLongerNote(detail string) {
	r.mu.Lock()
	if only := len(r.tasks) == 0 && !r.selfTurn; r.meta.OnlyWaited != only {
		r.meta.OnlyWaited = only
		r.saveMetaLocked()
	}
	unseen := slices.DeleteFunc(slices.Clone(r.queue), func(q message) bool { return q.Auto || q.Noted || q.Shown || q.handoff || q.Pause })
	r.mu.Unlock()
	for _, q := range unseen {
		r.noteQueued(detail, q)
	}
}

// mark says in a list from the store which sessions wait.
func (c *capacity) mark(all []core.Session) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range all {
		_, all[i].WaitsForRoom = c.waiting[all[i].ID]
	}
}

// rankLocked needs r.mu.
func (r *run) rankLocked(msg message) rank {
	switch {
	case msg.Now:
		return rankInsists
	case r.meta.DelegateOf != "":
		return rankDelegate
	case msg.FollowUp:
		return rankAuto
	case r.meta.IdeaAuto && (msg.Auto || r.meta.Work.Asked == ""):
		return rankAuto // nobody has written to it yet
	case msg.Auto:
		return rankContinues
	}
	return rankUser
}

// inOrder are those that wait, who goes first first.
func (c *capacity) inOrder() []waiter {
	out := make([]waiter, 0, len(c.waiting))
	for _, w := range c.waiting {
		out = append(out, w)
	}
	slices.SortFunc(out, func(a, b waiter) int { return cmp.Or(int(a.rank-b.rank), a.since.Compare(b.since)) })
	return out
}

// leave: the session does not wait any more. The caller holds c.mu.
func (c *capacity) leave(r *run) {
	if _, ok := c.waiting[r.id]; ok {
		delete(c.waiting, r.id)
		r.setWaits(false)
	}
}

// leaveIfEmpty: the last message that waited was taken back.
func (c *capacity) leaveIfEmpty(r *run) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r.mu.Lock()
	empty := len(r.queue) == 0
	r.mu.Unlock()
	if empty {
		c.leave(r)
	}
}

func (r *run) setWaits(on bool) { r.update(func(s *core.Session) { s.WaitsForRoom = on }) }

// entered is called when next has begun the turn, or found nothing to do.
func (c *capacity) entered(r *run) {
	c.mu.Lock()
	delete(c.entering, r.id)
	c.mu.Unlock()
}

// turnMeasured takes down what the turn that ended needed, and wakes those
// that wait: there may be room now.
func (c *capacity) turnMeasured(r *run) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.peak[r.id]; p > 0 {
		c.load.Peaks = append(c.load.Peaks, p)
		if n := len(c.load.Peaks) - keepSamples; n > 0 {
			c.load.Peaks = slices.Clone(c.load.Peaks[n:])
		}
		delete(c.peak, r.id)
		c.dirty = true
	}
	c.wake()
}

func (c *capacity) wake() {
	for _, w := range c.waiting {
		w.run.kick()
	}
}

// stopWaiting ends the wait of a session the user stopped before its turn
// began, and reports whether it did wait.
func (r *run) stopWaiting() bool {
	c := r.m.capacity
	c.mu.Lock()
	_, ok := c.waiting[r.id]
	ok = r.m.diskHolds.leave(r.id) || ok
	if ok {
		r.update(func(s *core.Session) { s.WaitsForRoom, s.WaitsForDisk = false, false })
		r.mu.Lock()
		r.hold = true
		r.mu.Unlock()
		c.leave(r)
	}
	c.mu.Unlock()
	if ok {
		r.holdWith("stopped while it waited for room on the server. Its message is kept and goes out with your next one")
	}
	return ok
}

func (c *capacity) forget(r *run) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.leave(r)
	r.m.diskHolds.leave(r.id)
	delete(c.wrote, r.id)
	for _, m := range []map[string]uint64{c.memory, c.peak} {
		delete(m, r.id)
	}
	delete(c.entering, r.id)
	c.wake()
}

func (c *capacity) watch(r *run, p *sandbox.Process) {
	c.mu.Lock()
	c.procs[p] = r
	c.mu.Unlock()
}

func (c *capacity) unwatch(p *sandbox.Process) {
	c.mu.Lock()
	delete(c.procs, p)
	delete(c.total, p)
	c.mu.Unlock()
}

// watchServer measures the sessions until galactusd stops.
func (m *Manager) watchServer(every time.Duration) {
	defer m.wg.Done()
	c := m.capacity
	if b, err := m.deps.Store.KVGet(context.Background(), kvNamespace, kvLoad); err == nil {
		c.mu.Lock()
		if json.Unmarshal(b, &c.load) != nil {
			c.load = loadRecord{}
		}
		c.mu.Unlock()
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	saved := time.Now()
	for {
		select {
		case <-m.stop:
			m.saveLoad()
			return
		case <-tick.C:
		}
		m.lookAtServer()
		if time.Since(saved) > 5*time.Minute {
			saved = time.Now()
			m.saveLoad()
		}
	}
}

func (m *Manager) saveLoad() {
	c := m.capacity
	c.mu.Lock()
	b, err := json.Marshal(c.load)
	dirty := c.dirty
	c.dirty = false
	c.mu.Unlock()
	if !dirty || err != nil {
		return
	}
	if err := m.deps.Store.KVPut(context.Background(), kvNamespace, kvLoad, b); err != nil {
		m.log.Warn("session: what was measured of the server cannot be stored", "err", err)
	}
}

// running is a command of a session on the server.
type running struct {
	sandbox.Command
	run  *run
	proc *sandbox.Process
}

func (m *Manager) lookAtServer() {
	c := m.capacity
	h, ok := c.host()
	table, err := sandbox.Look()
	if !ok || err != nil {
		return
	}
	c.mu.Lock()
	memory, light := map[string]uint64{}, map[string]uint64{}
	alive := map[string]bool{}
	var commands []running
	for id := range c.wrote {
		if c.wrote[id] *= 0.9; c.wrote[id] < 4096 {
			delete(c.wrote, id)
		}
	}
	for p, r := range c.procs {
		u := p.Usage(table)
		if u.WrittenBytes > c.total[p] { // less when a child ended just now
			c.wrote[r.id] += float64(u.WrittenBytes - c.total[p])
			c.total[p] = u.WrittenBytes
		}
		memory[r.id] += u.MemoryBytes
		light[r.id] += u.MemoryBytes
		for _, x := range u.Commands {
			commands = append(commands, running{x, r, p})
			if x.CPU < heavyCPU && x.MemoryBytes < heavyMemory && !c.heavy[x.Key] {
				continue
			}
			light[r.id] -= min(x.MemoryBytes, light[r.id])
			alive[x.Key] = true
			if !c.heavy[x.Key] {
				c.count(x.Name, false)
				m.log.Info("session: heavy work on the server", "session", r.id, "command", x.Name, "cpu", x.CPU, "memory_mib", x.MemoryBytes>>20)
			}
		}
	}
	c.heavy = alive
	c.memory = memory
	for id, n := range light {
		c.peak[id] = max(c.peak[id], n)
	}
	var stop *running
	if h.stopNow(c.stoppedAt, time.Now()) {
		for i := range commands {
			if x := &commands[i]; x.MemoryBytes >= stoppable && (stop == nil || x.MemoryBytes > stop.MemoryBytes) {
				stop = x
			}
		}
		if stop != nil {
			if !c.heavy[stop.Key] {
				c.count(stop.Name, false)
				c.heavy[stop.Key] = true
			}
			c.count(stop.Name, true)
			c.stoppedAt = time.Now()
		}
	}
	trim := len(c.waiting) > 0
	c.wake()
	c.mu.Unlock()
	if stop != nil {
		m.stopCommand(*stop, h)
	}
	if trim {
		m.trimIdle()
	}
}

// count takes a heavy command down. The caller holds c.mu.
func (c *capacity) count(name string, stopped bool) {
	d := c.today(time.Now())
	c.dirty = true
	if stopped {
		d.Stopped++
		return
	}
	d.Heavy++
	if d.Programs == nil {
		d.Programs = map[string]int{}
	}
	d.Programs[name]++
}

func (m *Manager) stopCommand(x running, h hostState) {
	short := fmt.Sprintf("the server was running out of memory (%d MiB left)", h.available>>20)
	if !h.nearlyFull() {
		short = "the server stood still for lack of memory"
	}
	why := fmt.Sprintf("galactus: this command was stopped, because %s and it took %d MiB. "+
		"The server only has room for the agents. Run it on a machine instead: galactus run -- <command>", short, x.MemoryBytes>>20)
	if err := x.proc.Stop(x.Command, why); err != nil {
		return // it has ended meanwhile
	}
	m.log.Warn("session: stopped heavy work, the server was running out of memory", "session", x.run.id, "command", x.Name, "memory_mib", x.MemoryBytes>>20, "available_mib", h.available>>20)
	x.run.note(fmt.Sprintf("stopped a command of the agent (%s): %s and it took %d MiB. The agent was told to run it on a machine.", x.Name, short, x.MemoryBytes>>20),
		map[string]any{"stopped_command": x.Name})
}

// trimIdle ends the process that has been at rest the longest, while others
// wait for its memory. Its conversation goes on with the next message.
func (m *Manager) trimIdle() {
	m.mu.Lock()
	runs := make([]*run, 0, len(m.runs))
	for _, r := range m.runs {
		runs = append(runs, r)
	}
	m.mu.Unlock()
	var oldest *run
	var last time.Time
	for _, r := range runs {
		if !r.isReady() {
			continue
		}
		r.mu.Lock()
		if r.proc != nil && r.turn == nil && len(r.tasks) == 0 && !r.selfTurn && !r.attached && len(r.queue) == 0 {
			if t := r.proc.lastOutput(); oldest == nil || t.Before(last) {
				oldest, last = r, t
			}
		}
		r.mu.Unlock()
	}
	if oldest != nil {
		select {
		case oldest.trim <- struct{}{}:
		default:
		}
	}
}

// Room says why the server cannot take on one more session that nobody asked
// for just now, "" if it can.
func (m *Manager) Room() string {
	if serverPoll <= 0 {
		return ""
	}
	c := m.capacity
	c.mu.Lock()
	defer c.mu.Unlock()
	h, ok := c.host()
	if !ok {
		return ""
	}
	working := m.workingBeside("")
	switch {
	case len(working) == 0:
		return ""
	case len(c.waiting) > 0:
		return "other sessions wait for room on the server"
	case h.danger() || h.stalled60 >= stalledMost || c.free(h, working) < 2*int64(c.need(h)):
		return "the server is short of memory"
	case h.busy300 >= busyMost:
		return "the server's processors are busy"
	}
	return ""
}

// ServerLoad is what was measured of the server, nil if nothing is.
func (m *Manager) ServerLoad(ctx context.Context) *core.ServerLoad {
	if serverPoll <= 0 {
		return nil
	}
	c := m.capacity
	c.mu.Lock()
	defer c.mu.Unlock()
	h, ok := c.host()
	if !ok {
		return nil
	}
	now := time.Now()
	c.today(now)
	working := m.workingBeside("")
	out := &core.ServerLoad{Carries: c.carries(h, working), Working: len(working), Waiting: len(c.waiting),
		SessionBytes: c.need(h), Measured: len(c.load.Peaks) >= needSamples, Days: loadDays, Programs: []core.HeavyProgram{}}
	programs := map[string]int{}
	for _, d := range c.load.Days {
		out.Most = max(out.Most, d.Most)
		out.Heavy += d.Heavy
		out.Stopped += d.Stopped
		for k, n := range d.Programs {
			programs[k] += n
		}
	}
	for k, n := range programs {
		out.Programs = append(out.Programs, core.HeavyProgram{Name: k, Count: n})
	}
	slices.SortFunc(out.Programs, func(a, b core.HeavyProgram) int { return cmp.Or(b.Count-a.Count, strings.Compare(a.Name, b.Name)) })
	out.Programs = out.Programs[:min(len(out.Programs), 8)]
	if now.Sub(c.jobsAt) > 5*time.Minute {
		if n, err := m.deps.Store.CountJobs(ctx, now.Add(-loadDays*24*time.Hour)); err == nil {
			c.jobs, c.jobsAt = n, now
		}
	}
	out.Jobs = c.jobs
	return out
}
