// Package hoststat watches the machine galactusd runs on: load, memory and
// disks (core.ServerStatus). What uses the disks is measured by package disk.
package hoststat

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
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
	// reportFile is written by the unit that takes disks into use
	// (nix/disks.sh), in the directory they are mounted in.
	reportFile = "report.json"
)

type Options struct {
	DataDir string
	// DisksDir is config.DisksDir.
	DisksDir string
	// UpdateStatusFile is config.UpdateStatusFile.
	UpdateStatusFile string
	Version          string
	// Sessions counts the sessions that are open and those at work.
	Sessions func(ctx context.Context) (open, working int, err error)
	// Load, when set, is what was measured of them.
	Load func(ctx context.Context) *core.ServerLoad
	Log  *slog.Logger
}

type Monitor struct {
	o       Options
	disks   *storage.Disks
	sampler *probe.Sampler
	machine proto.Capabilities
	started time.Time
	booted  time.Time
	proc    string // /proc, or a stand-in in tests

	mu      sync.Mutex
	now     proto.Load
	history []core.ServerSample
}

var _ core.ServerMonitor = (*Monitor)(nil)

func New(o Options) *Monitor {
	m := &Monitor{o: o, disks: storage.New(o.DataDir, o.DisksDir), sampler: probe.NewSampler(), machine: probe.Machine(),
		started: time.Now().UTC(), proc: "/proc"}
	m.booted = m.bootTime()
	return m
}

// Run watches until ctx ends.
func (m *Monitor) Run(ctx context.Context) {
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

func (m *Monitor) Status(ctx context.Context) (core.ServerStatus, error) {
	c := m.machine
	s := core.ServerStatus{
		Hostname: c.Hostname, OSVersion: c.OSVersion, Kernel: c.Kernel, Arch: c.Arch, CPUModel: c.CPU.Model, Threads: c.CPU.Threads,
		BootedAt: m.booted, StartedAt: m.started, Version: m.o.Version,
		MemoryBytes: c.MemoryBytes, SwapBytes: c.SwapBytes, SwapUsedBytes: probe.Swap(),
		Load: m.loadAverage(), Disks: m.listDisks(), Update: m.Update(),
	}
	m.mu.Lock()
	s.CPUPercent, s.MemoryUsedBytes = m.now.CPUPercent, m.now.MemoryUsedBytes
	s.History = append([]core.ServerSample{}, m.history...)
	m.mu.Unlock()
	var err error
	if m.o.Sessions != nil {
		s.SessionsOpen, s.SessionsWorking, err = m.o.Sessions(ctx)
	}
	if m.o.Load != nil {
		s.SessionLoad = m.o.Load(ctx)
	}
	return s, err
}

// Update is what the self-update wrote down, nil if there is none.
func (m *Monitor) Update() *core.ServerUpdate {
	if m.o.UpdateStatusFile == "" {
		return nil
	}
	b, err := os.ReadFile(m.o.UpdateStatusFile)
	if errors.Is(err, fs.ErrNotExist) {
		return &core.ServerUpdate{} // it has not run yet
	}
	var u core.ServerUpdate
	if err == nil {
		err = json.Unmarshal(b, &u)
	}
	if err != nil {
		if m.o.Log != nil {
			m.o.Log.Warn("reading the state of the self-update", "err", err)
		}
		return &core.ServerUpdate{CheckError: "The state of the update could not be read."}
	}
	// Cut off by a crash of the machine: nothing is going on any more.
	if u.Phase != "" && u.PhaseSince.Before(m.booted) {
		u.Phase, u.PhaseSince, u.Target = "", time.Time{}, nil
	}
	return &u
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
	// The last time its file system was enlarged, GrownAt in Unix seconds.
	GrownFrom uint64 `json:"grown_from"`
	GrownTo   uint64 `json:"grown_to"`
	GrownAt   int64  `json:"grown_at"`
}

// growthShown is how long the console says that a disk grew.
const growthShown = 30 * 24 * time.Hour

// tell adds what is said about a disk in use.
func (r reported) tell(d *core.ServerDisk) {
	d.Device, d.Model, d.Note = r.Device, r.Model, r.Note
	if at := time.Unix(r.GrownAt, 0); r.GrownAt > 0 && time.Since(at) < growthShown {
		d.Grown = &core.DiskGrowth{FromBytes: r.GrownFrom, ToBytes: r.GrownTo, At: at}
	}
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

// DiskName is what the console calls the further disk with Galactus's
// directory dir: its device and model, else where it is mounted.
func (m *Monitor) DiskName(dir string) string {
	mount := filepath.Dir(dir)
	for _, r := range m.report() {
		if r.State == "used" && r.Mount == mount && r.Device != "" {
			return strings.TrimSpace(r.Device + " " + r.Model)
		}
	}
	return mount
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
		add(core.ServerDisk{Use: core.ServerDiskSystem, Mount: p}, p)
	}
	// With a single disk that has the system on it there is no doubt which.
	if i := slices.IndexFunc(report, func(r reported) bool { return r.State == "system" }); i >= 0 && len(out) == 1 &&
		!slices.ContainsFunc(report[i+1:], func(r reported) bool { return r.State == "system" }) {
		report[i].tell(&out[0])
	}
	for _, p := range m.disks.Extra() {
		d := core.ServerDisk{Use: core.ServerDiskStorage, Mount: filepath.Dir(p)}
		for _, r := range report {
			if r.State == "used" && r.Mount == d.Mount {
				r.tell(&d)
			}
		}
		add(d, p)
	}
	for _, r := range report {
		if r.State == "unused" {
			out = append(out, core.ServerDisk{Use: core.ServerDiskUnused, Device: r.Device, Model: r.Model, TotalBytes: r.Size, Note: r.Note, Erase: r.Erase})
		}
	}
	return out
}
