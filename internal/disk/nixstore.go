package disk

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

const (
	kvStore = "nix-store"

	storeEvery = time.Minute
	storeLimit = time.Hour
	// A collection reads the whole store, which a small server feels. So it
	// is not repeated soon when it gave little, unless space got shorter by a
	// level since.
	storePause      = 30 * time.Minute // it helped, or failed while space is short
	storePauseShort = 2 * time.Hour    // it gave little, and space is short
	storePauseIdle  = 6 * time.Hour    // it gave little, and nothing is short yet
	storeWorthwhile = 256 << 20
)

// How short space is on the disk with the store, as in core.StoreCleanup.Stage.
const (
	stageRoom = iota
	stageEarly
	stageWarn
	stageStop
)

// NixStore collects the garbage in the server's own Nix store before space
// gets short (decision D208). Left to itself Nix does that weekly, or below a
// level at which Galactus has long stopped starting anything.
type NixStore struct {
	Guard *Guard // its limits and its Free
	Dir   string // the store
	// Collect deletes all garbage and returns how much that freed.
	Collect func(ctx context.Context) (uint64, error)
	// Busy reports work that uses what Nix does not know to be in use. It is
	// waited for.
	Busy func() bool

	now func() time.Time
	log *slog.Logger

	mu      sync.Mutex
	running bool
}

func NewNixStore(g *Guard, dir string, collect func(context.Context) (uint64, error), busy func() bool) *NixStore {
	return &NixStore{Guard: g, Dir: dir, Collect: collect, Busy: busy, now: time.Now, log: g.log}
}

// Run looks every minute until ctx ends.
func (n *NixStore) Run(ctx context.Context) {
	tick := time.NewTicker(storeEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			n.look(ctx)
		}
	}
}

// begin is the free space below which garbage is collected: twice the warning
// level, before files of sessions are moved for room (internal/diskroom), but
// no more of a small disk than it can have free.
func begin(set core.DiskSettings, total uint64) uint64 {
	warn := uint64(max(set.WarnGB, set.StopGB, 2)) * gib
	return min(2*warn, warn+total/5)
}

func stage(set core.DiskSettings, free, total uint64) int {
	switch {
	case free < uint64(set.StopGB)*gib:
		return stageStop
	case free < uint64(set.WarnGB)*gib:
		return stageWarn
	case free < begin(set, total):
		return stageEarly
	}
	return stageRoom
}

func (n *NixStore) look(ctx context.Context) {
	set, err := n.Guard.settings(ctx)
	if err != nil {
		return // the guard says so
	}
	free, total, err := n.Guard.Free(n.Dir)
	if err != nil || total == 0 {
		return
	}
	st := stage(set, free, total)
	last, err := n.last(ctx)
	if err != nil || !due(last, st, n.now()) || n.Busy != nil && n.Busy() {
		return
	}
	n.setRunning(true)
	defer n.setRunning(false)
	n.log.Info("disk: collecting garbage in the Nix store", "free", GB(free), "total", GB(total))
	cctx, cancel := context.WithTimeout(ctx, storeLimit)
	defer cancel()
	freed, err := n.Collect(cctx)
	if ctx.Err() != nil {
		return // cut off by a stop; the next start looks again
	}
	now := core.StoreCleanup{At: n.now().UTC(), FreedBytes: freed, Stage: st}
	if err != nil {
		now.Error = err.Error()
		n.log.Warn("disk: collecting garbage in the Nix store", "err", err)
	} else {
		n.log.Info("disk: collected garbage in the Nix store", "freed", GB(freed))
	}
	b, err := json.Marshal(now)
	if err == nil {
		err = n.Guard.store.KVPut(ctx, kvNamespace, kvStore, b)
	}
	if err != nil {
		n.log.Warn("disk: noting the collection of the Nix store", "err", err)
	}
}

func due(last core.StoreCleanup, stage int, now time.Time) bool {
	if stage == stageRoom {
		return false
	}
	pause := storePauseIdle
	switch {
	case last.At.IsZero() || stage > last.Stage || last.At.After(now):
		return true
	case last.FreedBytes >= storeWorthwhile, last.Error != "" && stage >= stageWarn:
		pause = storePause
	case stage >= stageWarn:
		pause = storePauseShort
	}
	return now.Sub(last.At) >= pause
}

func (n *NixStore) last(ctx context.Context) (out core.StoreCleanup, err error) {
	b, err := n.Guard.store.KVGet(ctx, kvNamespace, kvStore)
	if errors.Is(err, core.ErrNotFound) {
		return out, nil
	}
	if err == nil && json.Unmarshal(b, &out) != nil {
		out = core.StoreCleanup{} // as if there had been none
	}
	return out, err
}

func (n *NixStore) setRunning(v bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.running = v
}

// Status is the last collection, and the level at which the next one comes.
func (n *NixStore) Status(ctx context.Context) (core.StoreCleanup, error) {
	out, err := n.last(ctx)
	if err != nil {
		return out, err
	}
	set, err := n.Guard.settings(ctx)
	if err != nil {
		return out, err
	}
	if _, total, err := n.Guard.Free(n.Dir); err == nil {
		out.BelowBytes = begin(set, total)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	out.Running = n.running
	return out, nil
}
