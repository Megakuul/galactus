package main

import (
	"math"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

var demoStart = time.Now().UTC().Add(-50 * time.Hour)

// serverStatus plays the machine Galactus runs on: a small server with a
// second disk, and a third one it does not touch. Locked.
func (s *server) serverStatus() core.ServerStatus {
	const gib = 1 << 30
	now := time.Now().UTC()
	at := func(t time.Time) core.ServerSample {
		x := float64(t.Unix()) / 60
		return core.ServerSample{Time: t, CPUPercent: 28 + 16*math.Sin(x/3) + 9*math.Sin(x*2.3), MemoryPercent: 58 + 6*math.Sin(x/11)}
	}
	st := core.ServerStatus{
		Hostname: "galactus", OSVersion: "NixOS 26.11", Kernel: "6.18.68", Arch: "amd64", CPUModel: "Intel Xeon Processor (Skylake)", Threads: 2,
		BootedAt: demoStart.Add(-300 * time.Hour), StartedAt: demoStart, Version: "demo",
		Load: [3]float64{0.84, 0.71, 0.66}, MemoryBytes: 4 * gib, SwapBytes: 2 * gib, SwapUsedBytes: gib / 3,
		Disks: []core.ServerDisk{
			{Use: core.DiskSystem, Device: "/dev/sda", Model: "QEMU HARDDISK", Mount: "/var/lib/galactus", TotalBytes: 37 * gib, FreeBytes: 14 * gib},
			{Use: core.DiskStorage, Device: "/dev/sdb", Model: "Volume", Mount: "/var/lib/galactus-disks/0b6e5a0e-5d0f-4a55-9b1c-6c1c5f0f2a11", TotalBytes: 40 * gib, FreeBytes: 31 * gib},
			{Use: core.DiskUnused, Device: "/dev/sdc", Model: "Volume", TotalBytes: 20 * gib, Note: "It has files on it.",
				Erase: "wipefs --all /dev/disk/by-id/scsi-0HC_Volume_104 && dd if=/dev/zero of=/dev/disk/by-id/scsi-0HC_Volume_104 bs=1M count=16 conv=fsync"},
		},
		Usage: []core.ServerUsage{
			{What: "caches", Bytes: 6 * gib}, {What: "sessions", Bytes: 4 * gib}, {What: "working_trees", Bytes: 3 * gib}, {What: "repositories", Bytes: gib},
			{What: "database", Bytes: gib / 2}, {What: "artifacts", Bytes: gib / 5}, {What: "other", Bytes: gib / 20},
		},
		UsageAt: now.Add(-7 * time.Minute),
	}
	for t := now.Add(-time.Hour); !t.After(now); t = t.Add(30 * time.Second) {
		st.History = append(st.History, at(t))
	}
	last := st.History[len(st.History)-1]
	st.CPUPercent, st.MemoryUsedBytes = last.CPUPercent, uint64(last.MemoryPercent/100*4*gib)
	for _, ss := range s.sess {
		if ss.State != core.SessionClosed {
			st.SessionsOpen++
		}
		if ss.State == core.SessionRunning {
			st.SessionsWorking++
		}
	}
	return st
}
