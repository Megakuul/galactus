package main

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// The backups behind /settings/backups. Nothing is backed up here: a run ends
// well after a few seconds, and an address with "bad" in it does not answer.

func seedBackupSettings() map[core.BackupKind]*core.BackupSetting {
	now := time.Now()
	return map[core.BackupKind]*core.BackupSetting{
		core.BackupOfState: {Kind: core.BackupOfState, Source: core.BackupFromNowhere, Keys: []string{}, Items: []core.BackupItem{}},
		core.BackupOfProjects: {
			Kind: core.BackupOfProjects, Source: core.BackupFromConsole, Enabled: true, PasswordSet: true,
			Repository: "s3:https://s3.example.org/orbit-projects", Schedule: "03:00",
			Keys:        []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"},
			LastSuccess: now.Add(-7 * time.Hour),
			Items:       []core.BackupItem{{ProjectID: "orbit-notes", Name: "db", Cluster: "main", LastSuccess: now.Add(-7 * time.Hour), Since: now.Add(-900 * time.Hour)}},
		},
	}
}

func (s *server) backupView() obj {
	out := []core.BackupSetting{}
	for _, k := range core.BackupKinds {
		out = append(out, *s.backupConf[k])
	}
	return obj{"backups": out}
}

func unconfirmed(b *core.BackupSetting) bool {
	return b.Kind == core.BackupOfState && !b.RecoveryConfirmed
}

func (s *server) backupSummary() map[core.BackupKind]core.BackupSummary {
	out := map[core.BackupKind]core.BackupSummary{}
	for k, b := range s.backupConf {
		out[k] = core.BackupSummary{On: b.Enabled && !unconfirmed(b), Attention: b.Enabled && (unconfirmed(b) || b.LastError != "" || b.Overdue)}
	}
	return out
}

func (s *server) startBackup(b *core.BackupSetting) {
	b.Running = true
	time.AfterFunc(3*time.Second, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		b.Running = false
		if strings.Contains(b.Repository, "bad") {
			b.LastError = "the storage does not answer: connection refused"
			return
		}
		b.LastSuccess, b.LastError, b.Overdue = time.Now(), "", false
		for i := range b.Items {
			b.Items[i].LastSuccess = b.LastSuccess
		}
	})
}

// tryStep goes through a trial: locked.
func (s *server) tryStep(b *core.BackupSetting, t core.BackupTrial, wrong bool) {
	const total = 6 << 30
	switch {
	case wrong && t.Step == core.TrialRead:
		t = core.BackupTrial{StartedAt: t.StartedAt, EndedAt: time.Now(), OwnPassword: true, Error: "the backup cannot be opened: the repository exists, but this password does not open it"}
	case t.ReadBytes >= total:
		t.EndedAt, t.Files, t.Projects, t.Sessions, t.ServerKeys = time.Now(), 48211, 12, 340, 2
	default:
		next := t
		if t.Step == core.TrialRead {
			next.ReadBytes += total / 5
		}
		next.Step, next.Backup, next.TotalBytes = core.TrialRead, b.LastSuccess, total
		s.after(1500*time.Millisecond, func() { s.tryStep(b, next, wrong) })
	}
	b.Trial = &t
}

func (s *server) backupRoutes(api apiFunc) {
	conf := func(r *http.Request) (*core.BackupSetting, error) {
		if b := s.backupConf[core.BackupKind(r.PathValue("kind"))]; b != nil {
			return b, nil
		}
		return nil, notFound("backup")
	}
	api("GET /settings/backups", func(*http.Request) (any, error) { return s.backupView(), nil })
	api("PUT /settings/backups/{kind}", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		b, err := conf(r)
		if err != nil {
			return nil, err
		}
		var in core.BackupChange
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if !strings.Contains(in.Repository, ":") {
			return nil, invalid("%q is not the address of a restic repository, such as s3:https://s3.example.org/bucket", in.Repository)
		}
		for _, o := range s.backupConf {
			if o != b && o.Repository == in.Repository {
				return nil, conflict("this repository is used by the other backup already; each needs one of its own")
			}
		}
		password := in.Password
		if in.NewPassword || password == "" && !b.PasswordSet {
			password = "demo-demo-demo-demo-demo-demo-demo-demo"
		}
		b.Source, b.Enabled, b.Repository, b.Schedule, b.PasswordSet = core.BackupFromConsole, in.Enabled, in.Repository, in.Schedule, true
		if password != "" {
			b.RecoveryConfirmed = false
		}
		if len(in.Env) > 0 {
			b.Keys = slices.Sorted(maps.Keys(in.Env))
		}
		out := s.backupView()
		out["password"], out["warnings"] = password, []string{}
		return out, nil
	})
	api("DELETE /settings/backups/{kind}", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		b, err := conf(r)
		if err != nil {
			return nil, err
		}
		*b = core.BackupSetting{Kind: b.Kind, Source: core.BackupFromNowhere, Keys: []string{}, Items: []core.BackupItem{}}
		return s.backupView(), nil
	})
	api("POST /settings/backups/state/confirm", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		b := s.backupConf[core.BackupOfState]
		b.RecoveryConfirmed = true
		if b.Enabled {
			s.startBackup(b)
		}
		return s.backupView(), nil
	})
	api("POST /settings/backups/{kind}/test", func(r *http.Request) (any, error) {
		b, err := conf(r)
		if err != nil {
			return nil, err
		}
		if strings.Contains(b.Repository, "bad") {
			return obj{"ok": false, "message": "the storage does not answer: connection refused"}, nil
		}
		return obj{"ok": true, "message": "The storage answers and the password opens the repository."}, nil
	})
	api("POST /settings/backups/state/try", func(r *http.Request) (any, error) {
		var in struct {
			Password string `json:"password"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		b := s.backupConf[core.BackupOfState]
		if b.Source == core.BackupFromNowhere {
			return nil, conflict("the backup of Galactus itself is not set up")
		}
		s.tryStep(b, core.BackupTrial{StartedAt: time.Now(), Step: core.TrialFind, OwnPassword: in.Password != ""}, in.Password == "wrong")
		return s.backupView(), nil
	})
	api("POST /settings/backups/{kind}/run", func(r *http.Request) (any, error) {
		b, err := conf(r)
		if err != nil {
			return nil, err
		}
		if !b.Enabled || unconfirmed(b) {
			return nil, conflict("this backup is not on")
		}
		s.startBackup(b)
		return s.backupView(), nil
	})
}
