package session

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/storage"
)

// Making room by hand (decision D195): what each session and project takes
// on each disk, and for a session to delete what can be made again or to pack
// it. A packed session is paused and its files are in one archive
// (storage.Pack) on the emptiest disk, at <data>/packed/<session>. The events
// stay, so the console shows it as before; its files are back before anything
// runs in it.

// disposer (Projects): what can be deleted from a working tree.
type disposer interface {
	Disposable(ctx context.Context, projectID, checkoutID string) (temp, assets int64, err error)
	Dispose(ctx context.Context, projectID, checkoutID string, assets bool) (int64, error)
	// TreeDirs are the working tree and the copy of its Git objects.
	TreeDirs(ctx context.Context, projectID, checkoutID string) (tree, snapshot string)
}

// packRecord is what is stored of a packed session.
type packRecord struct {
	At time.Time `json:"at"`
	// Bytes is what the files took, Tree where the working tree was, relative
	// to the data directory ("" for one that another session uses too).
	Bytes int64  `json:"bytes"`
	Tree  string `json:"tree,omitempty"`
	Done  bool   `json:"done,omitempty"`
	// Starting: the user wants it back, so a restart of galactusd goes on.
	Starting bool `json:"starting,omitempty"`
}

type rescue struct {
	mu     sync.Mutex
	packs  map[string]*packRecord
	busy   map[string]core.PackState // being packed or unpacked right now
	errors map[string]string
}

// errPacked: nothing can run in it now.
var errPacked = fmt.Errorf("this session is packed; start it again first: %w", core.ErrConflict)

func (m *Manager) packDir(id string) string { return filepath.Join(m.cfg.DataDir, "packed", id) }

// packState tells what a session is for the list.
func (x *rescue) state(id string) core.PackState {
	x.mu.Lock()
	defer x.mu.Unlock()
	if s := x.busy[id]; s != "" {
		return s
	}
	switch p := x.packs[id]; {
	case p == nil:
		return core.PackNone
	case p.Done:
		return core.PackPacked
	}
	return core.PackPartly
}

func (x *rescue) set(id string, p *packRecord) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.packs == nil {
		x.packs = map[string]*packRecord{}
	}
	if p == nil {
		delete(x.packs, id)
	} else {
		x.packs[id] = p
	}
}

func (x *rescue) mark(all []core.Session) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for i := range all {
		all[i].Packed = x.packs[all[i].ID] != nil
	}
}

func (m *Manager) savePack(ctx context.Context, id string, p *packRecord) error {
	meta, err := m.loadMeta(ctx, id)
	if err != nil {
		return err
	}
	meta.Pack = p
	if err := m.saveMeta(ctx, id, meta); err != nil {
		return err
	}
	m.rescue.set(id, p)
	return nil
}

// ---------------------------------------------------------------- the sizes

// SessionRoom says what the actions would free. It measures now.
func (m *Manager) SessionRoom(ctx context.Context, id string) (core.SessionRoom, error) {
	s, err := m.deps.Store.GetSession(ctx, id)
	if err != nil {
		return core.SessionRoom{}, err
	}
	out := core.SessionRoom{SessionID: id, State: s.State, Pack: m.rescue.state(id), Shared: m.shared(ctx, s)}
	m.rescue.mu.Lock()
	out.PackError = m.rescue.errors[id]
	m.rescue.mu.Unlock()
	if out.Pack != core.PackNone {
		if rec := m.packed(id); rec != nil {
			out.PackBytes = rec.Bytes
		}
		out.ArchiveBytes = storage.Size(ctx, m.packDir(id))
		return out, nil
	}
	base := filepath.Join(m.cfg.SessionsDir(), id)
	for _, rel := range homeCaches {
		if dir, ok := within(filepath.Join(base, "home"), rel); ok {
			out.CleanBytes += storage.Size(ctx, dir)
		}
	}
	files := storage.Size(ctx, base)
	var tree, saved int64
	if d, ok := m.deps.Projects.(disposer); ok && !out.Shared {
		temp, assets, err := d.Disposable(ctx, s.ProjectID, s.Checkout())
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return out, err
		}
		dir, snap := d.TreeDirs(ctx, s.ProjectID, s.Checkout())
		out.AssetBytes = assets
		tree, saved = storage.Size(ctx, dir), storage.Size(ctx, snap)
		if s.State != core.SessionClosed { // text shrinks to a third, what Git and pictures keep hardly
			out.ArchiveBytes = max(0, tree-temp-assets)*3/4 + assets
		}
		out.CleanBytes += temp
	}
	if s.State != core.SessionClosed {
		out.PackBytes = files + tree + saved
		out.ArchiveBytes += max(0, files-out.CleanBytes) / 3
	}
	return out, ctx.Err()
}

// ------------------------------------------------------------- the actions

// StorageDo does one of the actions. Packing and starting again go on when it
// has returned; the list shows how far they are.
func (m *Manager) StorageDo(ctx context.Context, id string, what core.StorageAction) (freed int64, err error) {
	s, err := m.deps.Store.GetSession(ctx, id)
	if err != nil {
		return 0, err
	}
	switch what {
	case core.StorageClean, core.StorageAsset:
		freed, err = m.dispose(ctx, s, what == core.StorageAsset)
	case core.StoragePack:
		err = m.pack(ctx, s)
	case core.StorageUnpack:
		err = m.Resume(ctx, id)
	default:
		err = core.ErrInvalid
	}
	return freed, err
}

func (m *Manager) dispose(ctx context.Context, s core.Session, assets bool) (freed int64, err error) {
	if m.rescue.state(s.ID) != core.PackNone {
		return 0, errPacked
	}
	d, ok := m.deps.Projects.(disposer)
	if !ok {
		return 0, core.ErrInvalid
	}
	if m.shared(ctx, s) {
		return 0, fmt.Errorf("another session works in the same files: %w", core.ErrConflict)
	}
	err = m.WhileResting(ctx, []string{s.ID}, 0, func() error {
		ctx := context.WithoutCancel(ctx)
		if !assets {
			if freed, err = m.cleanCaches(ctx, s.ID, false); err != nil {
				return err
			}
		}
		n, err := d.Dispose(ctx, s.ProjectID, s.Checkout(), assets)
		freed += n
		if errors.Is(err, fs.ErrNotExist) {
			err = nil // it has no working tree any more
		}
		return err
	})
	if errors.Is(err, core.ErrConflict) {
		err = fmt.Errorf("it is working right now; pause it first, or pack it, which stops it: %w", core.ErrConflict)
	}
	return freed, err
}

// beginPack notes that something is being done with a packed session.
func (m *Manager) beginPack(id string, as core.PackState) error {
	x := &m.rescue
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.busy[id] != "" {
		return fmt.Errorf("this session is being packed or unpacked: %w", core.ErrConflict)
	}
	if x.busy == nil {
		x.busy, x.errors = map[string]core.PackState{}, map[string]string{}
	}
	x.busy[id] = as
	delete(x.errors, id)
	return nil
}

func (m *Manager) endPack(id string, err error) {
	x := &m.rescue
	x.mu.Lock()
	delete(x.busy, id)
	if err != nil {
		x.errors[id] = err.Error()
	}
	x.mu.Unlock()
	if err != nil && !m.isClosed() {
		m.log.Warn("session: packing or unpacking a session", "session", id, "err", err)
	}
}

// inBackground runs what packs or unpacks a session, until galactusd stops.
func (m *Manager) inBackground(id string, do func(ctx context.Context) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		m.endPackLater(id)
		return errClosing
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		ctx, cancel := m.stopContext()
		defer cancel()
		m.endPack(id, do(ctx))
	}()
	return nil
}

func (m *Manager) endPackLater(id string) {
	m.rescue.mu.Lock()
	delete(m.rescue.busy, id)
	m.rescue.mu.Unlock()
}

func (m *Manager) pack(ctx context.Context, s core.Session) error {
	switch state := m.rescue.state(s.ID); {
	case state == core.PackPacked:
		return nil
	case s.State == core.SessionClosed:
		return fmt.Errorf("the session is closed; its files are deleted by themselves: %w", core.ErrConflict)
	}
	if err := m.beginPack(s.ID, core.PackPacking); err != nil {
		return err
	}
	if m.rescue.state(s.ID) == core.PackPacking && m.packed(s.ID) == nil {
		if err := m.Pause(ctx, s.ID); err != nil {
			m.endPackLater(s.ID)
			return err
		}
	}
	return m.inBackground(s.ID, func(ctx context.Context) error { return m.packFiles(ctx, s.ID) })
}

func (m *Manager) packed(id string) *packRecord {
	m.rescue.mu.Lock()
	defer m.rescue.mu.Unlock()
	return m.rescue.packs[id]
}

func (m *Manager) packFiles(ctx context.Context, id string) error {
	// Until the agent has written down where it is.
	for {
		s, err := m.deps.Store.GetSession(ctx, id)
		if err != nil {
			return err
		}
		if s.State == core.SessionPaused {
			break
		}
		if s.State == core.SessionClosed {
			return errors.New("the session was closed meanwhile")
		}
		if meta, err := m.loadMeta(ctx, id); err == nil && meta.Pause == nil {
			return errors.New("the session was resumed meanwhile")
		}
		select {
		case <-ctx.Done():
			return errors.New("Galactus was restarted before the session was packed")
		case <-time.After(200 * time.Millisecond):
		}
	}
	s, err := m.deps.Store.GetSession(ctx, id)
	if err != nil {
		return err
	}
	return m.WhileResting(ctx, []string{id}, time.Minute, func() error {
		if meta, err := m.loadMeta(ctx, id); err != nil || meta.Pause == nil {
			return errors.Join(err, errors.New("the session was resumed meanwhile"))
		}
		return m.packStill(ctx, s)
	})
}

// packStill packs the files of a session nothing runs in.
func (m *Manager) packStill(ctx context.Context, s core.Session) error {
	id := s.ID
	var rec *packRecord
	if old := m.packed(id); old != nil { // goes on
		again := *old
		again.Starting = false
		rec = &again
	} else {
		rec = &packRecord{At: time.Now()}
		if d, ok := m.deps.Projects.(disposer); ok && !m.shared(ctx, s) {
			if tree, _ := d.TreeDirs(ctx, s.ProjectID, s.Checkout()); storage.Check(tree) == nil {
				var err error
				if rec.Tree, err = filepath.Rel(m.cfg.DataDir, tree); err != nil {
					return err
				}
			}
		}
		// What can be made again is not worth packing, and a full disk needs
		// the room.
		if _, err := m.cleanCaches(ctx, id, false); err != nil {
			return err
		}
		if d, ok := m.deps.Projects.(disposer); ok && rec.Tree != "" {
			if _, err := d.Dispose(ctx, s.ProjectID, s.Checkout(), false); err != nil {
				return err
			}
		}
	}
	dirs := m.packedDirs(id, rec)
	if m.packed(id) == nil {
		for _, d := range dirs {
			if storage.Check(d) == nil {
				rec.Bytes += storage.Size(ctx, d)
			}
		}
	}
	// From here on nothing starts in it until it is unpacked, also after a restart.
	if err := m.savePack(ctx, id, rec); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.packDir(id)), 0o700); err != nil {
		return err
	}
	if err := m.disks.Mkdir(m.packDir(id)); err != nil {
		return err
	}
	if err := storage.Pack(ctx, dirs, m.packDir(id)); err != nil {
		return fmt.Errorf("%w. What is packed so far is safe; pack it again to go on, or start it", err)
	}
	for _, d := range append(slices.Collect(maps.Values(dirs)), m.snapshotOf(ctx, s, rec)...) {
		if _, err := m.disks.Remove(ctx, d); err != nil {
			m.log.Warn("session: what a packed session left", "dir", d, "err", err)
		}
	}
	done := *rec
	done.Done = true
	if err := m.savePack(ctx, id, &done); err != nil {
		return err
	}
	size := storage.Size(ctx, m.packDir(id))
	m.recordState(ctx, id, core.SessionPaused, fmt.Sprintf("packed: its files are in an archive of %s on the server. Resume it and it continues exactly where it was.", mib(size)), map[string]any{"packed": true})
	s.Packed = true
	m.deps.Bus.Publish(core.TopicSessionState, s)
	m.log.Info("session: packed", "session", id, "from_mib", rec.Bytes>>20, "to_mib", size>>20)
	return nil
}

func mib(n int64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%d MB", max(1, n>>20))
}

func (m *Manager) packedDirs(id string, rec *packRecord) map[string]string {
	out := map[string]string{"session": filepath.Join(m.cfg.SessionsDir(), id)}
	if rec.Tree != "" {
		out["tree"] = filepath.Join(m.cfg.DataDir, rec.Tree)
	}
	return out
}

// snapshotOf is the saved state of a packed tree: it is a copy of the tree's
// commits, made again from it.
func (m *Manager) snapshotOf(ctx context.Context, s core.Session, rec *packRecord) []string {
	d, ok := m.deps.Projects.(disposer)
	if !ok || rec.Tree == "" {
		return nil
	}
	if _, snap := d.TreeDirs(ctx, s.ProjectID, s.Checkout()); storage.Check(snap) == nil {
		return []string{snap}
	}
	return nil
}

// unpack puts the files of a packed session back and resumes it.
func (m *Manager) unpack(id string) error {
	rec := m.packed(id)
	if rec == nil {
		return nil
	}
	if need := uint64(rec.Bytes) + 1<<30; m.disks.MostFree() < need {
		return fmt.Errorf("%w: its files need %s, and no disk of the server has that and 1 GB more", core.ErrNoSpace, mib(rec.Bytes))
	}
	if err := m.beginPack(id, core.PackUnpacking); err != nil {
		return err
	}
	return m.inBackground(id, func(ctx context.Context) error {
		again := *rec
		again.Starting = true
		if err := m.savePack(ctx, id, &again); err != nil {
			return err
		}
		if err := m.WhileResting(ctx, []string{id}, time.Minute, func() error { return m.unpackFiles(ctx, id, rec) }); err != nil {
			return err
		}
		return m.Resume(ctx, id)
	})
}

func (m *Manager) unpackFiles(ctx context.Context, id string, rec *packRecord) error {
	dirs := m.packedDirs(id, rec)
	for _, d := range dirs {
		if err := m.disks.Mkdir(d); err != nil {
			return err
		}
	}
	if err := storage.Unpack(ctx, m.packDir(id), dirs); err != nil {
		if rec.Done && ctx.Err() == nil { // the archive has all of it, and the room may be needed
			for _, d := range dirs {
				_, rerr := m.disks.Remove(ctx, d)
				err = errors.Join(err, rerr)
			}
		}
		return err
	}
	if err := m.savePack(context.WithoutCancel(ctx), id, nil); err != nil {
		return err
	}
	m.dropPack(ctx, id)
	return nil
}

// resumePacks goes on with what a restart of galactusd interrupted.
func (m *Manager) resumePacks() {
	m.rescue.mu.Lock()
	todo := map[string]packRecord{}
	for id, p := range m.rescue.packs {
		if p.Starting || !p.Done {
			todo[id] = *p
		}
	}
	m.rescue.mu.Unlock()
	for id, p := range todo {
		var err error
		if p.Starting {
			err = m.unpack(id)
		} else if err = m.beginPack(id, core.PackPacking); err == nil {
			err = m.inBackground(id, func(ctx context.Context) error { return m.packFiles(ctx, id) })
		}
		if err != nil {
			m.log.Warn("session: going on with packing or unpacking", "session", id, "err", err)
		}
	}
}

// dropPack deletes the archive of a session.
func (m *Manager) dropPack(ctx context.Context, id string) {
	m.rescue.set(id, nil)
	if _, err := m.disks.Remove(ctx, m.packDir(id)); err != nil {
		m.log.Warn("session: deleting the archive of a session", "session", id, "err", err)
	}
}

// sweepPacks deletes archives that belong to no packed session.
func (m *Manager) sweepPacks(ctx context.Context) error {
	entries, err := os.ReadDir(filepath.Join(m.cfg.DataDir, "packed"))
	if err != nil {
		return nil
	}
	for _, e := range entries {
		id := e.Name()
		if strings.HasPrefix(id, ".") || m.rescue.state(id) != core.PackNone {
			continue
		}
		s, err := m.deps.Store.GetSession(ctx, id)
		if err == nil {
			meta, err := m.loadMeta(ctx, id)
			if err != nil || meta.Pack != nil && s.State != core.SessionClosed || m.rescue.state(id) != core.PackNone {
				continue
			}
		} else if !errors.Is(err, core.ErrNotFound) {
			continue
		}
		m.dropPack(ctx, id)
	}
	return nil
}
