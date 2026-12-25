package backup

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// galactusd and the root service that backs up its data directory meet in two
// directories, each written by one side only:
//
//	<data dir>/backup/requests/<id>.json  what galactusd asks for. The service
//	                                      deletes a request when it takes it
//	<service dir>/status.json             what it answers, and how the backups
//	                                      went; readable by galactusd
//	<service dir>/secret.json             the settings with the password and the
//	                                      keys; readable by root only
//
// So galactusd needs no privilege to ask, cannot read back what it handed
// over, and the service trusts nothing but what it checked itself.

// request is one thing asked of the service.
type request struct {
	Op string `json:"op"`

	// For opConfigure. An empty password and nil keys keep what is set. The
	// password also for opTry, in place of the one that is set.
	Repository string            `json:"repository,omitempty"`
	Schedule   string            `json:"schedule,omitempty"`
	Enabled    bool              `json:"enabled,omitempty"`
	Password   string            `json:"password,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	ReplaceEnv bool              `json:"replace_env,omitempty"`
}

const (
	opConfigure = "configure"
	opConfirm   = "confirm"
	opRemove    = "remove"
	opTest      = "test"
	opRun       = "run"
	opTry       = "try"
)

// stateStatus is status.json. It holds no secret.
type stateStatus struct {
	Configured bool      `json:"configured"`
	Repository string    `json:"repository"`
	Keys       []string  `json:"keys"`
	Schedule   string    `json:"schedule"`
	Enabled    bool      `json:"enabled"`
	Confirmed  bool      `json:"confirmed"`
	Since      time.Time `json:"since"`

	LastAttempt time.Time `json:"last_attempt"`
	LastSuccess time.Time `json:"last_success"`
	Snapshot    string    `json:"snapshot"`
	LastError   string    `json:"last_error"`
	Warning     string    `json:"warning"`
	// Running is when the backup under way began.
	Running time.Time `json:"running"`
	// CutOff counts how often the last backup was cut off before its end, by
	// a restart of the server for one. It is made again then.
	CutOff int `json:"cut_off,omitempty"`
	// Trial is the last one, or the one under way.
	Trial *core.BackupTrial `json:"trial,omitempty"`
	// TrialCutOff counts how often it was cut off and made again.
	TrialCutOff int `json:"trial_cut_off,omitempty"`

	Results map[string]result `json:"results"`
}

type result struct {
	At      time.Time `json:"at"`
	Error   string    `json:"error,omitempty"`
	Message string    `json:"message,omitempty"`
}

func requestsDir(dataDir string) string { return filepath.Join(dataDir, "backup", "requests") }
func statusFile(dir string) string      { return filepath.Join(dir, "status.json") }

func readStatus(dir string) (stateStatus, error) {
	var st stateStatus
	err := readJSON(statusFile(dir), &st)
	return st, err
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// writeJSON replaces path in one step. gid -1 leaves the group alone.
func writeJSON(path string, v any, mode fs.FileMode, gid int) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".new-")
	if err != nil {
		return err
	}
	if gid >= 0 {
		err = f.Chown(-1, gid)
	}
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		_, err = f.Write(b)
	}
	err = errors.Join(err, f.Sync(), f.Close())
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

func flock(path string, how int) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		if err = syscall.Flock(int(f.Fd()), how); err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
