// Package disk watches the free space of the control plane's data directory
// (decision D83). A full disk stops every session and the database at once,
// so the console warns early, and below a second level nothing new starts.
package disk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	// OnFull is called when space gets short of the lower limit, and not
	// again before it was above the upper one. Set it before Run.
	OnFull func(core.DiskStatus)
	// OnLow is called while space on this disk is short of the upper limit, at most once
	// an hour, to delete what can be made again. Set it before Run.
	OnLow func()
	// Places says where which kind of data is, for Usage. Set it before use.
	Places func() []Place
	// Extra lists directories on the further disks Galactus uses, one each,
	// whose used space counts in Usage. Set it before use.
	Extra func() []string

	store kv
	bus   publisher
	dir   string
	log   *slog.Logger

	mu   sync.Mutex
	last core.DiskLevel
	told bool // OnFull was called for this shortage
	// lowAt is when OnLow was called last.
	lowAt time.Time
	usage core.DiskUsage
}

func New(store kv, bus publisher, dir string, log *slog.Logger) *Guard {
	if log == nil {
		log = slog.Default()
	}
	return &Guard{Free: free, store: store, bus: bus, dir: dir, log: log, last: core.DiskOK}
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
	if st.FreeBytes, st.TotalBytes, err = g.Free(g.dir); err != nil {
		g.log.Warn("disk: free space cannot be read", "dir", g.dir, "err", err)
		return st, nil
	}
	switch {
	case st.FreeBytes < uint64(set.StopGB)*gib:
		st.Level = core.DiskFull
	case st.FreeBytes < uint64(set.WarnGB)*gib:
		st.Level = core.DiskLow
	default:
		st.Level = core.DiskOK
	}
	return st, nil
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
// start. In doubt it does not refuse.
func (g *Guard) Refuse(ctx context.Context) error {
	st, err := g.Status(ctx)
	if err != nil || st.Level != core.DiskFull {
		return nil
	}
	return fmt.Errorf("%w: %s free, and below %d GB nothing new starts. Free some space (Settings > Cleanup), or lower the limit there",
		core.ErrNoSpace, GB(st.FreeBytes), st.Settings.StopGB)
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
	g.mu.Lock()
	changed := st.Level != g.last
	g.last = st.Level
	tell := st.Level == core.DiskFull && !g.told
	switch st.Level {
	case core.DiskFull:
		g.told = true
	case core.DiskOK:
		g.told = false
	}
	low := (st.Level == core.DiskLow || st.Level == core.DiskFull) && time.Since(g.lowAt) >= lowEvery
	if low {
		g.lowAt = time.Now()
	}
	g.mu.Unlock()
	if low && g.OnLow != nil {
		g.OnLow()
	}
	if changed {
		g.log.Info("disk: free space", "level", st.Level, "free", GB(st.FreeBytes), "total", GB(st.TotalBytes))
	}
	if changed || st.Level == core.DiskLow || st.Level == core.DiskFull {
		g.bus.Publish(core.TopicDisk, st)
	}
	if tell && g.OnFull != nil {
		g.OnFull(st)
	}
}
