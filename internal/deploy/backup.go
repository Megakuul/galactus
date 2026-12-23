package deploy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// backupCreds reads the settings of the backup repository. The files are read
// on every use, so a rotated password needs no restart.
func (s *Service) backupCreds() (backupCreds, error) {
	b := s.cfg.BackupProduction
	if b.Repository == "" {
		return backupCreds{}, errors.New("no backup repository is configured (backup_production.repository)")
	}
	if b.PasswordFile == "" {
		return backupCreds{}, errors.New("no backup password file is configured (backup_production.password_file)")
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
			return nil, fmt.Errorf("backup credential file, line %d: %s is set through backup_production.repository and backup_production.password_file", n, k)
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		env = append(env, [2]string{k, v})
	}
	return env, sc.Err()
}

// backupNote is the last known backup state of a service, kept so the status
// can be shown while its machine is unreachable.
type backupNote struct {
	LastSuccess time.Time `json:"last_success"`
	LastError   string    `json:"last_error"`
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

// cause strips the file path from an os error.
func cause(err error) error {
	if u := errors.Unwrap(err); u != nil {
		return u
	}
	return err
}
