// Package hoststat watches the machine galactusd runs on: load, memory, disks
// and what its own files take up (core.ServerStatus).
package hoststat

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/node/probe"
	"github.com/megakuul/galactus/internal/proto"
	"github.com/megakuul/galactus/internal/storage"
)

const (
	sampleEvery = 10 * time.Second
	keepSamples = int(time.Hour / sampleEvery)
	// usageEvery: counting reads the metadata of every file, on a machine
	// with little memory from the disk. It only happens while somebody looks.
	usageEvery = 15 * time.Minute
	// reportFile is written by the unit that takes disks into use
	// (nix/disks.sh), in the directory they are mounted in.
	reportFile = "report.json"
)

type Options struct {
	DataDir string
	// DisksDir is config.DisksDir.
	DisksDir string
	Version  string
	// Sessions counts the sessions that are open and those at work.
	Sessions func(ctx context.Context) (open, working int, err error)
	Log      *slog.Logger
}

type Monitor struct {
	o       Options
	disks   *storage.Disks
	sampler *probe.Sampler
	machine proto.Capabilities
	started time.Time
	booted  time.Time
	proc    string // /proc, or a stand-in in tests
	// count asks Run to add up the usage.
	count chan struct{}

	mu      sync.Mutex
	now     proto.Load
	history []core.ServerSample
	usage   []core.ServerUsage
	usageAt time.Time
}

var _ core.ServerMonitor = (*Monitor)(nil)

func New(o Options) *Monitor {
	m := &Monitor{o: o, disks: storage.New(o.DataDir, o.DisksDir), sampler: probe.NewSampler(), machine: probe.Machine(),
		started: time.Now().UTC(), proc: "/proc", count: make(chan struct{}, 1)}
	m.booted = m.bootTime()
	return m
}

// Run watches until ctx ends.
func (m *Monitor) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case <-m.count:
				m.countUsage(ctx)
			}
		}
	}()
	m.sample(ctx) // only sets the start of the first interval
	// Soon again, so that the page has a number right after a start.
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		l := m.sample(ctx)
		s := core.ServerSample{Time: l.Time, CPUPercent: l.CPUPercent}
		if m.machine.MemoryBytes > 0 {
			s.MemoryPercent = 100 * float64(l.MemoryUsedBytes) / float64(m.machine.MemoryBytes)
		}
		m.mu.Lock()
		m.history = append(m.history, s)
		if n := len(m.history) - keepSamples; n > 0 {
			m.history = slices.Delete(m.history, 0, n)
		}
		m.mu.Unlock()
		timer.Reset(sampleEvery)
	}
}

func (m *Monitor) sample(ctx context.Context) proto.Load {
	l := m.sampler.Sample(ctx)
	m.mu.Lock()
	m.now = l
	m.mu.Unlock()
	return l
}

func (m *Monitor) countUsage(ctx context.Context) {
	start := time.Now()
	u, err := m.disks.Usage(ctx)
	if err != nil {
		return // the end of galactusd
	}
	list := []core.ServerUsage{
		{What: "sessions", Bytes: u.Sessions}, {What: "working_trees", Bytes: u.Trees}, {What: "artifacts", Bytes: u.Artifacts}, {What: "caches", Bytes: u.Caches},
		{What: "repositories", Bytes: u.Repositories}, {What: "database", Bytes: u.Database}, {What: "other", Bytes: u.Other},
	}
	slices.SortStableFunc(list, func(a, b core.ServerUsage) int {
		switch {
		case a.Bytes > b.Bytes:
			return -1
		case a.Bytes < b.Bytes:
			return 1
		}
		return 0
	})
	m.mu.Lock()
	m.usage, m.usageAt = list, time.Now().UTC()
	m.mu.Unlock()
	if m.o.Log != nil {
		m.o.Log.Debug("server: counted the disk usage", "took", time.Since(start).Round(time.Millisecond))
	}
}

func (m *Monitor) Status(ctx context.Context) (core.ServerStatus, error) {
	c := m.machine
	s := core.ServerStatus{
		Hostname: c.Hostname, OSVersion: c.OSVersion, Kernel: c.Kernel, Arch: c.Arch, CPUModel: c.CPU.Model, Threads: c.CPU.Threads,
		BootedAt: m.booted, StartedAt: m.started, Version: m.o.Version,
		MemoryBytes: c.MemoryBytes, SwapBytes: c.SwapBytes, SwapUsedBytes: probe.Swap(),
		Load: m.loadAverage(), Disks: m.listDisks(),
	}
	m.mu.Lock()
	s.CPUPercent, s.MemoryUsedBytes = m.now.CPUPercent, m.now.MemoryUsedBytes
	s.History = append([]core.ServerSample{}, m.history...)
	s.Usage, s.UsageAt = append([]core.ServerUsage{}, m.usage...), m.usageAt
	m.mu.Unlock()
	if time.Since(s.UsageAt) > usageEvery {
		select {
		case m.count <- struct{}{}:
		default:
		}
	}
	var err error
	if m.o.Sessions != nil {
		s.SessionsOpen, s.SessionsWorking, err = m.o.Sessions(ctx)
	}
	return s, err
}

func (m *Monitor) loadAverage() (out [3]float64) {
	b, _ := os.ReadFile(filepath.Join(m.proc, "loadavg"))
	for i, f := range strings.Fields(string(b)) {
		if i == len(out) {
			break
		}
		out[i], _ = strconv.ParseFloat(f, 64)
	}
	return out
}

func (m *Monitor) bootTime() time.Time {
	b, _ := os.ReadFile(filepath.Join(m.proc, "stat"))
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "btime "); ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				return time.Unix(n, 0).UTC()
			}
		}
	}
	return time.Time{}
}

// reported is a disk as nix/disks.sh describes it.
type reported struct {
	Device string `json:"device"`
	Model  string `json:"model"`
	Size   uint64 `json:"size"`
	// State is used (by Galactus), system (something else is mounted from
	// it) or unused.
	State string `json:"state"`
	Mount string `json:"mount"`
	Note  string `json:"note"`
	Erase string `json:"erase"`
}

func (m *Monitor) report() (out []reported) {
	if m.o.DisksDir == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(m.o.DisksDir, reportFile))
	if err != nil || json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

func (m *Monitor) listDisks() []core.ServerDisk {
	out := []core.ServerDisk{}
	report := m.report()
	seen := map[uint64]bool{}
	add := func(d core.ServerDisk, path string) {
		sp, err := storage.Stat(path)
		if err != nil || sp.Total == 0 || seen[sp.ID] {
			return
		}
		seen[sp.ID] = true
		d.TotalBytes, d.FreeBytes = sp.Total, sp.Free
		out = append(out, d)
	}
	for _, p := range []string{m.o.DataDir, "/", "/nix/store"} {
		add(core.ServerDisk{Use: core.DiskSystem, Mount: p}, p)
	}
	// With a single disk that has the system on it there is no doubt which.
	if i := slices.IndexFunc(report, func(r reported) bool { return r.State == "system" }); i >= 0 && len(out) == 1 &&
		!slices.ContainsFunc(report[i+1:], func(r reported) bool { return r.State == "system" }) {
		out[0].Device, out[0].Model = report[i].Device, report[i].Model
	}
	for _, p := range m.disks.Extra() {
		d := core.ServerDisk{Use: core.DiskStorage, Mount: filepath.Dir(p)}
		for _, r := range report {
			if r.State == "used" && r.Mount == d.Mount {
				d.Device, d.Model = r.Device, r.Model
			}
		}
		add(d, p)
	}
	for _, r := range report {
		if r.State == "unused" {
			out = append(out, core.ServerDisk{Use: core.DiskUnused, Device: r.Device, Model: r.Model, TotalBytes: r.Size, Note: r.Note, Erase: r.Erase})
		}
	}
	return out
}
