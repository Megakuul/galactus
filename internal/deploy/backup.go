package deploy

import (
	"context"
	"errors"
	"time"

	"github.com/megakuul/galactus/internal/backup"
	"github.com/megakuul/galactus/internal/core"
)

// backupRepository is where backups go: what the console set (SetBackups),
// otherwise what the configuration names. It is read on every use, so a change
// needs no restart.
func (s *Service) backupRepository() (core.BackupRepository, error) {
	s.mu.Lock()
	source := s.backupSource
	s.mu.Unlock()
	switch {
	case source != nil:
		return source()
	case s.cfg.BackupProduction.Repository == "":
		return core.BackupRepository{}, backup.ErrNone
	}
	return backup.FromConfig(s.cfg.BackupProduction)
}

func credsOf(r core.BackupRepository) backupCreds {
	return backupCreds{Repository: r.Repository, Password: r.Password, Env: r.Env}
}

// backupCreds is for making backups, storedBackups for reading them, which
// also works while they are switched off.
func (s *Service) backupCreds() (backupCreds, error) {
	r, err := s.backupRepository()
	if err == nil && !r.Enabled {
		err = errors.New("backups are switched off (Settings > Backups)")
	}
	if err != nil {
		return backupCreds{}, err
	}
	return credsOf(r), nil
}

func (s *Service) storedBackups() (backupCreds, error) {
	r, err := s.backupRepository()
	if err != nil {
		return backupCreds{}, err
	}
	return credsOf(r), nil
}

// backupNote is the last known backup state of a service, kept so the status
// can be shown while its machine is unreachable.
type backupNote struct {
	LastSuccess time.Time `json:"last_success"`
	LastError   string    `json:"last_error"`
	Warning     string    `json:"warning,omitempty"`
}

func noteKey(v clusterService) string { return v.ID + "/" + v.ClusterID }

func (s *Service) noteBackup(v clusterService, success time.Time, errText string) {
	ctx := context.WithoutCancel(s.ctx)
	key := noteKey(v)
	var n backupNote
	_ = kvGetJSON(ctx, s.store, nsBackup, key, &n)
	if !success.IsZero() {
		n.LastSuccess, n.LastError = success, ""
	}
	if errText != "" {
		n.LastError = errText
	}
	_ = kvPutJSON(ctx, s.store, nsBackup, key, n)
}

func publicSnapshots(list []snapshotInfo) []core.BackupSnapshot {
	out := make([]core.BackupSnapshot, 0, len(list))
	for _, si := range list {
		c := si.tag("commit")
		if c == "unknown" {
			c = ""
		}
		out = append(out, core.BackupSnapshot{ID: si.ID, Time: si.Time, SizeBytes: si.Size, Commit: c})
	}
	return out
}
