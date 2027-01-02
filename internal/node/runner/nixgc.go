package runner

import (
	"github.com/megakuul/galactus/internal/nixgc"
	"github.com/megakuul/galactus/internal/proto"
)

// Nix garbage
//
// Everything a job has nix build or download lands in the machine's own
// /nix/store, outside the workspace. Its dev shell is kept by a root in the
// workspace; the rest, and the dev shell once the workspace is gone, is
// garbage that nix keeps until somebody collects it. Nobody did, and the
// machines ran full of it. Nix's own collector removes only what no root
// (system, profile, dev shell, `result` link) and no running process uses.

// Nix is the nix binary jobs use; empty where there is none.
func (r *Runner) Nix() string { return r.nix }

// NixDisk is what is free on the disk that holds the Nix store.
func NixDisk() (free, total uint64, ok bool) { return diskSpace(nixgc.StoreDir) }

// NixGarbageDue is how much garbage to collect with this much free: nothing
// while three times the reserve is free (at most 30 GiB), else enough for
// five times, so that it is not due again at once.
func NixGarbageDue(free, total uint64) uint64 {
	keep := proto.DiskReserve(total)
	if free >= 3*keep {
		return 0
	}
	return 5*keep - free
}
