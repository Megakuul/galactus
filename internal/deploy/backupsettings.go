package deploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/backup"
	"github.com/megakuul/galactus/internal/core"
)

// The scheduled backups run on the servers without the control plane, so the
// repository and the schedule are there as well. This file brings changed
// settings to them, and learns how the backups went.

var _ backup.Projects = (*Service)(nil)

const (
	backupTick = 10 * time.Minute
	// openTime is how long a storage may take to answer when it is tried.
	openTime = 40 * time.Second
)

// backupSent is what the machine of a service was told last.
type backupSent struct {
	// Version of the settings and the script (sentVersion), "" for none.
	Version string `json:"version"`
	// Since is when it got its first ones.
	Since time.Time `json:"since"`
	Error string    `json:"error,omitempty"`
}

// SetBackups has the repository come from source and keeps the servers up to
// date with it from now on.
func (s *Service) SetBackups(source func() (core.BackupRepository, error)) {
	s.mu.Lock()
	s.backupSource = source
	s.mu.Unlock()
	s.backupsOnce.Do(func() { close(s.backupsSet) })
	s.background(func() {
		// The first look at the machines comes first: it tells which answer.
		wait := time.NewTimer(min(backupTick, 2*s.tm.clusterTick))
		defer wait.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-wait.C:
			case <-s.backupWake:
			}
			next := backupTick
			if !s.sendBackupSettings(s.ctx) {
				next = time.Minute
			}
			s.lookAtBackups(s.ctx)
			wait.Reset(next)
		}
	})
}

func (s *Service) wakeBackups() {
	select {
	case s.backupWake <- struct{}{}:
	default:
	}
}

func (s *Service) BackupSettingsChanged() { s.wakeBackups() }

func sentKey(v clusterService) string { return v.ID + "/" + v.MachineID }

// persistent lists the services with data and the machines they are on.
func (s *Service) persistent(ctx context.Context) ([]clusterService, map[string]clusterMachine, error) {
	ms, svcs, err := s.clusterRecords(ctx, "")
	machines := map[string]clusterMachine{}
	for _, m := range ms {
		machines[m.ID] = m
	}
	svcs = slices.DeleteFunc(svcs, func(v clusterService) bool {
		_, ok := machines[v.MachineID]
		return !v.Spec.Persistent || !ok
	})
	return svcs, machines, err
}

// deliverBackup gives the machine of a service what its scheduled backup
// needs, or takes it away when there are to be none.
func (s *Service) deliverBackup(ctx context.Context, v clusterService, m clusterMachine, log io.Writer) error {
	r, err := s.backupRepository()
	if err == nil && !r.Enabled {
		err = errors.New("backups are switched off (Settings > Backups)")
	}
	why := err
	if err != nil {
		r.Version = ""
		err = s.rem.removeBackup(ctx, m, v.ID, log)
	} else {
		creds := credsOf(r)
		if lg, ok := log.(*deployLog); ok {
			lg.addSecrets(creds.secrets())
		}
		var timer bool
		timer, err = s.rem.installBackup(ctx, m, serviceBackup(v, "scheduled", creds), r.Schedule, log)
		if err == nil && !timer {
			err = errors.New("the server has no galactus-backup.timer, so no scheduled backups run: import Galactus' cluster-base module in its configuration")
		}
		if err != nil {
			err = errors.New(redact(err.Error(), creds.secrets()))
		}
	}
	var sent backupSent
	_ = kvGetJSON(ctx, s.store, nsBackupSent, sentKey(v), &sent)
	sent.Error = ""
	if err != nil {
		// The version stays the old one, so it is tried again.
		sent.Error = err.Error()
	} else {
		if r.Version == "" {
			sent.Since = time.Time{}
		} else if sent.Version == "" {
			sent.Since = s.now()
		}
		sent.Version = sentVersion(r.Version)
	}
	_ = kvPutJSON(context.WithoutCancel(ctx), s.store, nsBackupSent, sentKey(v), sent)
	return errors.Join(why, err)
}

// sendBackupSettings brings the machines up to date. It returns false when
// one is not yet.
func (s *Service) sendBackupSettings(ctx context.Context) bool {
	svcs, machines, err := s.persistent(ctx)
	if err != nil {
		return false
	}
	want := ""
	if r, err := s.backupRepository(); err == nil && r.Enabled {
		want = sentVersion(r.Version)
	}
	all := true
	for _, v := range svcs {
		var sent backupSent
		known := kvGetJSON(ctx, s.store, nsBackupSent, sentKey(v), &sent) == nil
		if known && sent.Version == want && sent.Error == "" {
			continue
		}
		if _, _, down := s.machineDown(v.MachineID); down {
			all = false
			continue
		}
		// A deployment or a move does it itself.
		h := hold{v.ClusterID, v.ProjectID}
		if s.acquire(h, "new backup settings") != nil {
			all = false
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, s.tm.probe)
		_ = s.deliverBackup(sctx, v, machines[v.MachineID], io.Discard)
		cancel()
		s.release(h)
		_ = kvGetJSON(ctx, s.store, nsBackupSent, sentKey(v), &sent)
		all = all && sent.Error == ""
	}
	return all
}

// lookAtBackup asks the machine of a service how its backups went; only it
// knows about the scheduled ones.
func (s *Service) lookAtBackup(ctx context.Context, v clusterService, m clusterMachine) backupNote {
	var note backupNote
	_ = kvGetJSON(ctx, s.store, nsBackup, noteKey(v), &note)
	if _, _, down := s.machineDown(v.MachineID); down || m.ID == "" {
		return note
	}
	pctx, cancel := context.WithTimeout(ctx, s.tm.probe)
	defer cancel()
	rs, err := s.rem.backupState(pctx, m, v.ID)
	if err != nil {
		return note
	}
	was := note
	if rs.LastSuccess.After(note.LastSuccess) {
		note.LastSuccess = rs.LastSuccess
	}
	note.LastError, note.Warning = rs.LastError, rs.Warning
	if r, err := s.backupRepository(); err == nil {
		secrets := credsOf(r).secrets()
		note.LastError, note.Warning = redact(note.LastError, secrets), redact(note.Warning, secrets)
	}
	if note != was {
		_ = kvPutJSON(context.WithoutCancel(ctx), s.store, nsBackup, noteKey(v), note)
	}
	return note
}

func (s *Service) lookAtBackups(ctx context.Context) {
	s.mu.Lock()
	s.backupsSeen = s.now()
	s.mu.Unlock()
	svcs, machines, err := s.persistent(ctx)
	if err != nil {
		return
	}
	slots := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, v := range svcs {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			s.lookAtBackup(ctx, v, machines[v.MachineID])
		})
	}
	wg.Wait()
}

func (s *Service) BackupItems(ctx context.Context) ([]core.BackupItem, error) {
	s.mu.Lock()
	old := s.backupSource != nil && s.now().Sub(s.backupsSeen) > time.Minute
	s.mu.Unlock()
	if old {
		s.wakeBackups()
	}
	svcs, _, err := s.persistent(ctx)
	if err != nil {
		return nil, err
	}
	out := []core.BackupItem{}
	for _, v := range svcs {
		var note backupNote
		var sent backupSent
		_ = kvGetJSON(ctx, s.store, nsBackup, noteKey(v), &note)
		_ = kvGetJSON(ctx, s.store, nsBackupSent, sentKey(v), &sent)
		it := core.BackupItem{ProjectID: v.ProjectID, Name: v.Name, Cluster: s.clusterName(ctx, v.ClusterID), LastSuccess: note.LastSuccess, LastError: note.LastError, Warning: note.Warning, Since: sent.Since}
		if sent.Error != "" {
			it.LastError = "the settings could not be brought to its server: " + lastLine(sent.Error)
		}
		out = append(out, it)
	}
	return out, nil
}

func (s *Service) TestBackup(ctx context.Context, r core.BackupRepository) (said string, tested bool, err error) {
	ms, err := s.clusterMachines(ctx, "")
	if err != nil {
		return "", false, err
	}
	creds := credsOf(r)
	type answer struct {
		name   string
		exists bool
		err    error
	}
	answers := make(chan answer, len(ms))
	n := 0
	var silent []string
	for _, m := range ms {
		if _, _, down := s.machineDown(m.ID); down {
			silent = append(silent, m.Name)
			continue
		}
		n++
		go func() {
			ctx, cancel := context.WithTimeout(ctx, openTime+s.tm.probe)
			defer cancel()
			exists, err := s.rem.openRepository(ctx, m, creds)
			answers <- answer{m.Name, exists, err}
		}()
	}
	if n == 0 {
		return "", false, nil
	}
	var names, failed []string
	exists := false
	for range n {
		a := <-answers
		if a.err != nil {
			failed = append(failed, a.name+": "+redact(a.err.Error(), creds.secrets()))
			continue
		}
		names, exists = append(names, a.name), exists || a.exists
	}
	if len(failed) > 0 {
		slices.Sort(failed)
		return "", true, errors.New(strings.Join(failed, "; "))
	}
	slices.Sort(names)
	said = "The storage answers on " + strings.Join(names, ", ") + " and the password opens the repository."
	if !exists {
		said = "The storage answers on " + strings.Join(names, ", ") + ". There is no repository yet: the first backup creates it, and shows whether the access keys may write."
	}
	if len(silent) > 0 {
		said += " Not tried on " + strings.Join(silent, ", ") + ": no contact."
	}
	return said, true, nil
}

func (s *Service) BackingUpAll() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.backingUp
}

// BackupAll backs up every project in every cluster, one after the other. How
// each went is in its status.
func (s *Service) BackupAll() error {
	if _, err := s.backupCreds(); err != nil {
		return fmt.Errorf("%w: %w", core.ErrConflict, err)
	}
	svcs, _, err := s.persistent(s.ctx)
	if err != nil {
		return err
	}
	if len(svcs) == 0 {
		return fmt.Errorf("%w: no service in a cluster keeps data, so there is nothing to back up", core.ErrConflict)
	}
	all := backupAll{ID: core.NewID()}
	for _, v := range svcs {
		if h := [2]string{v.ClusterID, v.ProjectID}; !slices.Contains(all.Left, h) {
			all.Left = append(all.Left, h)
		}
	}
	return s.backUpAll(all)
}

// backupAll is a run of BackupAll, kept under nsBackupAll until it is through.
type backupAll struct {
	ID string `json:"id"`
	// Left are the clusters and projects still to do.
	Left     [][2]string `json:"left"`
	Restarts int         `json:"restarts,omitempty"`
}

const nsBackupAll = "deploy.backup_all"

func (s *Service) backUpAll(all backupAll) error {
	s.mu.Lock()
	running := s.backingUp
	s.backingUp = true
	s.mu.Unlock()
	if running {
		return nil
	}
	if err := kvPutJSON(s.ctx, s.store, nsBackupAll, "run", all); err != nil {
		s.mu.Lock()
		s.backingUp = false
		s.mu.Unlock()
		return err
	}
	s.background(func() {
		defer func() {
			s.mu.Lock()
			s.backingUp = false
			s.mu.Unlock()
		}()
		if !s.awaitBegin(s.ctx) {
			return
		}
		for len(all.Left) > 0 {
			cluster, project := all.Left[0][0], all.Left[0][1]
			// The key finds the backup a restart cut off, or that is done.
			ctx := core.WithRequestKey(s.ctx, all.ID+"/"+cluster+"/"+project)
			_, err := s.Backup(ctx, project, cluster, "")
			for _, wait := range s.tm.again {
				// Something else is under way for the project.
				if !errors.Is(err, core.ErrConflict) || !s.sleep(s.ctx, wait) {
					break
				}
				_, err = s.Backup(ctx, project, cluster, "")
			}
			if s.ctx.Err() != nil {
				return // the next galactusd goes on
			}
			if errors.Is(err, core.ErrConflict) {
				svcs, _, _ := s.persistent(s.ctx)
				for _, v := range mine(svcs, project) {
					if v.ClusterID == cluster {
						s.noteBackup(v, time.Time{}, "it was not backed up on request: "+err.Error())
					}
				}
			}
			all.Left = all.Left[1:]
			_ = kvPutJSON(s.ctx, s.store, nsBackupAll, "run", all)
		}
		_ = s.store.KVDelete(s.ctx, nsBackupAll, "run")
	})
	return nil
}

// recoverBackupAll goes on with a run of BackupAll that a restart cut off.
func (s *Service) recoverBackupAll() error {
	var all backupAll
	err := kvGetJSON(s.ctx, s.store, nsBackupAll, "run", &all)
	if errors.Is(err, core.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	if all.Restarts++; all.Restarts > maxRestarts {
		return s.store.KVDelete(s.ctx, nsBackupAll, "run")
	}
	return s.backUpAll(all)
}

func (r *sshRemote) openRepository(ctx context.Context, t clusterMachine, creds backupCreds) (bool, error) {
	// The second time it takes a lock and removes it, which shows keys that
	// may not delete before backups fail for it.
	script := credsPreamble(creds) + haveRestic + resticLib + fmt.Sprintf(`
rc=0
timeout %d restic cat config --no-lock --quiet >/dev/null || rc=$?
if [ "$rc" = 0 ]; then
  locked 0 cat config --quiet || true
  if [ -n "$NODELETE" ]; then nodelete >&2; rc=nodelete; fi
fi
echo "GALACTUS_RESTIC=$rc"
`, int(openTime.Seconds()))
	var out, errb bytes.Buffer
	if err := r.script(ctx, t, "opening the backup repository", script, false, nil, &out, &errb); err != nil {
		return false, err
	}
	said := ""
	if errb.Len() > 0 {
		said = ": " + strings.TrimPrefix(lastLine(errb.String()), "Fatal: ")
	}
	switch rc := keyValues(out.Bytes())["GALACTUS_RESTIC"]; rc {
	case "0":
		return true, nil
	case "10":
		return false, nil
	case "nodelete":
		return false, errors.New("the password opens the repository, but " + lastLine(errb.String()))
	case "12":
		return false, errors.New("the repository exists, but this password does not open it")
	case "124":
		return false, errors.New("the storage did not answer in time" + said)
	default:
		return false, errors.New("the repository cannot be opened" + said)
	}
}
