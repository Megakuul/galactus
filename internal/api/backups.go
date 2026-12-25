package api

import (
	"context"
	"net/http"
	"strconv"

	"github.com/megakuul/galactus/internal/core"
)

// The backups of the installation, under /settings/backups. Passwords and
// access keys only go in; a new password comes back once, in the answer to the
// request that set it.

func (s *Server) backupSettings(w http.ResponseWriter) core.BackupSettings {
	if s.deps.Backups == nil {
		missing(w, "setting up backups")
	}
	return s.deps.Backups
}

func (s *Server) writeBackupSettings(w http.ResponseWriter, r *http.Request, b core.BackupSettings, extra map[string]any) {
	list, err := b.List(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	out := map[string]any{"backups": list}
	for k, v := range extra {
		out[k] = v
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getBackupSettings(w http.ResponseWriter, r *http.Request) {
	if b := s.backupSettings(w); b != nil {
		s.writeBackupSettings(w, r, b, nil)
	}
}

func (s *Server) putBackupSettings(w http.ResponseWriter, r *http.Request) {
	b := s.backupSettings(w)
	if b == nil || !s.requireFresh(w, r) {
		return
	}
	var in core.BackupChange
	if !readJSON(w, r, &in, false) {
		return
	}
	kind := core.BackupKind(r.PathValue("kind"))
	password, warnings, err := b.Configure(r.Context(), kind, in)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.log.Info("api: backup set up", "backup", kind, "enabled", in.Enabled, "new_password", password != "", "by", currentUser(r).ID)
	if warnings == nil {
		warnings = []string{}
	}
	s.writeBackupSettings(w, r, b, map[string]any{"password": password, "warnings": warnings})
}

func (s *Server) deleteBackupSettings(w http.ResponseWriter, r *http.Request) {
	b := s.backupSettings(w)
	if b == nil || !s.requireFresh(w, r) {
		return
	}
	kind := core.BackupKind(r.PathValue("kind"))
	if err := b.Remove(r.Context(), kind); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.log.Info("api: backup settings removed", "backup", kind, "by", currentUser(r).ID)
	s.writeBackupSettings(w, r, b, nil)
}

func (s *Server) confirmBackupPassword(w http.ResponseWriter, r *http.Request) {
	b := s.backupSettings(w)
	if b == nil || !s.requireFresh(w, r) {
		return
	}
	if err := b.Confirm(r.Context()); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.log.Info("api: recovery password of the backup confirmed", "by", currentUser(r).ID)
	s.writeBackupSettings(w, r, b, nil)
}

// backupAllowed limits how often a storage is tried, by whoever.
func (s *Server) backupAllowed(w http.ResponseWriter, r *http.Request) bool {
	ok, wait := s.integ.limit.allow(s.clientIP(r))
	if !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		httpError(w, http.StatusTooManyRequests, "too many requests, try again later")
	}
	return ok
}

func (s *Server) backupKind(w http.ResponseWriter, r *http.Request) (core.BackupKind, bool) {
	if !s.backupAllowed(w, r) {
		return "", false
	}
	kind := core.BackupKind(r.PathValue("kind"))
	for _, k := range core.BackupKinds {
		if k == kind {
			return k, true
		}
	}
	httpError(w, http.StatusNotFound, "there is no such backup")
	return "", false
}

// testBackup answers 200 also when the storage does not: that is the result.
func (s *Server) testBackup(w http.ResponseWriter, r *http.Request) {
	b := s.backupSettings(w)
	if b == nil {
		return
	}
	kind, ok := s.backupKind(w, r)
	if !ok {
		return
	}
	said, err := b.Test(r.Context(), kind)
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		said = err.Error()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": err == nil, "message": said})
}

func (s *Server) runBackup(w http.ResponseWriter, r *http.Request) {
	b := s.backupSettings(w)
	if b == nil {
		return
	}
	kind, ok := s.backupKind(w, r)
	if !ok {
		return
	}
	if err := b.Run(r.Context(), kind); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.log.Info("api: backup started", "backup", kind, "by", currentUser(r).ID)
	s.writeBackupSettings(w, r, b, nil)
}

// backupSummary is "backups" in /meta. Without the service only what the
// configuration says is known.
func (s *Server) backupSummary(ctx context.Context) map[core.BackupKind]core.BackupSummary {
	if s.deps.Backups != nil {
		return s.deps.Backups.Summary(ctx)
	}
	return map[core.BackupKind]core.BackupSummary{
		core.BackupOfState:    {On: s.cfg.StateBackup.Repository != ""},
		core.BackupOfProjects: {On: s.cfg.BackupProduction.Repository != ""},
	}
}

func allOn(m map[core.BackupKind]core.BackupSummary) bool {
	for _, b := range m {
		if !b.On {
			return false
		}
	}
	return true
}

// tryBackup begins to read the newest backup of Galactus itself. How far it is
// and what came of it is in the settings ("trial").
func (s *Server) tryBackup(w http.ResponseWriter, r *http.Request) {
	b := s.backupSettings(w)
	if b == nil {
		return
	}
	var in struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in, true) {
		return
	}
	if !s.backupAllowed(w, r) {
		return
	}
	if err := b.TryRestore(r.Context(), in.Password); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.log.Info("api: trying the backup of Galactus itself", "typed_password", in.Password != "", "by", currentUser(r).ID)
	s.writeBackupSettings(w, r, b, nil)
}
