package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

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
	if r := w.restored("db"); r.Error != "" || r.SavedAt.IsZero() {
		t.Errorf("%+v", r)
	}
	if len(w.rem.restored) != 2 || len(w.rem.backups) != saved {
		t.Errorf("restored %v, %d backups before and %d after", w.rem.restored, saved, len(w.rem.backups))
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
