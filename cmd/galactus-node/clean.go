package main

import (
	"context"
	"time"

	"github.com/megakuul/galactus/internal/nixgc"
	"github.com/megakuul/galactus/internal/node/runner"
)

const (
	// defaultWorkspaceAge is how long a workspace nobody uses is kept. It
	// holds only a copy of the project and caches: the next job of its
	// session makes it again.
	defaultWorkspaceAge = 7 * 24 * time.Hour

	cleanEvery      = time.Hour
	cleanEveryShort = 10 * time.Minute // while the disk is nearly full
	// A collection walks the whole store, so one that did not help is not
	// repeated soon; and a helper that just started has jobs coming.
	nixGCPause = 6 * time.Hour
	nixGCDelay = 10 * time.Minute
	nixGCLimit = time.Hour
)

// cleaner removes what jobs left on this machine, so that it does not run
// full: workspaces by age, by budget and when the disk is short, and garbage
// in the Nix store.
type cleaner struct {
	workDir string
	budget  int64
	maxAge  time.Duration
	idle    func() bool   // no job is running
	missing func() uint64 // to free until the disk's reserve is free again
	// nixDue is how much Nix garbage to collect; nil without nix.
	nixDue     func() uint64
	collectNix func(ctx context.Context, most uint64) (string, error)
	logf       func(string, ...any)

	lastClean time.Time
	nextNix   time.Time
	ranNix    bool // nextNix is no longer the delay after the start
}

func newCleaner(r *runner.Runner, workDir string, budget int64, maxAge time.Duration, logf func(string, ...any)) *cleaner {
	c := &cleaner{
		workDir: workDir, budget: budget, maxAge: maxAge, logf: logf,
		idle:    func() bool { return len(r.Jobs()) == 0 },
		missing: func() uint64 { return runner.DiskMissing(workDir) },
		nextNix: time.Now().Add(nixGCDelay),
	}
	if nix := r.Nix(); nix != "" {
		c.nixDue = func() uint64 {
			free, total, ok := runner.NixDisk()
			if !ok {
				return 0
			}
			return runner.NixGarbageDue(free, total)
		}
		c.collectNix = func(ctx context.Context, most uint64) (string, error) {
			ctx, cancel := context.WithTimeout(ctx, nixGCLimit)
			defer cancel()
			return nixgc.Collect(ctx, nix, most)
		}
	}
	return c
}

func (c *cleaner) run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		c.step(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// step is one look, every minute. Nix garbage goes first: nobody misses it,
// while a workspace that is removed has to be built again. So on a disk that is
// nearly full already when the helper starts, it does not wait for nixGCDelay.
func (c *cleaner) step(ctx context.Context, now time.Time) {
	if !now.Before(c.nextNix) || (!c.ranNix && c.missing() > 0) {
		c.nix(ctx, now)
	}
	missing := c.missing()
	// A full disk may be full of other things: no walk every minute.
	wait := cleanEvery
	if missing > 0 {
		wait = cleanEveryShort
	}
	if now.Sub(c.lastClean) < wait {
		return
	}
	c.lastClean = now
	ws, err := runner.GC(c.workDir, runner.GCOptions{Budget: c.budget, Free: int64(missing), MaxAge: c.maxAge})
	if err != nil {
		c.logf("workspace garbage collection: %v", err)
	}
	removed := false
	for _, u := range ws {
		switch {
		case u.Removed:
			removed = true
			c.logf("workspace %s removed: %s, not used since %s (kept for %s, within %s together, less when the disk is nearly full)",
				u.ID, mib(u.Bytes), u.LastUsed.Local().Format(time.DateTime), c.maxAge, mib(c.budget))
		case u.Err != nil:
			c.logf("workspace %s could not be removed: %v", u.ID, u.Err)
		}
	}
	// Their dev shells are garbage now: worth another collection soon.
	if removed && c.nextNix.After(now.Add(nixGCDelay)) {
		c.nextNix = now
	}
}

func (c *cleaner) nix(ctx context.Context, now time.Time) {
	if c.nixDue == nil {
		return
	}
	due := c.nixDue()
	// A job may use something it had built without a root for it, so
	// collecting waits for the jobs, until the disk is nearly full: then they
	// would fail anyway.
	if due == 0 || (!c.idle() && c.missing() == 0) {
		return
	}
	c.nextNix, c.ranNix = now.Add(nixGCPause), true
	summary, err := c.collectNix(ctx, due)
	if err != nil {
		c.logf("collecting garbage in the Nix store: %v", err)
		return
	}
	c.logf("the disk was short of space: garbage in the Nix store collected: %s", summary)
}
