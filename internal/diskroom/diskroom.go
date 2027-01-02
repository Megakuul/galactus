// Package diskroom keeps the disks of the control plane from running full
// (decision D191). When one gets short, long before anything stops, it brings
// what is on it to a disk with room, while the sessions work. In the console
// people see what uses each disk and have single sessions and projects moved,
// room made, or the files of a session deleted.
//
// It decides and keeps order. Package storage moves a directory, package disk
// measures, and the packages a directory belongs to say when it is at rest.
package diskroom

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/disk"
	"github.com/megakuul/galactus/internal/project"
	"github.com/megakuul/galactus/internal/storage"
)

const (
	gib = 1 << 30
	// every is how often the disks are looked at.
	every = 30 * time.Second
	// measureAge is how old the sizes may be that a decision is made from.
	measureAge = 30 * time.Minute
	// restWait is how long a session at work may take to come between two
	// turns; its files are copied by then and are brought up to date after it.
	restWait = 6 * time.Hour
	// atOnce is how many sessions in use are waited for at the same time.
	atOnce = 3
	// tooSmall is not worth a move.
	tooSmall = 4 << 20
	// keepWork is how much of what was done is shown.
	keepWork = 20

	kvNamespace = "diskroom"
	kvWanted    = "wanted"
)

// What a place is (disk.Place.Label).
const (
	labelTree      = "tree" // Session is Session.Checkout()
	labelSession   = "session"
	labelHome      = "home" // caches in a session's home
	labelRepo      = "repo"
	labelSnapshot  = "snapshot"
	labelLook      = "look"
	labelChat      = "chat" // Session is the user
	labelCache     = "cache"
	labelArtifacts = "artifacts"
	labelEvents    = "events"
	labelPacked    = "packed" // the archive of a packed session; stays where it is
)

type Projects interface {
	List(ctx context.Context) ([]core.Project, error)
	DataDirs(p core.Project) project.Data
	WhileRepoRests(ctx context.Context, projectID string, do func() error) error
	WhileLocked(ctx context.Context, projectID string, do func() error) error
	DropCopy(ctx context.Context, projectID, path string) (freed int64, err error)
}

type Sessions interface {
	List(ctx context.Context, projectID string) ([]core.Session, error)
	Dirs() (sessions map[string]string, chats map[[2]string]string)
	CachesOf() map[string]string
	CacheDirs() []string
	WhileResting(ctx context.Context, ids []string, wait time.Duration, do func() error) error
	StandsStill(id string) bool
	WhileChatRests(projectID, user string, do func() error) error
	WhileCacheRests(path string, do func() error) error
	RenewCaches(disk, project string, asked bool)
	CleanDisk(ctx context.Context, disk string) (core.CacheCleanup, error)
	FilesLost(ctx context.Context, id string) (string, error)
	DeleteFiles(ctx context.Context, id string, discard bool) error
}

// Events (store.Store) keeps the old events of sessions in files.
type Events interface {
	Archives() map[string]string // by session
	// ArchiveUndisturbed calls do while none is written; false: one is.
	ArchiveUndisturbed(ctx context.Context, do func(ctx context.Context) error) (bool, error)
}

type KV interface {
	KVGet(ctx context.Context, ns, key string) ([]byte, error)
	KVPut(ctx context.Context, ns, key string, value []byte) error
}

type Deps struct {
	Guard    *disk.Guard
	Disks    *storage.Disks
	Projects Projects
	Sessions Sessions
	// WhileArtifactsRest calls do while nobody uses an artifact.
	WhileArtifactsRest func(do func() error) error
	Events             Events
	// BackingUp reports whether the backup of the data directory runs. It
	// reads the main disk first, so nothing may come there behind its back.
	BackingUp func(ctx context.Context) bool
	// DataDir stays, what Logs has moves only when galactusd starts.
	DataDir  string
	Logs     []string
	Database string
	// Same tells whether two directories are on one disk.
	Same func(a, b string) bool
	KV   KV
	Log  *slog.Logger
	// Upkeep says what is cleaned by itself (core.DiskUsage). May be nil.
	Upkeep func(ctx context.Context) ([]core.CleanLimit, *core.StoreCleanup)
}

type Service struct {
	d Deps
	// copying: one directory is copied at a time, or the disks would be busy
	// with nothing else.
	copying chan struct{}
	wake    chan struct{}

	mu     sync.Mutex
	work   []*work              // the newest first
	busy   map[string]bool      // paths something is being done about
	retry  map[string]time.Time // by path: not again before
	stuck  map[string]bool      // by disk: short, and nothing more can be moved
	ctx    context.Context      // of Run
	wg     sync.WaitGroup
	wrote  map[string]uint64 // by core.DiskSpace.Dir: what ended moves copied there
	wanted []core.DiskMove   // asked for by people and not done, across restarts
}

type work struct {
	core.DiskWork
	from, to string // core.DiskSpace.Dir
	copied   func() int64
	base     uint64 // done before what copied counts
}

func New(d Deps) *Service {
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.Same == nil {
		d.Same = func(a, b string) bool {
			x, err1 := storage.Stat(a)
			y, err2 := storage.Stat(b)
			return err1 == nil && err2 == nil && x.ID == y.ID
		}
	}
	return &Service{d: d, copying: make(chan struct{}, 1), wake: make(chan struct{}, 1),
		busy: map[string]bool{}, retry: map[string]time.Time{}, stuck: map[string]bool{}, wrote: map[string]uint64{}}
}

// ------------------------------------------------------------------ the disks

// room is a disk and how much it should have free.
type room struct {
	dir               string
	name              string
	level             core.DiskLevel
	free, total, warn uint64
}

// Below short a disk is relieved until it has enough. That is before anybody
// is warned, with a distance between the two so that not every new session
// moves another one.
func (r room) short() uint64  { return min(r.warn*3/2, r.warn+r.total/10) }
func (r room) enough() uint64 { return min(r.warn*2, r.warn+r.total/5) }

// rooms are the disks Galactus uses, the one with the data directory first.
func (s *Service) rooms(ctx context.Context) ([]room, error) {
	st, err := s.d.Guard.Status(ctx)
	if err != nil {
		return nil, err
	}
	warn := uint64(max(st.Settings.WarnGB, st.Settings.StopGB, 2)) * gib
	out := []room{{name: "Main disk", level: st.Level, free: st.FreeBytes, total: st.TotalBytes, warn: warn}}
	for _, dir := range s.d.Disks.Extra() {
		free, total, err := s.d.Guard.Free(dir)
		// After a restore the files of a disk that is gone are on the main one.
		if err != nil || s.d.Same(dir, s.d.DataDir) {
			continue
		}
		r := room{dir: dir, name: dir, free: free, total: total, warn: warn, level: core.DiskOK}
		if s.d.Guard.Name != nil {
			r.name = s.d.Guard.Name(dir)
		}
		if free < uint64(st.Settings.StopGB)*gib {
			r.level = core.DiskFull
		} else if free < uint64(st.Settings.WarnGB)*gib {
			r.level = core.DiskLow
		}
		out = append(out, r)
	}
	return out, nil
}

func diskID(dir string) string {
	if dir == "" {
		return core.DiskMain
	}
	return filepath.Base(filepath.Dir(dir))
}

func find(rooms []room, dir string) (room, bool) {
	i := slices.IndexFunc(rooms, func(r room) bool { return r.dir == dir })
	if i < 0 {
		return room{}, false
	}
	return rooms[i], true
}

// target is the disk with the most room of those that have enough left after
// taking so many bytes from another; ok is false if there is none.
func target(rooms []room, from string, bytes uint64) (to room, ok bool) {
	for _, r := range rooms {
		if r.dir != from && r.level != core.DiskUnknown && r.free >= bytes+r.enough() && r.free > to.free {
			to, ok = r, true
		}
	}
	return to, ok
}

// ------------------------------------------------------------ what is on them

// Places lists what Galactus has on its disks, for disk.Guard.
func (s *Service) Places() []disk.Place {
	ctx := context.Background()
	var out []disk.Place
	add := func(kind core.DiskKind, label, project, session, path string) {
		out = append(out, disk.Place{Kind: kind, Label: label, Project: project, Session: session, Dirs: []string{path}, Path: path})
	}
	projects, err := s.d.Projects.List(ctx)
	if err != nil {
		s.d.Log.Warn("disk: listing the projects", "err", err)
	}
	for _, p := range projects {
		d := s.d.Projects.DataDirs(p)
		for _, path := range d.Repos {
			add(core.DiskProjects, labelRepo, p.ID, "", path)
		}
		for key, path := range d.Trees {
			add(core.DiskProjects, labelTree, p.ID, key, path)
		}
		for key, path := range d.Snapshots {
			add(core.DiskProjects, labelSnapshot, p.ID, key, path)
		}
		for key, path := range d.Looks {
			add(core.DiskProjects, labelLook, p.ID, key, path)
		}
	}
	owner := map[string]string{}
	sessions, err := s.d.Sessions.List(ctx, "")
	if err != nil {
		s.d.Log.Warn("disk: listing the sessions", "err", err)
	}
	for _, x := range sessions {
		owner[x.ID] = x.ProjectID
	}
	dirs, chats := s.d.Sessions.Dirs()
	for id, path := range dirs {
		add(core.DiskSessions, labelSession, owner[id], id, path)
		if d := filepath.Join(s.d.DataDir, "artifacts", id); storage.Check(d) == nil {
			add(core.DiskSessions, labelArtifacts, owner[id], id, d)
			owner["artifacts/"+id] = "listed"
		}
	}
	for _, x := range sessions { // those whose files are gone
		if d := filepath.Join(s.d.DataDir, "artifacts", x.ID); owner["artifacts/"+x.ID] == "" && storage.Check(d) == nil {
			add(core.DiskSessions, labelArtifacts, x.ProjectID, x.ID, d)
		}
	}
	for _, x := range sessions {
		if d := filepath.Join(s.d.DataDir, "packed", x.ID); x.Packed && storage.Check(d) == nil {
			add(core.DiskSessions, labelPacked, x.ProjectID, x.ID, d)
		}
	}
	if s.d.Events != nil {
		for id, path := range s.d.Events.Archives() {
			if storage.Check(path) == nil {
				add(core.DiskSessions, labelEvents, owner[id], id, path)
			}
		}
	}
	if s.d.Database != "" {
		add(core.DiskDatabase, "database", "", "", s.d.Database)
	}
	for who, path := range chats {
		add(core.DiskSessions, labelChat, who[0], who[1], path)
	}
	for path, project := range s.d.Sessions.CachesOf() {
		add(core.DiskCaches, labelCache, project, "", path)
	}
	for _, path := range s.d.Sessions.CacheDirs() {
		// <sessions>/<id>/home/...
		rel, err := filepath.Rel(filepath.Join(s.d.DataDir, "sessions"), path)
		id, _, _ := strings.Cut(rel, string(filepath.Separator))
		if err != nil || strings.HasPrefix(id, ".") {
			continue
		}
		p := disk.Place{Kind: core.DiskCaches, Label: labelHome, Project: owner[id], Session: id, Dirs: []string{path}, Path: path}
		if rest, ok := strings.CutPrefix(id, "chat-"); ok {
			p.Project, p.Session, _ = strings.Cut(rest, "-")
			p.Label = labelChat
		}
		out = append(out, p)
	}
	add(core.DiskSessions, "files", "", "", filepath.Join(s.d.DataDir, "attachments"))
	for _, dir := range []string{"sessions", "artifacts"} { // the small rest
		add(core.DiskSessions, "rest", "", "", filepath.Join(s.d.DataDir, dir))
	}
	add(core.DiskProjects, "rest", "", "", filepath.Join(s.d.DataDir, "projects"))
	for _, dir := range s.d.Logs {
		add(core.DiskLogs, "logs", "", "", dir)
	}
	return out
}

// Usage is what uses the disks, by disk, project and session.
func (s *Service) Usage(ctx context.Context, refresh bool) (core.DiskUsage, error) {
	u, err := s.d.Guard.Usage(ctx, refresh)
	if err != nil {
		return u, err
	}
	u.Work, u.Disks, u.Limits = s.Work(), []core.DiskShare{}, []core.CleanLimit{}
	if s.d.Upkeep != nil {
		u.Limits, u.Store = s.d.Upkeep(ctx)
	}
	rooms, err := s.rooms(ctx)
	if err != nil {
		return u, err
	}
	projects, err := s.d.Projects.List(ctx)
	if err != nil {
		return u, err
	}
	sessions, err := s.d.Sessions.List(ctx, "")
	if err != nil {
		return u, err
	}
	names := map[string]string{}
	for _, p := range projects {
		names[p.ID] = p.Name
	}
	known := byID(sessions)
	measured, _ := s.d.Guard.Measured()
	for _, r := range rooms {
		share := core.DiskShare{ID: diskID(r.dir), DiskSpace: core.DiskSpace{Name: r.name, Level: r.level, FreeBytes: r.free, TotalBytes: r.total},
			Projects: []core.DiskProject{}, Others: []core.DiskKindUsage{}}
		at, others := map[string]*core.DiskProject{}, map[core.DiskKind]uint64{}
		held := map[string]map[string]*core.DiskSession{}
		var sum uint64
		for _, m := range measured {
			// The files may have moved since they were measured.
			if s.now(m.Place) != r.dir {
				continue
			}
			sum += m.Bytes
			if m.Kind == core.DiskCaches {
				share.CacheBytes += m.Bytes
			}
			if m.Project == "" {
				others[m.Kind] += m.Bytes
				continue
			}
			p := at[m.Project]
			if p == nil {
				p = &core.DiskProject{ProjectID: m.Project, Name: cmp.Or(names[m.Project], "A deleted project"), Sessions: []core.DiskSession{}}
				at[m.Project], held[m.Project] = p, map[string]*core.DiskSession{}
			}
			p.Bytes += m.Bytes
			switch m.Label {
			case labelRepo:
				p.RepoBytes += m.Bytes
			case labelCache:
				p.CacheBytes += m.Bytes
			case labelLook, labelChat:
				p.ChatBytes += m.Bytes
			default:
				id := m.Session
				if m.Label == labelTree || m.Label == labelSnapshot {
					id = holder(sessions, id).ID
				}
				x := held[m.Project][id]
				if x == nil {
					x = &core.DiskSession{SessionID: id, Title: cmp.Or(known[id].Title, "A deleted session"), State: cmp.Or(known[id].State, core.SessionClosed)}
					held[m.Project][id] = x
				}
				x.Bytes += m.Bytes
				switch m.Label {
				case labelTree:
					x.TreeBytes += m.Bytes
				case labelSnapshot:
					x.SavedBytes += m.Bytes
				}
				if m.Kind == core.DiskCaches {
					x.CacheBytes += m.Bytes
				} else if x.State == core.SessionClosed && m.Label != labelArtifacts && m.Label != labelEvents {
					share.FinishedBytes += m.Bytes
				}
			}
		}
		for id, p := range at {
			for _, x := range held[id] {
				p.Sessions = append(p.Sessions, *x)
			}
			slices.SortFunc(p.Sessions, func(a, b core.DiskSession) int {
				return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(a.SessionID, b.SessionID))
			})
			share.Projects = append(share.Projects, *p)
		}
		slices.SortFunc(share.Projects, func(a, b core.DiskProject) int {
			return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(a.ProjectID, b.ProjectID))
		})
		if used := r.total - r.free; used > sum && len(measured) > 0 {
			others[core.DiskSystem] = used - sum
		}
		for k, n := range others {
			share.Others = append(share.Others, core.DiskKindUsage{Kind: k, Bytes: n})
		}
		slices.SortFunc(share.Others, func(a, b core.DiskKindUsage) int { return cmp.Compare(b.Bytes, a.Bytes) })
		u.Disks = append(u.Disks, share)
	}
	return u, nil
}

// now is the disk a place is on now.
func (s *Service) now(p disk.Place) string {
	if p.Label == labelHome || p.Label == labelChat && p.Kind == core.DiskCaches {
		id := p.Session
		if p.Label == labelChat {
			id = "chat-" + p.Project + "-" + p.Session
		}
		return s.d.Disks.On(filepath.Join(s.d.DataDir, "sessions", id))
	}
	return s.d.Disks.On(s.path(p))
}

func (s *Service) path(p disk.Place) string { return p.Path }

func byID(sessions []core.Session) map[string]core.Session {
	out := make(map[string]core.Session, len(sessions))
	for _, x := range sessions {
		out[x.ID] = x
	}
	return out
}

// holder is the session a working tree is shown with: of those that work in
// it one that is open, else the last.
func holder(sessions []core.Session, key string) (out core.Session) {
	for _, x := range sessions {
		open, was := x.State != core.SessionClosed, out.ID != "" && out.State != core.SessionClosed
		if x.Checkout() == key && (out.ID == "" || open && !was || open == was && x.UpdatedAt.After(out.UpdatedAt)) {
			out = x
		}
	}
	if out.ID == "" {
		out.ID = key
	}
	return out
}

// ------------------------------------------------------------------- the work

// Work lists what is being done and what was done lately.
func (s *Service) Work() []core.DiskWork {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]core.DiskWork, 0, len(s.work))
	for _, w := range s.work {
		x := w.DiskWork
		if w.copied != nil {
			x.DoneBytes = w.base + uint64(w.copied())
		}
		// A file that changed meanwhile is copied again.
		x.DoneBytes = min(x.DoneBytes, max(x.Bytes, x.FreedBytes))
		out = append(out, x)
	}
	return out
}

func (s *Service) begin(w core.DiskWork, from, to string) *work {
	w.ID, w.StartedAt = core.NewID(), time.Now().UTC()
	if w.State == "" {
		w.State = core.DiskWorkWaiting
	}
	x := &work{DiskWork: w, from: from, to: to}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.work = slices.Insert(s.work, 0, x)
	for i, ended := len(s.work)-1, len(s.work); i >= 0 && ended > keepWork; i-- {
		if !s.work[i].EndedAt.IsZero() {
			s.work = slices.Delete(s.work, i, i+1)
			ended--
		}
	}
	return x
}

func (s *Service) change(w *work, do func(*work)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	do(w)
}

func (s *Service) end(w *work, err error) {
	if w.Auto && errors.Is(err, core.ErrConflict) {
		// In use just now. That is no failure, and it is tried again.
		s.change(w, func(w *work) {
			if w.copied != nil {
				s.wrote[w.to] += uint64(w.copied())
			}
			s.work = slices.DeleteFunc(s.work, func(o *work) bool { return o == w })
		})
		s.d.Log.Info("disk: in use, it is moved later", "what", w.Title, "err", err)
		return
	}
	s.change(w, func(w *work) {
		w.EndedAt, w.State = time.Now().UTC(), core.DiskWorkDone
		if w.copied != nil {
			w.base += uint64(w.copied())
			s.wrote[w.to] += uint64(w.copied())
			w.copied = nil
		}
		w.DoneBytes = w.base
		if err != nil {
			w.State, w.Detail = core.DiskWorkFailed, plain(err)
			if errors.Is(err, context.Canceled) {
				w.Detail = "Galactus was restarted. Nothing is lost, and it goes on by itself."
			}
		}
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		s.d.Log.Warn("disk: making room", "what", w.Title, "kind", w.Kind, "err", err)
	} else if err == nil {
		s.d.Log.Info("disk: made room", "what", w.Title, "kind", w.Kind, "from", w.From, "to", w.To, "freed_mib", w.FreedBytes>>20)
	}
}

// plain is an error as people read it.
func plain(err error) string {
	return strings.TrimPrefix(err.Error(), core.ErrConflict.Error()+": ")
}

// Copied is disk.Guard.Copied.
func (s *Service) Copied(dir string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.wrote[dir]
	for _, w := range s.work {
		if w.to == dir && w.copied != nil {
			n += uint64(w.copied())
		}
	}
	return n
}

// Doing is disk.Guard.Doing.
func (s *Service) Doing(dir string, _ core.DiskLevel) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	waits := false
	for _, w := range s.work {
		if w.from != dir || !w.EndedAt.IsZero() {
			continue
		}
		if w.State == core.DiskWorkRunning {
			if w.Kind != "move" {
				return "Galactus is making room on it now."
			}
			return "Galactus is moving files to another disk now."
		}
		waits = true
	}
	switch {
	case waits:
		return "Galactus moves files to another disk as soon as their sessions are between two turns."
	case s.stuck[dir]:
		return "Galactus has moved what it could. More room comes from a larger or further disk, or from removing files of sessions."
	}
	return "Galactus is looking for what it can move to another disk."
}

// ------------------------------------------------------------------- deciding

// Run relieves disks that get short until ctx ends.
func (s *Service) Run(ctx context.Context) {
	s.mu.Lock()
	s.ctx = ctx
	s.mu.Unlock()
	defer s.wg.Wait()
	s.goOn(ctx)
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		// One thing at a time: each changes what is best next.
		for s.relieve(ctx) && ctx.Err() == nil {
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.wake:
		}
	}
}

// relieve does one thing for a disk that is short and reports whether there
// may be more to do at once.
func (s *Service) relieve(ctx context.Context) bool {
	rooms, err := s.rooms(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.d.Log.Warn("disk: reading the free space", "err", err)
		}
		return false
	}
	for _, r := range rooms {
		if r.level == core.DiskUnknown || r.total == 0 {
			continue
		}
		// Begun below short, it goes on until there is enough.
		s.mu.Lock()
		goes := slices.ContainsFunc(s.work, func(w *work) bool { return w.Auto && w.from == r.dir && time.Since(w.StartedAt) < time.Hour })
		s.mu.Unlock()
		if r.free >= r.short() && !(goes && r.free < r.enough()) {
			s.mu.Lock()
			delete(s.stuck, r.dir)
			s.mu.Unlock()
			continue
		}
		if s.relieveOne(ctx, rooms, r) {
			return true
		}
	}
	return s.even(ctx, rooms)
}

// counts is how much free space of a disk counts when they are compared: of
// the main one half, because the system and the database grow there. So it
// ends up the emptiest.
func (r room) counts() uint64 {
	if r.dir == "" {
		return r.free / 2
	}
	return r.free
}

// evenGap: disks that are closer to each other than this are left as they are.
const evenGap = 4 * gib

// even moves one thing from the fullest to the emptiest disk while no session
// works, though none is short yet, and reports whether it did. What is moved
// is at most a third of the difference, so nothing goes back and forth.
func (s *Service) even(ctx context.Context, rooms []room) bool {
	rooms = slices.DeleteFunc(slices.Clone(rooms), func(r room) bool { return r.level == core.DiskUnknown || r.total == 0 })
	if len(rooms) < 2 {
		return false
	}
	byRoom := func(a, b room) int { return cmp.Compare(a.counts(), b.counts()) }
	from, to := slices.MinFunc(rooms, byRoom), slices.MaxFunc(rooms, byRoom)
	gap := to.counts() - from.counts()
	if gap < evenGap {
		return false
	}
	sessions, err := s.d.Sessions.List(ctx, "")
	if err != nil {
		return false
	}
	for _, x := range sessions {
		// Asked again for each move: somebody who begins to work gets the disks.
		// One that waits for an answer writes nothing; units keeps its files here.
		if x.State != core.SessionClosed && x.State != core.SessionWaiting && !s.d.Sessions.StandsStill(x.ID) {
			return false
		}
	}
	units := s.units(s.measured(ctx), sessions, from.dir)
	slices.SortStableFunc(units, func(a, b unit) int { return cmp.Compare(b.bytes, a.bytes) })
	for _, u := range units {
		s.mu.Lock()
		skip := slices.ContainsFunc(u.paths(), func(p string) bool { return s.busy[p] || time.Now().Before(s.retry[p]) })
		s.mu.Unlock()
		// Copies that are made again are small and would come back by themselves.
		if skip || u.rank == rankCopies || u.rank > rankIdle || u.bytes < 4*tooSmall || u.bytes > gap/3 || to.free < u.bytes+to.enough() ||
			u.shared && u.rest(ctx, 0, func() error { return nil }) != nil {
			continue
		}
		s.move(ctx, u, from, to, true)
		return true
	}
	return false
}

func (s *Service) relieveOne(ctx context.Context, rooms []room, r room) bool {
	measured := s.measured(ctx)
	if ctx.Err() != nil {
		return false
	}
	sessions, err := s.d.Sessions.List(ctx, "")
	if err != nil {
		return false
	}
	units := s.units(measured, sessions, r.dir)
	slices.SortStableFunc(units, func(a, b unit) int { return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(b.bytes, a.bytes)) })
	var coming uint64 // from sessions that are waited for
	waiting := 0
	s.mu.Lock()
	for _, w := range s.work {
		if w.from == r.dir && w.EndedAt.IsZero() {
			waiting++
			coming += w.Bytes
		}
	}
	units = slices.DeleteFunc(units, func(u unit) bool {
		return u.bytes < tooSmall || slices.ContainsFunc(u.paths(), func(p string) bool { return s.busy[p] || time.Now().Before(s.retry[p]) })
	})
	s.mu.Unlock()
	// Shared caches in use stay until they are replaced.
	inUse := false
	units = slices.DeleteFunc(units, func(u unit) bool {
		used := u.shared && errors.Is(u.rest(ctx, 0, func() error { return nil }), core.ErrConflict)
		inUse = inUse || used
		return used
	})
	if r.level != core.DiskOK && !slices.ContainsFunc(units, func(u unit) bool {
		_, ok := target(rooms, r.dir, u.bytes)
		return ok && u.rank < rankWorking
	}) {
		// Its sessions build them again, on a disk with room if there is one.
		s.d.Sessions.RenewCaches(r.dir, "", false)
	}
	if r.free+coming >= r.enough() {
		return false
	}
	any := waiting > 0 || inUse && r.level != core.DiskOK
	for _, u := range units {
		to, ok := target(rooms, r.dir, u.bytes)
		if !ok {
			continue
		}
		any = true
		// A session can begin to work while it is copied, and then it is waited
		// for. Those that wait do not keep the ones at rest from going.
		if u.rank == rankIdle && waiting >= 2*atOnce || u.rank > rankIdle && waiting >= atOnce {
			continue
		}
		if u.rank >= rankIdle {
			s.start(u, r, to, true)
			return true
		}
		s.move(ctx, u, r, to, true)
		return true
	}
	s.mu.Lock()
	s.stuck[r.dir] = !any
	s.mu.Unlock()
	return false
}

// measured returns the sizes of all places, measured again if they are old.
func (s *Service) measured(ctx context.Context) []disk.Measured {
	m, at := s.d.Guard.Measured()
	if time.Since(at) < measureAge {
		return m
	}
	return s.remeasured(ctx)
}

func (s *Service) remeasured(ctx context.Context) []disk.Measured {
	u, _ := s.d.Guard.Usage(ctx, true)
	for u.Measuring {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(200 * time.Millisecond):
		}
		u, _ = s.d.Guard.Usage(ctx, false)
	}
	m, _ := s.d.Guard.Measured()
	return m
}

// ------------------------------------------------- what people have it do

// goOn takes up the moves people asked for before a restart.
func (s *Service) goOn(ctx context.Context) {
	b, err := s.d.KV.KVGet(ctx, kvNamespace, kvWanted)
	if err != nil {
		return
	}
	var wanted []core.DiskMove
	if err := json.Unmarshal(b, &wanted); err != nil {
		s.d.Log.Warn("disk: what was to be moved cannot be read", "err", err)
		return
	}
	for _, m := range wanted {
		if err := s.Move(ctx, m); err != nil {
			s.d.Log.Warn("disk: a move is not taken up again", "err", err)
		}
	}
}

func (s *Service) want(m core.DiskMove, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wanted = slices.DeleteFunc(s.wanted, func(o core.DiskMove) bool { return o.ProjectID == m.ProjectID && o.SessionID == m.SessionID })
	if on {
		s.wanted = append(s.wanted, m)
	}
	b, err := json.Marshal(s.wanted)
	if err == nil {
		err = s.d.KV.KVPut(context.Background(), kvNamespace, kvWanted, b)
	}
	if err != nil {
		s.d.Log.Warn("disk: noting what is to be moved", "err", err)
	}
}

func (s *Service) background() (context.Context, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil || s.ctx.Err() != nil {
		return nil, fmt.Errorf("%w: Galactus is starting or stopping; try again in a moment", core.ErrConflict)
	}
	s.wg.Add(1)
	return s.ctx, nil
}

// Move begins to move a session, or everything of a project, to a disk.
func (s *Service) Move(ctx context.Context, in core.DiskMove) error {
	rooms, err := s.rooms(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(rooms, func(r room) bool { return diskID(r.dir) == in.To })
	if i < 0 {
		return fmt.Errorf("%w: there is no disk %q", core.ErrInvalid, in.To)
	}
	to := rooms[i]
	if in.ProjectID == "" && in.SessionID == "" {
		return fmt.Errorf("%w: neither a session nor a project is named", core.ErrInvalid)
	}
	sessions, err := s.d.Sessions.List(ctx, "")
	if err != nil {
		return err
	}
	var units []unit
	measured, _ := s.d.Guard.Measured()
	for _, r := range rooms {
		if r.dir == to.dir {
			continue
		}
		for _, u := range s.units(measured, sessions, r.dir) {
			if in.SessionID != "" && u.session == in.SessionID || in.SessionID == "" && u.project == in.ProjectID {
				units = append(units, u)
			}
		}
	}
	if len(units) == 0 {
		return fmt.Errorf("%w: nothing of it is on another disk", core.ErrConflict)
	}
	var bytes uint64
	for _, u := range units {
		bytes += u.bytes
	}
	if keep := uint64(to.warn); to.free < bytes+keep {
		return fmt.Errorf("%w: it takes %s, and %s has %s free, of which %s are kept", core.ErrNoSpace, disk.GB(bytes), to.name, disk.GB(to.free), disk.GB(keep))
	}
	s.mu.Lock()
	taken := slices.ContainsFunc(units, func(u unit) bool {
		return slices.ContainsFunc(u.paths(), func(p string) bool { return s.busy[p] })
	})
	s.mu.Unlock()
	if taken && in.SessionID != "" {
		return fmt.Errorf("%w: it is being moved already", core.ErrConflict)
	}
	s.want(in, true)
	slices.SortStableFunc(units, func(a, b unit) int { return cmp.Compare(a.rank, b.rank) })
	run, err := s.background()
	if err != nil {
		return err
	}
	go func() {
		defer s.wg.Done()
		var each sync.WaitGroup
		for _, u := range units {
			from, _ := find(rooms, u.from)
			if u.rank >= rankIdle {
				each.Go(func() { s.move(run, u, from, to, false) })
				continue
			}
			s.move(run, u, from, to, false)
		}
		each.Wait()
		if run.Err() == nil {
			s.want(in, false)
		}
		s.poke()
	}()
	return nil
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Free begins to make room on a disk: it deletes the caches there, those of
// projects at work with the turns of their sessions, and the files of closed
// sessions that hold no work of their own.
func (s *Service) Free(ctx context.Context, id string) error {
	rooms, err := s.rooms(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(rooms, func(r room) bool { return diskID(r.dir) == id })
	if i < 0 {
		return fmt.Errorf("%w: there is no disk %q", core.ErrInvalid, id)
	}
	r := rooms[i]
	s.mu.Lock()
	on := slices.ContainsFunc(s.work, func(w *work) bool { return w.Kind == "free" && w.from == r.dir && w.EndedAt.IsZero() })
	s.mu.Unlock()
	if on {
		return fmt.Errorf("%w: room is being made on it already", core.ErrConflict)
	}
	run, err := s.background()
	if err != nil {
		return err
	}
	w := s.begin(core.DiskWork{Kind: "free", State: core.DiskWorkRunning, Title: r.name, From: r.name}, r.dir, "")
	go func() {
		defer s.wg.Done()
		s.end(w, s.free(run, w, r))
		s.poke()
	}()
	return nil
}

func (s *Service) free(ctx context.Context, w *work, r room) error {
	freed := func(n uint64) {
		s.change(w, func(w *work) { w.FreedBytes += n; w.base = w.FreedBytes })
	}
	measured := s.remeasured(ctx)
	sessions, err := s.d.Sessions.List(ctx, "")
	if err != nil {
		return err
	}
	closed := map[string]uint64{}
	var caches uint64
	for _, m := range measured {
		if s.now(m.Place) != r.dir {
			continue
		}
		if m.Kind == core.DiskCaches {
			caches += m.Bytes
			continue
		}
		id := m.Session
		if m.Label == labelTree || m.Label == labelSnapshot {
			id = holder(sessions, id).ID
		}
		if m.Label == labelTree || m.Label == labelSnapshot || m.Label == labelSession {
			closed[id] += m.Bytes
		}
	}
	known := byID(sessions)
	for id, n := range closed {
		if known[id].State != core.SessionClosed {
			delete(closed, id)
			continue
		}
		caches += n
	}
	s.change(w, func(w *work) { w.Bytes = caches })
	got, err := s.d.Sessions.CleanDisk(ctx, r.dir)
	freed(uint64(max(got.FreedBytes, 0)))
	errs := []error{err}
	s.d.Sessions.RenewCaches(r.dir, "", true)
	kept, gone := 0, 0
	for id, n := range closed {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch err := s.d.Sessions.DeleteFiles(ctx, id, false); {
		case errors.Is(err, core.ErrConflict):
			kept++
		case err != nil:
			errs = append(errs, err)
		default:
			gone++
			freed(n)
		}
	}
	s.change(w, func(w *work) {
		var says []string
		if gone > 0 {
			says = append(says, fmt.Sprintf("The files of %s were deleted.", count(gone, "closed session")))
		}
		if kept > 0 {
			says = append(says, fmt.Sprintf("%s kept: they hold work that is nowhere else.", count(kept, "closed session")))
		}
		if got.AtWork > 0 {
			says = append(says, "Sessions at work give their old caches back when their turn ends.")
		}
		w.Detail = strings.Join(says, " ")
	})
	return errors.Join(errs...)
}

func count(n int, what string) string {
	if n == 1 {
		return "one " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// Files says what Remove would give and take.
func (s *Service) Files(ctx context.Context, id string) (core.DiskFiles, error) {
	out := core.DiskFiles{SessionID: id}
	sessions, err := s.d.Sessions.List(ctx, "")
	if err != nil {
		return out, err
	}
	x, ok := byID(sessions)[id]
	if !ok {
		return out, fmt.Errorf("session %s: %w", id, core.ErrNotFound)
	}
	out.State, out.Bytes = x.State, s.bytesOf(sessions, id)
	out.Lost, err = s.d.Sessions.FilesLost(ctx, id)
	return out, err
}

func (s *Service) bytesOf(sessions []core.Session, id string) (n uint64) {
	measured, _ := s.d.Guard.Measured()
	for _, m := range measured {
		switch m.Label {
		case labelSession, labelHome, labelPacked:
			if m.Session == id && storage.Check(s.path(m.Place)) == nil {
				n += m.Bytes
			}
		case labelTree, labelSnapshot:
			if holder(sessions, m.Session).ID == id && storage.Check(s.path(m.Place)) == nil {
				n += m.Bytes
			}
		}
	}
	return n
}

// Remove begins to delete the files of a session and closes it before if it is
// open. Without discard it refuses with core.ErrConflict if work that is
// nowhere else would be lost.
func (s *Service) Remove(ctx context.Context, id string, discard bool) error {
	f, err := s.Files(ctx, id)
	if err != nil {
		return err
	}
	if f.Lost != "" && !discard {
		return fmt.Errorf("%w: it has work that is nowhere else: %s", core.ErrConflict, f.Lost)
	}
	sessions, err := s.d.Sessions.List(ctx, "")
	if err != nil {
		return err
	}
	x := byID(sessions)[id]
	var from room
	rooms, err := s.rooms(ctx)
	if err != nil {
		return err
	}
	dirs, _ := s.d.Sessions.Dirs()
	if d := dirs[id]; d != "" {
		from, _ = find(rooms, s.d.Disks.On(d))
	}
	run, err := s.background()
	if err != nil {
		return err
	}
	w := s.begin(core.DiskWork{Kind: "remove", State: core.DiskWorkRunning, SessionID: id, ProjectID: x.ProjectID, Title: x.Title, From: from.name, Bytes: f.Bytes}, from.dir, "")
	go func() {
		defer s.wg.Done()
		// Who asked counts for what is written into the session.
		err := s.d.Sessions.DeleteFiles(core.WithActor(run, core.Actor(ctx)), id, discard)
		if err == nil {
			s.change(w, func(w *work) { w.FreedBytes, w.base = f.Bytes, f.Bytes })
		}
		s.end(w, err)
	}()
	return nil
}
