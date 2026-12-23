package proto

import "testing"

func TestGranted(t *testing.T) {
	const gib = 1 << 30
	for _, c := range []struct {
		name    string
		l       Limits
		threads int
		mem     uint64
		cores   float64
		bytes   uint64
	}{
		{"nothing set", Limits{}, 16, 32 * gib, 8, 16 * gib},
		{"below the reserve", Limits{Cores: 2.5, MemoryBytes: gib}, 16, 32 * gib, 2.5, gib},
		{"everything", Limits{Cores: 32, MemoryBytes: 64 * gib}, 32, 64 * gib, 30, 60 * gib},
		{"more than there is", Limits{Cores: 99, MemoryBytes: 1 << 50}, 8, 20 * gib, 7, 18 * gib},
		{"small machine", Limits{Cores: 2, MemoryBytes: 2 * gib}, 2, 2 * gib, 1.5, 3 * gib / 2},
		{"size unknown", Limits{Cores: 4, MemoryBytes: gib}, 0, 0, 4, gib},
	} {
		if cores, mem := c.l.Granted(c.threads, c.mem); cores != c.cores || mem != c.bytes {
			t.Errorf("%s: %v cores, %d bytes; want %v, %d", c.name, cores, mem, c.cores, c.bytes)
		}
	}
	if DiskReserve(100*gib) != 5*gib || DiskReserve(4000*gib) != 10*gib {
		t.Error("disk reserve")
	}
}
