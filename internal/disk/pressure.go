package disk

import (
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Holding before a disk overflows. A level alone comes too late: nine sessions
// took the last 2 GB of the server in minutes (2026-12-29). So the speed at
// which a disk fills counts as well, and the last of the space is for
// Galactus itself.

const (
	// speedOver is the time over which the speed is taken, speedLeast the
	// least of it that says anything: a build that writes for a moment does not count.
	speedOver  = time.Minute
	speedLeast = 40 * time.Second
	// fullSoon: sessions are held when the disk would be full by then.
	fullSoon = 3 * time.Minute
	// hurry: no waiting for commands to end when it would be full by then.
	hurry = 45 * time.Second
	// holdLeast: a hold for the speed lasts at least this long.
	holdLeast = time.Minute
	// lastSpace is the least free space at which every session stops.
	lastSpace = 512 << 20
	// giveUp is the free space at which the reserve is given up.
	giveUp = 256 << 20
)

// trend is what is remembered of a disk to tell where it is going.
type trend struct {
	// own is how much Galactus itself ever wrote there to move data (Guard.Copied).
	own     uint64
	samples []sample
	hold    core.DiskHold
	since   time.Time // of the hold
}

type sample struct {
	at   time.Time
	free uint64
}

// last is the space at which sessions stop at once, and on the main disk
// all of them, whatever they write to.
func last(set core.DiskSettings, total uint64) uint64 {
	return min(max(lastSpace, uint64(set.StopGB)*gib/3), total/10)
}

// enough is the space from which held sessions go on.
func enough(set core.DiskSettings, total uint64) uint64 {
	return max(min(uint64(set.StopGB+1)*gib, max(uint64(set.WarnGB), 1)*gib), last(set, total)+last(set, total)/2)
}

// look takes in a measurement and decides who is held.
func (t *trend) look(d core.DiskSpace, set core.DiskSettings, now time.Time) core.DiskPressure {
	p := core.DiskPressure{DiskSpace: d, Hold: t.hold}
	if d.Level == core.DiskUnknown {
		return p // nobody is held or let go in doubt
	}
	t.samples = append(t.samples, sample{now, d.FreeBytes + t.own})
	for len(t.samples) > 2 && now.Sub(t.samples[1].at) >= speedOver {
		t.samples = t.samples[1:]
	}
	first := t.samples[0]
	if dt := now.Sub(first.at); dt >= speedLeast && first.free > d.FreeBytes+t.own {
		p.FullIn = time.Duration(float64(d.FreeBytes) / float64(first.free-d.FreeBytes-t.own) * float64(dt))
	}
	filling := p.FullIn > 0 && p.FullIn < fullSoon
	switch {
	case d.FreeBytes < last(set, d.TotalBytes):
		p.Hold, p.Now = core.DiskHoldFiles, true
		if d.Dir == "" { // the database is on it, which everybody writes to
			p.Hold = core.DiskHoldAll
		}
	case d.Level == core.DiskFull:
		p.Hold = core.DiskHoldFiles
	case t.hold == core.DiskHoldAll || t.hold == core.DiskHoldFiles:
		p.Hold = core.DiskHoldFiles
		if d.FreeBytes >= enough(set, d.TotalBytes) {
			p.Hold = core.DiskHoldNone
		}
	case filling:
		p.Hold = core.DiskHoldWriters
	case t.hold == core.DiskHoldWriters && now.Sub(t.since) >= holdLeast:
		p.Hold = core.DiskHoldNone
	}
	p.Now = p.Now || filling && p.FullIn < hurry
	if p.Hold != t.hold {
		t.hold, t.since = p.Hold, now
	}
	return p
}

func (g *Guard) reserved() uint64 {
	if g.Reserve == "" {
		return 0
	}
	fi, err := os.Stat(g.Reserve)
	if err != nil {
		return 0
	}
	return uint64(fi.Size())
}

// keepReserve makes the reserve as soon as it holds nobody up, and gives it up
// once nearly nothing is left. By then every session was stopped, so what it
// frees is for the cleanup and the database.
func (g *Guard) keepReserve(main core.DiskPressure, set core.DiskSettings) {
	if g.Reserve == "" || main.Level == core.DiskUnknown {
		return
	}
	have := g.reserved() > 0
	defer func() {
		if have == (g.reserved() > 0) {
			return
		}
		// What Galactus itself took or gave back says nothing about the sessions.
		g.mu.Lock()
		if w := g.seen[""]; w != nil {
			w.samples = nil
		}
		g.mu.Unlock()
	}()
	switch {
	case have && main.FreeBytes < giveUp:
		if err := os.Remove(g.Reserve); err != nil && !errors.Is(err, fs.ErrNotExist) {
			g.log.Error("disk: the reserve cannot be given up", "err", err)
			return
		}
		g.log.Warn("disk: nearly nothing is free, the reserve is used", "free", GB(main.FreeBytes), "reserve", GB(g.ReserveBytes))
	case !have && main.Hold == core.DiskHoldNone && main.FreeBytes >= g.ReserveBytes+enough(set, main.TotalBytes):
		if err := allocate(g.Reserve, g.ReserveBytes); err != nil {
			os.Remove(g.Reserve)
			g.log.Warn("disk: the reserve cannot be made", "err", err)
		}
	}
}
