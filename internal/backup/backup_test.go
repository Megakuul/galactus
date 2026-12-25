package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func TestSchedule(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	// 2026-12-23 is a Wednesday.
	for _, c := range []struct{ sched, from, next string }{
		{"daily", "2026-12-23 10:00:00", "2026-12-24 00:00:00"},
		{"hourly", "2026-12-23 10:00:00", "2026-12-23 11:00:00"},
		{"weekly", "2026-12-23 10:00:00", "2026-12-28 00:00:00"},
		{"monthly", "2026-12-23 10:00:00", "2027-01-01 00:00:00"},
		{"03:00", "2026-12-23 02:59:59", "2026-12-23 03:00:00"},
		{"03:00", "2026-12-23 03:00:00", "2026-12-24 03:00:00"},
		{"*-*-* 03:30:15", "2026-12-23 10:00:00", "2026-12-24 03:30:15"},
		{"Sun 04:30", "2026-12-23 10:00:00", "2026-12-27 04:30:00"},
		{"Mon..Fri *-*-* 22:00", "2026-12-25 22:00:00", "2026-12-28 22:00:00"},
		{"Fri..Mon 01:00", "2026-12-22 10:00:00", "2026-12-25 01:00:00"},
		{"*-*-* 00/6:00:00", "2026-12-23 10:00:00", "2026-12-23 12:00:00"},
		{"*-*-* 1,13:05", "2026-12-23 10:00:00", "2026-12-23 13:05:00"},
	} {
		s, err := parseSchedule(c.sched)
		if err != nil {
			t.Errorf("%s: %v", c.sched, err)
			continue
		}
		if got := s.next(at(c.from)); !got.Equal(at(c.next)) {
			t.Errorf("%s after %s: %s, want %s", c.sched, c.from, got, c.next)
		}
	}
	for _, bad := range []string{"now", "25:00", "3", "Son 03:00", "2027-01-01 03:00", "*-*-31 03:00", "03:00\nExecStart=x", "00/0:00", "+3:00", "a b c d", ":", "03:00:00:00"} {
		if _, err := parseSchedule(bad); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%q accepted: %v", bad, err)
		}
	}

	last := at("2026-12-23 03:05:00")
	for _, c := range []struct {
		sched, now string
		want       bool
	}{
		{"03:00", "2026-12-24 04:00:00", false},
		{"03:00", "2026-12-25 02:59:00", false},
		{"03:00", "2026-12-25 03:01:00", true},
		{"hourly", "2026-12-23 06:00:00", false},
		{"hourly", "2026-12-23 08:00:00", true},
		{"Wed 03:00", "2026-12-30 20:00:00", false},
		{"Wed 03:00", "2026-12-31 04:00:00", true},
	} {
		if got := overdue(c.sched, last, time.Time{}, at(c.now)); got != c.want {
			t.Errorf("%s at %s: overdue %v", c.sched, c.now, got)
		}
		if got := overdue(c.sched, time.Time{}, last, at(c.now)); got != c.want {
			t.Errorf("%s at %s, never succeeded: overdue %v", c.sched, c.now, got)
		}
	}
	if overdue("daily", time.Time{}, time.Time{}, last) {
		t.Error("overdue before it was set up")
	}
}

func TestBucketInHostName(t *testing.T) {
	for in, want := range map[string]string{
		"s3:https://b-123-us-east-1-an.s3.us-east-1.amazonaws.com/galactus": "s3:https://s3.us-east-1.amazonaws.com/b-123-us-east-1-an/galactus",
		" s3:https://b.s3.us-east-1.amazonaws.com ":                         "s3:https://s3.us-east-1.amazonaws.com/b",
		"s3:https://b.s3.amazonaws.com/":                                    "s3:https://s3.amazonaws.com/b/",
		"s3:b.s3-us-west-2.amazonaws.com/a/c":                               "s3:s3-us-west-2.amazonaws.com/b/a/c",
		"s3://b.s3.us-gov-west-1.amazonaws.com/a":                           "s3://s3.us-gov-west-1.amazonaws.com/b/a",
		"s3:https://b.c.s3.dualstack.eu-central-1.amazonaws.com:443/a":      "s3:https://s3.dualstack.eu-central-1.amazonaws.com:443/b.c/a",
		"s3:https://b.s3.cn-north-1.amazonaws.com.cn/a":                     "s3:https://s3.cn-north-1.amazonaws.com.cn/b/a",
	} {
		if got := resticAddress(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
		if again := resticAddress(want); again != want {
			t.Errorf("%s became %s", want, again)
		}
		if !overlap(in, want) {
			t.Errorf("%s and %s are the same place", in, want)
		}
		if _, err := checkRepository(in, false); err != nil {
			t.Errorf("%s: %v", in, err)
		}
	}
	for _, same := range []string{
		"s3:https://s3.dualstack.us-east-1.amazonaws.com/b/a", "s3:https://s3-us-west-2.amazonaws.com/b",
		"s3:https://ap-1.s3-accesspoint.us-east-1.amazonaws.com/a", "s3:https://bucket.vpce-1a.s3.us-east-1.vpce.amazonaws.com/b/a",
		"s3:https://b.s3.example.org/a", "s3:https://b.s3.us-east-1.amazonaws.com.example.org/a", "rest:https://b.s3.us-east-1.amazonaws.com/a",
	} {
		if got := resticAddress(same); got != same {
			t.Errorf("%s became %s", same, got)
		}
	}
}

// What an earlier version saved works without being entered again.
func TestSavedBucketInHostName(t *testing.T) {
	const saved, want = "s3:https://b.s3.us-east-1.amazonaws.com/galactus", "s3:https://s3.us-east-1.amazonaws.com/b/galactus"
	dir := t.TempDir()
	r := &runner{runnerOptions: runnerOptions{Dir: dir}}
	if err := writeJSON(r.secretPath(), secretFile{Repository: saved, Password: "abc"}, 0o600, -1); err != nil {
		t.Fatal(err)
	}
	if repo, err := r.repository(); err != nil || repo.Repository != want {
		t.Errorf("Galactus itself: %s, %v", repo.Repository, err)
	}
	s := &Service{cfg: config.Config{DataDir: dir}}
	if err := os.MkdirAll(filepath.Dir(s.projectPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(s.projectPath(), projectFile{Repository: saved, Password: "abc", Version: "v1"}, 0o600, -1); err != nil {
		t.Fatal(err)
	}
	// The servers only take settings with another version.
	if repo, err := s.ProjectRepository(); err != nil || repo.Repository != want || repo.Version == "v1" {
		t.Errorf("project data: %s, version %s, %v", repo.Repository, repo.Version, err)
	}
}

func TestRepositoryAddresses(t *testing.T) {
	for _, good := range []string{
		"s3:https://s3.example.org/bucket", "s3:s3.amazonaws.com/bucket/dir", "rest:https://backup.example.org:8000/x",
		"rest:https://user@host/", "b2:bucket:dir", "azure:box:/", "sftp:u1@u1.box.de:/dir", "sftp:u1@host:dir", "sftp://u1@host:23/dir",
	} {
		if _, err := checkRepository(good, false); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
	for _, bad := range []string{
		"", "bucket", "/srv/backup", "local:/srv", "s3:https://s3.example.org", "rclone:remote:x", "rest:https://user:hunter22@host/", "sftp://u:hunter22@host/dir",
		// ssh options: these would run a program as root.
		"sftp:-oProxyCommand=reboot:/x", "sftp:-oProxyCommand=reboot@host:/x", "sftp:u@-oProxyCommand=x:/x", "sftp://-oProxyCommand=x/x", "sftp://u@-oProxyCommand=x/x",
		"s3:https://h/b\nRESTIC_PASSWORD_COMMAND=x", "sftp:u@h", "b2::x",
	} {
		_, err := checkRepository(bad, false)
		if !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%q accepted: %v", bad, err)
		} else if strings.Contains(err.Error(), "hunter22") {
			t.Errorf("the password is in the error: %v", err)
		}
	}

	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"s3:https://h/b", "s3:https://h/b/", true},
		{"s3:https://H:443/b", "s3:h/b", true},
		{"s3:https://h/b", "s3:https://h/b/tests", true},
		{"s3:https://h/b/tests", "s3:https://h/b", true},
		{"s3:https://h/b", "s3:https://h/bb", false},
		{"s3:https://h/b/x/../y", "s3:https://h/b/y", true},
		{"sftp:u@h:/p", "sftp://u@h:22/p", true},
		{"sftp:u@h:/p", "sftp:v@h:/p", false},
		{"rest:http://h:8000/a", "rest:http://h:8000/b", false},
		{"rest:http://h:8000/", "rest:http://h:8000/b", true},
		{"/srv/x", "local:/srv/x/", true},
		{"gs:bucket:/", "gs:bucket:/", true},
	} {
		if overlap(c.a, c.b) != c.same || overlap(c.b, c.a) != c.same {
			t.Errorf("%s and %s: want %v", c.a, c.b, c.same)
		}
	}
	if got := hidePassword("rest:https://me:hunter22@host/x"); strings.Contains(got, "hunter22") || !strings.Contains(got, "@host/x") {
		t.Error(got)
	}

	for _, k := range []string{"RESTIC_PASSWORD_COMMAND", "AWS_SHARED_CREDENTIALS_FILE", "LD_PRELOAD", "PATH", "B2_ACCOUNT_KEY"} {
		if _, err := checkEnv("s3", map[string]string{k: "topsecret"}); err == nil || strings.Contains(err.Error(), "topsecret") {
			t.Errorf("%s: %v", k, err)
		}
	}
	if _, err := checkEnv("s3", map[string]string{"AWS_ACCESS_KEY_ID": "a\nLD_PRELOAD=x"}); err == nil {
		t.Error("a line break in a key is accepted")
	}
}

// ------------------------------------------------------------------- world

type fakeProjects struct {
	items   []core.BackupItem
	changed int
	all     int
	tried   []core.BackupRepository
}

func (f *fakeProjects) BackupItems(context.Context) ([]core.BackupItem, error) { return f.items, nil }
func (f *fakeProjects) BackupSettingsChanged()                                 { f.changed++ }
func (f *fakeProjects) TestBackup(_ context.Context, r core.BackupRepository) (string, bool, error) {
	f.tried = append(f.tried, r)
	return "fine", true, nil
}
func (f *fakeProjects) BackupAll() error   { f.all++; return nil }
func (f *fakeProjects) BackingUpAll() bool { return false }

type world struct {
	*testing.T
	*Service
	projects *fakeProjects
	run      *runner
	log      bytes.Buffer
}

// newWorld has the root service run in this process, whenever start is called.
func newWorld(t *testing.T, change func(*config.Config, *runnerOptions)) *world {
	t.Helper()
	cfg := config.Config{DataDir: filepath.Join(t.TempDir(), "data"), StateBackup: config.StateBackup{Dir: t.TempDir()}}
	opts := runnerOptions{DataDir: cfg.DataDir, Dir: cfg.StateBackup.Dir, PruneOpts: []string{"--keep-daily 7"}, linger: 100 * time.Millisecond, allowLocal: true}
	if change != nil {
		change(&cfg, &opts)
	}
	w := &world{T: t, projects: &fakeProjects{}}
	var err error
	if w.Service, err = New(cfg, slog.New(slog.NewTextHandler(&w.log, nil))); err != nil {
		t.Fatal(err)
	}
	w.UseProjects(w.projects)
	w.allowLocal, w.answerIn = true, 10*time.Second
	w.run = &runner{runnerOptions: opts, log: &w.log}
	return w
}

// serve stands in for the path unit until the test ends.
func (w *world) serve() {
	w.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			if err := w.run.serve(ctx); err != nil {
				w.Errorf("the root service: %v", err)
				return
			}
		}
	}()
	w.Cleanup(func() { cancel(); <-done })
}

func (w *world) get(kind core.BackupKind) core.BackupSetting {
	w.Helper()
	l, err := w.List(context.Background())
	if err != nil {
		w.Fatal(err)
	}
	for _, b := range l {
		if b.Kind == kind {
			return b
		}
	}
	w.Fatal("missing")
	return core.BackupSetting{}
}

func (w *world) settled() core.BackupSetting {
	w.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		b := w.get(core.BackupOfState)
		// That it is made again is said a moment before it starts.
		if !b.Running && (!b.LastSuccess.IsZero() || b.LastError != "") && b.LastError != interrupted(1) {
			return b
		}
		if time.Now().After(end) {
			w.Fatalf("no end: %+v\n%s", b, w.log.String())
		}
	}
}

func needRestic(t *testing.T) {
	for _, p := range []string{"restic", "sqlite3"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip(p + " is not installed")
		}
	}
}

// ------------------------------------------------------------------- tests

func TestStateBackupAndRestore(t *testing.T) {
	needRestic(t)
	w := newWorld(t, nil)
	ctx := context.Background()
	data, repo := w.cfg.DataDir, filepath.Join(t.TempDir(), "repo")
	db := func(q string) string {
		out, err := exec.Command("sqlite3", filepath.Join(data, "galactus.db"), q).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	db("pragma journal_mode=wal; create table t(x); insert into t values ('kept')")
	db("create table projects(id); create table sessions(id); insert into projects values (1), (2); insert into sessions values (1), (2), (3)")
	os.MkdirAll(filepath.Join(data, "deploy", "keys"), 0o700)
	os.WriteFile(filepath.Join(data, "deploy", "keys", "k1"), []byte("ssh key"), 0o600)
	w.run.Exclude = []string{filepath.Join(data, "caches")}
	os.MkdirAll(filepath.Join(data, "caches"), 0o700)
	os.WriteFile(filepath.Join(data, "caches", "big"), []byte("cache"), 0o600)
	w.serve()

	password, _, err := w.Configure(ctx, core.BackupOfState, core.BackupChange{Enabled: true, Repository: repo, Schedule: "daily"})
	if err != nil || len(password) != 39 {
		t.Fatalf("password %q, %v", password, err)
	}
	if b := w.get(core.BackupOfState); b.Source != core.BackupFromConsole || !b.Enabled || !b.PasswordSet || b.RecoveryConfirmed || b.Repository != repo {
		t.Errorf("%+v", b)
	}
	// Not before somebody has the password.
	if err := w.Service.Run(ctx, core.BackupOfState); err == nil || !strings.Contains(err.Error(), "recovery password") {
		t.Errorf("ran unconfirmed: %v", err)
	}
	if s := w.Summary(ctx)[core.BackupOfState]; s.On || !s.Attention {
		t.Errorf("summary before the confirmation: %+v", s)
	}
	if said, err := w.Test(ctx, core.BackupOfState); err != nil || said != saidEmpty {
		t.Errorf("test: %q %v", said, err)
	}
	if err := w.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	b := w.settled()
	if b.LastError != "" || b.Warning != "" || b.LastSuccess.IsZero() || b.Overdue {
		t.Fatalf("%+v\n%s", b, w.log.String())
	}
	if said, err := w.Test(ctx, core.BackupOfState); err != nil || said != saidOpens {
		t.Errorf("test: %q %v", said, err)
	}
	if s := w.Summary(ctx)[core.BackupOfState]; !s.On || s.Attention {
		t.Errorf("summary: %+v", s)
	}
	if _, err := os.Stat(filepath.Join(data, "backup", "dump")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the copy of the database stays")
	}

	w.trials(password)

	// The server is lost; what is left is the password.
	os.RemoveAll(filepath.Join(data, "deploy"))
	db("update t set x='lost'")
	to := t.TempDir()
	c := exec.Command("restic", "restore", "latest", "--tag", stateTag, "--target", to)
	c.Env = append(os.Environ(), "RESTIC_REPOSITORY="+repo, "RESTIC_PASSWORD="+password, "RESTIC_CACHE_DIR="+t.TempDir())
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("restore: %v\n%s", err, out)
	}
	if b, err := os.ReadFile(filepath.Join(to, data, "deploy", "keys", "k1")); err != nil || string(b) != "ssh key" {
		t.Errorf("key: %q %v", b, err)
	}
	for _, gone := range []string{"caches/big", "galactus.db", "backup/requests"} {
		if _, err := os.Stat(filepath.Join(to, data, gone)); err == nil {
			t.Errorf("%s is in the backup", gone)
		}
	}
	out, err := exec.Command("sqlite3", filepath.Join(to, data, "backup", "dump", "galactus.db"), "select x from t").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "kept" {
		t.Errorf("database: %s %v", out, err)
	}

	// A wrong password shows as one, and the next good run clears it.
	if _, _, err := w.Configure(ctx, core.BackupOfState, core.BackupChange{Enabled: true, Repository: repo, Password: "wrong-password"}); err != nil {
		t.Fatal(err)
	}
	if w.get(core.BackupOfState).RecoveryConfirmed {
		t.Error("another password counts as confirmed")
	}
	if _, err := w.Test(ctx, core.BackupOfState); err == nil || !strings.Contains(err.Error(), "password does not open it") {
		t.Errorf("wrong password: %v", err)
	}
	if err := w.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); w.get(core.BackupOfState).LastError == ""; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the failure does not show")
		}
	}
	if s := w.Summary(ctx)[core.BackupOfState]; !s.Attention {
		t.Error("a failure needs no attention")
	}
	if err := w.Remove(ctx, core.BackupOfState); err != nil {
		t.Fatal(err)
	}
	if b := w.get(core.BackupOfState); b.Source != core.BackupFromNowhere || b.PasswordSet {
		t.Errorf("after the removal: %+v", b)
	}
	if l, _ := filepath.Glob(filepath.Join(w.run.Dir, "*secret*")); len(l) != 0 {
		t.Errorf("left: %v", l)
	}
}

// Secrets go in and nowhere else.
func TestSecretsStayWhereTheyAre(t *testing.T) {
	w := newWorld(t, nil)
	ctx := context.Background()
	w.serve()
	const key, pw = "SECRETKEYVALUE", "my-own-password"
	env := map[string]string{"AWS_ACCESS_KEY_ID": "id-of-the-key", "AWS_SECRET_ACCESS_KEY": key}
	for i, kind := range core.BackupKinds {
		repo := "s3:https://127.0.0.1:1/bucket" + string(rune('a'+i))
		if _, _, err := w.Configure(ctx, kind, core.BackupChange{Enabled: true, Repository: repo, Password: pw, Env: env}); err != nil {
			t.Fatal(err)
		}
		// Kept when they are not sent again.
		if p, _, err := w.Configure(ctx, kind, core.BackupChange{Enabled: true, Repository: repo, Schedule: "03:00"}); err != nil || p != "" {
			t.Fatalf("%q %v", p, err)
		}
		b := w.get(kind)
		if b.Schedule != "03:00" || strings.Join(b.Keys, ",") != "AWS_ACCESS_KEY_ID,AWS_SECRET_ACCESS_KEY" {
			t.Errorf("%+v", b)
		}
	}
	r, err := w.ProjectRepository()
	if err != nil || r.Password != pw || len(r.Env) != 2 {
		t.Errorf("%v %v", r, err)
	}
	if s := r.String(); strings.Contains(s, pw) {
		t.Error(s)
	}
	for _, d := range []string{w.cfg.DataDir, w.run.Dir} {
		filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err != nil || !e.Type().IsRegular() {
				return err
			}
			b, _ := os.ReadFile(p)
			fi, _ := e.Info()
			if has := bytes.Contains(b, []byte(key)) || bytes.Contains(b, []byte(pw)); has {
				if n := filepath.Base(p); n != "secret.json" && n != "backup-projects.json" {
					t.Errorf("%s holds a secret", p)
				}
				if fi.Mode().Perm() != 0o600 {
					t.Errorf("%s has mode %v", p, fi.Mode())
				}
			}
			return nil
		})
	}
	if s := w.log.String(); strings.Contains(s, key) || strings.Contains(s, pw) {
		t.Errorf("in the log:\n%s", s)
	}
}

func TestOneRepositoryEach(t *testing.T) {
	w := newWorld(t, nil)
	ctx := context.Background()
	w.serve()
	set := func(kind core.BackupKind, repo string) error {
		_, _, err := w.Configure(ctx, kind, core.BackupChange{Enabled: true, Repository: repo})
		return err
	}
	if err := set(core.BackupOfState, "s3:https://h.example/state"); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"s3:https://h.example/state/", "s3:h.example/state/projects"} {
		if err := set(core.BackupOfProjects, repo); !errors.Is(err, core.ErrConflict) {
			t.Errorf("%s for both: %v", repo, err)
		}
	}
	if err := set(core.BackupOfProjects, "s3:https://h.example/projects"); err != nil {
		t.Fatal(err)
	}
	if err := set(core.BackupOfState, "s3:https://h.example/projects"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("the other way round: %v", err)
	}
	if w.projects.changed != 1 {
		t.Errorf("the servers were told %d times", w.projects.changed)
	}

	// The configuration can bring the same one later. The servers must not
	// get its credentials then.
	w.cfg.StateBackup.Repository = "s3:https://h.example/projects"
	if _, err := w.ProjectRepository(); !errors.Is(err, core.ErrConflict) {
		t.Errorf("handed out: %v", err)
	}
	if b := w.get(core.BackupOfProjects); b.Problem == "" {
		t.Errorf("%+v", b)
	}
}

func TestSetInTheConfiguration(t *testing.T) {
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("from-the-file\n"), 0o600)
	w := newWorld(t, func(c *config.Config, o *runnerOptions) {
		c.BackupProduction = config.Backup{Repository: "rest:https://u:hunter22@h/p", PasswordFile: pw, Schedule: "daily"}
		c.StateBackup.Repository, c.StateBackup.Schedule = "s3:https://h/state", "Sat 03:00"
		o.Job = &configuredJob{Unit: "x.service", Repository: "s3:https://h/state", PasswordFile: pw, Schedule: "Sat 03:00"}
	})
	ctx := context.Background()
	for kind, option := range map[core.BackupKind]string{core.BackupOfState: "services.galactus.stateBackup", core.BackupOfProjects: "services.galactus.backup.production"} {
		b := w.get(kind)
		if b.Source != core.BackupFromConfig || b.SetIn != option || !b.Enabled || strings.Contains(b.Repository, "hunter22") {
			t.Errorf("%+v", b)
		}
		if _, _, err := w.Configure(ctx, kind, core.BackupChange{Repository: "s3:https://h/other"}); !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), option) {
			t.Errorf("changed: %v", err)
		}
		if err := w.Remove(ctx, kind); !errors.Is(err, core.ErrConflict) {
			t.Errorf("removed: %v", err)
		}
	}
	// The unit tells how its job ended.
	if err := w.run.note("exit-code", "1"); err != nil {
		t.Fatal(err)
	}
	if b := w.get(core.BackupOfState); !strings.Contains(b.LastError, "exit-code") {
		t.Errorf("%+v", b)
	}
	if err := w.run.note("exit-code", "11"); err != nil {
		t.Fatal(err)
	}
	if b := w.get(core.BackupOfState); !strings.Contains(b.LastError, "another restic held the repository") {
		t.Errorf("%+v", b)
	}
	if err := w.run.note("success", "0"); err != nil {
		t.Fatal(err)
	}
	if b := w.get(core.BackupOfState); b.LastError != "" || b.LastSuccess.IsZero() {
		t.Errorf("%+v", b)
	}
	w.serve()
	if _, err := w.ask(ctx, request{Op: opConfigure, Repository: "s3:https://h/x", Password: "abc"}, 5*time.Second); err == nil {
		t.Error("the root service took settings over those of the configuration")
	}
}

func TestWithoutTheRootService(t *testing.T) {
	w := newWorld(t, func(c *config.Config, _ *runnerOptions) { c.StateBackup.Dir = "" })
	if b := w.get(core.BackupOfState); b.Unavailable == "" {
		t.Errorf("%+v", b)
	}
	if _, _, err := w.Configure(context.Background(), core.BackupOfState, core.BackupChange{Repository: "s3:https://h/b"}); err == nil {
		t.Error("set up without one")
	}
	// One that does not answer: nothing secret stays behind.
	w = newWorld(t, nil)
	w.answerIn = 200 * time.Millisecond
	if _, _, err := w.Configure(context.Background(), core.BackupOfState, core.BackupChange{Repository: "s3:https://h/b"}); err == nil || !strings.Contains(err.Error(), "galactus-state-backup") {
		t.Errorf("%v", err)
	}
	if l, _ := filepath.Glob(filepath.Join(requestsDir(w.cfg.DataDir), "*")); len(l) != 0 {
		t.Errorf("left: %v", l)
	}
}

// galactusd's directory is not trusted: links in it lead nowhere, and what
// does not look right is dropped.
func TestHostileRequests(t *testing.T) {
	w := newWorld(t, nil)
	dir := requestsDir(w.cfg.DataDir)
	secret := filepath.Join(t.TempDir(), "outside.json")
	os.WriteFile(secret, []byte(`{"op":"remove","password":"root-only"}`), 0o600)
	os.Symlink(secret, filepath.Join(dir, "link.json"))
	os.WriteFile(filepath.Join(dir, "junk.json"), []byte("root-only junk"), 0o600)
	os.WriteFile(filepath.Join(dir, "big.json"), bytes.Repeat([]byte("x"), maxRequest+1), 0o600)
	os.WriteFile(filepath.Join(dir, "ssh.json"), []byte(`{"op":"configure","repository":"sftp:-oProxyCommand=id:/x","password":"abc"}`), 0o600)
	os.WriteFile(filepath.Join(dir, "env.json"), []byte(`{"op":"configure","repository":"s3:https://h/b","password":"abc","replace_env":true,"env":{"RESTIC_PASSWORD_COMMAND":"id"}}`), 0o600)
	os.WriteFile(filepath.Join(dir, "UP.json"), []byte(`{"op":"test"}`), 0o600)
	if err := w.run.serve(context.Background()); err != nil {
		t.Fatal(err)
	}
	if l, _ := os.ReadDir(dir); len(l) != 0 {
		t.Errorf("left: %v", l)
	}
	if _, err := os.Stat(secret); err != nil {
		t.Error("a file outside was deleted")
	}
	st, err := readStatus(w.run.Dir)
	if err != nil || st.Configured {
		t.Fatalf("%+v %v", st, err)
	}
	for _, id := range []string{"link", "junk", "big", "ssh", "env"} {
		if e := st.Results[id].Error; e == "" || strings.Contains(e, "root-only") {
			t.Errorf("%s: %q", id, e)
		}
	}

	// The whole directory as a link out of the data directory.
	os.Remove(dir)
	out := t.TempDir()
	os.WriteFile(filepath.Join(out, "x.json"), []byte(`{"op":"test"}`), 0o600)
	os.Symlink(out, dir)
	if _, err := w.run.take(); err == nil {
		t.Error("the link was followed")
	}
	if _, err := os.Stat(filepath.Join(out, "x.json")); err != nil {
		t.Error("a file outside was deleted")
	}
}

func TestDue(t *testing.T) {
	w := newWorld(t, nil)
	now := time.Now()
	set := func(s secretFile, st stateStatus) {
		writeJSON(w.run.secretPath(), s, 0o600, -1)
		writeJSON(statusFile(w.run.Dir), st, 0o640, -1)
	}
	on := secretFile{Password: "x", Enabled: true, Confirmed: true, Schedule: "hourly", Since: now.Add(-3 * time.Hour)}
	off, unconfirmed, fresh := on, on, on
	off.Enabled, unconfirmed.Confirmed, fresh.Since, fresh.Schedule = false, false, now, "monthly"
	monthly := on
	monthly.Schedule = "monthly"
	monthly.Since = now
	for name, c := range map[string]struct {
		s    secretFile
		st   stateStatus
		want bool
	}{
		"never ran":         {on, stateStatus{}, true},
		"off":               {off, stateStatus{}, false},
		"unconfirmed":       {unconfirmed, stateStatus{}, false},
		"just set up":       {fresh, stateStatus{}, false},
		"failed just now":   {monthly, stateStatus{LastAttempt: now}, false},
		"failed a while":    {monthly, stateStatus{LastAttempt: now.Add(-61 * time.Minute)}, true},
		"succeeded a while": {monthly, stateStatus{LastAttempt: now.Add(-61 * time.Minute), LastSuccess: now.Add(-time.Hour)}, false},
	} {
		set(c.s, c.st)
		if got := w.run.due(now); got != c.want {
			t.Errorf("%s: due %v", name, got)
		}
	}
}

// A backup that the end of its process cut off is made again at the next
// start, though not for ever, and without a schedule as well.
func TestStateBackupCutOff(t *testing.T) {
	needRestic(t)
	for cut, again := range map[int]bool{0: true, maxCutOff: false} {
		w := newWorld(t, nil)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			for ctx.Err() == nil {
				_ = w.run.serve(ctx)
			}
		}()
		_, _, err := w.Configure(context.Background(), core.BackupOfState, core.BackupChange{Repository: filepath.Join(t.TempDir(), "repo"), Schedule: "daily"})
		if err == nil {
			err = w.Confirm(context.Background())
		}
		cancel()
		<-done
		if err != nil {
			t.Fatal(err)
		}
		// Killed in the middle: it still says that it runs.
		if err := w.run.update(func(st *stateStatus) { st.Running, st.CutOff = time.Now(), cut }); err != nil {
			t.Fatal(err)
		}
		w.serve()
		if b := w.settled(); (b.LastError == "") != again || b.LastSuccess.IsZero() == again {
			t.Errorf("after %d: %+v", cut, b)
		}
	}
}

// tried waits for the end of a trial.
func (w *world) tried(password string) core.BackupTrial {
	w.Helper()
	if err := w.TryRestore(context.Background(), password); err != nil {
		w.Fatal(err)
	}
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if t := w.get(core.BackupOfState).Trial; t != nil && !t.EndedAt.IsZero() {
			if _, err := os.Stat(filepath.Join(w.cfg.DataDir, trialDir)); !errors.Is(err, fs.ErrNotExist) {
				w.Error("the copy of the database stays")
			}
			return *t
		}
		if time.Now().After(end) {
			w.Fatalf("no end: %s", w.log.String())
		}
	}
}

// trials: a backup is good when everything in it was read and its database
// opened, and what is wrong with it is said.
func (w *world) trials(password string) {
	w.Helper()
	ctx := context.Background()
	good := w.tried("")
	if good.Error != "" || good.Projects != 2 || good.Sessions != 3 || good.ServerKeys != 1 || good.Files < 2 || good.ReadBytes == 0 || good.TotalBytes == 0 || good.Backup.IsZero() || good.OwnPassword {
		w.Errorf("trial: %+v\n%s", good, w.log.String())
	}
	if own := w.tried(password); own.Error != "" || !own.OwnPassword {
		w.Errorf("with the password that was kept: %+v", own)
	}
	if own := w.tried("not-the-password"); !strings.Contains(own.Error, "password does not open it") {
		w.Errorf("with another password: %+v", own)
	}
	if s := w.Summary(ctx)[core.BackupOfState]; s.Attention {
		w.Error("a mistyped password is a problem of the backup")
	}

	// A damaged backup: the database in it is none.
	real := filepath.Join(w.cfg.DataDir, "galactus.db")
	keep, _ := os.ReadFile(real)
	if out, err := exec.Command("sqlite3", real, "drop table projects").CombinedOutput(); err != nil {
		w.Fatalf("%v: %s", err, out)
	}
	back := func() {
		before := w.get(core.BackupOfState).LastSuccess
		if err := w.Service.Run(ctx, core.BackupOfState); err != nil {
			w.Fatal(err)
		}
		for end := time.Now().Add(30 * time.Second); !w.get(core.BackupOfState).LastSuccess.After(before); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				w.Fatal("no backup")
			}
		}
	}
	back()
	if bad := w.tried(""); !strings.Contains(bad.Error, "cannot be used") || !strings.Contains(bad.Error, "projects") {
		w.Errorf("without a table: %+v", bad)
	}
	if s := w.Summary(ctx)[core.BackupOfState]; !s.Attention {
		w.Error("a backup that is no good needs no attention")
	}
	os.WriteFile(real, keep, 0o600)
	back()
	if again := w.tried(""); again.Error != "" {
		w.Errorf("%+v", again)
	}
}

// What is damaged in the storage is found, wherever it is.
func TestTrialFindsDamage(t *testing.T) {
	needRestic(t)
	w := newWorld(t, nil)
	ctx := context.Background()
	repo := filepath.Join(t.TempDir(), "repo")
	if out, err := exec.Command("sqlite3", filepath.Join(w.cfg.DataDir, "galactus.db"), "create table projects(id); create table sessions(id)").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	noise := make([]byte, 3<<20)
	rand.Read(noise)
	os.WriteFile(filepath.Join(w.cfg.DataDir, "zz"), noise, 0o600)
	w.serve()
	if err := w.TryRestore(ctx, ""); !errors.Is(err, core.ErrConflict) {
		t.Errorf("without a backup: %v", err)
	}
	if _, _, err := w.Configure(ctx, core.BackupOfState, core.BackupChange{Enabled: true, Repository: repo, Schedule: "daily"}); err != nil {
		t.Fatal(err)
	}
	if e := w.tried(""); !strings.Contains(e.Error, "no backup in this storage yet") || !e.Unfinished {
		t.Errorf("an empty storage: %+v", e)
	}
	if err := w.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	w.settled()
	// Cut off by a restart of the server, it is made again.
	if err := w.run.update(func(st *stateStatus) { st.Trial = &core.BackupTrial{StartedAt: time.Now(), Step: core.TrialRead} }); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if e := w.get(core.BackupOfState).Trial; !e.EndedAt.IsZero() {
			if e.Unfinished || e.Files == 0 {
				t.Errorf("made again: %+v", e)
			}
			break
		} else if time.Now().After(end) {
			t.Fatal("it is not made again")
		}
	}
	var big string
	var size int64
	filepath.WalkDir(filepath.Join(repo, "data"), func(p string, d fs.DirEntry, err error) error {
		if fi, e := d.Info(); err == nil && e == nil && !d.IsDir() && fi.Size() > size {
			big, size = p, fi.Size()
		}
		return nil
	})
	b, err := os.ReadFile(big)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2] ^= 0xff
	os.Chmod(big, 0o600)
	if err := os.WriteFile(big, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if said, err := w.Test(ctx, core.BackupOfState); err != nil {
		t.Errorf("the connection is fine: %s %v", said, err)
	}
	if e := w.tried(""); !strings.Contains(e.Error, "cannot be read to its end") || e.Unfinished {
		t.Errorf("a damaged file: %+v", e)
	}
	// A storage that is away says nothing about the backup, one that lost it does.
	data := filepath.Join(repo, "data")
	os.Rename(data, data+".away")
	if e := w.tried(""); e.Error == "" || e.Unfinished {
		t.Errorf("lost data: %+v", e)
	}
	os.Rename(data+".away", data)
	os.Chmod(filepath.Join(repo, "snapshots"), 0)
	if e := w.tried(""); os.Getuid() != 0 && (e.Error == "" || !e.Unfinished) {
		t.Errorf("no answer: %+v", e)
	}
	os.Chmod(filepath.Join(repo, "snapshots"), 0o700)
	if s := w.Summary(ctx)[core.BackupOfState]; os.Getuid() != 0 && s.Attention {
		t.Error("a test that did not finish is no problem of the backup")
	}
	os.RemoveAll(filepath.Join(repo, "snapshots"))
	os.Mkdir(filepath.Join(repo, "snapshots"), 0o700)
	if e := w.tried(""); !strings.Contains(e.Error, "any more") || e.Unfinished {
		t.Errorf("the backups are gone: %+v", e)
	}
}
