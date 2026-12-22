package probe

import (
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// DRM fdinfo is the kernel's per-client usage accounting
// (Documentation/gpu/drm-usage-stats.rst): every open file of a DRM device
// lists, in /proc/<pid>/fdinfo/<fd>, the time its client spent on each
// engine and the memory it holds. It is the only utilisation figure the
// Intel drivers offer without perf events, which need privileges.

// drmClient is the accounting of one DRM client, i.e. one open of a device.
// File descriptors duplicated from that open share the client id.
type drmClient struct {
	driver, pdev string
	id           uint64
	engineNS     map[string]uint64 // drm-engine-<name>, cumulative busy time
	capacity     map[string]uint64 // drm-engine-capacity-<name>, engines of that class
	cycles       map[string]uint64 // drm-cycles-<name>, the xe driver's busy ticks
	totalCycles  map[string]uint64 // drm-total-cycles-<name>, the ticks elapsed
	mem          map[string]uint64 // region -> bytes
	memRank      map[string]int
}

func setMax(m *map[string]uint64, k string, v uint64) {
	if *m == nil {
		*m = map[string]uint64{}
	}
	if v >= (*m)[k] {
		(*m)[k] = v
	}
}

// fdinfoValue parses "93865953967 ns", "12304 KiB" or a bare number.
func fdinfoValue(v string) (uint64, bool) {
	f := strings.Fields(v)
	if len(f) == 0 {
		return 0, false
	}
	n, err := strconv.ParseUint(f[0], 10, 64)
	if err != nil {
		return 0, false
	}
	if len(f) > 1 {
		switch f[1] {
		case "KiB":
			n <<= 10
		case "MiB":
			n <<= 20
		case "GiB":
			n <<= 30
		}
	}
	return n, true
}

// parseFdinfo reads one fdinfo file. ok is false for files of anything but
// a DRM client.
func parseFdinfo(data string) (c drmClient, ok bool) {
	haveID := false
	for _, line := range strings.Split(data, "\n") {
		if !strings.HasPrefix(line, "drm-") {
			continue
		}
		k, v, found := field(line, ":")
		if !found {
			continue
		}
		switch k {
		case "drm-driver":
			c.driver = v
			continue
		case "drm-pdev":
			c.pdev = v
			continue
		case "drm-client-id":
			c.id, _ = strconv.ParseUint(v, 10, 64)
			haveID = true
			continue
		}
		n, valid := fdinfoValue(v)
		if !valid {
			continue
		}
		// Longer prefixes first: drm-total-cycles-rcs is not the memory
		// region "cycles-rcs".
		switch {
		case strings.HasPrefix(k, "drm-engine-capacity-"):
			setMax(&c.capacity, k[len("drm-engine-capacity-"):], n)
		case strings.HasPrefix(k, "drm-engine-"):
			setMax(&c.engineNS, k[len("drm-engine-"):], n)
		case strings.HasPrefix(k, "drm-total-cycles-"):
			setMax(&c.totalCycles, k[len("drm-total-cycles-"):], n)
		case strings.HasPrefix(k, "drm-cycles-"):
			setMax(&c.cycles, k[len("drm-cycles-"):], n)
		case strings.HasPrefix(k, "drm-resident-"):
			c.setMem(k[len("drm-resident-"):], n, 3)
		case strings.HasPrefix(k, "drm-total-"):
			c.setMem(k[len("drm-total-"):], n, 2)
		case strings.HasPrefix(k, "drm-memory-"):
			c.setMem(k[len("drm-memory-"):], n, 1)
		}
	}
	return c, haveID && c.driver != ""
}

// setMem keeps the best figure per region: resident (pages really backed)
// over total (allocated) over the legacy drm-memory key.
func (c *drmClient) setMem(region string, n uint64, rank int) {
	if c.mem == nil {
		c.mem, c.memRank = map[string]uint64{}, map[string]int{}
	}
	if rank >= c.memRank[region] {
		c.mem[region], c.memRank[region] = n, rank
	}
}

// merge folds in a second reading of the same client, taken through
// another file descriptor a moment later.
func (c *drmClient) merge(o drmClient) {
	for k, v := range o.engineNS {
		setMax(&c.engineNS, k, v)
	}
	for k, v := range o.capacity {
		setMax(&c.capacity, k, v)
	}
	for k, v := range o.cycles {
		setMax(&c.cycles, k, v)
	}
	for k, v := range o.totalCycles {
		setMax(&c.totalCycles, k, v)
	}
	for k, v := range o.mem {
		c.setMem(k, v, o.memRank[k])
	}
}

// memBytes is the device memory the client holds. Where the device has
// memory of its own (amdgpu "vram", i915 "local0", xe "vram0") only that
// counts, as VRAMUsedBytes means for a discrete card; a GPU that lives in
// system memory is charged with all its regions.
func (c drmClient) memBytes() uint64 {
	var own, all uint64
	for region, n := range c.mem {
		all += n
		if strings.HasPrefix(region, "vram") || strings.HasPrefix(region, "local") {
			own += n
		}
	}
	if own > 0 {
		return own
	}
	return all
}

type fdinfoKey struct {
	gpu int // index into the GPU list
	id  uint64
}

type fdinfoSample struct {
	at      time.Time
	clients map[fdinfoKey]drmClient
}

// fdinfoSampler turns successive fdinfo scans into load figures.
type fdinfoSampler struct {
	prev *fdinfoSample
	// What the scanner remembers between scans (Linux): how many it made
	// and, per process id, the DRM descriptors found when its open files
	// were last listed. An empty list is a process without any.
	scans  int
	drmFDs map[string][]drmFD
}

// drmFD is an open file of a DRM device node.
type drmFD struct {
	fd, node string
}

// update returns the load per GPU index since the previous scan.
//
// Utilisation is the busiest engine class: summing render, video and copy
// engines would report a GPU as overloaded that still has idle render time.
// A client seen for the first time is not counted until the next scan. Its
// counters run from when it opened the device, which is only known to be
// inside the interval if no scan ever missed it; counting it could report a
// burst of 100% that never happened.
//
// Memory is summed over clients, so a buffer shared between two of them
// (an application's window and the compositor showing it) counts twice.
func (s *fdinfoSampler) update(cur fdinfoSample) map[int]proto.GPULoad {
	prev := s.prev
	s.prev = &cur
	out := map[int]proto.GPULoad{}
	busy := map[int]map[string]float64{} // gpu -> engine -> fraction of the interval
	var elapsed float64
	if prev != nil {
		elapsed = float64(cur.at.Sub(prev.at).Nanoseconds())
	}
	for key, c := range cur.clients {
		l := out[key.gpu]
		l.VRAMUsedBytes += c.memBytes()
		out[key.gpu] = l
		if prev == nil {
			continue
		}
		p, seen := prev.clients[key]
		if !seen {
			continue
		}
		add := func(engine string, fraction float64) {
			if n := c.capacity[engine]; n > 1 {
				fraction /= float64(n)
			}
			if busy[key.gpu] == nil {
				busy[key.gpu] = map[string]float64{}
			}
			busy[key.gpu][engine] += fraction
		}
		if elapsed > 0 {
			for engine, ns := range c.engineNS {
				if was, ok := p.engineNS[engine]; ok && ns > was {
					add(engine, float64(ns-was)/elapsed)
				}
			}
		}
		// xe counts in GPU timestamp ticks and publishes the tick counter
		// itself, so no wall clock is needed.
		for engine, cy := range c.cycles {
			was, ok := p.cycles[engine]
			total, wasTotal := c.totalCycles[engine], p.totalCycles[engine]
			if ok && cy > was && total > wasTotal {
				add(engine, float64(cy-was)/float64(total-wasTotal))
			}
		}
	}
	for gpu, engines := range busy {
		var max float64
		for _, f := range engines {
			if f > max {
				max = f
			}
		}
		if max > 1 {
			max = 1
		}
		l := out[gpu]
		l.UtilPercent = 100 * max
		out[gpu] = l
	}
	return out
}
