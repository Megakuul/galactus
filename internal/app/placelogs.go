package app

import (
	"context"
	"path/filepath"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/storage"
)

const (
	// placeFor is what a start of galactusd waits for at most, placeMost what
	// is likely to be copied in it. Less than placeLeast is not worth a move.
	placeFor   = 15 * time.Second
	placeMost  = 1 << 30
	placeLeast = 16 << 20
)

// placeShared puts what belongs to no single project or session on the
// emptiest disk (decision D196). It runs before the services that write there
// start: they write at any time, so there is no later moment to move it. The
// logs of deployments stay: an installation of a machine writes there from a
// unit of its own, which outlives galactusd and reaches no further disk.
func (a *App) placeShared(cfg config.Config, disks *storage.Disks) {
	ctx, cancel := context.WithTimeout(context.Background(), placeFor)
	defer cancel()
	for _, dir := range []string{cfg.JobLogsDir(), filepath.Join(cfg.DataDir, "deploy", "cluster"), filepath.Join(cfg.DataDir, "attachments")} {
		// Without its disk galactusd starts all the same, with an empty one.
		if err := disks.Usable(ctx, dir); err != nil {
			a.log.Warn("disks: a directory is not as it was", "dir", dir, "err", err)
			continue
		}
		to := disks.Emptier()
		if to == "" || disks.On(dir) != "" {
			continue
		}
		if n := storage.Size(ctx, dir); n < placeLeast || n > placeMost {
			continue
		}
		if err := place(ctx, disks, dir, to); err != nil {
			a.log.Warn("disks: a directory stays where it is", "dir", dir, "err", err)
			continue
		}
		a.log.Info("disks: moved to the emptiest disk", "dir", dir, "disk", to)
	}
}

func place(ctx context.Context, disks *storage.Disks, dir, to string) error {
	m, err := disks.Begin(ctx, dir, to, 4<<30)
	if err != nil {
		return err
	}
	err = m.Swap(ctx)
	// Also when the time is over: only the copy or the old directory goes.
	if _, eerr := m.End(context.WithoutCancel(ctx)); err == nil {
		err = eerr
	}
	return err
}
