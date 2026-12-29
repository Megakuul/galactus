package diskroom

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/disk"
	"github.com/megakuul/galactus/internal/storage"
)

// unit is what moves together: a repository, or all of one session.
type unit struct {
	rank             int
	from             string // core.DiskSpace.Dir
	project, session string
	title            string
	bytes            uint64
	// moved are the directories that are copied; dropped are copies that are
	// made again where there is room.
	moved, dropped []string
	// shared are caches that sessions at work use together: they get new ones
	// instead (session.Manager.RenewCaches).
	shared bool
	// rest calls its argument while nobody uses them.
	rest func(ctx context.Context, wait time.Duration, do func() error) error
	drop func(ctx context.Context, path string) (int64, error)
}

func (u unit) paths() []string { return slices.Concat(u.moved, u.dropped) }

// The ranks: what concerns nobody first.
const (
	rankCopies  = iota // are made again from what stays
	rankQuiet          // nobody works with it
	rankIdle           // an open session that waits for its user
	rankWorking        // in use: has to come between two turns first
	rankAsking         // the same, and it waits for an answer, which can take long
)

// units lists what can leave a disk.
func (s *Service) units(measured []disk.Measured, sessions []core.Session, from string) []unit {
	known := byID(sessions)
	var out []unit
	of := map[string]*unit{} // by session
	for _, m := range measured {
		path := s.path(m.Place)
		if m.Project == "" || s.now(m.Place) != from || storage.Check(path) != nil {
			continue
		}
		one := unit{from: from, project: m.Project, bytes: m.Bytes, moved: []string{path}}
		project := m.Project
		switch m.Label {
		case labelRepo:
			one.rank, one.title = rankQuiet, "The repository"
			one.rest = func(ctx context.Context, _ time.Duration, do func() error) error {
				return s.d.Projects.WhileRepoRests(ctx, project, do)
			}
		case labelSnapshot, labelLook:
			one.rank, one.title = rankCopies, "A copy of the repository"
			one.moved, one.dropped = nil, one.moved
			one.drop = func(ctx context.Context, path string) (int64, error) {
				return s.d.Projects.DropCopy(ctx, project, path)
			}
			if user := m.Session; m.Label == labelLook {
				one.drop = func(ctx context.Context, path string) (n int64, err error) {
					err = s.d.Sessions.WhileChatRests(project, user, func() (err error) {
						n, err = s.d.Projects.DropCopy(ctx, project, path)
						return err
					})
					return n, err
				}
			}
			if m.Label == labelSnapshot {
				one.session = holder(sessions, m.Session).ID
			}
		case labelCache:
			one.rank, one.title, one.shared = rankQuiet, "Shared caches", true
			one.rest = func(_ context.Context, _ time.Duration, do func() error) error {
				return s.d.Sessions.WhileCacheRests(path, do)
			}
		case labelChat:
			if m.Kind == core.DiskCaches {
				continue // moves with the rest of the chat
			}
			user := m.Session
			one.rank, one.title = rankQuiet, "The project chat"
			one.rest = func(_ context.Context, _ time.Duration, do func() error) error {
				return s.d.Sessions.WhileChatRests(project, user, do)
			}
		case labelArtifacts:
			one.rank, one.title, one.session = rankQuiet, "Artifacts", m.Session
			one.rest = func(_ context.Context, _ time.Duration, do func() error) error { return s.d.WhileArtifactsRest(do) }
		case labelEvents:
			one.rank, one.title, one.session = rankQuiet, "Old events", m.Session
			one.rest = func(ctx context.Context, _ time.Duration, do func() error) error {
				free, err := s.d.Events.ArchiveUndisturbed(ctx, func(context.Context) error { return do() })
				if err == nil && !free {
					return fmt.Errorf("%w: old events are being written", core.ErrConflict)
				}
				return err
			}
		case labelTree, labelSession, labelHome:
			id := m.Session
			if m.Label == labelTree {
				id = holder(sessions, id).ID
			}
			u := of[id]
			if u == nil {
				u = &unit{from: from, project: project, session: id, title: known[id].Title}
				of[id] = u
			}
			u.bytes += m.Bytes
			if m.Label != labelHome {
				u.moved = append(u.moved, path)
			}
			continue
		default:
			continue
		}
		out = append(out, one)
	}
	for id, u := range of {
		if len(u.moved) == 0 {
			continue
		}
		// Also the sessions that share its working tree.
		ids, tree := []string{id}, known[id].Checkout()
		u.rank = rankQuiet
		for _, x := range sessions {
			if x.ID != id && x.Checkout() == tree {
				ids = append(ids, x.ID)
			} else if x.ID != id {
				continue
			}
			switch {
			case x.State == core.SessionClosed:
			case !s.d.Sessions.StandsStill(x.ID):
				u.rank = max(u.rank, rankWorking)
				if x.State == core.SessionWaiting {
					u.rank = rankAsking
				}
			default:
				u.rank = max(u.rank, rankIdle)
			}
		}
		project := u.project
		u.rest = func(ctx context.Context, wait time.Duration, do func() error) error {
			return s.d.Sessions.WhileResting(ctx, ids, wait, func() error {
				return s.d.Projects.WhileLocked(ctx, project, do)
			})
		}
		out = append(out, *u)
	}
	return out
}

// start is move in the background.
func (s *Service) start(u unit, from, to room, auto bool) {
	ctx, err := s.background()
	if err != nil {
		return
	}
	w := s.claim(u, from, to, auto)
	go func() {
		defer s.wg.Done()
		s.moveAs(ctx, w, u, to)
		s.poke()
	}()
}

func (s *Service) move(ctx context.Context, u unit, from, to room, auto bool) {
	s.moveAs(ctx, s.claim(u, from, to, auto), u, to)
}

func (s *Service) claim(u unit, from, to room, auto bool) *work {
	w := s.begin(core.DiskWork{Kind: "move", Auto: auto, ProjectID: u.project, SessionID: u.session, Title: u.title, From: from.name, To: to.name, Bytes: u.bytes}, from.dir, to.dir)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range u.paths() {
		s.busy[p] = true
	}
	return w
}

func (s *Service) moveAs(ctx context.Context, w *work, u unit, to room) {
	err := s.doMove(ctx, w, u, to)
	s.mu.Lock()
	for _, p := range u.paths() {
		delete(s.busy, p)
		delete(s.retry, p)
		if err != nil {
			wait := 30 * time.Minute
			if errors.Is(err, core.ErrConflict) { // in use just now
				wait = 2 * time.Minute
				if u.rank >= rankIdle { // it was waited for long already
					wait = time.Hour
				}
			}
			s.retry[p] = time.Now().Add(wait)
		}
	}
	s.mu.Unlock()
	s.end(w, err)
}

func (s *Service) doMove(ctx context.Context, w *work, u unit, to room) error {
	select {
	case s.copying <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	copying := true
	free := func() {
		if copying {
			copying = false
			<-s.copying
		}
	}
	defer free()
	s.change(w, func(w *work) { w.State = core.DiskWorkRunning })
	freed := func(n int64) {
		s.change(w, func(w *work) { w.FreedBytes += uint64(max(n, 0)) })
	}
	for _, p := range u.dropped {
		n, err := u.drop(ctx, p)
		freed(n)
		if err != nil {
			return err
		}
	}
	if len(u.moved) == 0 {
		return nil
	}
	if u.shared {
		if err := u.rest(ctx, 0, func() error { return nil }); errors.Is(err, core.ErrConflict) && !w.Auto {
			s.d.Sessions.RenewCaches(u.from, u.project, true)
			s.change(w, func(w *work) {
				w.Detail = "Sessions at work use them. Each takes new ones with its next turn, and the old ones are deleted after the last."
			})
			return nil
		} else if err != nil {
			return err
		}
	}
	backup := func() error {
		if u.from != "" && s.d.BackingUp != nil && s.d.BackingUp(ctx) {
			return fmt.Errorf("%w: the backup of the server is running, and it could miss what moves now", core.ErrConflict)
		}
		return nil
	}
	if err := backup(); err != nil {
		return err
	}

	var moves []*storage.Move
	defer func() {
		// Also when Galactus is stopping; what is left the next one deletes.
		for _, m := range moves {
			n, err := m.End(ctx)
			freed(n)
			if err != nil && ctx.Err() == nil {
				s.d.Log.Warn("disk: deleting what was moved; it is tried again", "err", err)
			}
		}
	}()
	s.change(w, func(w *work) {
		w.copied = func() (n int64) {
			for _, m := range moves {
				n += m.Copied()
			}
			return n
		}
	})
	for _, p := range u.moved {
		m, err := s.d.Disks.Begin(ctx, p, to.dir, to.warn)
		if err != nil {
			return err
		}
		s.change(w, func(*work) { moves = append(moves, m) })
	}
	for _, m := range moves {
		if err := m.Copy(ctx); err != nil {
			return err
		}
	}
	wait := time.Minute
	if u.rank >= rankIdle {
		wait = restWait
		free() // it can take hours, and others can be copied meanwhile
		s.change(w, func(w *work) {
			w.State, w.Detail = core.DiskWorkWaiting, "Copied. It changes over as soon as the session is between two turns."
			if u.rank == rankAsking {
				w.Detail = "Copied. It changes over when the session's question is answered and its turn is over."
			}
		})
	}
	err := u.rest(ctx, wait, func() error {
		if err := backup(); err != nil {
			return err
		}
		for _, m := range moves {
			if err := m.Swap(ctx); err != nil {
				return err
			}
		}
		return nil
	})
	s.change(w, func(w *work) { w.Detail = "" })
	return err
}
