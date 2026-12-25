package agentapi

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// betterFactor is how much more a machine must get done than the ones a job
// is limited to before it is pointed out: less would not pay for an adaption.
const betterFactor = 1.3

func platform(n core.Node) string { return n.Capabilities.OS + "/" + n.Capabilities.Arch }

// betterMachine points out a machine that is free and much faster than what
// the job limits itself to by naming a system, an architecture or a machine.
// Agents write `--os linux` out of habit; whether the work depends on it only
// they can tell, so this says what it costs and leaves the decision to them.
// Each machine is pointed out once per session. "" when there is nothing to say.
func (ss *session) betterMachine(jr core.JobRequest) string {
	if jr.Needs.OS == "" && jr.Needs.Arch == "" && jr.Needs.Node == "" {
		return ""
	}
	nodes, err := ss.nodes().List(ss.ctx)
	if err != nil {
		return ""
	}
	n, text := betterThan(nodes, jr)
	if text == "" {
		return ""
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.hinted[n.ID] {
		return ""
	}
	if ss.hinted == nil {
		ss.hinted = map[string]bool{}
	}
	ss.hinted[n.ID] = true
	return text
}

// powerNow is what the job would get done per second on a node right now; 0
// when the node is on battery or would not start the job now.
func powerNow(n core.Node, needs core.JobNeeds) float64 {
	l := effectiveLimits(n)
	if !n.Online || l.Paused || n.Load.OnBattery || n.Load.Updating || n.Short(needs.MemoryBytes) != "" {
		return 0
	}
	if v := nodeView(n); v.Free.Cores < max(needs.Cores, 1) || v.Free.MemoryBytes < needs.MemoryBytes {
		return 0
	}
	free := n.Load.FreeThreads(n.Capabilities.CPU, l.Cores)
	want := needs.Cores
	if want == 0 {
		want = free
	}
	return n.Capabilities.CPU.Power(want, free)
}

func betterThan(nodes []core.Node, jr core.JobRequest) (core.Node, string) {
	open := jr.Needs
	open.OS, open.Arch, open.Node = "", "", ""
	chosen := func(n core.Node) bool {
		return (jr.Needs.Node == "" || n.ID == jr.Needs.Node || strings.EqualFold(n.Name, jr.Needs.Node)) && len(mismatches(n, jr.Needs)) == 0
	}
	var have, best float64
	var top core.Node
	for _, n := range nodes {
		p := powerNow(n, jr.Needs)
		switch {
		case chosen(n):
			have = max(have, p)
		// Without a measurement there is nothing to claim.
		case n.Capabilities.CPU.Speed == 0 || len(mismatches(n, open)) > 0:
		case p > best || p == best && p > 0 && cmp.Less(n.Name, top.Name):
			best, top = p, n
		}
	}
	if best == 0 || best < have*betterFactor {
		return top, ""
	}
	gain := "while no machine you limit this job to is free"
	if have > 0 {
		gain = fmt.Sprintf("and gets about %.1f times as much done as the best machine you limit this job to", best/have)
	}
	c := top.Capabilities
	s := fmt.Sprintf("%s (%s, %s) is free %s. If the command does not depend on that choice, leave out --os, --arch and --on", top.Name, platform(top), cmp.Or(c.CPU.Model, "unknown processor"), gain)
	if slices.Contains(jr.Unprepared, platform(top)) {
		s += "; the project's flake.nix does not list this platform yet, which is often a small addition"
	}
	return top, s + " (galactus nodes)"
}
