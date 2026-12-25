package backup

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/backup/s3test"
	"github.com/megakuul/galactus/internal/core"
)

// A restic that was killed does not block the backups after it, and one at
// work is left alone.
func TestLockedStateRepository(t *testing.T) {
	needRestic(t)
	w := newWorld(t, nil)
	ctx := context.Background()
	w.run.lockWait = 2 * time.Second
	os.MkdirAll(filepath.Join(w.cfg.DataDir, "backup"), 0o700)
	repo := core.BackupRepository{Repository: filepath.Join(t.TempDir(), "repo"), Password: "lock-password"}
	if err := writeJSON(w.run.secretPath(), secretFile{Repository: repo.Repository, Password: repo.Password, Enabled: true, Confirmed: true}, 0o600, -1); err != nil {
		t.Fatal(err)
	}
	ok := func() {
		t.Helper()
		if id, warning, err := w.run.backupState(ctx); err != nil || id == "" || warning != "" {
			t.Fatalf("%q %q %v", id, warning, err)
		}
	}
	ok()
	locks := func() []string {
		m, _ := filepath.Glob(filepath.Join(repo.Repository, "locks", "*"))
		return slices.DeleteFunc(m, func(p string) bool { return strings.Contains(p, "-tmp-") }) // half written
	}
	hold := func(args ...string) *exec.Cmd {
		t.Helper()
		c := resticCmd(ctx, repo, w.run.cache(), args...)
		if _, err := c.StdinPipe(); err != nil {
			t.Fatal(err)
		}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(10 * time.Second); len(locks()) == 0; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("no lock")
			}
		}
		c.Process.Signal(syscall.SIGSTOP)
		return c
	}
	kill := func(c *exec.Cmd) { c.Process.Kill(); c.Wait() }

	c := hold("check", "--read-data")
	_, _, err := w.run.backupState(ctx)
	if err == nil || !strings.Contains(err.Error(), "nothing was saved: another restic holds the repository: PID ") || strings.Contains(err.Error(), "`unlock`") {
		t.Errorf("%v", err)
	}
	if len(locks()) != 1 {
		t.Error("the lock of a running restic was removed")
	}
	kill(c)
	ok()

	c = hold("backup", "--stdin")
	id, warning, err := w.run.backupState(ctx)
	if err != nil || id == "" || !strings.Contains(warning, "the backup was saved, but old ones could not be removed: another restic holds the repository: PID ") {
		t.Errorf("%q %q %v", id, warning, err)
	}
	kill(c)
	ok()
	if len(locks()) != 0 {
		t.Errorf("left: %v", locks())
	}
}

// Access keys that may not delete are named as the cause, and no cleanup is
// begun that would leave a lock.
func TestStateStorageRefusesToDelete(t *testing.T) {
	needRestic(t)
	w := newWorld(t, nil)
	ctx := context.Background()
	w.run.lockWait = 20 * time.Second
	os.MkdirAll(filepath.Join(w.cfg.DataDir, "backup"), 0o700)
	s3 := s3test.New(t)
	repo := core.BackupRepository{Repository: s3.URL, Password: "lock-password", Env: s3test.Env}
	env := map[string]string{}
	for _, kv := range s3test.Env {
		env[kv[0]] = kv[1]
	}
	if err := writeJSON(w.run.secretPath(), secretFile{Repository: repo.Repository, Password: repo.Password, Env: env, Enabled: true, Confirmed: true}, 0o600, -1); err != nil {
		t.Fatal(err)
	}
	told := func(said string) {
		t.Helper()
		if !strings.Contains(said, "not allowed to delete") || !strings.Contains(said, "The storage said: User: arn:aws") || strings.Contains(said, "another restic") {
			t.Errorf("%q", said)
		}
	}
	if _, warning, err := w.run.backupState(ctx); err != nil || warning != "" {
		t.Fatalf("%q %v", warning, err)
	}
	if said, err := testRepository(ctx, repo, w.run.cache()); err != nil || said != saidOpens {
		t.Errorf("%q %v", said, err)
	}
	s3.ForbidDelete(true)
	if _, err := testRepository(ctx, repo, w.run.cache()); err == nil {
		t.Error("the connection test passes")
	} else {
		told(err.Error())
	}
	for range 2 {
		id, warning, err := w.run.backupState(ctx)
		if err != nil || id == "" {
			t.Fatalf("%q %v", id, err)
		}
		told(warning)
	}
	s3.ForbidDelete(false)
	if _, err := restic(ctx, repo, w.run.cache(), "unlock"); err != nil {
		t.Fatal(err)
	}
	s3.ForbidDelete(true)
	if _, err := restic(ctx, repo, w.run.cache(), "forget", "--keep-last", "1", "--prune"); err == nil || strings.Contains(err.Error(), ".go:") || strings.Contains(err.Error(), "runtime.") {
		t.Errorf("%v", err)
	}
	if _, _, err := w.run.backupState(ctx); err == nil {
		t.Error("backed up in spite of the lock")
	} else {
		told(err.Error())
	}
	s3.ForbidDelete(false)
	if _, warning, err := w.run.backupState(ctx); err != nil || warning != "" {
		t.Errorf("%q %v", warning, err)
	}
}
