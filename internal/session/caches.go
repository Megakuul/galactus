package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/megakuul/galactus/internal/rmtree"
)

// homeCaches are the places in a session's home where tools keep what they
// can fetch or build again.
var homeCaches = []string{
	".cache", // most of them: go-build, nix, pip, uv, yarn, pre-commit, ...
	// The private store Nix makes when it has no daemon, and its profiles.
	".local/share/nix",
	".local/state/nix",
	"go/pkg",
	".npm",
	".bun/install/cache",
	".pnpm-store",
	".local/share/pnpm",
	".yarn/berry",
	".cargo/registry",
	".cargo/git",
	".rustup",
	".gradle",
	".m2/repository",
	".nuget/packages",
	".local/share/uv",
	".local/share/virtualenv",
}

// cleanCaches deletes the caches in a session's home and nothing else. No
// process of the session may be running.
func (m *Manager) cleanCaches(ctx context.Context, id string) (freed int64, err error) {
	m.cleanup.trashMu.Lock()
	defer m.cleanup.trashMu.Unlock()
	home := filepath.Join(m.cfg.SessionsDir(), id, "home")
	var errs []error
	for _, rel := range homeCaches {
		dir, ok := within(home, rel)
		if !ok {
			continue
		}
		n, err := rmtree.Remove(ctx, dir)
		freed += n
		errs = append(errs, err)
		if ctx.Err() != nil {
			break
		}
	}
	if freed > 0 {
		m.log.Info("session: deleted the caches of a session", "session", id, "freed_mib", freed>>20)
	}
	return freed, errors.Join(errs...)
}

// within returns the path of rel below home if it exists and no directory on
// the way is a link. The agent writes there: a link could lead to the files
// of another session.
func within(home, rel string) (string, bool) {
	dir := home
	parts := strings.Split(rel, "/")
	for i, p := range append([]string{""}, parts...) {
		dir = filepath.Join(dir, p)
		fi, err := os.Lstat(dir)
		if err != nil || (i < len(parts) && !fi.IsDir()) {
			return "", false
		}
	}
	return dir, true
}
