package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultLimits(t *testing.T) {
	for _, c := range []struct {
		threads int
		memory  uint64
		cores   float64
		max     uint64
	}{
		{1, 1 * gib, 0.75, gib / 4 * 3},
		{2, 3818 << 20, 1.75, 2 * gib}, // a small server
		{4, 8 * gib, 3.5, 4 * gib},
		{32, 64 * gib, 31, 32 * gib},
		{4, 0, 3.5, 0},
	} {
		if cores, memory := defaultLimits(c.threads, c.memory); cores != c.cores || memory != c.max {
			t.Errorf("%d threads, %d MiB: %v cores, %d MiB", c.threads, c.memory>>20, cores, memory>>20)
		}
	}
}

// What the file names wins, also a zero for no limit.
func TestLoadLimits(t *testing.T) {
	load := func(s string) Sandbox {
		t.Helper()
		f := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(f, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(f)
		if err != nil {
			t.Fatal(err)
		}
		return c.Sandbox
	}
	if s := load(`{"sandbox":{"disabled":false}}`); s.CPUQuota <= 0 || (machineMemory("/proc/meminfo") > 0) != (s.MemoryMax > 0) {
		t.Errorf("no default: %+v", s)
	}
	if s := load(`{"sandbox":{"cpu_quota":0,"memory_max":0}}`); s.CPUQuota != 0 || s.MemoryMax != 0 {
		t.Errorf("unlimited: %+v", s)
	}
	if s := load(`{"sandbox":{"cpu_quota":2,"memory_max":5}}`); s.CPUQuota != 2 || s.MemoryMax != 5 {
		t.Errorf("chosen: %+v", s)
	}
}

func TestMachineMemory(t *testing.T) {
	f := filepath.Join(t.TempDir(), "meminfo")
	if err := os.WriteFile(f, []byte("MemTotal:        3909836 kB\nMemFree: 1 kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := machineMemory(f); got != 3909836<<10 {
		t.Errorf("%d", got)
	}
	if got := machineMemory(f + ".missing"); got != 0 {
		t.Errorf("%d", got)
	}
}
