package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// A restore runs on its own: it takes minutes, and a page that is closed must
// not leave a service with half of its data. Its record says how far it is, so
// it can be watched, and the next start goes on with it.

// restoreError is a failure with what the machine said about it, in words for
// the user.
type restoreError struct {
	error
	said string
}

func (e *restoreError) Unwrap() error { return e.error }

func (s *Service) setRestore(id string, r core.ServiceRestore) {
	s.mu.Lock()
	s.restores[id] = r
	s.mu.Unlock()
	_ = kvPutJSON(context.WithoutCancel(s.ctx), s.store, nsRestores, id, r) // only watching suffers
	s.publishClusters()
}

// beginRestore puts the service's data back in the background. Step is where to
// begin: RestoreSave, or later when the data before it is saved already.
func (s *Service) beginRestore(ctx context.Context, v clusterService, r core.ServiceRestore) error {
	h := hold{v.ClusterID, v.ProjectID}
	if err := s.acquire(h, "a restore of "+v.Name); err != nil {
		return err
	}
	// Held, because a look at the machine would start the stopped service.
	unlock, err := s.lockClusterSoon(ctx, v.ClusterID)
	if err != nil {
		s.release(h)
		return err
	}
	if r.StartedAt.IsZero() {
		r.StartedAt = s.now()
	}
	s.setRestore(v.ID, r)
	s.background(func() {
		defer s.release(h)
		defer unlock()
		s.runRestore(v.ID, r)
	})
	return nil
}

func (s *Service) runRestore(id string, r core.ServiceRestore) {
	ctx := s.ctx
	v, m, err := s.clusterServiceByID(ctx, id)
	if err != nil {
		r.Error, r.EndedAt = err.Error(), s.now()
		s.setRestore(id, r)
		return
	}
	step := func(name string) {
		if r.Step != name {
			r.Step = name
			s.setRestore(id, r)
		}
	}
	_, done := s.audit(core.AuditEntry{ClusterID: v.ClusterID, ProjectID: v.ProjectID, Action: "restore", Detail: v.Name + " snapshot=" + r.Snapshot[:min(len(r.Snapshot), 8)]})
	if r.Step == core.RestoreSave {
		if saved, err := s.backupService(ctx, v, []clusterMachine{m}, "pre-restore", io.Discard); err == nil {
			r.SavedAt = saved.Time
		} else if ctx.Err() == nil {
			r.SaveError = lastLine(err.Error())
		}
	}
	note := "the data before it is saved"
	if r.SaveError != "" {
		note = "WARNING: the data before it could not be saved: " + r.SaveError
	}
	log := &tailBuffer{max: 4000}
	if ctx.Err() == nil {
		step(core.RestoreStop)
		if err = s.restoreData(ctx, v, m, r.Snapshot, true, step, log); err == nil {
			step(core.RestoreCheck)
			err = s.checkHealth(ctx, []clusterMachine{m}, []clusterService{v}, log)
		}
	}
	if s.ctx.Err() != nil {
		done("interrupted by a restart of Galactus, which goes on with it")
		return // the record stays open: resumeRestores
	}
	r.EndedAt = s.now()
	if err != nil {
		r.Error = err.Error()
		var re *restoreError
		if errors.As(err, &re) && re.said != "" {
			r.Error = re.said
		}
		done("failed: " + err.Error() + "; " + note)
	} else {
		r.Step = core.RestoreCheck
		done("restored; " + note)
	}
	s.setRestore(id, r)
}

// resumeRestores loads the restores and goes on with those that a restart
// interrupted: until then a service may have half of its data. Doing it again
// gives the same data.
func (s *Service) resumeRestores() error {
	all, err := s.store.KVList(s.ctx, nsRestores)
	if err != nil {
		return err
	}
	for id := range all {
		var r core.ServiceRestore
		if err := kvGetJSON(s.ctx, s.store, nsRestores, id, &r); err != nil {
			return err
		}
		v, _, err := s.clusterServiceByID(s.ctx, id)
		if errors.Is(err, core.ErrNotFound) {
			_ = s.store.KVDelete(s.ctx, nsRestores, id) // removed since
			continue
		} else if err != nil {
			return err
		}
		s.mu.Lock()
		s.restores[id] = r
		s.mu.Unlock()
		if !r.EndedAt.IsZero() {
			continue
		}
		if err := s.beginRestore(s.ctx, v, r); err != nil {
			r.EndedAt = s.now()
			r.Error = strings.TrimSpace(fmt.Sprintf("Galactus restarted meanwhile and could not go on: %v. The data may be a mixture of old and restored files: restore again", err))
			s.setRestore(id, r)
		}
	}
	return nil
}
