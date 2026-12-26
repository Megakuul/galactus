package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
// process of the session may be running; with ifIdle that is checked, and
// nothing happens if one is.
func (m *Manager) cleanCaches(ctx context.Context, id string, ifIdle bool) (freed int64, err error) {
	m.cleanup.trashMu.Lock()
	defer m.cleanup.trashMu.Unlock()
	base := filepath.Join(m.cfg.SessionsDir(), id)
	// Moved away at once, so that a process that starts meanwhile finds
	// either all of them or none.
	gone := filepath.Join(base, removingPrefix+"caches")
	freed, err = rmtree.Remove(ctx, gone)
	if err != nil {
		return freed, err
	}
	move := func() error {
		var errs []error
		for i, rel := range homeCaches {
			dir, ok := within(filepath.Join(base, "home"), rel)
			if !ok {
				continue
			}
			err := os.MkdirAll(gone, 0o700)
			if err == nil {
				err = os.Rename(dir, filepath.Join(gone, strconv.Itoa(i)))
			}
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	}
	if ifIdle {
		err = m.whileIdle(id, move)
	} else {
		err = move()
	}
	n, rmErr := rmtree.Remove(ctx, gone)
	if freed += n; freed > 0 {
		m.log.Info("session: deleted the caches of a session", "session", id, "freed_mib", freed>>20)
	}
	return freed, errors.Join(err, rmErr)
}

// startProcess starts a process of the session and counts it while it runs.
func (r *run) startProcess(spec sandbox.Spec) (*sandbox.Process, error) {
	project := r.s.ProjectID
	r.m.countProcess(r.id, project, 1)
	// The caches may have been deleted since the spec was made.
	r.makeGoCaches()
	if r.nix != nil {
		_ = r.nix.makeDirs()
	}
	p, err := r.m.sb.Start(spec)
	if err != nil {
		r.m.countProcess(r.id, project, -1)
		return nil, err
	}
	r.m.capacity.watch(r, p)
	go func() {
		<-p.Done()
		r.m.capacity.unwatch(p)
		r.m.countProcess(r.id, project, -1)
	}()
	return p, nil
}

// owedFor is how long a project whose caches could not be deleted for a
// shortage has them deleted when its last process ends. The guard asks again
// every hour while space is short, so this ends with the shortage.
const owedFor = 65 * time.Minute

// cleanOwed deletes the shared caches of a project in the background.
func (m *Manager) cleanOwed(projectID string) {
	go func() {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return
		}
		m.wg.Add(1)
		m.mu.Unlock()
		defer m.wg.Done()
		ctx, cancel := m.stopContext()
		defer cancel()
		freed, err := m.cleanProjectCache(ctx, m.cfg.CachesDir(), projectID)
		if err != nil && ctx.Err() == nil {
			m.log.Warn("session: deleting the caches of a project while space is short", "project", projectID, "err", err)
			return
		}
		m.log.Info("session: deleted the caches of a project now at rest, for space is short", "project", projectID, "freed_mib", freed>>20)
	}()
}

func (m *Manager) countProcess(sessionID, projectID string, n int) {
	c := m.cleanup
	c.busyMu.Lock()
	defer c.busyMu.Unlock()
	if c.busy == nil {
		c.busy = map[string]int{}
	}
	for _, id := range []string{sessionID, projectID} {
		if c.busy[id] += n; c.busy[id] == 0 {
			delete(c.busy, id)
			if at, ok := c.owed[id]; ok {
				delete(c.owed, id)
				if time.Since(at) < owedFor {
					m.cleanOwed(id)
				}
			}
		}
	}
}

// whileIdle calls do, which must be quick, unless the session or project has
// a process running. None starts meanwhile.
func (m *Manager) whileIdle(id string, do func() error) error {
	m.cleanup.busyMu.Lock()
	defer m.cleanup.busyMu.Unlock()
	if m.cleanup.busy[id] > 0 {
		return nil
	}
	return do()
}

// CleanCaches deletes every cache nobody is using: those in the homes of
// sessions, and what the sessions of a project share, where no process runs.
// It goes on when ctx ends, until the manager stops.
func (m *Manager) CleanCaches(context.Context) (core.CacheCleanup, error) {
	return m.cleanUnused(func(string) bool { return true })
}

// KeepFree is storage.Disks.KeepFree for what sessions and projects keep.
func (m *Manager) KeepFree(bytes func() uint64) { m.disks.KeepFree(bytes) }

// CleanDisk is CleanCaches for what is on one disk (core.DiskSpace.Dir):
// deleting the caches on the others would not help it. What a project at work
// shares goes when its last process ends.
func (m *Manager) CleanDisk(_ context.Context, disk string) (core.CacheCleanup, error) {
	onIt := func(path string) bool { return m.disks.On(path) == disk }
	// First, so that a project coming to rest meanwhile is not missed.
	entries, _ := os.ReadDir(m.cfg.CachesDir())
	m.cleanup.busyMu.Lock()
	if m.cleanup.owed == nil {
		m.cleanup.owed = map[string]time.Time{}
	}
	for _, e := range entries {
		if !onIt(filepath.Join(m.cfg.CachesDir(), e.Name())) {
			continue
		}
		delete(m.cleanup.owed, e.Name())
		if m.cleanup.busy[e.Name()] > 0 {
			m.cleanup.owed[e.Name()] = time.Now()
		}
	}
	m.cleanup.busyMu.Unlock()
	return m.cleanUnused(onIt)
}

// cleanUnused deletes the unused caches of the sessions and projects whose
// directory is wanted.
func (m *Manager) cleanUnused(want func(path string) bool) (core.CacheCleanup, error) {
	var out core.CacheCleanup
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return out, errClosing
	}
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()
	ctx, cancel := m.stopContext()
	defer cancel()

	names := func(dir string) []string {
		entries, _ := os.ReadDir(dir)
		var out []string
		for _, e := range entries {
			if !strings.HasPrefix(e.Name(), removingPrefix) && want(filepath.Join(dir, e.Name())) {
				out = append(out, e.Name())
			}
		}
		return out
	}
	var errs []error
	for _, id := range names(m.cfg.SessionsDir()) {
		if !sessionDirRE.MatchString(id) {
			continue
		}
		n, err := m.cleanCaches(ctx, id, true)
		out.FreedBytes += n
		errs = append(errs, err)
		m.cleanup.busyMu.Lock()
		if m.cleanup.busy[id] > 0 {
			out.AtWork++
		}
		m.cleanup.busyMu.Unlock()
	}
	dir := m.cfg.CachesDir()
	for _, id := range names(dir) {
		n, err := m.cleanProjectCache(ctx, dir, id)
		out.FreedBytes += n
		errs = append(errs, err)
	}
	m.log.Info("session: deleted the caches nobody uses", "freed_mib", out.FreedBytes>>20, "sessions_at_work", out.AtWork)
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	return out, errors.Join(errs...)
}

func (m *Manager) cleanProjectCache(ctx context.Context, dir, id string) (freed int64, err error) {
	m.cleanup.trashMu.Lock()
	defer m.cleanup.trashMu.Unlock()
	gone := filepath.Join(dir, removingPrefix+id)
	if freed, err = m.disks.Remove(ctx, gone); err != nil {
		return freed, err
	}
	err = m.whileIdle(id, func() error { return os.Rename(filepath.Join(dir, id), gone) })
	n, rmErr := m.disks.Remove(ctx, gone)
	return freed + n, errors.Join(err, rmErr)
}

// CacheDirs lists the caches in the homes of sessions, for measuring them.
func (m *Manager) CacheDirs() []string {
	var dirs []string
	entries, _ := os.ReadDir(m.cfg.SessionsDir())
	for _, e := range entries {
		for _, rel := range homeCaches {
			if dir, ok := within(filepath.Join(m.cfg.SessionsDir(), e.Name(), "home"), rel); ok {
				dirs = append(dirs, dir)
			}
		}
	}
	return dirs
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

// makeCache makes that directory unless it exists, on the disk with the most
// room.
func (m *Manager) makeCache(projectID string) (string, error) {
	dir := m.projectCache(projectID)
	return dir, m.disks.Mkdir(dir)
}

// touchCache notes that the project's shared caches are in use.
func (r *run) touchCache() {
	if dir, err := r.m.makeCache(r.s.ProjectID); err == nil {
		now := time.Now()
		_ = os.Chtimes(dir, now, now)
	}
}

// shareGoCaches gives a process of the session the Go build cache and module
// cache of its project, which all its sessions write to (decision D86). Go
// locks them itself and checks what it downloads against go.sum.
func (r *run) shareGoCaches(spec *sandbox.Spec) {
	r.makeGoCaches()
	for name, dir := range r.goCaches() {
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			continue // then Go uses the session's home
		}
		spec.RW = append(spec.RW, dir)
		spec.Env = append(spec.Env, name+"="+dir)
	}
}

// goCaches are the shared Go caches by the variable that names them.
func (r *run) goCaches() map[string]string {
	dir := r.m.projectCache(r.s.ProjectID)
	return map[string]string{"GOCACHE": filepath.Join(dir, "go-build"), "GOMODCACHE": filepath.Join(dir, "go-mod")}
}

func (r *run) makeGoCaches() {
	if _, err := r.m.makeCache(r.s.ProjectID); err != nil {
		return
	}
	for _, dir := range r.goCaches() {
		_ = os.MkdirAll(dir, 0o700)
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
			_, err := m.disks.Remove(ctx, filepath.Join(dir, e.Name()))
			errs = append(errs, err)
			continue
		}
		// The time is that of the directory itself, not of the link to
		// another disk; without that disk the link's has to do.
		used, err := os.Stat(filepath.Join(dir, e.Name()))
		if err != nil {
			used, err = e.Info()
		}
		if err != nil || time.Since(used.ModTime()) < time.Duration(days)*24*time.Hour || m.projectInUse(ctx, e.Name()) {
			continue
		}
		_, err = m.removeDir(ctx, dir, e.Name())
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
