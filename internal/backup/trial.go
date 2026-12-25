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
	"regexp"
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
		st.TrialCutOff = 0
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
		return // it stays open: serve makes it again
	}
	t.EndedAt = time.Now().UTC()
	if err != nil {
		var bad *trialError
		t.Error, t.Unfinished = err.Error(), !errors.As(err, &bad)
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
		return r.noBackup()
	} else if err != nil && (res.code == resticPassword || damagedRE.MatchString(res.said)) {
		return &trialError{"the backup cannot be opened: " + err.Error()}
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
		return r.noBackup()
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
	res, err := resticTo(ctx, repo, r.cache(), pw, "dump", "--no-lock", "--archive", "tar", id, "/")
	pw.CloseWithError(err) // nil: the end
	readErr := <-read
	var own *trialError
	var unable *unableError
	switch {
	case errors.As(readErr, &unable):
		return unable
	case errors.As(readErr, &own):
		return own
	case err != nil && damagedRE.MatchString(res.said):
		return &trialError{"the backup cannot be read to its end: " + res.said}
	case err != nil:
		return fmt.Errorf("the backup cannot be read to its end: %w", err)
	case readErr != nil: // all of it came, and it is not what it should be
		return &trialError{"the backup cannot be read to its end: " + readErr.Error()}
	}
	return nil
}

// damagedRE is what restic says when something in the repository is broken or
// missing, and not when the storage does not answer.
var damagedRE = regexp.MustCompile(`(?i)wrong hash|does not match|invalid data returned|ciphertext verification|unauthenticated|not found in (the )?index|decrypt|does not exist|NoSuchKey|no such file|is not valid`)

func (r *runner) noBackup() error {
	if st, err := readStatus(r.Dir); err == nil && !st.LastSuccess.IsZero() {
		return &trialError{"there is no backup in this storage any more"}
	}
	return errors.New("there is no backup in this storage yet")
}

// trialError is what is wrong with the backup itself. Any other error kept the
// test from its end.
type trialError struct{ said string }

func (e *trialError) Error() string { return e.said }

// unableError is what this server lacks to go on.
type unableError struct{ said string }

func (e *unableError) Error() string { return e.said }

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
		return &unableError{fmt.Sprintf("the disk of this server has no room to open the database of the backup (%d MB)", size>>20)}
	}
	c, err := r.asOwner(ctx, `umask 077
trap 'rm -rf `+trialDir+`' EXIT
rm -rf `+trialDir+` && mkdir -p `+trialDir+` && cat > `+trialDir+`/galactus.db &&
sqlite3 `+trialDir+`/galactus.db 'pragma quick_check(1); select count(*) from projects; select count(*) from sessions'`)
	if err != nil {
		return &unableError{"the database of the backup could not be opened here: " + err.Error()}
	}
	var out, errb bytes.Buffer
	var cut error // the storage stopped in the middle: half a database says nothing
	c.Stdin = readerFunc(func(p []byte) (int, error) {
		n, err := body.Read(p)
		if err != nil && !errors.Is(err, io.EOF) {
			cut = err
		}
		return n, err
	})
	c.Stdout, c.Stderr = &out, &errb
	err = c.Run()
	if cut != nil {
		return cut
	}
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
		return &unableError{"the database of the backup could not be opened here: " + err.Error()}
	}
	said := strings.TrimSpace(errb.String())
	if said == "" {
		said = strings.TrimSpace(out.String())
	}
	said, _, _ = strings.Cut(said, "\n")
	if c := c.ProcessState.ExitCode(); c < 0 || c == 126 || c == 127 || strings.Contains(errb.String(), "No space left") || strings.Contains(errb.String(), "disk is full") {
		return &unableError{"the database of the backup could not be opened here" + because(said[:min(len(said), 300)])}
	}
	return &trialError{"the database in this backup cannot be used" + because(said[:min(len(said), 300)])}
}

type writerFunc func(p []byte) (int, error)

type readerFunc func(p []byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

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
