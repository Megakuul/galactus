package runner

import "testing"

func TestNixGarbageDue(t *testing.T) {
	const gib = 1 << 30
	for _, c := range []struct{ free, total, want uint64 }{
		{31 * gib, 500 * gib, 0},
		{26 * gib, 500 * gib, 24 * gib},
		{0, 500 * gib, 50 * gib},
		{16 * gib, 100 * gib, 0}, // a small disk: 5 GiB of reserve
		{10 * gib, 100 * gib, 15 * gib},
		{0, 0, 0},
	} {
		if got := NixGarbageDue(c.free, c.total); got != c.want {
			t.Errorf("%d of %d GiB free: %d, want %d", c.free/gib, c.total/gib, got, c.want)
		}
	}
}
