package deploy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// backupConfig is the repository for targets of a kind. Test and production
// targets use different repositories and there is no fallback: with a shared
// one, root on a test server could read and delete production's backups.
func (s *Service) backupConfig(kind core.TargetKind) (config.Backup, string) {
	if kind == core.TargetProduction {
		return s.cfg.BackupProduction, "backup_production"
	}
	return s.cfg.Backup, "backup"
}

// backupCreds reads the repository settings for targets of a kind. The files
// are read on every use, so a rotated password needs no restart.
func (s *Service) backupCreds(kind core.TargetKind) (backupCreds, error) {
	b, name := s.backupConfig(kind)
	if b.Repository == "" {
		return backupCreds{}, fmt.Errorf("no backup repository is configured for %s targets (%s.repository)", kind, name)
	}
	if b.PasswordFile == "" {
		return backupCreds{}, fmt.Errorf("no backup password file is configured for %s targets (%s.password_file)", kind, name)
	}
	pw, err := config.Secret(b.PasswordFile)
	if err != nil {
		return backupCreds{}, fmt.Errorf("backup password file cannot be read: %v", cause(err))
	}
	if pw == "" {
		return backupCreds{}, errors.New("the backup password file is empty")
	}
	c := backupCreds{Repository: b.Repository, Password: pw}
	if b.EnvFile != "" {
		data, err := os.ReadFile(b.EnvFile)
		if err != nil {
			return backupCreds{}, fmt.Errorf("backup credential file cannot be read: %v", cause(err))
		}
		c.Env, err = parseEnvFile(data)
		if err != nil {
			return backupCreds{}, err
		}
	}
	return c, nil
}

// parseEnvFile reads KEY=VALUE lines. Errors name the line, never its
// content: the values are credentials.
func parseEnvFile(data []byte) ([][2]string, error) {
	var env [][2]string
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || !envKeyRE.MatchString(k) {
			return nil, fmt.Errorf("backup credential file, line %d: expected KEY=VALUE", n)
		}
		if strings.HasPrefix(k, "RESTIC_REPOSITORY") || strings.HasPrefix(k, "RESTIC_PASSWORD") {
			return nil, fmt.Errorf("backup credential file, line %d: %s is set through backup.repository and backup.password_file", n, k)
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		env = append(env, [2]string{k, v})
	}
	return env, sc.Err()
}

// backupNote is the last known backup state, kept so the status can be shown
// while a target is unreachable.
type backupNote struct {
	LastSuccess time.Time `json:"last_success"`
	LastError   string    `json:"last_error"`
	Snapshots   int       `json:"snapshots"`
}

func (s *Service) noteBackup(projectID, targetID string, success time.Time, errText string) {
	ctx := context.WithoutCancel(s.ctx)
	key := projectID + "/" + targetID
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

// deployedState returns the target and the declaration of what currently
// runs there for the project.
func (s *Service) deployedState(ctx context.Context, projectID, targetID string) (core.DeployTarget, *record, error) {
	t, err := s.GetTarget(ctx, targetID)
	if err != nil {
		return t, nil, err
	}
	cur, err := s.current(ctx, projectID, t.ID)
	if err != nil {
		return t, nil, err
	}
	if cur == nil {
		return t, nil, fmt.Errorf("project %s has no deployment on %s: %w", projectID, t.Name, core.ErrNotFound)
	}
	return t, cur, nil
}

// tailLog keeps the end of a remote command's output for an error message.
func tailText(b *tailBuffer, secrets []string) string {
	lines := strings.Split(strings.TrimSpace(redact(b.String(), secrets)), "\n")
	if len(lines) > 15 {
		lines = lines[len(lines)-15:]
	}
	return strings.Join(lines, "\n")
}

func (s *Service) Backup(ctx context.Context, projectID, targetID, sessionID string) (core.BackupSnapshot, error) {
	if s.isCluster(ctx, targetID) {
		return s.clusterBackup(ctx, projectID, sessionID)
	}
	t, cur, err := s.deployedState(ctx, projectID, targetID)
	if err != nil {
		return core.BackupSnapshot{}, err
	}
	_, done := s.audit(core.AuditEntry{TargetID: t.ID, ProjectID: projectID, SessionID: sessionID, Action: "backup", Detail: "backup project=" + projectID})
	snap, err := s.backupNow(ctx, t, cur, "manual")
	if err != nil {
		done("failed: " + err.Error())
		return core.BackupSnapshot{}, err
	}
	done("snapshot " + snap.ID)
	return snap, nil
}

func (s *Service) backupNow(ctx context.Context, t core.DeployTarget, cur *record, reason string) (core.BackupSnapshot, error) {
	if cur.Decl.State.empty() {
		return core.BackupSnapshot{}, fmt.Errorf("the deployed commit declares no persistent state for target %s in %s: there is nothing to back up", t.Name, DeclarationFile)
	}
	creds, err := s.backupCreds(t.Kind)
	if err != nil {
		return core.BackupSnapshot{}, err
	}
	if t.HostKey == "" {
		return core.BackupSnapshot{}, errNotChecked(t)
	}
	if err := s.acquire(t, "a backup"); err != nil {
		return core.BackupSnapshot{}, err
	}
	defer s.release(t.ID)
	ctx, cancel := context.WithTimeout(ctx, s.tm.backup)
	defer cancel()
	out := &tailBuffer{max: 8192}
	id, err := s.rem.backup(ctx, t, backupSpec{
		ProjectID: cur.ProjectID, TargetID: t.ID, TargetName: t.Name, Commit: cur.Commit, Reason: reason,
		State: cur.Decl.State, Retention: cur.Decl.Backup.Retention, Creds: creds,
	}, out)
	if err != nil {
		if errors.Is(err, errSkipped) {
			err = errors.New("none of the declared paths exists on the target")
		} else if tail := tailText(out, creds.secrets()); tail != "" {
			err = fmt.Errorf("%w:\n%s", err, tail)
		}
		s.noteBackup(cur.ProjectID, t.ID, time.Time{}, lastLine(err.Error()))
		return core.BackupSnapshot{}, err
	}
	now := s.now()
	s.noteBackup(cur.ProjectID, t.ID, now, "")
	snap := core.BackupSnapshot{ID: id, Time: now, Commit: cur.Commit}
	// The size is known to the repository only; the snapshot itself is
	// already safe if this lookup fails.
	if list, err := s.rem.snapshots(ctx, t, creds, cur.ProjectID, t.ID); err == nil {
		for _, si := range list {
			if si.ID == id {
				snap.Time, snap.SizeBytes = si.Time, si.Size
			}
		}
	}
	return snap, nil
}

func (s *Service) listSnapshots(ctx context.Context, t core.DeployTarget, projectID string) ([]snapshotInfo, backupCreds, error) {
	creds, err := s.backupCreds(t.Kind)
	if err != nil {
		return nil, creds, err
	}
	if t.HostKey == "" {
		return nil, creds, errNotChecked(t)
	}
	list, err := s.rem.snapshots(ctx, t, creds, projectID, t.ID)
	if err != nil {
		return nil, creds, err
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].Time.After(list[j].Time) })
	return list, creds, nil
}

func (s *Service) Snapshots(ctx context.Context, projectID, targetID string) ([]core.BackupSnapshot, error) {
	if s.isCluster(ctx, targetID) {
		return s.clusterSnapshots(ctx, projectID)
	}
	t, err := s.GetTarget(ctx, targetID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.tm.hook)
	defer cancel()
	list, _, err := s.listSnapshots(ctx, t, projectID)
	if err != nil {
		return nil, err
	}
	return publicSnapshots(list), nil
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

// Restore replaces the project's live data on the target with a snapshot.
// It has no session parameter on purpose: it is a user action, and the
// agent-facing API must not offer it.
func (s *Service) Restore(ctx context.Context, projectID, targetID, snapshotID string) error {
	if s.isCluster(ctx, targetID) {
		return invalidf("restore one service of the cluster at a time (POST /cluster/services/{id}/restore)")
	}
	t, cur, err := s.deployedState(ctx, projectID, targetID)
	if err != nil {
		return err
	}
	_, done := s.audit(core.AuditEntry{TargetID: t.ID, ProjectID: projectID, Action: "restore", Detail: "restore project=" + projectID + " snapshot=" + snapshotID})
	note, err := s.restore(ctx, t, cur, snapshotID)
	if err != nil {
		done(strings.TrimSpace("failed: " + lastLine(err.Error()) + " " + note))
		return err
	}
	done(strings.TrimSpace("restored " + note))
	return nil
}

func (s *Service) restore(ctx context.Context, t core.DeployTarget, cur *record, snapshotID string) (note string, err error) {
	if !snapshotRE.MatchString(snapshotID) {
		return "", invalidf("%q is not a snapshot ID", snapshotID)
	}
	state := cur.Decl.State
	if state.empty() {
		return "", fmt.Errorf("the deployed commit declares no persistent state for target %s: there is nothing to restore into", t.Name)
	}
	lctx, cancel := context.WithTimeout(ctx, s.tm.hook)
	list, creds, err := s.listSnapshots(lctx, t, cur.ProjectID)
	cancel()
	if err != nil {
		return "", err
	}
	// The list only holds snapshots tagged with this project and target:
	// another project's data can never be restored here.
	var snap *snapshotInfo
	for i := range list {
		if strings.HasPrefix(list[i].ID, snapshotID) {
			if snap != nil {
				return "", fmt.Errorf("snapshot ID %q is ambiguous; give more characters", snapshotID)
			}
			snap = &list[i]
		}
	}
	if snap == nil {
		return "", fmt.Errorf("no snapshot %q of this project on target %s: %w", snapshotID, t.Name, core.ErrNotFound)
	}
	// Checked before any service is stopped: a snapshot taken under an
	// older declaration may lack what the current one wants restored.
	paths := map[string]bool{}
	for _, p := range snap.Paths {
		paths[p] = true
	}
	for _, d := range state.Directories {
		if !paths[d] {
			return "", fmt.Errorf("snapshot %s does not contain the declared directory %s (it holds: %s); nothing was changed", snap.ID[:8], d, strings.Join(snap.Paths, ", "))
		}
	}
	if len(state.Databases) > 0 {
		has := false
		for p := range paths {
			has = has || strings.HasSuffix(p, "/dumps")
		}
		if !has {
			return "", fmt.Errorf("snapshot %s contains no database dumps but the deployment declares databases; nothing was changed", snap.ID[:8])
		}
	}
	if err := s.acquire(t, "a restore"); err != nil {
		return "", err
	}
	defer s.release(t.ID)
	ctx, cancel = context.WithTimeout(ctx, s.tm.backup)
	defer cancel()
	spec := backupSpec{
		ProjectID: cur.ProjectID, TargetID: t.ID, TargetName: t.Name, Commit: cur.Commit, Reason: "pre-restore",
		State: state, Retention: cur.Decl.Backup.Retention, Creds: creds, AllowMissing: true,
	}
	out := &tailBuffer{max: 8192}
	// The data about to be replaced is saved first. This is best effort:
	// a restore is most needed exactly when the data is too broken to dump.
	if id, err := s.rem.backup(ctx, t, spec, out); err == nil {
		note = "(previous data saved as snapshot " + id + ")"
	} else {
		note = "(WARNING: the previous data could not be saved first: " + lastLine(redact(err.Error(), creds.secrets())) + ")"
	}
	out = &tailBuffer{max: 8192}
	if err := s.rem.restore(ctx, t, spec, snap.ID, out); err != nil {
		if tail := tailText(out, creds.secrets()); tail != "" {
			err = fmt.Errorf("%w:\n%s", err, tail)
		}
		return note, fmt.Errorf("restore failed, the data may be partly restored: %w", err)
	}
	if cur.Decl.HealthCheck != nil {
		lg := &deployLog{}
		if err := s.healthCheck(ctx, t, cur.Decl, time.Time{}, lg); err != nil {
			return note, fmt.Errorf("the snapshot was restored, but afterwards the %w", err)
		}
	}
	return note, nil
}

func (s *Service) BackupStatus(ctx context.Context, projectID, targetID string) (core.BackupStatus, error) {
	if s.isCluster(ctx, targetID) {
		return s.clusterBackupStatus(ctx, projectID)
	}
	t, err := s.GetTarget(ctx, targetID)
	if err != nil {
		return core.BackupStatus{}, err
	}
	st := core.BackupStatus{ProjectID: projectID, TargetID: t.ID}
	cur, err := s.current(ctx, projectID, t.ID)
	if err != nil {
		return st, err
	}
	var note backupNote
	key := projectID + "/" + t.ID
	_ = kvGetJSON(ctx, s.store, nsBackup, key, &note)
	st.LastSuccess, st.LastError, st.Snapshots = note.LastSuccess, note.LastError, note.Snapshots
	_, credErr := s.backupCreds(t.Kind)
	st.Configured = credErr == nil && cur != nil && !cur.Decl.State.empty()
	if !st.Configured || t.HostKey == "" {
		if credErr != nil && cur != nil && !cur.Decl.State.empty() {
			st.LastError = credErr.Error()
		}
		return st, nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.tm.probe)
	defer cancel()
	// The scheduled job runs on the target without the control plane; only
	// the target knows when it last succeeded.
	rs, err := s.rem.backupState(ctx, t, projectID)
	if err != nil {
		st.LastError = "status is from the last contact; the target cannot be reached now: " + err.Error()
		return st, nil
	}
	if rs.LastSuccess.After(st.LastSuccess) {
		st.LastSuccess = rs.LastSuccess
	}
	st.LastError = rs.LastError
	if !rs.Timer && st.LastError == "" {
		st.LastError = "no scheduled backups: the target has no active galactus-backup.timer (import the deploy-target module)"
	}
	if list, _, err := s.listSnapshots(ctx, t, projectID); err == nil {
		st.Snapshots = len(list)
	} else if st.LastError == "" {
		st.LastError = "snapshots cannot be listed: " + lastLine(err.Error())
	}
	note = backupNote{LastSuccess: st.LastSuccess, LastError: rs.LastError, Snapshots: st.Snapshots}
	_ = kvPutJSON(context.WithoutCancel(ctx), s.store, nsBackup, key, note)
	return st, nil
}

// cause strips the file path from an os error.
func cause(err error) error {
	if u := errors.Unwrap(err); u != nil {
		return u
	}
	return err
}
