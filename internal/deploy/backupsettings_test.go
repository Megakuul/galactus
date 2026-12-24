package deploy

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/backup"
	"github.com/megakuul/galactus/internal/core"
)

type fakeSource struct {
	mu sync.Mutex
	r  core.BackupRepository
}

func (f *fakeSource) get() (core.BackupRepository, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.r.Repository == "" {
		return f.r, backup.ErrNone
	}
	return f.r, nil
}

func (f *fakeSource) set(w *clusterWorld, r core.BackupRepository) {
	f.mu.Lock()
	f.r = r
	f.mu.Unlock()
	w.svc.BackupSettingsChanged()
}

func (w *clusterWorld) persistentService(t *testing.T) clusterService {
	t.Helper()
	svcs, _, err := w.svc.persistent(context.Background())
	if err != nil || len(svcs) != 1 {
		t.Fatalf("services with data: %v %v", svcs, err)
	}
	return svcs[0]
}

// What the console sets reaches the servers without a deployment, and is
// taken from them when it is switched off.
func TestBackupSettingsReachTheServers(t *testing.T) {
	w := newClusterWorld(t, 10*time.Millisecond, "a")
	w.up("proj1")
	ctx := context.Background()
	src := &fakeSource{}
	w.svc.SetBackups(src.get)
	count := func() (installed, removed int) {
		w.rem.mu.Lock()
		defer w.rem.mu.Unlock()
		return len(w.rem.installed), len(w.rem.removed)
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("not %s", what)
			}
		}
	}
	installed, _ := count()
	until("removed", func() bool { _, r := count(); return r > 0 })

	first := core.BackupRepository{Repository: "s3:https://h/one", Password: "first-password", Schedule: "03:00", Enabled: true, Version: "v1"}
	src.set(w, first)
	until("delivered", func() bool { n, _ := count(); return n == installed+1 })
	w.rem.mu.Lock()
	last := w.rem.installed[installed]
	w.rem.mu.Unlock()
	if last.Creds.Repository != first.Repository || last.Creds.Password != first.Password || last.Reason != "scheduled" {
		t.Errorf("delivered %+v", last)
	}
	until("recorded", func() bool { l, _ := w.svc.BackupItems(ctx); return len(l) == 1 && !l[0].Since.IsZero() })
	w.kv.mu.Lock()
	for ns, m := range w.kv.m {
		for k, v := range m {
			if strings.Contains(string(v), first.Password) {
				t.Errorf("the password is in the database: %s/%s", ns, k)
			}
		}
	}
	w.kv.mu.Unlock()

	// Nothing new, nothing sent.
	w.svc.BackupSettingsChanged()
	time.Sleep(50 * time.Millisecond)
	if n, _ := count(); n != installed+1 {
		t.Errorf("sent again: %d", n)
	}

	// A server with the script of an earlier Galactus gets the new one, also
	// without a deployment.
	items, _ := w.svc.BackupItems(ctx)
	if err := kvPutJSON(ctx, w.kv, nsBackupSent, sentKey(w.persistentService(t)), backupSent{Version: "v1", Since: items[0].Since}); err != nil {
		t.Fatal(err)
	}
	w.svc.BackupSettingsChanged()
	until("delivered again", func() bool { n, _ := count(); return n == installed+2 })
	until("recorded again", func() bool {
		var sent backupSent
		_ = kvGetJSON(ctx, w.kv, nsBackupSent, sentKey(w.persistentService(t)), &sent)
		return sent.Version == sentVersion("v1") && sent.Since.Equal(items[0].Since)
	})

	if said, tested, err := w.svc.TestBackup(ctx, first); err != nil || !tested || !strings.Contains(said, "opens the repository") {
		t.Errorf("%q %v %v", said, tested, err)
	}
	if err := w.svc.BackupAll(); err != nil {
		t.Fatal(err)
	}
	until("backed up", func() bool { l, _ := w.svc.BackupItems(ctx); return !l[0].LastSuccess.IsZero() })

	// Off: no more backups, but what is there can be listed.
	off := first
	off.Enabled, off.Version = false, "v2"
	_, removed := count()
	src.set(w, off)
	until("taken back", func() bool { _, r := count(); return r > removed })
	if _, err := w.svc.Backup(ctx, "proj1", "main", ""); err == nil || !strings.Contains(err.Error(), "switched off") {
		t.Errorf("backup while off: %v", err)
	}
	if l, err := w.svc.Snapshots(ctx, "proj1", "main"); err != nil || len(l) == 0 {
		t.Errorf("snapshots while off: %v %v", l, err)
	}
}
