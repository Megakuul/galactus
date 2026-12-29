// Package disk watches the free space of the control plane's disks (decision
// D83). A full main disk stops every session and the database at once, so the
// console warns early, and below a second level nothing new starts. A further
// disk stops the sessions that have files on it, and gets nothing new.
package disk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

const (
	kvNamespace = "disk"
	kvSettings  = "settings"
	// Interval is how often Run looks.
	Interval = 30 * time.Second
	gib      = 1 << 30
	lowEvery = time.Hour
)

type kv interface {
	KVGet(ctx context.Context, ns, key string) ([]byte, error)
	KVPut(ctx context.Context, ns, key string, value []byte) error
}

type publisher interface {
	Publish(topic string, payload any)
}

type Guard struct {
	// Free reads the free and the total space of the file system with path.
	Free func(path string) (free, total uint64, err error)
	// OnFull is called when space on a disk gets short of the lower limit, and
	// not again before it was above the upper one. Set it before Run.
	OnFull func(core.DiskSpace)
	// OnLow is called while space on a disk (core.DiskSpace.Dir) is short of
	// the upper limit, at most once an hour each, to delete what can be made
	// again. Set it before Run.
	OnLow func(dir string)
	// Further lists the directories on further disks that are watched as
	// well, one each. Set it before use.
	Further func() []string
	// Name says what people call the disk with such a directory. Set it
	// before use.
	Name func(dir string) string
	// Places says where which kind of data is, for Usage. Set it before use.
	Places func() []Place
	// Extra lists directories on the further disks Galactus uses, one each,
	// whose used space counts in Usage. Set it before use.
	Extra func() []string
	// Doing says what is done about a disk (core.DiskSpace.Dir) that is short
	// (core.DiskStatus). Set it before use.
	Doing func(dir string, level core.DiskLevel) string

	store kv
	bus   publisher
	dir   string
	log   *slog.Logger

	mu    sync.Mutex
	seen  map[string]*watched // by core.DiskSpace.Dir
	usage core.DiskUsage
	// measured is what usage was made from.
	measured []Measured
}

// watched is what look remembers of a disk.
type watched struct {
	level core.DiskLevel
	told  bool // OnFull was called for this shortage
	// lowAt is when OnLow was called last.
	lowAt time.Time
}

func New(store kv, bus publisher, dir string, log *slog.Logger) *Guard {
	if log == nil {
		log = slog.Default()
	}
	return &Guard{Free: free, store: store, bus: bus, dir: dir, log: log, seen: map[string]*watched{}}
}

func (g *Guard) settings(ctx context.Context) (core.DiskSettings, error) {
	set := core.DefaultDiskSettings
	b, err := g.store.KVGet(ctx, kvNamespace, kvSettings)
	if errors.Is(err, core.ErrNotFound) {
		return set, nil
	}
	if err != nil {
		return set, err
	}
	if err := json.Unmarshal(b, &set); err != nil {
		return core.DefaultDiskSettings, fmt.Errorf("disk: stored settings: %w", err)
	}
	return set, nil
}

// Status measures now.
func (g *Guard) Status(ctx context.Context) (core.DiskStatus, error) {
	set, err := g.settings(ctx)
	if err != nil {
		return core.DiskStatus{Settings: set, Level: core.DiskUnknown}, err
	}
	st := core.DiskStatus{Settings: set, Level: core.DiskUnknown, CheckedAt: time.Now()}
	st.Level, st.FreeBytes, st.TotalBytes = g.measureDisk(g.dir, set)
	if g.Further != nil {
		for _, dir := range g.Further() {
			d := core.DiskSpace{Dir: dir, Name: dir}
			if g.Name != nil {
				d.Name = g.Name(dir)
			}
			d.Level, d.FreeBytes, d.TotalBytes = g.measureDisk(dir, set)
			st.Further = append(st.Further, d)
		}
	}
	if g.Doing != nil {
		short := func(l core.DiskLevel) bool { return l == core.DiskLow || l == core.DiskFull }
		if short(st.Level) {
			st.Doing = g.Doing("", st.Level)
		}
		for i, d := range st.Further {
			if short(d.Level) {
				st.Further[i].Doing = g.Doing(d.Dir, d.Level)
			}
		}
	}
	return st, nil
}

func (g *Guard) measureDisk(dir string, set core.DiskSettings) (level core.DiskLevel, free, total uint64) {
	free, total, err := g.Free(dir)
	switch {
	case err != nil:
		g.log.Warn("disk: free space cannot be read", "dir", dir, "err", err)
		return core.DiskUnknown, 0, 0
	case free < uint64(set.StopGB)*gib:
		level = core.DiskFull
	case free < uint64(set.WarnGB)*gib:
		level = core.DiskLow
	default:
		level = core.DiskOK
	}
	return level, free, total
}

// Keep is the lower limit in bytes: a disk with less free gets nothing new.
func (g *Guard) Keep() uint64 {
	set, err := g.settings(context.Background())
	if err != nil {
		return 0
	}
	return uint64(set.StopGB) * gib
}

// Configure stores the limits and applies them at once.
func (g *Guard) Configure(ctx context.Context, set core.DiskSettings) error {
	if err := set.Validate(); err != nil {
		return err
	}
	b, err := json.Marshal(set)
	if err != nil {
		return err
	}
	if err := g.store.KVPut(ctx, kvNamespace, kvSettings, b); err != nil {
		return err
	}
	g.look(ctx)
	return nil
}

// Refuse returns an error wrapping core.ErrNoSpace while nothing new may
// start. In doubt it does not refuse. Only the main disk counts: with room
// there, new work has a place however full the others are.
func (g *Guard) Refuse(ctx context.Context) error {
	st, err := g.Status(ctx)
	if err != nil || st.Level != core.DiskFull {
		return nil
	}
	return fmt.Errorf("%w: %s free, and below %d GB nothing new starts. Free some space (Settings > Cleanup), or lower the limit there",
		core.ErrNoSpace, GB(st.FreeBytes), st.Settings.StopGB)
}

// Room returns an error wrapping core.ErrNoSpace when n more bytes on the main
// disk would leave less free than the lower limit. In doubt it does not refuse.
func (g *Guard) Room(n int64) error {
	set, err := g.settings(context.Background())
	if err != nil {
		return nil
	}
	free, _, err := g.Free(g.dir)
	if err != nil || free >= uint64(set.StopGB)*gib+uint64(max(n, 0)) {
		return nil
	}
	return fmt.Errorf("%w: %s free, of which %d GB are kept, so this file does not fit. Free some space (Settings > Cleanup) and attach it again",
		core.ErrNoSpace, GB(free), set.StopGB)
}

// GB writes a size in GiB, as people read it.
func GB(n uint64) string { return fmt.Sprintf("%.1f GB", float64(n)/gib) }

// Run looks until ctx ends.
func (g *Guard) Run(ctx context.Context) {
	tick := time.NewTicker(Interval)
	defer tick.Stop()
	for {
		g.look(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (g *Guard) look(ctx context.Context) {
	st, err := g.Status(ctx)
	if err != nil {
		if ctx.Err() == nil {
			g.log.Warn("disk: reading the limits", "err", err)
		}
		return
	}
	disks := append([]core.DiskSpace{{Level: st.Level, FreeBytes: st.FreeBytes, TotalBytes: st.TotalBytes}}, st.Further...)
	publish := false
	var low, full []core.DiskSpace
	g.mu.Lock()
	for dir, w := range g.seen {
		if !slices.ContainsFunc(disks, func(d core.DiskSpace) bool { return d.Dir == dir }) {
			// Not in use any more, so what was said about it is over.
			publish = publish || w.level != core.DiskOK
			delete(g.seen, dir)
		}
	}
	for _, d := range disks {
		w := g.seen[d.Dir]
		if w == nil {
			w = &watched{level: core.DiskOK}
			g.seen[d.Dir] = w
		}
		short := d.Level == core.DiskLow || d.Level == core.DiskFull
		if d.Level != w.level {
			publish = true
			g.log.Info("disk: free space", "disk", d.Name, "level", d.Level, "free", GB(d.FreeBytes), "total", GB(d.TotalBytes))
		}
		publish = publish || short
		w.level = d.Level
		if d.Level == core.DiskFull && !w.told {
			w.told = true
			full = append(full, d)
		} else if d.Level == core.DiskOK {
			w.told = false
		}
		if short && time.Since(w.lowAt) >= lowEvery {
			w.lowAt = time.Now()
			low = append(low, d)
		}
	}
	g.mu.Unlock()
	if g.OnLow != nil {
		for _, d := range low {
			g.OnLow(d.Dir)
		}
	}
	if publish {
		g.bus.Publish(core.TopicDisk, st)
	}
	if g.OnFull != nil {
		for _, d := range full {
			g.OnFull(d)
		}
	}
}
