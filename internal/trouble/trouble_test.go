package trouble

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

type memory struct {
	kv   map[string][]byte
	sent int
}

func (m *memory) KVGet(_ context.Context, ns, key string) ([]byte, error) {
	if b, ok := m.kv[ns+key]; ok {
		return b, nil
	}
	return nil, core.ErrNotFound
}
func (m *memory) KVPut(_ context.Context, ns, key string, v []byte) error {
	m.kv[ns+key] = v
	return nil
}
func (m *memory) Publish(string, any) { m.sent++ }

type world struct {
	t       *testing.T
	mem     *memory
	w       *Watch
	now     time.Time
	cluster core.ClusterView
	service *core.ClusterService
	backups []core.BackupSetting
	disk    core.DiskStatus
	update  *core.ServerUpdate
	asked   int // for the backups
	err     error
}

func newWorld(t *testing.T) *world {
	h := &world{t: t, mem: &memory{kv: map[string][]byte{}}, now: time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)}
	h.cluster = core.ClusterView{Cluster: core.Cluster{ID: "c1", Name: "main"},
		Machines: []core.ClusterMachine{{ID: "m1", Name: "node-1", Reachable: true, Update: core.SystemUpdateOn}},
		Services: []core.ClusterService{{ID: "v1", ProjectID: "p1", Name: "db", MachineID: "m1", State: core.ServiceRunning}}}
	h.service = &h.cluster.Services[0]
	h.backups = []core.BackupSetting{{Kind: core.BackupOfState, Enabled: true, RecoveryConfirmed: true},
		{Kind: core.BackupOfProjects, Enabled: true, RecoveryConfirmed: true, Items: []core.BackupItem{{ProjectID: "p1", Name: "db", Cluster: "main", LastSuccess: h.now}}}}
	h.disk = core.DiskStatus{Level: core.DiskOK, FreeBytes: 9 << 30, Further: []core.DiskSpace{{Name: "sdb", Level: core.DiskOK}}}
	h.start()
	return h
}

// start is a (re)start of Galactus.
func (h *world) start() {
	h.w = New(Sources{
		Clusters: func(context.Context) ([]core.ClusterView, error) { return []core.ClusterView{h.cluster}, h.err },
		Backups: func(context.Context) ([]core.BackupSetting, error) {
			h.asked++
			return h.backups, h.err
		},
		Disk:    func(context.Context) (core.DiskStatus, error) { return h.disk, h.err },
		Update:  func() *core.ServerUpdate { return h.update },
		Project: func(context.Context, string) (core.Project, error) { return core.Project{Name: "Shop"}, nil },
	}, h.mem, h.mem, nil)
	h.w.now = func() time.Time { return h.now }
	h.w.load(context.Background())
}

// after lets minutes pass and compares what is open then.
func (h *world) after(minutes int, want ...string) {
	h.t.Helper()
	for range minutes {
		h.now = h.now.Add(time.Minute)
		h.w.look(context.Background())
	}
	var got []string
	for _, t := range h.w.Open() {
		got = append(got, t.ID)
		if t.Title == "" || t.Text == "" || !strings.HasPrefix(t.URL, "/") || t.Since.IsZero() {
			h.t.Errorf("incomplete: %+v", t)
		}
	}
	if !slices.Equal(got, want) {
		h.t.Fatalf("open: %v, want %v", got, want)
	}
}

func TestServiceKeepsFailing(t *testing.T) {
	h := newWorld(t)
	h.after(10)
	h.service.State = core.ServiceFailing // the restart of a deployment
	h.after(1)
	h.service.State = core.ServiceRunning
	h.after(10)

	// It dies again and again, and looks well in between.
	for range 2 {
		h.service.State = core.ServiceFailing
		h.after(1)
		h.service.State = core.ServiceRunning
		h.after(1)
	}
	h.service.State = core.ServiceFailing
	h.after(1, "service/v1")
	if got := h.w.Open()[0]; got.Title != "Shop: db keeps failing" || got.URL != "/deploy?cluster=c1" {
		t.Errorf("%+v", got)
	}
	h.start() // what was told stays, though nothing is known yet
	h.service.State = ""
	h.after(10, "service/v1")
	h.service.State = core.ServiceDown
	h.after(10, "service/v1")
	h.service.State = core.ServiceRunning
	h.after(3, "service/v1")
	h.after(3)
	sent := h.mem.sent
	h.after(5)
	if h.mem.sent != sent {
		t.Error("it goes on publishing that nothing is wrong")
	}
}

// Its server stops a service that another one may have taken over.
func TestHaltedService(t *testing.T) {
	h := newWorld(t)
	h.service.State, h.service.Halted = core.ServiceFailing, "its server does not reach the others"
	h.after(4, "service/v1")
	if got := h.w.Open()[0]; got.Title != "Shop: db is stopped" || strings.Contains(got.Text, "again and again") {
		t.Errorf("%+v", got)
	}
}

func TestFailedBackup(t *testing.T) {
	h := newWorld(t)
	h.after(10)
	item := &h.backups[1].Items[0]
	if h.asked != 1 {
		t.Errorf("asked the servers %d times in 10 minutes", h.asked)
	}
	item.LastError = "repository is locked\nmore"
	h.after(1, "backup/p1/main/db")
	if got := h.w.Open()[0]; got.Title != "Shop: backup of db failed" || got.Text != "Repository is locked. The newest backup is from 26 Dec 01:00 UTC." {
		t.Errorf("%+v", got)
	}
	item.LastError = ""
	h.after(1)
	item.Overdue = true
	h.after(1, "backup/p1/main/db")
	h.cluster.Machines[0].Reachable = false // the server is gone, which is told by itself
	item.Overdue = false
	h.after(9, "backup/p1/main/db")
	h.cluster.Machines[0].Reachable = true
	h.after(1)
	h.cluster.Machines[0].Reachable = false
	item.Overdue = true
	h.after(9)
	h.cluster.Machines[0].Reachable = true
	item.Overdue = false

	h.backups[0].LastError = "no space"
	h.after(1, "backup/state")
	h.err = errors.New("cannot look")
	h.after(9, "backup/state")
	h.err = nil
	h.backups[0].Enabled = false // switched off is not a failure
	h.after(1)
}

func TestFailedUpdate(t *testing.T) {
	h := newWorld(t)
	h.after(10)
	m := &h.cluster.Machines[0]
	m.Update, m.UpdateDetail = core.SystemUpdateSetupFailed, "SSH does not answer"
	h.after(1, "update/m1")
	m.Update = core.SystemUpdateSetup // tried again
	h.after(9, "update/m1")
	m.Update = core.SystemUpdateFailed
	h.after(1, "update/m1")
	m.Update = core.SystemUpdateRestart
	h.after(1)
	h.update = &core.ServerUpdate{Failed: &core.ServerUpdateFailure{Commit: "0123456789abcdef"}}
	h.after(1, "update/galactus")
	h.update.Failed = nil
	h.after(1)
}

func TestFullDisk(t *testing.T) {
	h := newWorld(t)
	h.disk.Level = core.DiskLow // deleting caches helps
	h.after(3)
	h.disk.Level = core.DiskOK
	h.after(9)
	h.disk.Level = core.DiskLow
	h.after(5)
	h.after(1, "disk/main")
	if h.w.Open()[0].Severe {
		t.Error("nearly full is not full")
	}
	h.disk.Level = core.DiskFull
	h.after(1, "disk/main")
	if !h.w.Open()[0].Severe {
		t.Error("that it got worse is not said")
	}
	h.disk.Level = core.DiskOK
	h.disk.Further[0].Level = core.DiskFull // told at once
	h.after(1, "disk/main", "disk/sdb")
	if got := h.w.Open()[1]; got.Title != "The server's disk sdb is nearly full" {
		t.Errorf("%+v", got)
	}
	h.after(5, "disk/sdb")
}

// told lets a trouble come and go and counts how often the user hears of it.
func (h *world) told(rounds, bad, good int, set func(wrong bool)) (n int) {
	loud := map[string]core.Trouble{}
	for range rounds {
		for i := range bad + good {
			set(i < bad)
			h.now = h.now.Add(time.Minute)
			h.w.look(context.Background())
			next := map[string]core.Trouble{}
			for _, t := range h.w.Open() {
				if t.Quiet {
					continue
				}
				if was, ok := loud[t.ID]; !ok || t.Severe && !was.Severe {
					n++
				}
				next[t.ID] = t
			}
			loud = next
		}
	}
	return n
}

func TestHoveringIsToldOnceADay(t *testing.T) {
	h := newWorld(t)
	h.after(10)
	disk := func(level core.DiskLevel) func(bool) {
		return func(wrong bool) {
			h.disk.Level = core.DiskOK
			if wrong {
				h.disk.Level = level
			}
		}
	}
	if n := h.told(20, 7, 7, disk(core.DiskLow)); n != 1 {
		t.Errorf("a hovering disk was told %d times in five hours", n)
	}
	h.start() // a restart forgets nothing
	if n := h.told(5, 7, 7, disk(core.DiskLow)); n != 0 {
		t.Errorf("told %d times after a restart", n)
	}
	if n := h.told(20, 7, 7, disk(core.DiskFull)); n != 1 {
		t.Errorf("that it got worse was told %d times", n)
	}
	disk(core.DiskLow)(true)
	h.after(1)
	h.after(6, "disk/main")
	if !h.w.Open()[0].Quiet {
		t.Error("it is told again")
	}
	h.after(24*60, "disk/main")
	if h.w.Open()[0].Quiet {
		t.Error("still short a day later, and nothing is said")
	}
	h.disk.Level = core.DiskOK
	h.after(9)

	service := func(wrong bool) {
		h.service.State = core.ServiceRunning
		if wrong {
			h.service.State = core.ServiceFailing
		}
	}
	h.service.DeploymentID = "d1"
	if n := h.told(5, 5, 7, service); n != 1 {
		t.Errorf("a service was told %d times", n)
	}
	h.service.DeploymentID = "d2" // a new version fails too
	if n := h.told(5, 5, 7, service); n != 1 {
		t.Errorf("a new version was told %d times", n)
	}
}
