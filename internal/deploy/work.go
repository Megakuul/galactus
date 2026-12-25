package deploy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// What a restart of galactusd, or a connection that breaks, may cut off is
// done again until it is done. Deployments have their record for it; moves,
// restores and backups somebody asked for are kept in nsWork until they end.
// All of them can be repeated: a build that is there already takes no time,
// what runs is only recorded once it works, and data is copied or restored as
// a whole.

const (
	nsWork = "deploy.work" // ID -> work

	workMove    = "move"
	workRestore = "restore"
	workBackup  = "backup"

	// maxRestarts is how many restarts one piece of work is taken up after.
	// One that never ends may be what brings galactusd down.
	maxRestarts = 5
	// workKept is how long the end of a piece of work is remembered for a
	// client that did not hear of it and sends its request again.
	workKept = time.Hour
)

type work struct {
	ID        string           `json:"id"`
	Kind      string           `json:"kind"`
	ClusterID string           `json:"cluster_id"`
	ProjectID string           `json:"project_id"`
	SessionID string           `json:"session_id,omitempty"`
	ServiceID string           `json:"service_id,omitempty"`
	Name      string           `json:"name,omitempty"` // of the service
	Move      core.MoveRequest `json:"move,omitzero"`
	Snapshot  string           `json:"snapshot,omitempty"`
	// Saved: the data a restore replaces was saved, or could not be (Note).
	Saved bool   `json:"saved,omitempty"`
	Note  string `json:"note,omitempty"`
	// Services whose backup is made already, by ID.
	Done map[string]core.BackupSnapshot `json:"done,omitempty"`
	Last core.BackupSnapshot            `json:"last,omitzero"`

	Restarts int       `json:"restarts,omitempty"`
	Ended    time.Time `json:"ended,omitzero"`
	Error    string    `json:"error,omitempty"`

	over chan struct{} // closed at the end
	err  error
}

func (w *work) hold() hold { return hold{w.ClusterID, w.ProjectID} }

func (w *work) what() string {
	switch w.Kind {
	case workMove:
		return "a move of " + w.Name
	case workRestore:
		return "a restore of " + w.Name
	}
	return "a backup"
}

func (s *Service) putWork(w *work) {
	if err := kvPutJSON(context.WithoutCancel(s.ctx), s.store, nsWork, w.ID, w); err != nil {
		s.publishClusters()
	}
}

// asked finds the work a request started that is sent again.
func (s *Service) asked(ctx context.Context, id string) *work {
	if id == "" {
		return nil
	}
	s.mu.Lock()
	w := s.works[id]
	s.mu.Unlock()
	if w != nil {
		return w
	}
	w = &work{}
	if kvGetJSON(ctx, s.store, nsWork, id, w) != nil || w.Ended.IsZero() {
		return nil
	}
	w.over = make(chan struct{})
	close(w.over)
	if w.Error != "" {
		w.err = errors.New(w.Error)
	}
	return w
}

// begin starts work in the background. The caller waits with wait, or not.
func (s *Service) begin(ctx context.Context, w work) (*work, error) {
	w.ID = cmp.Or(core.RequestID(ctx, w.Kind), core.NewID())
	if err := s.acquire(w.hold(), w.what()); err != nil {
		return nil, err
	}
	s.putWork(&w)
	return s.run(&w), nil
}

func (s *Service) wait(ctx context.Context, w *work) error {
	select {
	case <-w.over:
		return w.err
	case <-ctx.Done():
		return ctx.Err() // it goes on
	}
}

// run does the work. The caller has acquired its hold.
func (s *Service) run(w *work) *work {
	w.over = make(chan struct{})
	s.mu.Lock()
	s.works[w.ID] = w
	s.mu.Unlock()
	unlock := func() {}
	if w.Kind == workRestore && w.Restarts > 0 {
		// Before anybody looks at the machine: that would start the service
		// on data that is half restored.
		if u, err := s.lockCluster(s.ctx, w.ClusterID); err == nil {
			unlock = u
		}
	}
	started := s.background(func() {
		defer func() {
			s.release(w.hold())
			s.mu.Lock()
			delete(s.works, w.ID)
			s.mu.Unlock()
			close(w.over)
			s.publishClusters()
		}()
		var err error
		if s.awaitBegin(s.ctx) {
			switch w.Kind {
			case workMove:
				err = s.move(w.ServiceID, w.Move, "asked by the user", w)
			case workRestore:
				err = s.restore(w, unlock)
			case workBackup:
				err = s.backupProject(w)
			}
		} else {
			unlock()
		}
		if s.ctx.Err() != nil {
			w.err = core.ErrRestarting // the next galactusd goes on
			return
		}
		w.err, w.Ended = err, s.now()
		if err != nil {
			w.Error = err.Error()
		}
		s.putWork(w)
	})
	if !started {
		unlock()
		w.err = core.ErrRestarting
		close(w.over)
	}
	return w
}

// awaitBegin waits until galactusd is complete (Begin).
func (s *Service) awaitBegin(ctx context.Context) bool {
	select {
	case <-s.began:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

// Begin has what a restart cut off go on. It is called once the parts of
// galactusd that hear of deployments, or decide about backups, are there.
func (s *Service) Begin() { s.beginOnce.Do(func() { close(s.began) }) }

// recoverWork takes up what the previous galactusd left behind.
func (s *Service) recoverWork() error {
	all, err := kvListJSON[work](s.ctx, s.store, nsWork)
	if err != nil {
		return err
	}
	for i := range all {
		w := &all[i]
		if !w.Ended.IsZero() {
			if s.now().Sub(w.Ended) > workKept {
				_ = s.store.KVDelete(s.ctx, nsWork, w.ID)
			}
			continue
		}
		w.Restarts++
		err := s.acquire(w.hold(), w.what())
		if err == nil && w.Restarts > maxRestarts {
			s.release(w.hold())
			err = fmt.Errorf("it was cut off by %d restarts of Galactus in a row", w.Restarts)
		}
		if err != nil {
			w.Ended, w.Error = s.now(), err.Error()
			_, done := s.audit(core.AuditEntry{ClusterID: w.ClusterID, ProjectID: w.ProjectID, SessionID: w.SessionID, Action: w.Kind, Detail: w.what()})
			done("failed: " + w.Error)
			s.putWork(w)
			continue
		}
		s.putWork(w)
		s.run(w)
	}
	return nil
}

// persist does f again while a server cannot be reached: networks fail for a
// moment, and servers restart. say tells about every wait.
func (s *Service) persist(ctx context.Context, say func(string), f func() error) error {
	for _, wait := range s.tm.again {
		err := f()
		if err == nil || !errors.Is(err, errConn) || ctx.Err() != nil {
			return err
		}
		say(fmt.Sprintf("%v; trying again in %s", err, wait))
		if !s.sleep(ctx, wait) {
			return err
		}
	}
	return f()
}

// ------------------------------------------------------------ deployments

// recoverInterrupted takes up the deployments that a previous galactusd left
// running, from the start: what they had done is not done a second time.
// Canceled ones end; what those had started is undone by the next look at the
// machines, which run what is recorded, and that is what ran before.
func (s *Service) recoverInterrupted() error {
	recs, err := s.records(s.ctx)
	if err != nil {
		return err
	}
	for i := range slices.Backward(recs) {
		rec := &recs[i]
		if terminal(rec.State) {
			continue
		}
		rec.Restarts++
		why := ""
		switch {
		case rec.Canceling:
			why = "galactusd restarted meanwhile"
		case rec.Restarts > maxRestarts:
			why = fmt.Sprintf("the deployment was cut off by %d restarts of Galactus in a row", rec.Restarts)
		default:
			if err := s.acquire(hold{rec.ClusterID, rec.ProjectID}, "a deployment"); err != nil {
				why = err.Error()
			} else if lg, err := s.start(rec); err != nil {
				s.release(hold{rec.ClusterID, rec.ProjectID})
				why = err.Error()
			} else {
				lg.Printf("Galactus was restarted while the deployment was %s; it goes on", rec.State)
				s.resumeDeployment(rec, lg)
				continue
			}
		}
		rec.EndedAt, rec.Outcome = s.now(), outcomeUnchanged
		rec.Error = why + "; the cluster goes back to what ran before"
		state, said := core.DeployFailed, "failed: "
		if rec.Canceling {
			state, said = core.DeployCanceled, ""
			rec.Error = "canceled; " + rec.Error
			s.appendLog(rec.ID, rec.Error)
		} else {
			s.appendLog(rec.ID, "FAILED: "+rec.Error)
		}
		s.setState(rec, state)
		s.setAuditResult(rec.AuditKey, said+rec.Error)
	}
	return nil
}

func (s *Service) resumeDeployment(rec *record, lg *deployLog) {
	okState := core.DeployLive
	if rec.Kind == kindRollback {
		okState = core.DeployRolledBack
	}
	s.runDeployment(rec, lg, okState, func(ctx context.Context) error {
		if s.isOut(ctx, rec) {
			lg.Printf("the new version was recorded before the restart")
			return errIsOut
		}
		// A command outlives the connection it was started over.
		ms, _ := s.clusterMachines(ctx, rec.ClusterID)
		s.stopLeft(rec, lg, ms...)
		return s.sourceAgain(ctx, rec)
	})
}

// errIsOut: the deployment got through before the restart.
var errIsOut = errors.New("the deployment is out already")

// isOut reports whether the project's services are those of rec: then only
// the word about it is missing.
func (s *Service) isOut(ctx context.Context, rec *record) bool {
	svcs, err := s.clusterServices(ctx, rec.ClusterID)
	if err != nil {
		return false
	}
	svcs = mine(svcs, rec.ProjectID)
	return len(svcs) == len(rec.Services) && !slices.ContainsFunc(svcs, func(v clusterService) bool { return v.DeploymentID != rec.ID })
}

// sourceAgain saves the source of rec if that had not been done yet.
func (s *Service) sourceAgain(ctx context.Context, rec *record) error {
	if s.hasSource(rec.ProjectID, rec.Commit) {
		return nil
	}
	p, err := s.projects.Get(ctx, rec.ProjectID)
	if err != nil {
		return err
	}
	src, err := s.resolveSource(ctx, p, rec.SessionID, rec.Commit)
	if err != nil && rec.SessionID != "" {
		src, err = s.resolveSource(ctx, p, "", rec.Commit) // the session is gone
	}
	if err != nil {
		return err
	}
	return s.saveSource(ctx, rec.ProjectID, src)
}
