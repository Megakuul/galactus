package hoststat

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func TestStatus(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("galactusd runs on Linux")
	}
	root := t.TempDir()
	data, disks := filepath.Join(root, "data"), filepath.Join(root, "disks")
	for _, d := range []string{data, disks} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	report := `[{"device":"/dev/sda","size":10,"state":"system"},
		{"device":"/dev/sdb","model":"Volume","state":"used","mount":"/disks/b"},
		{"device":"/dev/sdc","model":"Volume","size":42,"state":"unused","note":"it has partitions","erase":"wipefs"}]`
	if err := os.WriteFile(filepath.Join(disks, reportFile), []byte(report), 0o600); err != nil {
		t.Fatal(err)
	}
	m := New(Options{DataDir: data, DisksDir: disks, Version: "v1",
		Sessions: func(context.Context) (int, int, error) { return 3, 1, nil }})
	for dir, want := range map[string]string{"/disks/b/galactus": "/dev/sdb Volume", "/disks/c/galactus": "/disks/c"} {
		if got := m.DiskName(dir); got != want {
			t.Errorf("%s is called %q", dir, got)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	defer func() { cancel(); <-done }()

	var st core.ServerStatus
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		var err error
		if st, err = m.Status(ctx); err != nil {
			t.Fatal(err)
		}
		if len(st.History) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no sample: %+v", st)
		}
	}
	if st.Threads == 0 || st.MemoryBytes == 0 || st.MemoryUsedBytes == 0 || st.BootedAt.IsZero() || st.Version != "v1" || st.SessionsOpen != 3 || st.SessionsWorking != 1 {
		t.Errorf("%+v", st)
	}
	if first := st.Disks[0]; first.Use != core.ServerDiskSystem || first.Mount != data || first.TotalBytes == 0 {
		t.Errorf("disks: %+v", st.Disks)
	}
	if last := st.Disks[len(st.Disks)-1]; last != (core.ServerDisk{Use: core.ServerDiskUnused, Device: "/dev/sdc", Model: "Volume", TotalBytes: 42, Note: "it has partitions", Erase: "wipefs"}) {
		t.Errorf("the unused disk: %+v", last)
	}
}

func TestUpdate(t *testing.T) {
	file := filepath.Join(t.TempDir(), "status.json")
	m := &Monitor{booted: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)}
	if u := m.Update(); u != nil {
		t.Errorf("without a self-update: %+v", u)
	}
	m.o.UpdateStatusFile = file
	if u := m.Update(); u == nil || *u != (core.ServerUpdate{}) {
		t.Errorf("before its first run: %+v", u)
	}
	write := func(s string) *core.ServerUpdate {
		t.Helper()
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return m.Update()
	}
	u := write(`{"phase":"building","phase_since":"2026-12-24T11:00:00Z","target":{"commit":"b"},"current":{"commit":"a","committed_at":"2026-12-24T09:00:00Z"},
		"failed":{"commit":"c","step":"build","at":"2026-12-24T10:30:00Z","log":"no"}}`)
	if u.Phase != core.ServerUpdateBuilding || u.Target.Commit != "b" || u.Current.CommittedAt.IsZero() || u.Failed.Step != "build" {
		t.Errorf("while building: %+v", u)
	}
	u = write(`{"phase":"building","phase_since":"2026-12-24T09:59:00Z","target":{"commit":"b"},"current":{"commit":"a"}}`)
	if u.Phase != "" || u.Target != nil || u.Current == nil {
		t.Errorf("a build from before the machine started: %+v", u)
	}
	if u = write(`{`); u == nil || u.CheckError == "" {
		t.Errorf("a broken file: %+v", u)
	}
}

func TestGrownDisk(t *testing.T) {
	var d core.ServerDisk
	reported{GrownFrom: 40, GrownTo: 100, GrownAt: time.Now().Add(-growthShown - time.Hour).Unix()}.tell(&d)
	if d.Grown != nil {
		t.Error("said forever")
	}
	reported{GrownFrom: 40, GrownTo: 100, GrownAt: time.Now().Unix()}.tell(&d)
	if d.Grown == nil || d.Grown.FromBytes != 40 || d.Grown.ToBytes != 100 {
		t.Errorf("%+v", d)
	}
}
