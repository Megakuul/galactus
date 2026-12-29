package disk

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func TestUsage(t *testing.T) {
	root := t.TempDir()
	write := func(rel string, kib int) {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, make([]byte, kib<<10), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("sessions/a/uploads/f", 100)
	write("sessions/a/home/.cache/go", 1000)
	write("caches/p/nix/x", 2000)
	write("projects/p/repo", 300)
	write("joblogs/j.log", 50)
	if err := os.Link(filepath.Join(root, "caches/p/nix/x"), filepath.Join(root, "caches/p/nix/y")); err != nil {
		t.Fatal(err)
	}
	os.Symlink(filepath.Join(root, "projects"), filepath.Join(root, "sessions/a/link"))
	// A session on a further disk, and its cache.
	write("disk2/s/uploads/f", 200)
	write("disk2/s/home/.cache/go", 4000)
	os.Symlink(filepath.Join(root, "disk2/s"), filepath.Join(root, "sessions/b"))

	m := &memory{kv: map[string][]byte{}}
	g := New(m, m, root, nil)
	g.Free = func(string) (uint64, uint64, error) { return 10 * gib, 30 * gib, nil }
	dir := func(rel string) string { return filepath.Join(root, rel) }
	g.Places = func() []Place {
		return []Place{
			{Kind: core.DiskSessions, Dirs: []string{dir("sessions"), dir("disk2/s")}},
			{Kind: core.DiskCaches, Dirs: []string{dir("caches"), dir("sessions/a/home/.cache"), dir("sessions/b/home/.cache")}},
			{Kind: core.DiskProjects, Dirs: []string{dir("projects")}},
			{Kind: core.DiskLogs, Dirs: []string{dir("joblogs"), dir("missing")}},
		}
	}
	g.Extra = func() []string { return []string{dir("disk2")} }
	measured := func(refresh bool) core.DiskUsage {
		t.Helper()
		u, _ := g.Usage(context.Background(), refresh)
		for end := time.Now().Add(10 * time.Second); u.Measuring && time.Now().Before(end); time.Sleep(time.Millisecond) {
			u, _ = g.Usage(context.Background(), false)
		}
		return u
	}
	u := measured(false)
	var sum uint64
	for i, want := range []struct {
		kind core.DiskKind
		kib  uint64
	}{{core.DiskSessions, 300}, {core.DiskCaches, 7000}, {core.DiskProjects, 300}, {core.DiskLogs, 50}, {core.DiskSystem, 0}} {
		k := u.Kinds[i]
		sum += k.Bytes
		// Directories and whole blocks come on top.
		if k.Kind != want.kind || k.Bytes < want.kib<<10 || (k.Kind != core.DiskSystem && k.Bytes > (want.kib+80)<<10) {
			t.Errorf("%s: %d KiB, want about %s with %d", k.Kind, k.Bytes>>10, want.kind, want.kib)
		}
	}
	if sum != 40*gib { // 20 on each of two disks
		t.Errorf("the kinds make %d together, used are %d", sum, 40*gib)
	}
	if again := measured(false); !again.MeasuredAt.Equal(u.MeasuredAt) {
		t.Error("measured again although that was just done")
	}
	if again := measured(true); again.MeasuredAt.Equal(u.MeasuredAt) {
		t.Error("not measured again on request")
	}
}

// While space is short what can be made again is deleted, once an hour.
func TestOnLow(t *testing.T) {
	m := &memory{kv: map[string][]byte{}}
	g := New(m, m, "/data", nil)
	free := uint64(20 * gib)
	g.Free = func(string) (uint64, uint64, error) { return free, 40 * gib, nil }
	n := 0
	g.OnLow = func(string) { n++ }
	look := func(want int) {
		t.Helper()
		g.look(context.Background())
		if n != want {
			t.Errorf("called %d times, want %d", n, want)
		}
	}
	look(0)
	free = 5 * gib
	look(1)
	free = 1 * gib
	look(1)
	g.seen[""].lowAt = time.Now().Add(-lowEvery)
	look(2)
}
