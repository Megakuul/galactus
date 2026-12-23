package agentapi

import (
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func TestBetterThan(t *testing.T) {
	node := func(name, os, arch string, threads int, one, all float64) core.Node {
		return core.Node{ID: "id-" + name, Name: name, Online: true,
			Capabilities: proto.Capabilities{OS: os, Arch: arch, MemoryBytes: 16 << 30, CPU: proto.CPU{Model: "CPU of " + name, Threads: threads, Speed: one, SpeedAll: all}},
			Limits:       proto.Limits{Cores: float64(threads), MemoryBytes: 16 << 30}}
	}
	box := node("box", "linux", "amd64", 16, 1, 9)
	mini := node("mini", "darwin", "arm64", 10, 2.2, 12.5)
	with := func(n core.Node, f func(*core.Node)) core.Node { f(&n); return n }
	linux := core.JobNeeds{OS: "linux"}

	for _, tc := range []struct {
		name  string
		nodes []core.Node
		jr    core.JobRequest
		want  string // "" for no hint
	}{
		{"faster and free", []core.Node{box, mini}, core.JobRequest{Needs: linux}, "mini (darwin/arm64, CPU of mini) is free and gets about 1.3 times"},
		{"faster per core", []core.Node{box, mini}, core.JobRequest{Needs: core.JobNeeds{Node: "box", Cores: 2}}, "about 2.2 times"},
		{"says what is missing", []core.Node{box, mini}, core.JobRequest{Needs: linux, Unprepared: []string{"darwin/arm64"}}, "flake.nix does not list this platform yet"},
		{"chosen ones busy", []core.Node{with(box, func(n *core.Node) { n.Load.JobCores = 16 }), mini}, core.JobRequest{Needs: linux}, "while no machine you limit this job to is free"},
		{"not worth it", []core.Node{box, with(mini, func(n *core.Node) { n.Capabilities.CPU.SpeedAll = 10 })}, core.JobRequest{Needs: linux}, ""},
		{"its owner is using it", []core.Node{box, with(mini, func(n *core.Node) { n.Load.CPUPercent = 80 })}, core.JobRequest{Needs: linux}, ""},
		{"on battery", []core.Node{box, with(mini, func(n *core.Node) { n.Load.OnBattery = true })}, core.JobRequest{Needs: linux}, ""},
		{"paused", []core.Node{box, with(mini, func(n *core.Node) { n.Limits.Paused = true })}, core.JobRequest{Needs: linux}, ""},
		{"refuses jobs", []core.Node{box, with(mini, func(n *core.Node) { n.Capabilities.Owner = &proto.OwnerSettings{RequireIsolation: true} })}, core.JobRequest{Needs: linux}, ""},
		{"offline", []core.Node{box, with(mini, func(n *core.Node) { n.Online = false })}, core.JobRequest{Needs: linux}, ""},
		{"never measured", []core.Node{box, with(mini, func(n *core.Node) { n.Capabilities.CPU.Speed = 0 })}, core.JobRequest{Needs: linux}, ""},
		{"lacks another need", []core.Node{with(box, func(n *core.Node) { n.Capabilities.KVM = true }), mini}, core.JobRequest{Needs: core.JobNeeds{OS: "linux", KVM: true}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, got := betterThan(tc.nodes, tc.jr)
			if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
