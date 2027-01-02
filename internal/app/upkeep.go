package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/deploy"
	"github.com/megakuul/galactus/internal/disk"
	"github.com/megakuul/galactus/internal/nixgc"
	"github.com/megakuul/galactus/internal/storage"
)

const (
	// Nix remembers every flake it fetched for galactusd, which are those of
	// machines that were installed, and never forgets one.
	nixCacheMost     = 2 << 30
	nixCacheInterval = 24 * time.Hour
)

// nixStore is what keeps the server's own Nix store small; nil without nix.
func (a *App) nixStore() *disk.NixStore {
	nix, err := exec.LookPath("nix-store")
	if err != nil {
		return nil
	}
	if _, err := os.Stat(nixgc.StoreDir); err != nil {
		return nil
	}
	return disk.NewNixStore(a.Disk, nixgc.StoreDir, func(ctx context.Context) (uint64, error) {
		summary, err := nixgc.Collect(ctx, nix, 0)
		if err != nil {
			return 0, err
		}
		freed, ok := nixgc.Freed(summary)
		if !ok {
			a.log.Warn("disk: nix did not say how much it freed", "said", summary)
		}
		return freed, nil
	}, a.Deployments.Installing)
}

// upkeep is what the console says about what is cleaned by itself. Each line
// is read from the limit that is in force.
func (a *App) upkeep(ctx context.Context) ([]core.CleanLimit, *core.StoreCleanup) {
	out := []core.CleanLimit{}
	add := func(name, limit string) { out = append(out, core.CleanLimit{Name: name, Limit: limit}) }
	if set, err := a.Sessions.CleanupSettings(ctx); err == nil {
		after := "as soon as the session is closed"
		if d := set.FolderDays; d > 0 {
			after = days(d) + " after the session is closed"
		}
		add("Files of closed sessions, and caches their project shares", after+". Conversations and work that is nowhere else stay")
	}
	add("Output of jobs", fmt.Sprintf("after %s, and the oldest above %d MB", days(int(a.Nodes.JobLogMaxAge/(24*time.Hour))), a.Nodes.JobLogDirBytes>>20))
	if a.EventRetention > 0 {
		add("Raw output of agents, for finding faults", "after "+days(int(a.EventRetention/(24*time.Hour))))
	}
	add("Logs of deployments", fmt.Sprintf("the last %d of a project in a cluster stay", deploy.KeepDeployments))
	add("Logs of installed machines", fmt.Sprintf("the last %d stay", deploy.KeepMachines))
	for _, l := range a.cfg.SystemLimits {
		add(l.Name, l.Limit)
	}
	if a.nixGarbage == nil {
		return out, nil
	}
	st, err := a.nixGarbage.Status(ctx)
	if err != nil {
		a.log.Warn("disk: reading the last collection of the Nix store", "err", err)
		return out, nil
	}
	if c := a.updateCollected(); c.At.After(st.At) {
		st.At, st.FreedBytes, st.Error = c.At, c.FreedBytes, ""
	}
	return out, &st
}

// updateCollected is the last collection of the server's own update, which
// makes one after each new version (nix/self-update.sh).
func (a *App) updateCollected() (out core.StoreCleanup) {
	var status struct {
		Collected struct {
			At   time.Time `json:"at"`
			Said string    `json:"said"`
		} `json:"collected"`
	}
	b, err := os.ReadFile(a.cfg.UpdateStatusFile)
	if err != nil || json.Unmarshal(b, &status) != nil {
		return out
	}
	freed, ok := nixgc.Freed(status.Collected.Said)
	if !ok {
		return out
	}
	return core.StoreCleanup{At: status.Collected.At, FreedBytes: freed}
}

func days(n int) string {
	if n == 1 {
		return "a day"
	}
	return fmt.Sprintf("%d days", n)
}

// leftovers are the temporary files and folders of work that a stop of
// galactusd cut off. Each is made below its directory under a name of its own,
// and nothing ever looks for it again.
var leftovers = []string{
	".sync-*", ".format-*", ".index-*", ".global-config-*", ".galactus-probe-*",
	"projects/.look-*", "projects/*/.relink-*", "projects/*/look/.tmp-*",
	// Of a fetch. Git removes them only when it prunes, which is off in these
	// repositories (D193).
	"projects/*/repo.git/objects/pack/tmp_*", "projects/*/repo.git/objects/pack/.tmp-*",
	"projects/*/repo.git/objects/[0-9a-f][0-9a-f]/tmp_obj_*",
	"projects/*/snapshots/*.git/objects/pack/tmp_*", "projects/*/snapshots/*.git/objects/pack/.tmp-*",
	"projects/*/snapshots/*.git/objects/[0-9a-f][0-9a-f]/.tmp-*",
	"packed/*/.tmp-*", "artifacts/*/upload-*", "attachments/*/*/.upload-*",
	"deploy/*/.tmp-*", "deploy/known_hosts/.pin-*", "settings/.*.tmp-*",
}

// clearLeftovers removes them. Called before any work begins.
func (a *App) clearLeftovers(disks *storage.Disks) {
	for _, pattern := range leftovers {
		left, _ := filepath.Glob(filepath.Join(a.cfg.DataDir, pattern))
		for _, path := range left {
			if err := disks.RemoveBelow(a.ctx, path); err != nil {
				a.log.Warn("disk: a leftover of interrupted work stays", "path", path, "err", err)
			}
		}
	}
}

// trimNixCache deletes what nix remembers of flakes once it is large. It
// fetches again what it needs.
func (a *App) trimNixCache(ctx context.Context) ([]any, error) {
	dir := filepath.Join(a.cfg.DataDir, ".cache", "nix")
	if storage.Size(ctx, dir) <= nixCacheMost || a.Deployments.Installing() {
		return nil, ctx.Err()
	}
	return []any{"deleted", dir}, os.RemoveAll(dir)
}
