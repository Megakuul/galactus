package disk

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A day on a disk of 40 GB with the limits 6 and 3.
func TestNixStore(t *testing.T) {
	ctx := context.Background()
	m := &memory{kv: map[string][]byte{}}
	g := New(m, m, "/data", nil)
	var gb float64
	g.Free = func(string) (uint64, uint64, error) { return uint64(gb * gib), 40 * gib, nil }
	now := time.Date(2027, 1, 2, 8, 0, 0, 0, time.UTC)
	var ran int
	var gives uint64
	var fails error
	busy := false
	n := NewNixStore(g, "/nix/store", func(context.Context) (uint64, error) { ran++; return gives, fails }, func() bool { return busy })
	n.now = func() time.Time { return now }

	for i, c := range []struct {
		after time.Duration
		free  float64
		gives uint64
		busy  bool
		runs  int // so far
	}{
		{0, 13, 0, false, 0},
		{time.Minute, 11, 4 * gib, true, 0}, // a machine is being installed
		{time.Minute, 11, 4 * gib, false, 1},
		{time.Minute, 11, 0, false, 1},
		{time.Hour, 11, 0, false, 2}, // the last one helped
		{time.Hour, 11, 0, false, 2}, // this one did not
		{time.Minute, 5, 0, false, 3},
		{time.Minute, 7, 0, false, 3},
		{time.Minute, 5, 0, false, 3}, // back and forth at the level
		{time.Minute, 2, 0, false, 4},
		{time.Hour, 2, 0, false, 4},
		{time.Hour, 2, 0, false, 5},
		{5 * time.Hour, 11, 0, false, 5},
		{2 * time.Hour, 11, 0, false, 6},
	} {
		now = now.Add(c.after)
		gb, gives, busy = c.free, c.gives, c.busy
		n.look(ctx)
		if ran != c.runs {
			t.Fatalf("step %d: %d collections, want %d", i, ran, c.runs)
		}
	}

	// It is known after a restart, and a failure is said.
	n = NewNixStore(g, "/nix/store", n.Collect, nil)
	n.now = func() time.Time { return now }
	n.look(ctx)
	if ran != 6 {
		t.Error("collected again after a restart")
	}
	now, fails = now.Add(7*time.Hour), errors.New("not allowed")
	n.look(ctx)
	st, err := n.Status(ctx)
	if err != nil || st.Error != "not allowed" || !st.At.Equal(now) || st.BelowBytes != 12*gib || st.Running {
		t.Errorf("%+v %v", st, err)
	}
	// While space is short it is tried again soon.
	gb, now = 5, now.Add(time.Minute)
	n.look(ctx)
	before := ran
	now = now.Add(time.Hour)
	if n.look(ctx); ran != before+1 {
		t.Error("not tried again after a failure")
	}
}
