package deploy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/backup"
	"github.com/megakuul/galactus/internal/core"
)

// restored waits until the restore of a service is over.
func (w *clusterWorld) restored(name string) core.ServiceRestore {
	w.t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		v, _ := w.at(name)
		if v.Restore != nil && !v.Restore.EndedAt.IsZero() {
			return *v.Restore
		}
		if time.Now().After(end) {
			w.t.Fatalf("no end: %+v", v.Restore)
		}
	}
}

func (w *clusterWorld) copying(name string) {
	w.t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if v, _ := w.at(name); v.Restore != nil && v.Restore.Step == core.RestoreCopy {
			return
		}
		if time.Now().After(end) {
			w.t.Fatal("it never copies")
		}
	}
}

// A restore outlives the page that asked for it, can be watched, and says how
// it ended until the next deployment.
func TestRestoreIsWatched(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.up("proj1")
	db, _ := w.at("db")
	snap, err := w.svc.Backup(context.Background(), "proj1", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	hold := make(chan struct{})
	w.rem.set(func(f *fakeRemote) { f.restoreHold = hold })
	page, leave := context.WithCancel(context.Background())
	if err := w.svc.RestoreService(page, db.ID, snap.ID); err != nil {
		t.Fatal(err)
	}
	leave()
	w.copying("db")
	if v, _ := w.at("db"); !v.Restore.EndedAt.IsZero() || v.Restore.SavedAt.IsZero() || v.Restore.SizeBytes != 1234 {
		t.Errorf("under way: %+v", v.Restore)
	}
	if err := w.svc.RestoreService(context.Background(), db.ID, snap.ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("two at once: %v", err)
	}
	close(hold)
	if r := w.restored("db"); r.Error != "" {
		t.Errorf("%+v", r)
	}
	var steps []string
	for _, m := range w.bus.all() {
		if all, ok := m.Payload.([]core.ClusterView); ok {
			for _, v := range all[0].Services {
				if v.Name == "db" && v.Restore != nil && !slices.Contains(steps, v.Restore.Step) {
					steps = append(steps, v.Restore.Step)
				}
			}
		}
	}
	if got := strings.Join(steps, " "); got != "save stop copy check" { // the stand-in does not start anything
		t.Errorf("steps told: %s", got)
	}
	w.commit(map[string]string{"x": "2"}, "second")
	w.up("proj1")
	if v, _ := w.at("db"); v.Restore != nil {
		t.Errorf("still told after a deployment: %+v", v.Restore)
	}
}

func TestRestoreThatFails(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.up("proj1")
	db, _ := w.at("db")
	snap, _ := w.svc.Backup(context.Background(), "proj1", "main", "")
	w.rem.set(func(f *fakeRemote) { f.restoreErr = errors.New("exit 1") })
	if err := w.svc.RestoreService(context.Background(), db.ID, snap.ID); err != nil {
		t.Fatal(err)
	}
	if r := w.restored("db"); r.Step != core.RestoreCopy || !strings.HasPrefix(r.Error, "the restore stopped halfway") || strings.Contains(r.Error, "prod-password") {
		t.Errorf("%+v", r)
	}
	// Nothing is held any more.
	w.rem.set(func(f *fakeRemote) { f.restoreErr = nil })
	if err := w.svc.RestoreService(context.Background(), db.ID, snap.ID); err != nil {
		t.Fatal(err)
	}
	if r := w.restored("db"); r.Error != "" {
		t.Errorf("%+v", r)
	}
}

// Galactus restarts in the middle: the service may have half of its data, so
// the next start copies it again, without saving the mixture first.
func TestRestoreGoesOnAfterRestart(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.up("proj1")
	db, _ := w.at("db")
	snap, _ := w.svc.Backup(context.Background(), "proj1", "main", "")
	w.rem.set(func(f *fakeRemote) { f.restoreHold = make(chan struct{}) })
	if err := w.svc.RestoreService(context.Background(), db.ID, snap.ID); err != nil {
		t.Fatal(err)
	}
	w.copying("db")
	w.svc.Close()
	saved := len(w.rem.backups)
	w.rem.set(func(f *fakeRemote) { f.restoreHold = nil })
	w.start()
	time.Sleep(50 * time.Millisecond)
	if v, _ := w.at("db"); !v.Restore.EndedAt.IsZero() || len(w.rem.restored) != 1 {
		t.Errorf("it did not wait for the settings of the backup: %+v", v.Restore)
	}
	w.svc.SetBackups(func() (core.BackupRepository, error) { return backup.FromConfig(w.cfg.BackupProduction) })
	if r := w.restored("db"); r.Error != "" || r.SavedAt.IsZero() {
		t.Errorf("%+v", r)
	}
	if len(w.rem.restored) != 2 || len(w.rem.backups) != saved {
		t.Errorf("restored %v, %d backups before and %d after", w.rem.restored, saved, len(w.rem.backups))
	}
}

// Whatever ends a restore, the user reads why and what it means for the data,
// and never how far the script was.
func TestRestoreFailure(t *testing.T) {
	const at = "looking for the snapshot\nstopping u\nrestoring /var/lib/x\n"
	lost := fmt.Errorf("restore: %w: restoring /var/lib/x", errConn)
	for name, c := range map[string]struct {
		step, said string
		err        error
		want, not  string
	}{
		"lost while copying":     {core.RestoreCopy, at, lost, "connection to the server was lost. The server may go on", "/var/lib/x"},
		"lost, and ssh says so":  {core.RestoreCopy, at + "client_loop: send disconnect: Broken pipe\n", lost, "was lost: client_loop: send disconnect: Broken pipe. The server may", ""},
		"too long":               {core.RestoreCopy, at, fmt.Errorf("restore: %w", context.DeadlineExceeded), "within 3h. The server may go on", "/var/lib/x"},
		"killed":                 {core.RestoreCopy, at, &exitError{"restore", 137}, "exit code 137. The data may be a mixture", "/var/lib/x"},
		"its own words":          {core.RestoreCopy, at + "the restore stopped halfway, so: no room\nJob failed\n", &exitError{"restore", 1}, "the restore stopped halfway, so: no room", "Job"},
		"never reached":          {core.RestoreStop, "ssh: connect to host h: No route to host\n", lost, "nothing was restored: the server cannot be reached: ssh: connect to host h: No route to host", "mixture"},
		"lost while looking":     {core.RestoreStop, "looking for the snapshot\n", lost, "may be a mixture", ""},
		"does not stop":          {core.RestoreStop, "looking for the snapshot\nstopping u\nno such unit\n", &exitError{"restore", 1}, "nothing was restored: no such unit", "mixture"},
		"does not start":         {core.RestoreStart, at + "starting u\nJob for u failed.\nSee \"systemctl status u\" for details.\n", &exitError{"restore", 1}, "Job for u failed. The logs of the service say why", "See"},
		"lost while it starts":   {core.RestoreStart, at + "starting u\n", lost, "Whether the service started is not known", "mixture"},
		"no settings of backups": {core.RestoreStop, "", errors.New("no repository"), "nothing was restored: no repository", "mixture"},
	} {
		err := c.err
		if c.said != "" {
			err = &restoreError{err, c.said}
		}
		if got := restoreFailure(c.step, err, 3*time.Hour); !strings.Contains(got, c.want) || c.not != "" && strings.Contains(got, c.not) {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestRestoreStepsFromTheScript(t *testing.T) {
	var got []string
	w := &restoreSteps{step: func(s string) { got = append(got, s) }}
	for _, p := range []string{"stopping gal", "actus-app-1\nrestoring /var/lib/x\nstart", "ing galactus-app-1\nrestore of snapshot 1 finished\n"} {
		w.Write([]byte(p))
	}
	if strings.Join(got, " ") != "stop copy start" {
		t.Error(got)
	}
}
