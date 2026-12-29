package session

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Holding sessions before a disk overflows. The guard (package disk) says how
// a disk is doing; here it is decided which sessions that concerns and how
// they stop: between two tool calls where there is time, with what cut them
// off at the head of their queue. They wait like sessions for which the server
// has no room (capacity.go), which also survives a restart, and are let go one
// after the other once there is space.

const (
	// holdGrace is how long a command may go on before the turn is stopped
	// in the middle of it.
	holdGrace = 30 * time.Second
	// writerShare: a session that wrote less than this part of what all wrote
	// lately is not what fills the disk.
	writerShare = 0.05
	// holdClean is how often unused caches are deleted while sessions wait.
	holdClean = 5 * time.Minute
)

// releaseEvery is the least time between two sessions let go, so that they
// do not fill the disk together again. Tests shorten it.
var releaseEvery = 15 * time.Second

const diskContinuePrompt = "Galactus stopped you because the server's disk was about to fill up. There is room again. The conversation is kept; " +
	"files you already changed are as you left them, and commands that were running were stopped. Check the state of the working tree, start again what was stopped, and continue. " +
	"Run what writes much with `galactus run` instead of here. The message you were working on was:\n\n"

type diskHolds struct {
	mu       sync.Mutex
	byDisk   map[string]*diskHold // by core.DiskSpace.Dir
	waiting  map[string]bool      // sessions with something to do that wait
	released time.Time
}

type diskHold struct {
	core.DiskPressure
	writers map[string]bool
	freed   map[string]bool // let go since space came back
	cleaned time.Time
}

// concerns reports whether the session must not write now.
func (h *diskHold) concerns(r *run) bool {
	if h.freed[r.id] {
		return false
	}
	switch h.Hold {
	case core.DiskHoldAll:
		return true
	case core.DiskHoldFiles:
		return r.filesOn(h.Dir)
	case core.DiskHoldWriters:
		return h.writers[r.id]
	}
	return false
}

func (r *run) filesOn(disk string) bool {
	return slices.ContainsFunc([]string{r.base, r.dir, r.m.projectCache(r.s.ProjectID)},
		func(dir string) bool { return r.m.disks.On(dir) == disk })
}

func (m *Manager) liveRuns() []*run {
	m.mu.Lock()
	runs := make([]*run, 0, len(m.runs))
	for _, r := range m.runs {
		runs = append(runs, r)
	}
	m.mu.Unlock()
	return slices.DeleteFunc(runs, func(r *run) bool { return !r.isReady() })
}

// HoldDisk takes in how a disk is doing. It is called with every look of the
// guard and returns at once.
func (m *Manager) HoldDisk(p core.DiskPressure) {
	runs := m.liveRuns()
	var writers map[string]bool
	if p.Hold == core.DiskHoldWriters {
		writers = m.capacity.writers(runs, p.Dir) // its lock comes first
	}
	d := &m.diskHolds
	d.mu.Lock()
	h := d.byDisk[p.Dir]
	if p.Gone {
		delete(d.byDisk, p.Dir)
		runs = slices.DeleteFunc(runs, func(r *run) bool { return !d.waiting[r.id] })
		d.mu.Unlock()
		for _, r := range runs {
			r.kick()
		}
		return
	}
	if p.Hold == core.DiskHoldNone {
		if h != nil {
			m.letGoLocked(h, runs)
		}
		d.mu.Unlock()
		return
	}
	if h == nil {
		h = &diskHold{}
		if d.byDisk == nil {
			d.byDisk = map[string]*diskHold{}
		}
		d.byDisk[p.Dir] = h
	}
	if h.Hold != p.Hold {
		m.log.Warn("session: sessions are held, a disk is filling up", "disk", p.Name, "free_mib", p.FreeBytes>>20, "full_in", p.FullIn, "who", p.Hold)
	}
	h.DiskPressure, h.freed = p, nil
	for id := range writers {
		if h.writers == nil {
			h.writers = map[string]bool{}
		}
		h.writers[id] = true
	}
	clean := time.Since(h.cleaned) >= holdClean
	if clean {
		h.cleaned = time.Now()
	}
	stop := slices.DeleteFunc(runs, func(r *run) bool { return !h.concerns(r) })
	d.mu.Unlock()
	for _, r := range stop {
		r.stopForDisk(p.Now)
	}
	if clean {
		go func() {
			if _, err := m.CleanDisk(context.Background(), p.Dir); err != nil && !m.isClosed() {
				m.log.Warn("session: deleting caches while sessions are held", "disk", p.Dir, "err", err)
			}
		}()
		select {
		case m.cleanup.wake <- struct{}{}:
		default:
		}
	}
}

// letGoLocked lets the next session go on. The caller holds diskHolds.mu.
func (m *Manager) letGoLocked(h *diskHold, runs []*run) {
	d := &m.diskHolds
	if time.Since(d.released) < releaseEvery {
		return
	}
	runs = slices.DeleteFunc(runs, func(r *run) bool { return !d.waiting[r.id] || !h.concerns(r) })
	if len(runs) == 0 {
		delete(d.byDisk, h.Dir)
		return
	}
	next := slices.MinFunc(runs, func(a, b *run) int { return a.session().UpdatedAt.Compare(b.session().UpdatedAt) })
	if h.freed == nil {
		h.freed = map[string]bool{}
	}
	h.freed[next.id] = true
	d.released = time.Now()
	next.kick()
}

// diskRoom reports whether the message at the head of the queue may begin a
// turn as far as the disks are concerned. If not, the session is woken when it may.
func (r *run) diskRoom() bool {
	r.mu.Lock()
	idle := r.closed || r.attached || len(r.queue) == 0 || r.hold || r.moving || r.meta.Pause != nil
	r.mu.Unlock()
	d := &r.m.diskHolds
	d.mu.Lock()
	var held *diskHold
	if !idle {
		for _, h := range d.byDisk {
			if h.concerns(r) {
				held = h
			}
		}
	}
	was := d.waiting[r.id]
	if held == nil {
		delete(d.waiting, r.id)
		d.mu.Unlock()
		if was {
			r.update(func(s *core.Session) { s.WaitsForRoom, s.WaitsForDisk = false, false })
		}
		return true
	}
	if d.waiting == nil {
		d.waiting = map[string]bool{}
	}
	d.waiting[r.id] = true
	text := holdText(held.DiskPressure)
	d.mu.Unlock()
	if !was {
		r.update(func(s *core.Session) { s.WaitsForRoom, s.WaitsForDisk = true, true })
		r.note(text, map[string]any{"waits_for_room": true, "waits_for_disk": true})
	}
	r.waitsLongerNote("message queued; it is delivered when the server's disk has room")
	return false
}

func holdText(p core.DiskPressure) string {
	which := "the server's disk"
	if p.Dir != "" {
		which += " " + p.Name
	}
	why := fmt.Sprintf("has only %.1f GB left", float64(p.FreeBytes)/(1<<30))
	if p.Hold == core.DiskHoldWriters {
		why = fmt.Sprintf("would be full in about %s at the speed it fills now (%.1f GB left)", p.FullIn.Round(10*time.Second), float64(p.FreeBytes)/(1<<30))
	}
	return "held: " + which + " " + why + ". The agent is stopped and nothing is lost; the session continues by itself, with its queue, when there is room."
}

// leave: the session does not wait for a disk any more; it reports whether it did.
func (d *diskHolds) leave(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	was := d.waiting[id]
	delete(d.waiting, id)
	return was
}

func (d *diskHolds) mark(all []core.Session) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range all {
		if d.waiting[all[i].ID] {
			all[i].WaitsForRoom, all[i].WaitsForDisk = true, true
		}
	}
}

// stopForDisk stops what the session is doing: at once with now or when it
// is between two commands, else as soon as it is or its time is over.
func (r *run) stopForDisk(now bool) {
	r.mu.Lock()
	busy := r.turn != nil || r.selfTurn || len(r.tasks) > 0
	if !busy || r.closed || r.attached || r.moving || r.meta.Pause != nil || r.waiting && !now {
		r.mu.Unlock()
		return
	}
	if r.holdAsked.IsZero() || time.Since(r.holdAsked) > 5*holdGrace {
		r.holdAsked = time.Now()
	}
	if len(r.openTools) > 0 && !now && time.Since(r.holdAsked) < holdGrace {
		r.mu.Unlock()
		return // toolSeen or the next look does it
	}
	r.holdAsked = time.Time{}
	if t := r.turn; t != nil {
		r.mu.Unlock()
		t.once.Do(func() {
			t.forDisk.Store(true)
			close(t.interrupt)
		})
		return
	}
	work := r.meta.Turn
	r.mu.Unlock()
	if !r.holding.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer r.holding.Store(false)
		msg := r.afterHold(work)
		r.stopProc(true)
		if _, err := r.enqueue(msg, true); err != nil {
			r.m.log.Warn("session: what a held session was doing cannot be kept", "session", r.id, "err", err)
		}
	}()
}

// afterHold is the prompt that picks up what a hold cut off.
func (r *run) afterHold(work string) message {
	return message{ID: core.NewID(), Time: time.Now(), Text: diskContinuePrompt + firstNonEmpty(work, "(it is further up in this conversation)") + "\n" + r.lostAgents(), Continues: work, Auto: true}
}

// toolSeen keeps track of the commands in progress, those of sub-agents
// too, and stops a turn that is to be held once there is none.
func (r *run) toolSeen(e core.Event) {
	var d struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if json.Unmarshal(e.Data, &d) != nil || d.ID == "" || agentTool(d.Name) {
		return
	}
	r.mu.Lock()
	if e.Kind == core.EventToolUse {
		if r.openTools == nil {
			r.openTools = map[string]bool{}
		}
		r.openTools[d.ID] = true
	} else {
		delete(r.openTools, d.ID)
	}
	stop := len(r.openTools) == 0 && !r.holdAsked.IsZero() && time.Since(r.holdAsked) < holdGrace
	r.mu.Unlock()
	if stop {
		r.stopForDisk(false)
	}
}

// writers are the sessions with files on the disk that wrote a good part of
// what was written lately; all of them where that cannot be told.
func (c *capacity) writers(runs []*run, disk string) map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	var sum float64
	on := slices.DeleteFunc(slices.Clone(runs), func(r *run) bool { return !r.filesOn(disk) })
	for _, r := range on {
		sum += c.wrote[r.id]
	}
	out := map[string]bool{}
	for _, r := range on {
		if sum < 1<<20 || c.wrote[r.id] >= writerShare*sum {
			out[r.id] = true
		}
	}
	return out
}
