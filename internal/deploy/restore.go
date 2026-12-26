package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// A restore runs on its own: it takes minutes, and a page that is closed must
// not leave a service with half of its data. Its record says how far it is, so
// it can be watched, and the next start goes on with it.

// restoreError is a failure with what the machine said about it.
type restoreError struct {
	error
	said string
}

func (e *restoreError) Unwrap() error { return e.error }

// What the script of a restore says about how far it is, by the first word, and
// the outcomes it words itself.
var (
	restoreProgress = map[string]string{"looking": "", "stopping": core.RestoreStop, "restoring": core.RestoreCopy, "starting": core.RestoreStart, "restore": ""}
	restoreOutcomes = []string{"nothing was restored", "the restore stopped halfway"}
)

const restoreBegan = "looking for the snapshot"

// restoreFailure says why a restore failed at a step and what that means for
// the data. A script that was cut off says nothing about it itself.
func restoreFailure(step string, err error, limit time.Duration) string {
	said, last := "", ""
	var re *restoreError
	if errors.As(err, &re) {
		said = re.said
	}
	for line := range strings.Lines(said) {
		line = strings.TrimSpace(line)
		if slices.ContainsFunc(restoreOutcomes, func(o string) bool { return strings.HasPrefix(line, o) }) {
			return line
		}
		first, _, _ := strings.Cut(line, " ")
		if _, progress := restoreProgress[first]; !progress && line != "" && !strings.HasPrefix(line, `See "`) {
			last = line
		}
	}
	cause, cut := err.Error(), true // cut: the server may still be at it
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		cause = "it did not end within " + strings.TrimSuffix(limit.String(), "0m0s")
	case errors.Is(err, errConn) && step == core.RestoreStop && !strings.Contains(said, restoreBegan):
		return strings.TrimSuffix("nothing was restored: the server cannot be reached: "+last, ": ")
	case errors.Is(err, errConn):
		cause = strings.TrimSuffix("the connection to the server was lost: "+last, ": ")
	case exitCode(err) >= 0:
		cut = false
		if cause = last; cause == "" {
			cause = fmt.Sprintf("the restore ended on the server with exit code %d", exitCode(err))
		}
	default:
		cut = re != nil
	}
	cause = strings.TrimSuffix(cause, ".")
	switch {
	case step == core.RestoreStart && cut:
		return cause + ". Whether the service started is not known"
	case step == core.RestoreStart:
		return cause + ". The logs of the service say why"
	case cut:
		return cause + ". The server may go on with it by itself, so the data may be a mixture of old and restored files: when it answers, restore again, this snapshot or the one made just before"
	case step == core.RestoreCopy:
		return cause + ". The data may be a mixture of old and restored files: restore again, this snapshot or the one made just before"
	}
	return "nothing was restored: " + cause
}

func (s *Service) setRestore(id string, r core.ServiceRestore) {
	s.mu.Lock()
	s.restores[id] = r
	s.mu.Unlock()
	_ = kvPutJSON(context.WithoutCancel(s.ctx), s.store, nsRestores, id, r) // only watching suffers
	s.publishClusters()
}

// beginRestore puts the service's data back in the background. Step is where to
// begin: RestoreSave, or later when the data before it is saved already. It
// holds the service at once, and begins when ready, if set, is closed.
func (s *Service) beginRestore(ctx context.Context, v clusterService, r core.ServiceRestore, ready <-chan struct{}) error {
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
		if ready != nil {
			select {
			case <-ready:
			case <-s.ctx.Done():
				return
			}
		}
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
			r.Step, r.Touched = name, r.Touched || name == core.RestoreCopy
			s.setRestore(id, r)
		}
	}
	_, done := s.audit(core.AuditEntry{ClusterID: v.ClusterID, ProjectID: v.ProjectID, Action: "restore", Detail: v.Name + " snapshot=" + r.Snapshot[:min(len(r.Snapshot), 8)]})
	again := r.Step != core.RestoreSave // a restart cut it off
	if !again {
		var saved core.BackupSnapshot
		err := s.persist(ctx, func(string) {}, func() (err error) {
			saved, err = s.backupService(ctx, v, []clusterMachine{m}, "pre-restore", io.Discard)
			return err
		})
		if err == nil {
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
	halfway := r.Touched // by a try that was cut off
	if ctx.Err() == nil {
		step(core.RestoreStop)
		mctx, quiet := withMark(ctx, v.ID), func(string) {}
		err = s.persist(ctx, quiet, func() error {
			// No other server goes on with it while it is stopped here.
			ms, svcs, err := s.clusterRecords(ctx, v.ClusterID)
			if err != nil {
				return err
			}
			if err := s.suspend(ctx, ms, svcs, v.ID); err != nil {
				return err
			}
			if again {
				// What the try before started may still be at it.
				halfway = halfway || r.Touched
				sctx, cancel := context.WithTimeout(ctx, s.tm.probe)
				defer cancel()
				if err := s.rem.stop(sctx, m, v.ID, log); err != nil {
					return err
				}
			}
			again = true
			return s.restoreData(mctx, v, m, r.Snapshot, true, step, log)
		})
		if err == nil {
			step(core.RestoreCheck)
			err = s.persist(ctx, quiet, func() error { return s.checkHealth(ctx, []clusterMachine{m}, []clusterService{v}, log) })
		}
	}
	if s.ctx.Err() != nil {
		done("interrupted by a restart of Galactus, which goes on with it")
		return // the record stays open: resumeRestores
	}
	r.EndedAt = s.now()
	if err != nil {
		if r.Error = err.Error(); r.Step != core.RestoreCheck {
			r.Error = restoreFailure(r.Step, err, s.tm.backup)
			if halfway && r.Step != core.RestoreStart && !strings.Contains(r.Error, "mixture") {
				r.Error += ". This restore was interrupted before, so the data may be a mixture of old and restored files: restore again"
			}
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
		// It waits for the backup settings, which are not there yet.
		if err := s.beginRestore(s.ctx, v, r, s.backupsSet); err != nil {
			r.EndedAt = s.now()
			r.Error = strings.TrimSpace(fmt.Sprintf("Galactus restarted meanwhile and could not go on: %v. The data may be a mixture of old and restored files: restore again", err))
			s.setRestore(id, r)
		}
	}
	return nil
}
