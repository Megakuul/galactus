package deploy

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/backup/s3test"
)

// lockWorld is a server with real restic and one service that has a snapshot.
type lockWorld struct {
	*testing.T
	w    *sshWorld
	tg   clusterMachine
	spec backupSpec
	id   string
}

func newLockWorld(t *testing.T, wait string) *lockWorld {
	needRestic(t)
	w := newSSHWorld(t)
	root := t.TempDir()
	// The scripts are run by the server, which is this process.
	t.Setenv("RESTIC_CACHE_DIR", t.TempDir())
	t.Setenv("GALACTUS_LOCK_WAIT", wait)
	l := &lockWorld{T: t, w: w, tg: w.pinned(t)}
	l.spec = l.service("svc1", backupCreds{Repository: filepath.Join(root, "repo"), Password: "lock-password"})
	l.id = l.mustBackup(l.spec)
	return l
}

func (l *lockWorld) service(id string, creds backupCreds) backupSpec {
	dir := filepath.Join(l.TempDir(), id)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("saved"), 0o644)
	return backupSpec{ServiceID: id, ClusterID: "c1", Commit: strings.Repeat("1", 40), Reason: "manual", Dir: dir, Creds: creds}
}

func (l *lockWorld) mustBackup(spec backupSpec) string {
	l.Helper()
	var log bytes.Buffer
	id, _, err := l.w.rem.backup(context.Background(), l.tg, spec, &log)
	if err != nil {
		l.Fatalf("backup: %v\n%s", err, log.String())
	}
	return id
}

func (l *lockWorld) locks() []string {
	m, _ := filepath.Glob(filepath.Join(l.spec.Creds.Repository, "locks", "*"))
	return slices.DeleteFunc(m, func(p string) bool { return strings.Contains(p, "-tmp-") }) // half written
}

func (l *lockWorld) restic(args ...string) *exec.Cmd {
	c := exec.Command("restic", args...)
	c.Env = append(os.Environ(), "RESTIC_REPOSITORY="+l.spec.Creds.Repository, "RESTIC_PASSWORD="+l.spec.Creds.Password)
	return c
}

// hold starts a restic that needs the repository for itself and freezes it
// while it has the lock: it is running, and does not end.
func (l *lockWorld) hold() *exec.Cmd {
	l.Helper()
	for range 20 {
		c := l.restic("check", "--read-data")
		if err := c.Start(); err != nil {
			l.Fatal(err)
		}
		for end := time.Now().Add(5 * time.Second); len(l.locks()) == 0 && time.Now().Before(end); {
			time.Sleep(time.Millisecond)
		}
		c.Process.Signal(syscall.SIGSTOP)
		time.Sleep(20 * time.Millisecond)
		if len(l.locks()) == 1 {
			l.Cleanup(func() { c.Process.Kill(); c.Wait() })
			return c
		}
		c.Process.Kill()
		c.Wait()
	}
	l.Fatal("no restic could be caught with its lock")
	return nil
}

func kill(c *exec.Cmd) {
	c.Process.Kill()
	c.Wait()
}

func TestStaleLockIsRemoved(t *testing.T) {
	l := newLockWorld(t, "20")
	ctx := context.Background()
	kill(l.hold())
	if n := len(l.locks()); n != 1 {
		t.Fatalf("%d locks left by the killed restic", n)
	}
	l.mustBackup(l.spec)
	if n := len(l.locks()); n != 0 {
		t.Errorf("%d locks after the backup", n)
	}
	kill(l.hold())
	if s, err := l.w.rem.snapshots(ctx, l.tg, l.spec.Creds, "svc1", "c1"); err != nil || len(s) != 2 {
		t.Errorf("snapshots: %v %v", s, err)
	}
	kill(l.hold())
	if err := l.w.rem.restore(ctx, l.tg, l.spec, l.id, "", nil, io.Discard); err != nil {
		t.Errorf("restore: %v", err)
	}
}

func TestLockInUseIsWaitedFor(t *testing.T) {
	l := newLockWorld(t, "40")
	c := l.hold()
	held := l.locks()[0]
	time.AfterFunc(3*time.Second, func() {
		if _, err := os.Stat(held); err != nil {
			t.Error("the lock of a running restic was removed")
		}
		c.Process.Signal(syscall.SIGCONT)
	})
	l.mustBackup(l.spec)
}

func TestLockInUseForTooLong(t *testing.T) {
	l := newLockWorld(t, "2")
	ctx := context.Background()
	c := l.hold()
	held := l.locks()[0]

	var log bytes.Buffer
	if _, _, err := l.w.rem.backup(ctx, l.tg, l.spec, &log); err == nil {
		t.Fatal("backed up in spite of the lock")
	}
	st, err := l.w.rem.backupState(ctx, l.tg, "svc1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"nothing was saved", "still locked", "PID ", ", since 20", "try again"} {
		if !strings.Contains(st.LastError, want) || !strings.Contains(plainFailure(log.String()), want) {
			t.Errorf("%q is missing in %q and\n%s", want, st.LastError, log.String())
		}
	}
	// The list needs no lock.
	if s, err := l.w.rem.snapshots(ctx, l.tg, l.spec.Creds, "svc1", "c1"); err != nil || len(s) != 1 {
		t.Errorf("snapshots: %v %v", s, err)
	}

	// The service is left alone while the storage is locked.
	calls := l.fakeSystemctl("", "")
	os.WriteFile(filepath.Join(l.spec.Dir, "a.txt"), []byte("live"), 0o644)
	log.Reset()
	if err := l.w.rem.restore(ctx, l.tg, l.spec, l.id, "app.service", nil, &log); err == nil || !strings.Contains(log.String(), "nothing was restored") {
		t.Errorf("restore: %v\n%s", err, log.String())
	}
	if got := calls(); got != "" {
		t.Errorf("systemctl was called: %s", got)
	}
	if b, _ := os.ReadFile(filepath.Join(l.spec.Dir, "a.txt")); string(b) != "live" {
		t.Errorf("a.txt = %q", b)
	}
	if _, err := os.Stat(held); err != nil {
		t.Error("the lock of a running restic was removed")
	}

	kill(c)
	log.Reset()
	if err := l.w.rem.restore(ctx, l.tg, l.spec, l.id, "app.service", nil, &log); err != nil {
		t.Errorf("restore: %v\n%s", err, log.String())
	}
	if got := calls(); got != "stop app.service\nstart app.service\n" {
		t.Errorf("systemctl: %q", got)
	}
	// So does one that cannot find its snapshot.
	if err := l.w.rem.restore(ctx, l.tg, l.spec, "deadbeef", "app.service", nil, io.Discard); err == nil {
		t.Error("restored a snapshot that does not exist")
	}
	if got := calls(); strings.Count(got, "stop") != 1 {
		t.Errorf("systemctl: %q", got)
	}
}

// fakeSystemctl records its calls and runs a command at each stop and start.
func (l *lockWorld) fakeSystemctl(onStop, onStart string) (calls func() string) {
	bin := l.TempDir()
	file := filepath.Join(bin, "calls")
	script := "#!/usr/bin/env bash\necho \"$*\" >> " + shellQuote(file) + "\ncase \"$1\" in\nstop) :\n" + onStop + "\n;;\nstart) :\n" + onStart + "\n;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte(script), 0o755); err != nil {
		l.Fatal(err)
	}
	l.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return func() string { b, _ := os.ReadFile(file); return string(b) }
}

// Another restic takes the lock between the look at it and the restore: the
// service runs again until it is free.
func TestRestoreLosesTheRaceForTheLock(t *testing.T) {
	l := newLockWorld(t, "60")
	l.hold()
	lock := l.locks()[0]
	aside := filepath.Join(t.TempDir(), "lock")
	if err := os.Rename(lock, aside); err != nil {
		t.Fatal(err)
	}
	mark := aside + ".done"
	calls := l.fakeSystemctl("[ -e "+shellQuote(mark)+" ] || mv "+shellQuote(aside)+" "+shellQuote(lock),
		"[ -e "+shellQuote(mark)+" ] || { mv "+shellQuote(lock)+" "+shellQuote(aside)+"; touch "+shellQuote(mark)+"; }")
	os.WriteFile(filepath.Join(l.spec.Dir, "a.txt"), []byte("live"), 0o644)
	var log bytes.Buffer
	if err := l.w.rem.restore(context.Background(), l.tg, l.spec, l.id, "app.service", nil, &log); err != nil {
		t.Fatalf("restore: %v\n%s", err, log.String())
	}
	if got := calls(); got != strings.Repeat("stop app.service\nstart app.service\n", 2) {
		t.Errorf("systemctl: %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(l.spec.Dir, "a.txt")); string(b) != "saved" {
		t.Errorf("a.txt = %q", b)
	}
}

// A long backup of another service keeps the cleanup from running, which is
// told until one succeeds.
func TestCleanupThatCannotRunIsTold(t *testing.T) {
	l := newLockWorld(t, "2")
	ctx := context.Background()
	c := l.restic("backup", "--stdin")
	var said bytes.Buffer
	c.Stderr = &said
	in, err := c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); len(l.locks()) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no lock")
		}
	}
	l.mustBackup(l.spec)
	st, err := l.w.rem.backupState(ctx, l.tg, "svc1")
	if err != nil || st.LastError != "" || !strings.Contains(st.Warning, "the backup was saved, but old backups could not be removed") || !strings.Contains(st.Warning, "PID ") {
		t.Errorf("%+v %v", st, err)
	}
	io.WriteString(in, "data")
	in.Close()
	if err := c.Wait(); err != nil {
		t.Errorf("the other backup was disturbed: %v\n%s", err, said.String())
	}
	l.mustBackup(l.spec)
	if st, err := l.w.rem.backupState(ctx, l.tg, "svc1"); err != nil || st.Warning != "" {
		t.Errorf("%+v %v", st, err)
	}
}

// Services share a repository that none of them has created yet.
func TestServicesAtOnce(t *testing.T) {
	l := newLockWorld(t, "60")
	creds := backupCreds{Repository: filepath.Join(t.TempDir(), "fresh"), Password: "lock-password"}
	var wg sync.WaitGroup
	for _, id := range []string{"one", "two", "three"} {
		spec := l.service(id, creds)
		wg.Go(func() {
			for range 3 {
				var log bytes.Buffer
				if _, _, err := l.w.rem.backup(context.Background(), l.tg, spec, &log); err != nil {
					t.Errorf("%s: %v\n%s", id, err, log.String())
				}
			}
		})
	}
	wg.Wait()
	l.spec.Creds = creds
	for _, id := range []string{"one", "two", "three"} {
		if s, err := l.w.rem.snapshots(context.Background(), l.tg, creds, id, "c1"); err != nil || len(s) != 3 {
			t.Errorf("snapshots of %s: %d %v", id, len(s), err)
		}
		if st, _ := l.w.rem.backupState(context.Background(), l.tg, id); st.Warning != "" || st.LastError != "" {
			t.Errorf("%s: %+v", id, st)
		}
	}
	if out, err := l.restic("check").CombinedOutput(); err != nil {
		t.Errorf("check: %v\n%s", err, out)
	}
}

// Access keys that may not delete: restic cannot remove its own locks, so a
// cleanup would keep everybody out. The message names the permission.
func TestStorageThatRefusesToDelete(t *testing.T) {
	l := newLockWorld(t, "20")
	ctx := context.Background()
	s3 := s3test.New(t)
	spec := l.service("s3svc", backupCreds{Repository: s3.URL, Password: "lock-password", Env: s3test.Env})
	first := l.mustBackup(spec)
	if ok, err := l.w.rem.openRepository(ctx, l.tg, spec.Creds); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	told := func(what, said string) {
		t.Helper()
		for _, want := range []string{"not allowed to delete", "s3:DeleteObject for", "The storage said: User: arn:aws"} {
			if !strings.Contains(said, want) {
				t.Errorf("%s: %q is missing in %q", what, want, said)
			}
		}
		if strings.Contains(said, "another restic") || strings.Contains(said, "PID ") {
			t.Errorf("%s blames somebody else: %q", what, said)
		}
	}
	state := func() remoteBackupState {
		t.Helper()
		st, err := l.w.rem.backupState(ctx, l.tg, "s3svc")
		if err != nil {
			t.Fatal(err)
		}
		return st
	}

	s3.ForbidDelete(true)
	if _, err := l.w.rem.openRepository(ctx, l.tg, spec.Creds); err == nil {
		t.Error("the connection test passes")
	} else {
		told("connection test", err.Error())
	}
	// Backups go on, one after the other, because no cleanup locks them out.
	for range 2 {
		l.mustBackup(spec)
		st := state()
		if st.LastError != "" || !strings.HasPrefix(st.Warning, "the backup was saved, but ") {
			t.Errorf("%+v", st)
		}
		told("warning", st.Warning)
	}

	// What an earlier Galactus left: the lock of a cleanup.
	s3.ForbidDelete(false)
	l.spec = spec
	if out, err := l.s3restic("unlock").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	s3.ForbidDelete(true)
	if out, err := l.s3restic("forget", "--keep-last", "1", "--prune").CombinedOutput(); err == nil {
		t.Fatalf("the cleanup worked:\n%s", out)
	}
	begin := time.Now()
	if _, _, err := l.w.rem.backup(ctx, l.tg, spec, io.Discard); err == nil {
		t.Error("backed up in spite of the lock")
	}
	if d := time.Since(begin); d > 15*time.Second {
		t.Errorf("waited %v for nothing", d)
	}
	if st := state(); !strings.Contains(st.LastError, "nothing was saved: ") {
		t.Errorf("%+v", st)
	} else {
		told("error", st.LastError)
	}
	var log bytes.Buffer
	if err := l.w.rem.restore(ctx, l.tg, spec, first, "", nil, &log); err == nil {
		t.Error("restored in spite of the lock")
	}
	told("restore", lastLine(log.String()))

	// The permission is all it takes.
	s3.ForbidDelete(false)
	l.mustBackup(spec)
	if st := state(); st.LastError != "" || st.Warning != "" {
		t.Errorf("%+v", st)
	}
	if k := s3.Keys("locks/"); len(k) != 0 {
		t.Errorf("left: %v", k)
	}
}

func (l *lockWorld) s3restic(args ...string) *exec.Cmd {
	c := l.restic(args...)
	for _, kv := range l.spec.Creds.Env {
		c.Env = append(c.Env, kv[0]+"="+kv[1])
	}
	return c
}
