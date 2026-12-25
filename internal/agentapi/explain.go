package agentapi

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// effectiveLimits is what jobs may use of a node (see proto.Limits.Granted).
func effectiveLimits(n core.Node) proto.Limits {
	l := n.Limits
	threads := n.Capabilities.CPU.Threads
	if threads == 0 {
		threads = n.Capabilities.CPU.Cores
	}
	l.Cores, l.MemoryBytes = l.Granted(threads, n.Capabilities.MemoryBytes)
	return l
}

func nodeView(n core.Node) wire.NodeView {
	l := effectiveLimits(n)
	v := wire.NodeView{Node: n, EffectiveLimits: l}
	if !n.Online || l.Paused || n.Capabilities.RefusesJobs() || n.Load.Updating || n.Short(0) != "" {
		return v // nothing starts there, so nothing is free
	}
	v.Free.Cores = max(l.Cores-n.Load.JobCores, 0)
	var mem uint64
	if l.MemoryBytes > n.Load.JobMemoryBytes {
		mem = l.MemoryBytes - n.Load.JobMemoryBytes
	}
	// The user's own programs on that machine count too.
	if spare, ok := n.SpareMemory(); ok {
		mem = min(mem, spare)
	} else if total := n.Capabilities.MemoryBytes; total > 0 && n.Load.MemoryUsedBytes > 0 {
		var machineFree uint64
		if total > n.Load.MemoryUsedBytes {
			machineFree = total - n.Load.MemoryUsedBytes
		}
		mem = min(mem, machineFree)
	}
	v.Free.MemoryBytes = mem
	return v
}

// explain says, per node, why it cannot take a job with these needs. It
// mirrors the scheduler's matching so the agent learns which requirement to
// relax or which machine to ask the user about; the scheduler's own error
// message is shown next to it.
func explain(nodes []core.Node, needs core.JobNeeds, now time.Time) []wire.Exclusion {
	if len(nodes) == 0 {
		return []wire.Exclusion{{Node: "(none)", Reasons: []string{"no machines are enrolled; the user has to add one in the control panel"}}}
	}
	var out []wire.Exclusion
	if needs.Node != "" {
		i := slices.IndexFunc(nodes, func(n core.Node) bool { return n.ID == needs.Node || n.Name == needs.Node })
		if i < 0 {
			names := make([]string, len(nodes))
			for i, n := range nodes {
				names[i] = n.Name
			}
			return []wire.Exclusion{{Node: needs.Node, Reasons: []string{"no machine with this name; known: " + strings.Join(names, ", ")}}}
		}
		nodes = nodes[i : i+1]
	}
	for _, n := range nodes {
		r := nodeReasons(n, needs, now)
		if len(r) > 0 {
			out = append(out, wire.Exclusion{Node: n.Name, Reasons: r})
		}
	}
	return out
}

// nodeReasons says why a node cannot take a job now: what keeps it from
// starting anything (offline, paused) and what it lacks for this job.
func nodeReasons(n core.Node, needs core.JobNeeds, now time.Time) []string {
	var r []string
	if a := unavailable(n, now); a != "" {
		r = append(r, a)
	}
	return append(r, mismatches(n, needs)...)
}

// unavailable says why a node cannot start any job right now, or "".
func unavailable(n core.Node, now time.Time) string {
	if !n.Online {
		s := "offline"
		if !n.LastSeen.IsZero() {
			s += ", last seen " + ago(now.Sub(n.LastSeen)) + " ago"
		}
		return s
	}
	if effectiveLimits(n).Paused {
		return "paused by the user"
	}
	return ""
}

// mismatches lists the needs a node can never satisfy as it is configured.
func mismatches(n core.Node, needs core.JobNeeds) []string {
	var r []string
	c := n.Capabilities
	l := effectiveLimits(n)
	if why := c.Refusal(); why != "" {
		r = append(r, "refuses every job: "+why)
	}
	if needs.OS != "" && !strings.EqualFold(c.OS, needs.OS) {
		r = append(r, fmt.Sprintf("os is %s, need %s", orUnknown(c.OS), needs.OS))
	}
	if needs.Arch != "" && !strings.EqualFold(c.Arch, needs.Arch) {
		r = append(r, fmt.Sprintf("arch is %s, need %s", orUnknown(c.Arch), needs.Arch))
	}
	wantGPU := needs.GPU || needs.GPUVendor != "" || len(needs.GPUAPIs) > 0 || needs.MinVRAM > 0
	if wantGPU {
		if len(c.GPUs) == 0 {
			r = append(r, "no gpu")
		} else if !slices.ContainsFunc(c.GPUs, func(g proto.GPU) bool { return gpuFits(g, needs) }) {
			r = append(r, "no gpu with "+gpuNeedText(needs)+" (has "+gpuList(c.GPUs)+")")
		}
	}
	if needs.Display {
		if len(c.Displays) == 0 {
			r = append(r, "no display (headless)")
		} else if why := c.DisplayRefusal(); why != "" {
			r = append(r, why)
		}
	}
	if needs.KVM && !c.KVM {
		r = append(r, "no kvm")
	}
	var missing []string
	for _, f := range needs.CPUFlags {
		if !slices.ContainsFunc(c.CPU.Flags, func(h string) bool { return strings.EqualFold(h, f) }) {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		r = append(r, "cpu lacks "+strings.Join(missing, ", "))
	}
	if needs.Cores > 0 && needs.Cores > l.Cores {
		r = append(r, fmt.Sprintf("jobs may use at most %g cores there, need %g", l.Cores, needs.Cores))
	}
	if needs.MemoryBytes > 0 && needs.MemoryBytes > l.MemoryBytes {
		r = append(r, fmt.Sprintf("jobs may use at most %s memory there, need %s", wire.FormatBytes(l.MemoryBytes), wire.FormatBytes(needs.MemoryBytes)))
	}
	return r
}

// moreMemory says how much memory to reserve for another run of a job that was
// killed at had bytes: twice as much, or what the largest machine that can
// take it now may give. 0 when that is hardly more than it had.
func moreMemory(nodes []core.Node, needs core.JobNeeds, had uint64, now time.Time) uint64 {
	if had == 0 {
		return 0
	}
	want := min(max(2*had, needs.MemoryBytes), mostMemory(nodes, needs, now))
	if want < had+had/4 {
		return 0
	}
	return want
}

// mostMemory is what the largest machine that can take the job now may give it.
func mostMemory(nodes []core.Node, needs core.JobNeeds, now time.Time) uint64 {
	needs.MemoryBytes = 0
	var most uint64
	for _, n := range nodes {
		if needs.Node != "" && n.ID != needs.Node && n.Name != needs.Node {
			continue
		}
		if len(nodeReasons(n, needs, now)) == 0 {
			most = max(most, effectiveLimits(n).MemoryBytes)
		}
	}
	return most
}

func gpuFits(g proto.GPU, needs core.JobNeeds) bool {
	if needs.GPUVendor != "" && !strings.EqualFold(g.Vendor, needs.GPUVendor) {
		return false
	}
	if needs.MinVRAM > 0 && g.VRAMBytes < needs.MinVRAM {
		return false
	}
	for _, api := range needs.GPUAPIs {
		if _, ok := g.APIs[strings.ToLower(api)]; !ok {
			return false
		}
	}
	return true
}

func gpuNeedText(needs core.JobNeeds) string {
	var p []string
	if needs.GPUVendor != "" {
		p = append(p, "vendor "+needs.GPUVendor)
	}
	if len(needs.GPUAPIs) > 0 {
		p = append(p, strings.Join(needs.GPUAPIs, "+"))
	}
	if needs.MinVRAM > 0 {
		p = append(p, ">= "+wire.FormatBytes(needs.MinVRAM)+" vram")
	}
	return strings.Join(p, ", ")
}

func gpuList(gs []proto.GPU) string {
	var p []string
	for _, g := range gs {
		apis := make([]string, 0, len(g.APIs))
		for k := range g.APIs {
			apis = append(apis, k)
		}
		slices.Sort(apis)
		s := g.Model
		if g.VRAMBytes > 0 {
			s += " " + wire.FormatBytes(g.VRAMBytes)
		}
		if len(apis) > 0 {
			s += " " + strings.Join(apis, ",")
		}
		p = append(p, s)
	}
	return strings.Join(p, "; ")
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// queueDetail says what a queued job is waiting for: the machines that fit
// its needs and why each cannot start it yet. The scheduler decides; this is
// the agent's view of the same data, so it can judge whether waiting is worth
// it or whether only the user can unblock it.
func queueDetail(nodes []core.Node, needs core.JobNeeds, now time.Time) string {
	if needs.Node != "" {
		i := slices.IndexFunc(nodes, func(n core.Node) bool { return n.ID == needs.Node || n.Name == needs.Node })
		if i >= 0 {
			nodes = nodes[i : i+1]
		}
	}
	var fit []string
	blocked, other := 0, 0
	for _, n := range nodes {
		if len(mismatches(n, needs)) > 0 {
			other++
			continue
		}
		why := unavailable(n, now)
		switch {
		case why != "":
			blocked++
		case n.Load.DiskLow:
			why = "short of disk space and takes no jobs until some is freed"
			blocked++
		case n.Load.Updating:
			why = "about to update its helper and takes no jobs until that is done"
		case n.Short(0) != "":
			why = "short of memory and takes no jobs until some is free"
		default:
			v := nodeView(n)
			l := v.EffectiveLimits
			why = fmt.Sprintf("busy (%g of %g cores and %s of %s memory free", round1(v.Free.Cores), l.Cores, wire.FormatBytes(v.Free.MemoryBytes), wire.FormatBytes(l.MemoryBytes))
			if n.Load.RunningJobs > 0 {
				why += fmt.Sprintf(", %d jobs running", n.Load.RunningJobs)
			}
			why += ")"
		}
		fit = append(fit, n.Name+" is "+why)
	}
	if len(fit) == 0 {
		return "waiting for a machine with free capacity"
	}
	s := "waiting for a machine that fits: " + strings.Join(fit, "; ")
	if other > 0 {
		s += fmt.Sprintf(". %d other machine(s) do not fit the needs", other)
	}
	if blocked == len(fit) {
		s += ". Nothing will start until the user brings one of them back or frees its disk: give up (Ctrl-C or --queue-timeout), and relax the needs or do other work meanwhile"
	}
	return s
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }
