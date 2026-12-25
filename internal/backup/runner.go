package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// The root service: `galactusd state-backup <options.json>` with the NixOS
// module's galactus-state-backup.service. It starts when a request file
// appears and every few minutes, does what is asked for and what is due, and
// ends. Everything that comes from galactusd is checked here again: whoever
// takes over galactusd must not become root through this.

const (
	runnerCommand = "state-backup"
	stateTag      = "galactus-state"
	runnerPoll    = 200 * time.Millisecond
	// retryAfter is when a failed backup is tried again.
	retryAfter = time.Hour
	maxRequest = 64 << 10
)

// runnerOptions is the options file, written by the NixOS module.
type runnerOptions struct {
	DataDir string `json:"data_dir"`
	// Dir is the service's own directory, see files.go.
	Dir string `json:"dir"`
	// Paths are backed up besides DataDir.
	Paths     []string `json:"paths"`
	Exclude   []string `json:"exclude"`
	PruneOpts []string `json:"prune_opts"`
	// Job is the backup of the NixOS configuration, if that has one. The
	// console's settings are not used then.
	Job *configuredJob `json:"job"`

	// For tests: how long to wait for further requests, and whether a
	// directory may be the repository.
	linger     time.Duration
	allowLocal bool
}

type configuredJob struct {
	Unit         string `json:"unit"`
	Repository   string `json:"repository"`
	PasswordFile string `json:"password_file"`
	EnvFile      string `json:"env_file"`
	Schedule     string `json:"schedule"`
}

// secretFile is secret.json.
type secretFile struct {
	Repository string            `json:"repository"`
	Password   string            `json:"password"`
	Env        map[string]string `json:"env"`
	Schedule   string            `json:"schedule"`
	Enabled    bool              `json:"enabled"`
	Confirmed  bool              `json:"confirmed"`
	Since      time.Time         `json:"since"`
}

func (s secretFile) repository() core.BackupRepository {
	return core.BackupRepository{Repository: s.Repository, Password: s.Password, Env: envList(s.Env)}
}

type runner struct {
	runnerOptions
	log io.Writer
	// lockWait shortens the wait for a locked repository in tests.
	lockWait time.Duration
}

// MaybeRun makes the process the root service and exits, if it was started as
// one.
//
//	galactusd state-backup <options>             serve requests and the schedule
//	galactusd state-backup <options> note        record how the NixOS job ended
//	galactusd state-backup <options> restic ...  restic with the settings
func MaybeRun() {
	if len(os.Args) < 3 || os.Args[1] != runnerCommand {
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	r := &runner{log: os.Stderr}
	r.linger = 3 * time.Second
	err := readJSON(os.Args[2], &r.runnerOptions)
	if err == nil {
		switch args := os.Args[3:]; {
		case len(args) == 0:
			err = r.serve(ctx)
		case args[0] == "note":
			err = r.note(os.Getenv("SERVICE_RESULT"), os.Getenv("EXIT_STATUS"))
		case args[0] == "restic":
			err = r.passThrough(args[1:])
		default:
			err = fmt.Errorf("unknown argument %q", args[0])
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "galactusd state-backup:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// maxCutOff is how often a backup that was cut off is made again at once.
// Afterwards the schedule decides: it may be what brings the server down.
const maxCutOff = 3

func interrupted(n int) string {
	if n > maxCutOff {
		return fmt.Sprintf("the backup was interrupted %d times in a row; the next one is made as scheduled", n)
	}
	return "the backup was interrupted and is made again"
}

func (r *runner) secretPath() string { return filepath.Join(r.Dir, "secret.json") }

func (r *runner) secret() (secretFile, error) {
	var s secretFile
	err := readJSON(r.secretPath(), &s)
	if errors.Is(err, os.ErrNotExist) {
		return secretFile{}, nil
	}
	s.Repository = resticAddress(s.Repository)
	return s, err
}

// gid is the group that may read the status: the one of the directory.
func (r *runner) gid() int {
	if fi, err := os.Stat(r.Dir); err == nil {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			return int(st.Gid)
		}
	}
	return -1
}

// update changes status.json. The NixOS job writes to it as well.
func (r *runner) update(change func(*stateStatus)) error {
	l, err := flock(filepath.Join(r.Dir, "status.lock"), syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer l.Close()
	st, err := readStatus(r.Dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(r.log, "the status was not readable and starts anew:", err)
		st = stateStatus{}
	}
	change(&st)
	return writeJSON(statusFile(r.Dir), st, 0o640, r.gid())
}

func (r *runner) serve(ctx context.Context) error {
	l, err := flock(filepath.Join(r.Dir, "run.lock"), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		return fmt.Errorf("another one runs already: %w", err)
	}
	defer l.Close()
	again, tryAgain := false, false
	if err := r.publish(func(st *stateStatus) {
		if !st.Running.IsZero() {
			st.Running, st.CutOff = time.Time{}, st.CutOff+1
			st.LastError = interrupted(st.CutOff)
		}
		again = st.CutOff > 0 && st.CutOff <= maxCutOff
		if t := st.Trial; t != nil && t.EndedAt.IsZero() {
			// A password that was typed in is not kept, so that one cannot be
			// made again.
			if st.TrialCutOff++; t.OwnPassword || st.TrialCutOff > maxCutOff {
				t.EndedAt, t.Error, t.Unfinished = time.Now().UTC(), "it was interrupted; start it again", true
			} else {
				tryAgain = true
			}
		}
	}); err != nil {
		return err
	}
	r.dropTrial(ctx)
	var running chan struct{}
	trying := false
	start := func(what func()) {
		running = make(chan struct{})
		go func() {
			defer close(running)
			what()
		}()
	}
	backup := func() { trying = false; start(func() { r.backup(ctx) }) }
	if again && r.mayRun() == nil {
		backup()
	} else if tryAgain {
		trying = true
		start(func() { r.try(ctx, "") })
	}
	idle := time.Now()
	for {
		reqs, err := r.take()
		if err != nil {
			// The path unit starts us again for as long as the file is there.
			select {
			case <-ctx.Done():
			case <-time.After(30 * time.Second):
			}
			return err
		}
		for _, q := range reqs {
			idle = time.Now()
			res := result{At: time.Now().UTC()}
			if q.err == nil && q.Op == opRun {
				if q.err = r.mayRun(); q.err == nil && running == nil {
					backup()
				} else if q.err == nil && trying {
					q.err = errors.New("the newest backup is being tested; back up when that is done")
				}
			} else if q.err == nil && q.Op == opTry {
				switch {
				case trying && running != nil:
					q.err = errors.New("the newest backup is being tested already")
				case running != nil:
					q.err = errors.New("a backup is running; test it when that is done")
				default:
					if q.err = r.beginTrial(q.Password); q.err == nil {
						trying = true
						start(func() { r.try(ctx, q.Password) })
					}
				}
			} else if q.err == nil {
				res.Message, q.err = r.do(ctx, q.request)
			}
			if q.err != nil {
				res.Error = q.err.Error()
			}
			if err := r.update(func(st *stateStatus) {
				maps.DeleteFunc(st.Results, func(_ string, x result) bool { return time.Since(x.At) > 10*time.Minute })
				if st.Results == nil {
					st.Results = map[string]result{}
				}
				st.Results[q.id] = res
			}); err != nil {
				return err
			}
		}
		if running == nil && r.due(time.Now()) {
			backup()
		}
		if running == nil && time.Since(idle) >= r.linger {
			return nil
		}
		select {
		case <-ctx.Done():
			if running != nil {
				<-running
			}
			return nil
		case <-running:
			running, idle = nil, time.Now()
		case <-time.After(runnerPoll):
		}
	}
}

type takenRequest struct {
	id string
	request
	err error
}

var requestID = regexp.MustCompile(`^[a-z0-9]{1,64}$`)

// take reads the requests and deletes them. They are in a directory that
// belongs to galactusd: os.Root keeps a link in it from leading elsewhere.
func (r *runner) take() ([]takenRequest, error) {
	root, err := os.OpenRoot(r.DataDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir := "backup/requests"
	d, err := root.Open(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	var out []takenRequest
	for _, n := range names {
		id, ok := strings.CutSuffix(n, ".json")
		if !ok {
			continue
		}
		q := takenRequest{id: id}
		q.request, q.err = readRequest(root, dir+"/"+n)
		// Also when it is not understood: we are started for as long as it
		// is there.
		if err := root.Remove(dir + "/" + n); errors.Is(err, os.ErrNotExist) {
			continue // withdrawn
		} else if err != nil {
			return nil, err
		}
		if requestID.MatchString(id) {
			out = append(out, q)
		}
	}
	return out, nil
}

func readRequest(root *os.Root, name string) (request, error) {
	var q request
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return q, errors.New("the request is not readable")
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Size() > maxRequest {
		return q, errors.New("the request is not a small file")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxRequest))
	if err != nil || json.Unmarshal(b, &q) != nil {
		// What is in it may be a secret.
		return q, errors.New("the request is not understood")
	}
	return q, nil
}

func (r *runner) do(ctx context.Context, q request) (string, error) {
	if q.Op == opTest {
		repo, err := r.repository()
		if err != nil {
			return "", err
		}
		return testRepository(ctx, repo, r.cache())
	}
	if r.Job != nil {
		return "", errors.New("this backup is set in the NixOS configuration of the server")
	}
	s, err := r.secret()
	if err != nil {
		return "", err
	}
	changed := false
	switch q.Op {
	case opConfigure:
		repo, err := checkRepository(q.Repository, r.allowLocal)
		if err != nil {
			return "", err
		}
		if _, err := parseSchedule(q.Schedule); err != nil {
			return "", err
		}
		if err := checkPassword(q.Password); err != nil {
			return "", err
		}
		if q.ReplaceEnv {
			s.Env = q.Env
		}
		if s.Env, err = checkEnv(repo.scheme, s.Env); err != nil {
			return "", err
		}
		if q.Password != "" {
			s.Confirmed = s.Confirmed && s.Password == q.Password
			s.Password = q.Password
		}
		if s.Password == "" {
			return "", errors.New("the password is missing")
		}
		if q.Enabled && !s.Enabled {
			s.Since = time.Now().UTC()
		}
		// What was tried was another backup.
		changed = q.Password != "" || resticAddress(q.Repository) != s.Repository
		s.Repository, s.Schedule, s.Enabled = resticAddress(q.Repository), strings.TrimSpace(q.Schedule), q.Enabled
	case opConfirm:
		if s.Password == "" {
			return "", errors.New("this backup is not set up")
		}
		s.Confirmed, s.Since = true, time.Now().UTC()
	case opRemove:
		if err := os.Remove(r.secretPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		return "", r.publish(func(st *stateStatus) {
			*st = stateStatus{Results: st.Results, Running: st.Running}
		})
	default:
		return "", errors.New("the request is not understood")
	}
	if err := writeJSON(r.secretPath(), s, 0o600, -1); err != nil {
		return "", err
	}
	return "", r.publish(func(st *stateStatus) {
		if changed {
			st.Trial = nil
		}
	})
}

// publish writes the settings, without what is secret, into the status.
func (r *runner) publish(change func(*stateStatus)) error {
	s, err := r.secret()
	if err != nil {
		return err
	}
	return r.update(func(st *stateStatus) {
		if change != nil {
			change(st)
		}
		if j := r.Job; j != nil {
			st.Configured, st.Enabled, st.Confirmed = true, true, true
			st.Repository, st.Schedule, st.Keys = hidePassword(j.Repository), j.Schedule, nil
			if st.Since.IsZero() {
				st.Since = time.Now().UTC()
			}
			return
		}
		st.Configured, st.Enabled, st.Confirmed = s.Password != "", s.Enabled, s.Confirmed
		st.Repository, st.Schedule, st.Since = s.Repository, s.Schedule, s.Since
		st.Keys = slices.Sorted(maps.Keys(s.Env))
	})
}

// repository is what restic is run with.
func (r *runner) repository() (core.BackupRepository, error) {
	if r.Job == nil {
		s, err := r.secret()
		if err == nil && s.Password == "" {
			err = errors.New("this backup is not set up")
		}
		return s.repository(), err
	}
	return FromConfig(config.Backup{Repository: r.Job.Repository, PasswordFile: r.Job.PasswordFile, EnvFile: r.Job.EnvFile, Schedule: r.Job.Schedule})
}

func (r *runner) mayRun() error {
	if r.Job != nil {
		return nil
	}
	s, err := r.secret()
	switch {
	case err != nil:
		return err
	case s.Password == "":
		return errors.New("this backup is not set up")
	case !s.Confirmed:
		return errors.New("confirm first that the recovery password is kept somewhere else")
	}
	return nil
}

func (r *runner) due(now time.Time) bool {
	s, err := r.secret()
	if err != nil || r.Job != nil || !s.Enabled || !s.Confirmed {
		return false
	}
	sched, err := parseSchedule(s.Schedule)
	if err != nil {
		return false
	}
	st, err := readStatus(r.Dir)
	if err != nil {
		return false
	}
	last := s.Since
	if st.LastAttempt.After(last) {
		last = st.LastAttempt
	}
	return !now.Before(sched.next(last.In(now.Location()))) ||
		st.LastAttempt.After(st.LastSuccess) && now.Sub(st.LastAttempt) > retryAfter
}

func (r *runner) cache() string { return filepath.Join(r.Dir, "cache") }

// backup makes one and records how it went.
func (r *runner) backup(ctx context.Context) {
	now := time.Now().UTC()
	if err := r.update(func(st *stateStatus) { st.Running, st.LastAttempt = now, now }); err != nil {
		fmt.Fprintln(r.log, err)
		return
	}
	if r.Job != nil {
		// Its end is recorded by the unit itself (note), however it began.
		err := exec.CommandContext(ctx, "systemctl", "start", r.Job.Unit).Run()
		_ = r.update(func(st *stateStatus) {
			st.Running = time.Time{}
			if err != nil && st.LastError == "" {
				st.LastError = "the backup failed; see journalctl -u " + r.Job.Unit
			}
		})
		return
	}
	snapshot, warning, err := r.backupState(ctx)
	if ctx.Err() != nil {
		err = errors.New("the backup was interrupted")
	}
	if err != nil {
		fmt.Fprintln(r.log, "backup failed:", err)
	} else {
		fmt.Fprintln(r.log, "saved snapshot", snapshot, warning)
	}
	_ = r.update(func(st *stateStatus) {
		st.Running = time.Time{}
		if ctx.Err() != nil {
			st.CutOff++
			st.LastError = interrupted(st.CutOff)
			return
		}
		st.CutOff = 0
		if err != nil {
			st.LastError = err.Error()
			return
		}
		st.LastSuccess, st.Snapshot, st.LastError, st.Warning = time.Now().UTC(), snapshot, "", warning
	})
}

func (r *runner) backupState(ctx context.Context) (snapshot, warning string, err error) {
	repo, err := r.repository()
	if err != nil {
		return "", "", err
	}
	res, err := restic(ctx, repo, r.cache(), "cat", "config", "--no-lock", "--quiet")
	if res.code == resticNoRepository {
		_, err = restic(ctx, repo, r.cache(), "init", "--quiet")
	}
	if err != nil {
		return "", "", fmt.Errorf("the repository cannot be opened: %w", err)
	}
	if err := r.dump(ctx, true); err != nil {
		return "", "", err
	}
	defer r.dump(context.WithoutCancel(ctx), false)
	wait, cleanupWait := 35*time.Minute, 10*time.Minute // a lock is stale after 30
	if r.lockWait > 0 {
		wait, cleanupWait = r.lockWait, r.lockWait
	}
	args := []string{"backup", "--json", "--tag", stateTag}
	for _, x := range append(slices.Clone(r.Exclude), filepath.Join(r.DataDir, "galactus.db"), filepath.Join(r.DataDir, "galactus.db-*"), requestsDir(r.DataDir), filepath.Join(r.DataDir, trialDir)) {
		args = append(args, "--exclude", x)
	}
	args = append(args, "--", r.DataDir)
	for _, p := range r.Paths {
		if _, err := os.Stat(p); err == nil {
			args = append(args, p)
		}
	}
	res, err = lockedRestic(ctx, wait, repo, r.cache(), args...)
	switch {
	case res.code == resticIncomplete && res.snapshot != "":
		// Sessions work in there meanwhile: what one just deleted is no
		// failure, but it is said.
		warning = fmt.Sprintf("%d files could not be read, %s", res.problems, res.said)
	case err != nil:
		return "", "", fmt.Errorf("nothing was saved: %w", err)
	case res.snapshot == "":
		return "", "", errors.New("restic did not report a snapshot")
	}
	saved := res.snapshot
	if res.noDelete != "" {
		return saved, strings.TrimPrefix(warning+"; the backup was saved, but "+mayNotDelete(res.noDelete).Error(), "; "), nil
	}
	forget := []string{"forget", "--quiet", "--prune", "--tag", stateTag, "--group-by", "tags"}
	for _, o := range r.PruneOpts {
		forget = append(forget, strings.Fields(o)...)
	}
	if res, err := lockedRestic(ctx, cleanupWait, repo, r.cache(), forget...); err != nil && len(r.PruneOpts) > 0 {
		if res.noDelete != "" {
			err = mayNotDelete(res.noDelete)
		}
		// The snapshot exists. With keys that may only add, this is normal.
		warning = strings.TrimPrefix(warning+"; the backup was saved, but old ones could not be removed: "+err.Error(), "; ")
	}
	return saved, warning, nil
}

// dump makes a consistent copy of the database while galactusd uses it, or
// removes it. That is done as galactusd's user: it is its file, and nothing it
// put in there is opened by root.
func (r *runner) dump(ctx context.Context, create bool) error {
	script := "rm -rf backup/dump"
	if create {
		script += ` && umask 077 && mkdir -p backup/dump && if [ -e galactus.db ]; then sqlite3 galactus.db ".backup 'backup/dump/galactus.db'"; fi`
	}
	c, err := r.asOwner(ctx, script)
	if err != nil {
		return err
	}
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("copying the database: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// asOwner prepares a script that runs in the data directory as galactusd's
// user.
func (r *runner) asOwner(ctx context.Context, script string) (*exec.Cmd, error) {
	c := exec.CommandContext(ctx, "sh", "-c", script)
	c.Dir = r.DataDir
	c.Env = []string{"PATH=" + os.Getenv("PATH")}
	fi, err := os.Stat(r.DataDir)
	if err != nil {
		return nil, err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		c.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: st.Uid, Gid: st.Gid}}
	}
	return c, nil
}

// note is called when the NixOS job ends, with systemd's word for how.
func (r *runner) note(how, exit string) error {
	now := time.Now().UTC()
	return r.update(func(st *stateStatus) {
		st.LastAttempt = now
		if how == "success" {
			st.LastSuccess, st.LastError = now, ""
			return
		}
		unit := ""
		if r.Job != nil {
			unit = "; see journalctl -u " + r.Job.Unit
		}
		st.LastError = "the backup failed (" + how + ")" + unit
		if exit == strconv.Itoa(resticLocked) {
			st.LastError = "another restic held the repository for too long, so the backup or the removal of old ones did not run" + unit + ". If that restic was interrupted, its lock expires 30 minutes later and the next backup removes it. If this stays, the access keys may not be allowed to delete (on S3: s3:DeleteObject)"
		}
	})
}

// passThrough replaces this process with restic, for restoring by hand.
func (r *runner) passThrough(args []string) error {
	repo, err := r.repository()
	if err != nil {
		return err
	}
	c := resticCmd(context.Background(), repo, r.cache(), args...)
	if c.Err != nil {
		return c.Err
	}
	return syscall.Exec(c.Path, c.Args, c.Env)
}
