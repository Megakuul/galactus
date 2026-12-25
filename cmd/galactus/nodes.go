package main

import (
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/proto"
)

// notableFlags are the CPU flags that decide whether code can run or how fast
// (SIMD levels, crypto, matrix units). The full list is in --json.
var notableFlags = []string{
	"avx2", "avx512f", "avx512bw", "avx512vl", "avx512_bf16", "avx512_fp16", "avx_vnni",
	"amx_tile", "sha_ni", "aes", "neon", "sve", "sve2", "sme",
}

// writeNodesTable prints one line per machine so it can be grepped, with
// usage given as free/max where max is what the user allows.
func writeNodesTable(w io.Writer, nodes []wire.NodeView, now time.Time) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATE\tPLATFORM\tCPU\tSPEED core/all\tCORES free/max\tMEMORY free/max\tGPU\tFEATURES\tLOAD")
	for _, n := range nodes {
		c := n.Capabilities
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			n.Name, nodeState(n, now), orDash(platform(c)), orDash(cpuText(c.CPU)), speedText(c.CPU),
			coresText(n), memText(n), gpuText(c.GPUs), featuresText(c), loadText(n))
	}
	tw.Flush()
}

func nodeState(n wire.NodeView, now time.Time) string {
	if !n.Online {
		if n.LastSeen.IsZero() {
			return "offline"
		}
		return "offline " + ago(now.Sub(n.LastSeen))
	}
	s := "online"
	switch {
	case n.Capabilities.RefusesJobs():
		s = "refuses jobs"
	case n.EffectiveLimits.Paused:
		s = "paused"
	case n.Short(0) != "":
		s = "short of " + n.Short(0)
	case n.Load.Updating:
		s = "updating"
	}
	if n.Load.OnBattery {
		s += ",battery"
	}
	return s
}

func platform(c proto.Capabilities) string {
	if c.OS == "" && c.Arch == "" {
		return ""
	}
	s := c.OS + "/" + c.Arch
	if c.IsVM {
		s += " vm"
	}
	return s
}

var (
	cpuNoise = regexp.MustCompile(`(?i)\((r|tm)\)|\bcpu\b|\bprocessor\b|@.*$|\d+-core|with radeon.*$`)
	spaces   = regexp.MustCompile(`\s+`)
)

func cpuText(c proto.CPU) string {
	model := strings.TrimSpace(spaces.ReplaceAllString(cpuNoise.ReplaceAllString(c.Model, " "), " "))
	parts := []string{}
	if model != "" {
		parts = append(parts, model)
	}
	if c.Cores > 0 || c.Threads > 0 {
		parts = append(parts, fmt.Sprintf("%dc/%dt", c.Cores, c.Threads))
	}
	var flags []string
	for _, f := range notableFlags {
		if slices.Contains(c.Flags, f) {
			flags = append(flags, f)
		}
	}
	if len(flags) > 0 {
		parts = append(parts, strings.Join(flags, ","))
	}
	return strings.Join(parts, " ")
}

func speedText(c proto.CPU) string {
	if c.Speed == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f/%.1f", c.Speed, c.SpeedAll)
}

func fmtCores(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// takesNoJobs: whatever the machine has idle, no job gets it now.
func takesNoJobs(n wire.NodeView) bool {
	return !n.Online || n.EffectiveLimits.Paused || n.Capabilities.RefusesJobs() || n.Load.Updating || n.Short(0) != ""
}

func coresText(n wire.NodeView) string {
	if takesNoJobs(n) {
		return "-/" + fmtCores(n.EffectiveLimits.Cores)
	}
	return fmtCores(round1(n.Free.Cores)) + "/" + fmtCores(n.EffectiveLimits.Cores)
}

func memText(n wire.NodeView) string {
	max := wire.FormatBytes(n.EffectiveLimits.MemoryBytes)
	if takesNoJobs(n) {
		return "-/" + max
	}
	return wire.FormatBytes(n.Free.MemoryBytes) + "/" + max
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }

var gpuNoise = regexp.MustCompile(`(?i)\b(nvidia|amd|intel\(r\)|corporation|\[|\])\s*`)

func gpuText(gs []proto.GPU) string {
	if len(gs) == 0 {
		return "-"
	}
	var out []string
	for _, g := range gs {
		model := strings.TrimSpace(gpuNoise.ReplaceAllString(g.Model, ""))
		if model == "" {
			model = g.Vendor
		}
		s := model
		if g.VRAMBytes > 0 {
			s += " " + wire.FormatBytes(g.VRAMBytes)
		}
		if g.Integrated {
			s += " igpu"
		}
		apis := make([]string, 0, len(g.APIs))
		for k := range g.APIs {
			apis = append(apis, k)
		}
		slices.Sort(apis)
		if len(apis) > 0 {
			s += " " + strings.Join(apis, ",")
		}
		out = append(out, s)
	}
	return strings.Join(out, "; ")
}

func featuresText(c proto.Capabilities) string {
	var f []string
	for _, d := range c.Displays {
		f = append(f, "display:"+d)
	}
	// Only shown where it matters: a machine with a display.
	if len(c.Displays) > 0 {
		if c.Screenshots == "on" {
			f = append(f, "screenshots")
		} else {
			f = append(f, "no-screenshots")
		}
	}
	if c.VirtualDisplay {
		f = append(f, "job-displays")
	}
	if c.LiveScreen.Shown() {
		f = append(f, "live-screen:"+string(c.LiveScreen))
	}
	if c.KVMJobs {
		f = append(f, "kvm")
	}
	if c.Isolation != "" {
		f = append(f, "isolation:"+c.Isolation)
	}
	if c.IsolationLevel == proto.IsolationStrong {
		f = append(f, "no-private-network")
	}
	if c.Nix != "" {
		f = append(f, "nix")
	}
	if len(f) == 0 {
		return "-"
	}
	return strings.Join(f, " ")
}

func loadText(n wire.NodeView) string {
	if !n.Online {
		return "-"
	}
	s := fmt.Sprintf("cpu %.0f%%", n.Load.CPUPercent)
	if n.Load.RunningJobs > 0 {
		s += fmt.Sprintf(", jobs %d", n.Load.RunningJobs)
	}
	return s
}
