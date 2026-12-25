package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// A trial answers whether Galactus could be set up again from its newest
// backup, without a second server and without room for a copy: the whole backup
// is read as one stream, which decrypts and checks every file, and only the
// database in it is written down, to be opened, and deleted again.

const (
	trialDir     = "backup/trial" // below the data directory
	trialTimeout = 6 * time.Hour
	trialReport  = time.Second
	// configuredDump is where the job of the NixOS configuration copies the
	// database to (nix/module.nix, stateDump).
	configuredDump = "/var/backup/galactus-state/galactus.db"
)

// beginTrial records it, so that who asked sees it at once.
func (r *runner) beginTrial(password string) error {
	if _, err := r.repository(); err != nil {
		return err
	}
	return r.update(func(st *stateStatus) {
		st.Trial = &core.BackupTrial{StartedAt: time.Now().UTC(), Step: core.TrialFind, OwnPassword: password != ""}
	})
}

func (r *runner) try(ctx context.Context, password string) {
	ctx, cancel := context.WithTimeout(ctx, trialTimeout)
	defer cancel()
	t := core.BackupTrial{StartedAt: time.Now().UTC(), Step: core.TrialFind, OwnPassword: password != ""}
	save := func() {
		c := t
		if err := r.update(func(st *stateStatus) { st.Trial = &c }); err != nil {
			fmt.Fprintln(r.log, err)
		}
	}
	err := r.tryState(ctx, password, &t, save)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("the backup could not be read within %s", trialTimeout)
	} else if ctx.Err() != nil {
		err = errors.New("the test was interrupted; start it again")
	}
	t.EndedAt = time.Now().UTC()
	if err != nil {
		t.Error = err.Error()
		fmt.Fprintln(r.log, "testing the backup failed:", err)
	}
	save()
}

func (r *runner) tryState(ctx context.Context, password string, t *core.BackupTrial, save func()) error {
	repo, err := r.repository()
	if err != nil {
		return err
	}
	if password != "" {
		repo.Password = password
	}
	// Without locks: nothing is written, and keys that may not delete would
	// leave them behind.
	var list bytes.Buffer
	if res, err := resticTo(ctx, repo, r.cache(), &list, "snapshots", "--json", "--no-lock", "--latest", "1", "--tag", stateTag); res.code == resticNoRepository {
		return errors.New("there is no backup in this storage yet")
	} else if err != nil {
		return fmt.Errorf("the backup cannot be opened: %w", err)
	}
	var snaps []struct {
		ID      string    `json:"id"`
		Time    time.Time `json:"time"`
		Summary struct {
			Bytes uint64 `json:"total_bytes_processed"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(list.Bytes(), &snaps); err != nil {
		return fmt.Errorf("the list of backups is not understood: %w", err)
	}
	id := ""
	for _, s := range snaps { // one for each set of directories
		if s.Time.After(t.Backup) {
			id, t.Backup, t.TotalBytes = s.ID, s.Time.UTC(), s.Summary.Bytes
		}
	}
	if id == "" {
		return errors.New("there is no backup in this storage yet")
	}
	t.Step = core.TrialRead
	save()

	pr, pw := io.Pipe()
	read := make(chan error, 1)
	go func() {
		err := r.readBackup(ctx, pr, t, save)
		pr.CloseWithError(errors.Join(err, io.ErrClosedPipe)) // ends restic
		read <- err
	}()
	_, err = resticTo(ctx, repo, r.cache(), pw, "dump", "--no-lock", "--archive", "tar", id, "/")
	pw.CloseWithError(err) // nil: the end
	readErr := <-read
	var own *trialError
	switch {
	case errors.As(readErr, &own):
		return own
	case err != nil:
		return fmt.Errorf("the backup cannot be read to its end: %w", err)
	case readErr != nil:
		return fmt.Errorf("the backup cannot be read to its end: %w", readErr)
	}
	return nil
}

// trialError is what is wrong with the contents of a backup, not with reading it.
type trialError struct{ said string }

func (e *trialError) Error() string { return e.said }

func (r *runner) readBackup(ctx context.Context, in io.Reader, t *core.BackupTrial, save func()) error {
	last := time.Now()
	progress := writerFunc(func(p []byte) (int, error) {
		t.ReadBytes += uint64(len(p))
		if time.Since(last) >= trialReport {
			last = time.Now()
			save()
		}
		return len(p), nil
	})
	database := false
	tr := tar.NewReader(in)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		t.Files++
		name, body := path.Clean("/"+h.Name), io.TeeReader(tr, progress)
		if name == filepath.Join(r.DataDir, "backup/dump/galactus.db") || r.Job != nil && name == configuredDump {
			if err := r.openDatabase(ctx, body, h.Size, t); err != nil {
				return err
			}
			database = true
		} else if filepath.Dir(name) == filepath.Join(r.DataDir, "deploy/keys") {
			t.ServerKeys++
		}
		if _, err := io.Copy(io.Discard, body); err != nil {
			return err
		}
	}
	if !database {
		return &trialError{"the database is missing in this backup, so Galactus could not be set up from it"}
	}
	return nil
}

// openDatabase checks the copy of the database and counts what is in it. That
// is done as galactusd's user, who may have written anything in there.
func (r *runner) openDatabase(ctx context.Context, body io.Reader, size int64, t *core.BackupTrial) error {
	const spare = 1 << 30
	var disk syscall.Statfs_t
	if err := syscall.Statfs(r.DataDir, &disk); err == nil && disk.Bavail*uint64(disk.Bsize) < uint64(size)+spare {
		return &trialError{fmt.Sprintf("the disk of this server has no room to open the database of the backup (%d MB)", size>>20)}
	}
	c, err := r.asOwner(ctx, `umask 077
trap 'rm -rf `+trialDir+`' EXIT
rm -rf `+trialDir+` && mkdir -p `+trialDir+` && cat > `+trialDir+`/galactus.db &&
sqlite3 `+trialDir+`/galactus.db 'pragma quick_check(1); select count(*) from projects; select count(*) from sessions'`)
	if err != nil {
		return err
	}
	var out, errb bytes.Buffer
	c.Stdin, c.Stdout, c.Stderr = body, &out, &errb
	err = c.Run()
	lines := strings.Fields(out.String())
	if err == nil && len(lines) == 3 && lines[0] == "ok" {
		var e1, e2 error
		t.Projects, e1 = strconv.Atoi(lines[1])
		t.Sessions, e2 = strconv.Atoi(lines[2])
		if e1 == nil && e2 == nil {
			return nil
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		return err // the stream ended, or there is no sh
	}
	said := strings.TrimSpace(errb.String())
	if said == "" {
		said = strings.TrimSpace(out.String())
	}
	said, _, _ = strings.Cut(said, "\n")
	return &trialError{"the database in this backup cannot be used" + because(said[:min(len(said), 300)])}
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// dropTrial removes what a trial left that was killed.
func (r *runner) dropTrial(ctx context.Context) {
	if _, err := os.Lstat(filepath.Join(r.DataDir, trialDir)); err != nil {
		return
	}
	if c, err := r.asOwner(ctx, "rm -rf "+trialDir); err == nil {
		_ = c.Run()
	}
}
