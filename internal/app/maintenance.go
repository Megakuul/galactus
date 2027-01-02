package app

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/megakuul/galactus/internal/store"
)

// Defaults of the event retention fields of App.
const (
	// Raw events are the CLI's own unmodified output, kept for debugging an
	// adapter. Everything shown in the UI is stored as its own event kind
	// and is not pruned.
	DefaultEventRetention     = 14 * 24 * time.Hour
	DefaultEventPruneInterval = 24 * time.Hour
	DefaultMaintenanceDelay   = 5 * time.Minute

	jobLogPruneInterval = 6 * time.Hour

	shareInterval = 6 * time.Hour

	// archiveAfter is the age at which events leave the database, except the
	// archiveKeep newest of a session.
	archiveInterval = time.Hour
	archiveAfter    = 24 * time.Hour
	archiveKeep     = 500
)

// task is one periodic maintenance job owned by app.
type task struct {
	name  string
	every time.Duration
	run   func(ctx context.Context) (summary []any, err error)
}

// startMaintenance starts one goroutine per task. They end with ctx and are
// waited for in Close before the store is closed.
func (a *App) startMaintenance(ctx context.Context) {
	tasks := []task{{
		name:  "job logs",
		every: jobLogPruneInterval,
		run: func(context.Context) ([]any, error) {
			a.Nodes.PruneJobLogs()
			return nil, nil
		},
	}, {
		name:  "attachments",
		every: attachmentsPruneInterval,
		run:   a.pruneAttachments,
	}, {
		name:  "nix cache",
		every: nixCacheInterval,
		run:   a.trimNixCache,
	}, {
		name:  "project deletions",
		every: deletionInterval,
		run:   a.resumeDeletions,
	}, {
		name:  "requests to owners",
		every: 10 * time.Minute,
		run:   func(ctx context.Context) ([]any, error) { return nil, a.Approval.Tidy(ctx) },
	}}
	if a.EventRetention <= 0 || a.EventPruneInterval <= 0 || len(a.EventPruneKinds) == 0 {
		a.log.Info("maintenance: event retention is switched off")
	} else {
		tasks = append(tasks, task{
			name:  "event retention",
			every: a.EventPruneInterval,
			run:   a.pruneEvents,
		})
	}
	tasks = append(tasks, task{name: "old events", every: archiveInterval, run: a.archiveEvents})
	tasks = append(tasks, task{name: "saved states", every: shareInterval, run: a.shareSnapshots})
	for _, t := range tasks {
		a.bg.Add(1)
		go func() {
			defer a.bg.Done()
			a.loop(ctx, t)
		}()
	}
}

// loop runs t first after MaintenanceDelay and then every t.every, both with
// jitter so that the tasks of one daemon, and several daemons on one host,
// do not all hit the disk in the same second.
func (a *App) loop(ctx context.Context, t task) {
	log := a.log.With("task", t.name)
	wait := jitter(a.MaintenanceDelay)
	log.Debug("maintenance: scheduled", "first_run_in", wait.Round(time.Second), "every", t.every)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		start := time.Now()
		summary, err := t.run(ctx)
		took := time.Since(start).Round(time.Millisecond)
		switch {
		case ctx.Err() != nil:
			// Interrupted by shutdown; the next start picks it up again.
			return
		case err != nil:
			log.Error("maintenance: failed", append([]any{"error", err, "took", took}, summary...)...)
		default:
			log.Info("maintenance: done", append([]any{"took", took}, summary...)...)
		}
		timer.Reset(jitter(t.every))
	}
}

// jitter spreads d by up to 10% in either direction.
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	spread := int64(d) / 10
	if spread == 0 {
		return d
	}
	return d + time.Duration(rand.Int64N(2*spread+1)-spread)
}

// shareSnapshots takes from the saved states of sessions what the repository
// of their project has as well (decision D193).
func (a *App) shareSnapshots(ctx context.Context) ([]any, error) {
	projects, err := a.Store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	var errs []error
	for _, p := range projects {
		if err := a.Projects.ShareSnapshots(ctx, p.ID); err != nil {
			errs = append(errs, fmt.Errorf("project %s: %w", p.Slug, err))
		}
	}
	return nil, errors.Join(errs...)
}

// archiveEvents moves what sessions said and did before yesterday out of the
// database, which stays on the main disk, into files on the emptiest one
// (decision D192). The newest of every session stay, so that a chat opens at once.
func (a *App) archiveEvents(ctx context.Context) ([]any, error) {
	old := store.Archive{OlderThan: time.Now().Add(-archiveAfter), Keep: archiveKeep}
	if a.EventRetention > 0 {
		old.Short, old.Until = a.EventPruneKinds, time.Now().Add(-a.EventRetention)
	}
	before, _ := a.Store.Size(ctx)
	n, err := a.Store.ArchiveEvents(ctx, old)
	after, _ := a.Store.Size(ctx)
	return []any{"moved", n, "database_mib_before", before >> 20, "database_mib", after >> 20}, err
}

// pruneEvents deletes old events of the prunable kinds and returns the freed
// pages to the file system. The store keeps the newest event of every
// session regardless, so sequence numbers keep increasing.
func (a *App) pruneEvents(ctx context.Context) ([]any, error) {
	cutoff := time.Now().Add(-a.EventRetention)
	n, err := a.Store.PruneEvents(ctx, cutoff, a.EventPruneKinds...)
	summary := []any{"deleted", n, "older_than", cutoff.UTC().Format(time.RFC3339)}
	if err != nil {
		return summary, err
	}
	// Also without deletions: Vacuum checkpoints and truncates the WAL, and
	// converts a first-wave database to incremental auto-vacuum once.
	if err := a.Store.Vacuum(ctx); err != nil {
		return summary, err
	}
	return summary, nil
}
