package disk

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

type memory struct {
	kv   map[string][]byte
	sent []core.DiskStatus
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
func (m *memory) Publish(_ string, p any) { m.sent = append(m.sent, p.(core.DiskStatus)) }

func TestGuard(t *testing.T) {
	ctx := context.Background()
	m := &memory{kv: map[string][]byte{}}
	g := New(m, m, "/data", nil)
	var gb float64
	var broken error
	g.Free = func(path string) (uint64, uint64, error) {
		if path != "/data" {
			t.Errorf("measured %s", path)
		}
		return uint64(gb * gib), 40 * gib, broken
	}
	told := 0
	g.OnFull = func(core.DiskSpace) { told++ }

	for i, c := range []struct {
		free   float64
		level  core.DiskLevel
		sent   int // messages so far
		told   int
		refuse bool
	}{
		{20, core.DiskOK, 0, 0, false},
		{5, core.DiskLow, 1, 0, false},
		{2, core.DiskFull, 2, 1, true},
		{1, core.DiskFull, 3, 1, true},
		// Going back and forth at the limit does not tell the sessions again.
		{4, core.DiskLow, 4, 1, false},
		{2, core.DiskFull, 5, 1, true},
		{20, core.DiskOK, 6, 1, false},
		{2, core.DiskFull, 7, 2, true},
	} {
		gb = c.free
		g.look(ctx)
		st, err := g.Status(ctx)
		if err != nil || st.Level != c.level || len(m.sent) != c.sent || told != c.told {
			t.Errorf("step %d: %v %v, %d sent, told %d", i, st.Level, err, len(m.sent), told)
		}
		if err := g.Refuse(ctx); errors.Is(err, core.ErrNoSpace) != c.refuse {
			t.Errorf("step %d: refuse: %v", i, err)
		}
	}

	if err := g.Configure(ctx, core.DiskSettings{WarnGB: 1, StopGB: 2}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("a warning below the stop: %v", err)
	}
	if err := g.Configure(ctx, core.DiskSettings{WarnGB: 2, StopGB: 1}); err != nil {
		t.Fatal(err)
	}
	if last := m.sent[len(m.sent)-1]; last.Level != core.DiskOK || last.Settings.StopGB != 1 {
		t.Errorf("the new limits did not apply at once: %+v", last)
	}
	broken = errors.New("no")
	if err := g.Refuse(ctx); err != nil {
		t.Errorf("refused without knowing: %v", err)
	}
}

// Every disk in use is watched on its own; only the main one stops new work.
func TestGuardFurtherDisks(t *testing.T) {
	ctx := context.Background()
	m := &memory{kv: map[string][]byte{}}
	g := New(m, m, "/data", nil)
	space := map[string]float64{"/data": 20, "/disks/a": 20, "/disks/b": 20}
	g.Free = func(path string) (uint64, uint64, error) { return uint64(space[path] * gib), 40 * gib, nil }
	further := []string{"/disks/a", "/disks/b"}
	g.Further = func() []string { return further }
	g.Name = func(dir string) string { return "disk " + dir[len(dir)-1:] }
	var full, low []string
	g.OnFull = func(d core.DiskSpace) { full = append(full, d.Dir+"="+d.Name) }
	g.OnLow = func(dir string) { low = append(low, dir) }

	g.look(ctx)
	if len(m.sent)+len(full)+len(low) != 0 {
		t.Errorf("with room everywhere: %v %v %v", m.sent, full, low)
	}
	space["/disks/b"] = 2
	g.look(ctx)
	g.look(ctx)
	if !slices.Equal(full, []string{"/disks/b=disk b"}) || !slices.Equal(low, []string{"/disks/b"}) || len(m.sent) != 2 {
		t.Errorf("one disk is full: told %v, cleaned %v, sent %d", full, low, len(m.sent))
	}
	st := m.sent[1]
	if st.Level != core.DiskOK || st.Further[0].Level != core.DiskOK || st.Further[1].Level != core.DiskFull || st.Further[1].Name != "disk b" {
		t.Errorf("%+v", st)
	}
	if err := g.Refuse(ctx); err != nil {
		t.Errorf("refused although other disks have room: %v", err)
	}
	// The main disk gets short as well: it is cleaned at once, and stops new work.
	space["/data"] = 1
	g.look(ctx)
	if !slices.Equal(low, []string{"/disks/b", ""}) || len(full) != 2 || !errors.Is(g.Refuse(ctx), core.ErrNoSpace) {
		t.Errorf("the main disk is full: told %v, cleaned %v", full, low)
	}
	// A disk that is gone takes its warning along.
	space["/data"] = 20
	further = further[:1]
	g.look(ctx)
	if last := m.sent[len(m.sent)-1]; last.Level != core.DiskOK || len(last.Further) != 1 {
		t.Errorf("%+v", last)
	}
	if n := len(m.sent); n != 4 {
		t.Errorf("%d messages", n)
	}
	if g.Keep() != 3*gib {
		t.Errorf("keep %d", g.Keep())
	}
}

func TestFreeReadsTheRealDisk(t *testing.T) {
	free, total, err := free(t.TempDir())
	if err != nil || total == 0 || free > total {
		t.Errorf("%d of %d: %v", free, total, err)
	}
}
