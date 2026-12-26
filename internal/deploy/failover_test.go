package deploy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// silent makes a machine one that has not answered for so long.
func (w *clusterWorld) silent(id string, by time.Duration) {
	w.svc.mu.Lock()
	defer w.svc.mu.Unlock()
	v := w.svc.clusterSeen[id]
	v.ok = v.ok.Add(-by)
	w.svc.clusterSeen[id] = v
}

func (w *clusterWorld) lose(t *testing.T, name string) {
	t.Helper()
	w.set(func(c *fakeCluster) { c.down[name] = true })
	eventually(t, name+" is gone", func() bool { return w.machine(name).Gone })
}

func (w *clusterWorld) scheduled(name, id string) bool {
	w.rem.mu.Lock()
	defer w.rem.mu.Unlock()
	return w.rem.scheduled[name+"/"+id]
}

// A service with data goes on with a copy from the start, one from before there
// were copies too, until somebody chooses.
func TestFailoverDefault(t *testing.T) {
	ctx := context.Background()
	w := newClusterWorld(t, 0, "a", "b")
	w.up("proj1")
	db, _ := w.at("db")
	if web, _ := w.at("web"); db.FailoverLossMinutes != core.DefaultFailoverLoss || db.FailoverChosen || web.FailoverLossMinutes != 0 {
		t.Fatalf("new ones: %+v %+v", db, web)
	}
	again := func(change func(v *clusterService)) core.ClusterService {
		t.Helper()
		change(&db)
		if err := kvPutJSON(ctx, w.svc.store, nsClusterServices, db.ID, db); err != nil {
			t.Fatal(err)
		}
		w.svc.Close()
		w.start()
		v, _ := w.at("db")
		return v
	}
	if v := again(func(v *clusterService) { v.FailoverLossMinutes = 0 }); v.FailoverLossMinutes != core.DefaultFailoverLoss {
		t.Errorf("an old one: %+v", v)
	}
	if v := again(func(v *clusterService) { v.FailoverLossMinutes, v.FailoverMinutes = 0, 15 }); v.FailoverLossMinutes != 0 || v.FailoverMinutes != 15 {
		t.Errorf("an old one with a choice: %+v", v)
	}
	if err := w.svc.SetFailover(ctx, db.ID, core.Failover{}); err != nil {
		t.Fatal(err)
	}
	w.svc.Close()
	w.start()
	w.up("proj1")
	if v, _ := w.at("db"); v.FailoverLossMinutes != 0 || v.FailoverMinutes != 0 {
		t.Errorf("somebody wants to be asked: %+v", v)
	}
}

func TestFailoverOfData(t *testing.T) {
	ctx := context.Background()
	w := newClusterWorld(t, 10*time.Millisecond, "a", "b")
	w.up("proj1")
	db, on := w.at("db")
	to, old := other(on), w.machine(on).ID
	if _, err := w.svc.Backup(ctx, "proj1", "main", ""); err != nil {
		t.Fatal(err)
	}
	good := w.rem.snaps[len(w.rem.snaps)-1].ID

	// It waits unless the user said something else.
	w.lose(t, on)
	w.silent(old, 48*time.Hour)
	time.Sleep(100 * time.Millisecond)
	if v, m := w.at("db"); m != on || !v.Waiting || !v.FailoverAt.IsZero() || v.LastBackup.IsZero() {
		t.Fatalf("by default: on %s, %+v", m, v)
	}
	w.set(func(c *fakeCluster) { c.down[on] = false })
	eventually(t, "it is back", func() bool { return w.machine(on).Reachable })

	web, _ := w.at("web")
	for _, c := range []struct {
		id      string
		minutes int
	}{{web.ID, 15}, {db.ID, 1}, {db.ID, -5}, {db.ID, 100000}} {
		if err := w.svc.SetFailover(ctx, c.id, core.Failover{Minutes: c.minutes}); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if err := w.svc.SetFailover(ctx, db.ID, core.Failover{Minutes: 15}); err != nil {
		t.Fatal(err)
	}
	if l, err := w.svc.Audit(ctx, w.id, 1); err != nil || len(l) != 1 || l[0].Action != "set failover" || !strings.Contains(l[0].Detail, "db: start from the latest backup after 15 minutes") {
		t.Errorf("%+v %v", l, err)
	}
	// A deployment keeps the choice.
	w.commit(map[string]string{"again": "x"}, "again")
	w.up("proj1")
	if v, _ := w.at("db"); v.FailoverMinutes != 15 {
		t.Fatalf("after a deployment: %+v", v)
	}
	good = w.rem.snaps[len(w.rem.snaps)-1].ID

	w.lose(t, on)
	time.Sleep(100 * time.Millisecond)
	v, m := w.at("db")
	if left := time.Until(v.FailoverAt); m != on || !v.Waiting || left < 14*time.Minute || left > 15*time.Minute {
		t.Fatalf("too early: on %s, %+v", m, v)
	}
	w.silent(old, 15*time.Minute)
	eventually(t, "db moves", func() bool { v, m := w.at("db"); return m == to && !v.Moving })
	v, _ = w.at("db")
	if r := v.Restored; r == nil || r.MachineID != old || r.Machine != on || v.Waiting || v.FailoverMinutes != 15 || w.rem.restored[len(w.rem.restored)-1] != to+"/"+good {
		t.Fatalf("%+v, restored %v", v, w.rem.restored)
	}
	eventually(t, "it is backed up there", func() bool { return w.scheduled(to, db.ID) })

	// The old server had only been cut off, and went on saving its data.
	stale := snapshotInfo{ID: strings.Repeat("f", 64), Time: time.Now().Add(time.Minute), Tags: []string{"project=" + db.ID, "target=" + w.id, "machine=" + old}}
	w.rem.set(func(f *fakeRemote) { f.snaps = append(f.snaps, stale) })
	if !w.scheduled(on, db.ID) {
		t.Fatal("the test proves nothing")
	}
	w.set(func(c *fakeCluster) { c.down[on] = false })
	eventually(t, "the old server gives it up", func() bool {
		units := 1
		w.set(func(c *fakeCluster) {
			units = 0
			for id := range c.specs[on].Units {
				if id == db.ID {
					units++
				}
			}
		})
		return units == 0 && !w.scheduled(on, db.ID) && w.machine(on).Reachable
	})
	if !w.scheduled(to, db.ID) {
		t.Error("the backups of the new one ended")
	}
	snaps, err := w.svc.ServiceSnapshots(ctx, db.ID)
	if err != nil || !snaps[0].LeftBehind || snaps[1].LeftBehind {
		t.Errorf("%+v %v", snaps, err)
	}
	// Its data is not what the service gets the next time.
	w.lose(t, to)
	w.silent(w.machine(to).ID, 15*time.Minute)
	eventually(t, "db moves back", func() bool { v, m := w.at("db"); return m == on && !v.Moving })
	if got := w.rem.restored[len(w.rem.restored)-1]; got != on+"/"+good {
		t.Errorf("restored %s, want %s", got, good)
	}
	eventually(t, "it is backed up again", func() bool { return w.scheduled(on, db.ID) })
}

// Nothing to start from, or no room: it goes on waiting and says why.
func TestFailoverImpossible(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		prepare func(w *clusterWorld, to string)
		want    string
	}{
		"no backup": {func(w *clusterWorld, _ string) { w.rem.set(func(f *fakeRemote) { f.snaps = nil }) }, "there is no backup of db"},
		"no room": {func(w *clusterWorld, to string) {
			if err := w.svc.DrainMachine(ctx, w.machine(to).ID, true); err != nil {
				t.Fatal(err)
			}
		}, "no machine of the cluster can take"},
	} {
		w := newClusterWorld(t, 10*time.Millisecond, "a", "b")
		w.up("proj1")
		db, on := w.at("db")
		if err := w.svc.SetFailover(ctx, db.ID, core.Failover{Minutes: 5}); err != nil {
			t.Fatal(name, err)
		}
		c.prepare(w, other(on))
		w.lose(t, on)
		w.silent(w.machine(on).ID, 5*time.Minute)
		eventually(t, name, func() bool { v, _ := w.at("db"); return v.MoveError != "" && !v.Moving && v.FailoverAt.IsZero() })
		v, m := w.at("db")
		if m != on || !v.Waiting || !v.FailoverAt.IsZero() || !strings.Contains(v.MoveError, c.want) || len(w.rem.restored) != 0 {
			t.Errorf("%s: on %s, restored %v, %+v", name, m, w.rem.restored, v)
		}
	}
}

// The server answers again while the backup is being restored: its own data wins.
func TestFailoverTooLate(t *testing.T) {
	ctx := context.Background()
	w := newClusterWorld(t, 10*time.Millisecond, "a", "b")
	w.up("proj1")
	db, on := w.at("db")
	if _, err := w.svc.Backup(ctx, "proj1", "main", ""); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.SetFailover(ctx, db.ID, core.Failover{Minutes: 5}); err != nil {
		t.Fatal(err)
	}
	block := make(chan struct{})
	w.set(func(c *fakeCluster) { c.block = block })
	w.lose(t, on)
	w.silent(w.machine(on).ID, 5*time.Minute)
	eventually(t, "the move begins", func() bool { v, _ := w.at("db"); return v.Moving })
	w.set(func(c *fakeCluster) { c.down[on] = false })
	eventually(t, on+" answers", func() bool { return w.machine(on).Reachable })
	close(block)
	eventually(t, "the move ends", func() bool { v, _ := w.at("db"); return !v.Moving })
	if v, m := w.at("db"); m != on || v.MoveError != "" || v.Restored != nil {
		t.Errorf("on %s, %+v", m, v)
	}
}
