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

// A session leaves the machine with its files only for one that is clearly
// faster, and the more there is to copy, the clearer.
func TestMoveToAFasterNode(t *testing.T) {
	const mib = 1 << 20
	for _, tc := range []struct {
		name  string
		speed float64 // of the other machine; the one with the files has 1
		size  int64
		mod   func(other *core.Node)
		want  string
	}{
		{"a little faster", 1.4, 20 * mib, nil, "old"},
		{"clearly faster", 1.6, 20 * mib, nil, "new"},
		{"size unknown", 1.6, 0, nil, "new"},
		{"not worth copying gigabytes", 3, 2 << 30, nil, "old"},
		{"worth copying anything", 12, 50 << 30, nil, "new"},
		{"faster but its disk is full", 12, mib, func(n *core.Node) { n.Load.DiskLow = true }, "old"},
		{"faster but in use", 3, mib, func(n *core.Node) { n.Load.CPUPercent = 80 }, "old"},
	} {
		s := &Service{nodes: map[string]*nodeState{}, treeSize: map[string]int64{"ws": tc.size}}
		s.MaxJobsFactor = 1
		for name, speed := range map[string]float64{"old": 1, "new": tc.speed} {
			n := core.Node{ID: name, Name: name, Limits: proto.Limits{Cores: 8, MemoryBytes: 8 * gib}, Capabilities: proto.Capabilities{
				OS: "linux", Arch: "amd64", MemoryBytes: 32 * gib, CPU: proto.CPU{Threads: 10, Speed: speed, SpeedAll: 8 * speed}}}
			if name == "new" && tc.mod != nil {
				tc.mod(&n)
			}
			s.nodes[name] = &nodeState{node: n, conn: &conn{}, jobs: map[string]*job{}}
		}
		s.nodes["old"].synced = []string{"ws"}
		if ns := s.bestLocked(&job{s: s, spec: proto.JobSpec{WorkspaceID: "ws"}}); ns == nil || ns.node.Name != tc.want {
			t.Errorf("%s: placed on %v, want %s", tc.name, ns, tc.want)
		}
	}
}
