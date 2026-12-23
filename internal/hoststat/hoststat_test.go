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
	for _, d := range []string{filepath.Join(data, "sessions", "s1"), disks} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(data, "sessions", "s1", "big"), make([]byte, 2<<20), 0o600)
	report := `[{"device":"/dev/sda","size":10,"state":"system"},
		{"device":"/dev/sdc","model":"Volume","size":42,"state":"unused","note":"it has partitions","erase":"wipefs"}]`
	if err := os.WriteFile(filepath.Join(disks, reportFile), []byte(report), 0o600); err != nil {
		t.Fatal(err)
	}
	m := New(Options{DataDir: data, DisksDir: disks, Version: "v1",
		Sessions: func(context.Context) (int, int, error) { return 3, 1, nil }})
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
		if len(st.History) > 0 && !st.UsageAt.IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no sample or usage: %+v", st)
		}
	}
	if st.Threads == 0 || st.MemoryBytes == 0 || st.MemoryUsedBytes == 0 || st.BootedAt.IsZero() || st.Version != "v1" || st.SessionsOpen != 3 || st.SessionsWorking != 1 {
		t.Errorf("%+v", st)
	}
	if u := st.Usage[0]; u.What != "sessions" || u.Bytes < 2<<20 || len(st.Usage) != 6 {
		t.Errorf("usage: %+v", st.Usage)
	}
	if first := st.Disks[0]; first.Use != core.DiskSystem || first.Mount != data || first.TotalBytes == 0 {
		t.Errorf("disks: %+v", st.Disks)
	}
	if last := st.Disks[len(st.Disks)-1]; last != (core.ServerDisk{Use: core.DiskUnused, Device: "/dev/sdc", Model: "Volume", TotalBytes: 42, Note: "it has partitions", Erase: "wipefs"}) {
		t.Errorf("the unused disk: %+v", last)
	}
}
