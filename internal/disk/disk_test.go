package disk

import (
	"context"
	"errors"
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
	g.OnFull = func(core.DiskStatus) { told++ }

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

func TestFreeReadsTheRealDisk(t *testing.T) {
	free, total, err := free(t.TempDir())
	if err != nil || total == 0 || free > total {
		t.Errorf("%d of %d: %v", free, total, err)
	}
}
