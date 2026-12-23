package nodes

import (
	"testing"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// Placement goes by what a machine gets done, not by how many threads it has.
func TestPlacementByPower(t *testing.T) {
	type mod func(box, mini *core.Node)
	for _, tc := range []struct {
		name string
		req  core.JobRequest
		mod  mod
		want string
	}{
		{name: "fewer but faster cores", want: "mini"},
		{name: "one core", req: core.JobRequest{Needs: core.JobNeeds{Cores: 1}}, want: "mini"},
		{name: "bound to linux", req: core.JobRequest{Needs: core.JobNeeds{OS: "linux"}}, want: "box"},
		{name: "no toolchain there", req: core.JobRequest{Unprepared: []string{"darwin/arm64"}}, want: "box"},
		{name: "no toolchain anywhere", req: core.JobRequest{Unprepared: []string{"darwin/arm64", "linux/amd64"}}, want: "mini"},
		{name: "someone works on it", mod: func(_, m *core.Node) { m.Load.CPUPercent = 70 }, want: "box"},
		{name: "never measured", mod: func(_, m *core.Node) { m.Capabilities.CPU.Speed, m.Capabilities.CPU.SpeedAll = 0, 0 }, want: "box"},
		{name: "on battery", mod: func(_, m *core.Node) { m.Load.OnBattery = true }, want: "box"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			box := core.Node{ID: "1", Name: "box", Limits: proto.Limits{Cores: 14, MemoryBytes: 10 * gib},
				Capabilities: proto.Capabilities{OS: "linux", Arch: "amd64", MemoryBytes: 32 * gib, CPU: proto.CPU{Threads: 16, Speed: 1, SpeedAll: 9}}}
			mini := core.Node{ID: "2", Name: "mini", Limits: proto.Limits{Cores: 10, MemoryBytes: 16 * gib},
				Capabilities: proto.Capabilities{OS: "darwin", Arch: "arm64", MemoryBytes: 16 * gib, CPU: proto.CPU{Threads: 10, Speed: 2.2, SpeedAll: 12}}}
			if tc.mod != nil {
				tc.mod(&box, &mini)
			}
			s := &Service{nodes: map[string]*nodeState{}}
			s.MaxJobsFactor = 1
			for _, n := range []core.Node{box, mini} {
				s.nodes[n.ID] = &nodeState{node: n, conn: &conn{}, jobs: map[string]*job{}}
			}
			j := &job{s: s, req: tc.req, reserveCores: tc.req.Needs.Cores}
			ns := s.bestLocked(j)
			if ns == nil || ns.node.Name != tc.want {
				t.Fatalf("placed on %v, want %s", ns, tc.want)
			}
		})
	}
}
