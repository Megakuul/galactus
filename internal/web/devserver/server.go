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
			{Use: core.ServerDiskSystem, Device: "/dev/sda", Model: "QEMU HARDDISK", Mount: "/var/lib/galactus", TotalBytes: 37 * gib, FreeBytes: 14 * gib},
			{Use: core.ServerDiskStorage, Device: "/dev/sdb", Model: "Volume", Mount: "/var/lib/galactus-disks/0b6e5a0e-5d0f-4a55-9b1c-6c1c5f0f2a11", TotalBytes: 98 * gib, FreeBytes: 86 * gib,
				Grown: &core.DiskGrowth{FromBytes: 39 * gib, ToBytes: 98 * gib, At: now.Add(-3 * time.Hour)}},
			{Use: core.ServerDiskUnused, Device: "/dev/sdc", Model: "Volume", TotalBytes: 20 * gib, Note: "It has files on it.",
				Erase: "wipefs --all /dev/disk/by-id/scsi-0HC_Volume_104 && dd if=/dev/zero of=/dev/disk/by-id/scsi-0HC_Volume_104 bs=1M count=16 conv=fsync"},
		},
	}
	st.Update = demoUpdate(now)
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
	st.SessionLoad = &core.ServerLoad{Carries: 3, Working: st.SessionsWorking, SessionBytes: 430 << 20, Measured: true, Days: 7, Most: 4,
		Heavy: 9, Stopped: 1, Jobs: 212, Programs: []core.HeavyProgram{{Name: "go test", Count: 5}, {Name: "npm run", Count: 3}, {Name: "nix build", Count: 1}}}
	for _, ss := range s.sess {
		if ss.WaitsForRoom {
			st.SessionLoad.Waiting++
			st.SessionLoad.Working--
		}
	}
	return st
}

// demoUpdate goes through what an update can look like, half a minute each.
func demoUpdate(now time.Time) *core.ServerUpdate {
	version := func(commit string, age time.Duration) *core.ServerVersion {
		return &core.ServerVersion{Commit: commit, CommittedAt: demoStart.Add(-age), Repository: "https://github.com/megakuul/galactus", Branch: "main"}
	}
	old, next := version("907e5f5c0d3b1a2948576fe0d1c2b3a495867f01", 5*time.Hour), version("3d56ab3e9f8071625344f5e6d7c8b9a0f1e2d3c4", 2*time.Hour)
	u := &core.ServerUpdate{Current: old, CheckedAt: now.Add(-4 * time.Minute), UpdatedAt: demoStart}
	switch now.Unix() / 30 % 4 {
	case 1:
		u.Phase, u.PhaseSince, u.Target = core.ServerUpdateBuilding, now.Add(-80*time.Second), next
	case 2:
		u.Phase, u.PhaseSince, u.Target = core.ServerUpdateSwitching, now.Add(-10*time.Second), next
	case 3:
		u.Failed = &core.ServerUpdateFailure{Commit: next.Commit, Step: "build", At: now.Add(-9 * time.Minute),
			Log: "building '/nix/store/7c1x-galactus-go-linux-amd64-internal-session.drv'...\ninternal/session/queue.go:88:14: undefined: nextTurn\nerror: Cannot build '/nix/store/7c1x-galactus-go-linux-amd64-internal-session.drv'."}
	}
	return u
}
