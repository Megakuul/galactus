package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/rmtree"
	"github.com/megakuul/galactus/internal/sandbox"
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

// projectCache is the directory with what the sessions of a project share.
func (m *Manager) projectCache(projectID string) string {
	return filepath.Join(m.cfg.CachesDir(), projectID)
}

// touchCache notes that the project's shared caches are in use.
func (r *run) touchCache() {
	dir := r.m.projectCache(r.s.ProjectID)
	if os.MkdirAll(dir, 0o700) == nil {
		now := time.Now()
		_ = os.Chtimes(dir, now, now)
	}
}

// shareGoCaches gives a process of the session the Go build cache and module
// cache of its project, which all its sessions write to (decision D86). Go
// locks them itself and checks what it downloads against go.sum.
func (r *run) shareGoCaches(spec *sandbox.Spec) {
	dir := r.m.projectCache(r.s.ProjectID)
	for _, c := range [][2]string{{"GOCACHE", "go-build"}, {"GOMODCACHE", "go-mod"}} {
		p := filepath.Join(dir, c[1])
		if os.MkdirAll(p, 0o700) != nil {
			continue // then Go uses the session's home
		}
		spec.RW = append(spec.RW, p)
		spec.Env = append(spec.Env, c[0]+"="+p)
	}
}

// projectInUse reports whether a session of the project is open. In doubt
// one is.
func (m *Manager) projectInUse(ctx context.Context, projectID string) bool {
	sessions, err := m.deps.Store.ListSessions(ctx, projectID)
	return err != nil || slices.ContainsFunc(sessions, func(s core.Session) bool { return s.State != core.SessionClosed })
}

// sweepCaches deletes what the sessions of a project shared once no session
// of it is open and none was for the time the files of sessions are kept.
func (m *Manager) sweepCaches(ctx context.Context, days int) error {
	dir := m.cfg.CachesDir()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if strings.HasPrefix(e.Name(), removingPrefix) {
			_, err := rmtree.Remove(ctx, filepath.Join(dir, e.Name()))
			errs = append(errs, err)
			continue
		}
		used, err := e.Info()
		if err != nil || time.Since(used.ModTime()) < time.Duration(days)*24*time.Hour || m.projectInUse(ctx, e.Name()) {
			continue
		}
		_, err = m.removeDir(ctx, dir, e.Name())
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
