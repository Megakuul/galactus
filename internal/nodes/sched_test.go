package nodes

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

const gib = 1 << 30

func schedNodes() []core.Node {
	workstation := core.Node{ID: "id-ws", Name: "workstation", Capabilities: proto.Capabilities{
		OS: "linux", Arch: "amd64", KVM: true, KVMJobs: true, Displays: []string{"wayland"},
		CPU:         proto.CPU{Threads: 32, Flags: []string{"avx2", "avx512f"}},
		MemoryBytes: 64 * gib,
		GPUs: []proto.GPU{
			{Vendor: "intel", Model: "UHD 770", VRAMBytes: 0, Integrated: true, APIs: map[string]string{"vulkan": "1.3", "opengl": "4.6"}},
			{Vendor: "nvidia", Model: "RTX 4090", VRAMBytes: 24 * gib, APIs: map[string]string{"vulkan": "1.3", "cuda": "12.4"}},
		},
	}, Limits: proto.Limits{Cores: 8, MemoryBytes: 16 * gib}}
	mac := core.Node{ID: "id-mac", Name: "macbook", Capabilities: proto.Capabilities{
		OS: "darwin", Arch: "arm64", Displays: []string{"quartz"}, HasBattery: true,
		CPU:         proto.CPU{Threads: 10, Flags: []string{"neon"}},
		MemoryBytes: 32 * gib,
		GPUs:        []proto.GPU{{Vendor: "apple", Model: "M3 Pro", VRAMBytes: 32 * gib, APIs: map[string]string{"metal": "3"}}},
	}} // no limits set: half of 10 threads, half of 32 GiB
	server := core.Node{ID: "id-srv", Name: "server", Capabilities: proto.Capabilities{
		OS: "linux", Arch: "arm64",
		CPU:         proto.CPU{Threads: 4, Flags: []string{"neon"}},
		MemoryBytes: 8 * gib,
	}, Limits: proto.Limits{Cores: 4, MemoryBytes: 8 * gib}}
	fresh := core.Node{ID: "id-new", Name: "fresh"} // enrolled, never connected
	return []core.Node{fresh, mac, server, workstation}
}

func TestSchedulerMatching(t *testing.T) {
	nodes := schedNodes()
	cases := []struct {
		name  string
		needs core.JobNeeds
		// fit lists the nodes that qualify.
		fit []string
		// reasons maps an excluded node to text its line must contain.
		reasons map[string]string
	}{
		{name: "no needs", needs: core.JobNeeds{}, fit: []string{"macbook", "server", "workstation"},
			reasons: map[string]string{"fresh": "has never connected"}},
		{name: "os", needs: core.JobNeeds{OS: "linux"}, fit: []string{"server", "workstation"},
			reasons: map[string]string{"macbook": "os is darwin, job needs linux"}},
		{name: "os case", needs: core.JobNeeds{OS: "Linux"}, fit: []string{"server", "workstation"}},
		{name: "arch", needs: core.JobNeeds{Arch: "arm64"}, fit: []string{"macbook", "server"},
			reasons: map[string]string{"workstation": "arch is amd64, job needs arm64"}},
		{name: "os and arch", needs: core.JobNeeds{OS: "linux", Arch: "arm64"}, fit: []string{"server"},
			reasons: map[string]string{"macbook": "os is darwin", "workstation": "arch is amd64"}},
		{name: "any gpu", needs: core.JobNeeds{GPU: true}, fit: []string{"macbook", "workstation"},
			reasons: map[string]string{"server": "has no GPU"}},
		{name: "gpu vendor", needs: core.JobNeeds{GPUVendor: "NVIDIA"}, fit: []string{"workstation"},
			reasons: map[string]string{"macbook": `no GPU with vendor NVIDIA (it has apple "M3 Pro"`}},
		{name: "gpu api", needs: core.JobNeeds{GPUAPIs: []string{"cuda"}}, fit: []string{"workstation"},
			reasons: map[string]string{"macbook": "no GPU with APIs cuda", "server": "has no GPU"}},
		{name: "gpu apis on one card", needs: core.JobNeeds{GPUAPIs: []string{"vulkan", "cuda"}, MinVRAM: 16 * gib}, fit: []string{"workstation"}},
		// opengl is on the Intel GPU and cuda on the NVIDIA one: no single GPU has both.
		{name: "gpu apis split over cards", needs: core.JobNeeds{GPUAPIs: []string{"opengl", "cuda"}}, fit: nil,
			reasons: map[string]string{"workstation": "no GPU with APIs opengl+cuda (it has intel"}},
		{name: "vram", needs: core.JobNeeds{MinVRAM: 28 * gib}, fit: []string{"macbook"},
			reasons: map[string]string{"workstation": "at least 28.0 GiB VRAM"}},
		{name: "vendor and vram", needs: core.JobNeeds{GPUVendor: "nvidia", MinVRAM: 48 * gib}, fit: nil,
			reasons: map[string]string{"workstation": `nvidia "RTX 4090" with 24.0 GiB VRAM and APIs [cuda vulkan]`}},
		{name: "display", needs: core.JobNeeds{Display: true}, fit: []string{"macbook", "workstation"},
			reasons: map[string]string{"server": "has no display server"}},
		{name: "real display", needs: core.JobNeeds{RealDisplay: true}, fit: []string{"macbook", "workstation"},
			reasons: map[string]string{"server": "has no display server"}},
		{name: "kvm", needs: core.JobNeeds{KVM: true}, fit: []string{"workstation"},
			reasons: map[string]string{"macbook": "KVM is not usable", "server": "KVM is not usable"}},
		{name: "cpu flags", needs: core.JobNeeds{CPUFlags: []string{"AVX2", "avx512f"}}, fit: []string{"workstation"},
			reasons: map[string]string{"server": "CPU lacks AVX2, avx512f"}},
		{name: "cpu flag missing", needs: core.JobNeeds{CPUFlags: []string{"avx2", "avx512vnni"}}, fit: nil,
			reasons: map[string]string{"workstation": "CPU lacks avx512vnni"}},
		// Cores and memory are checked against what the user allows, not the hardware.
		{name: "cores within limit", needs: core.JobNeeds{Cores: 8}, fit: []string{"workstation"},
			reasons: map[string]string{
				"macbook": "job needs 8 cores, but only 5 may be used here (default limit of half its threads, the user can raise it; the machine has 10 threads)",
				"server":  "job needs 8 cores, but only 3 may be used here (the rest is kept free for the system; the machine has 4 threads)",
			}},
		{name: "cores over limit under hardware", needs: core.JobNeeds{Cores: 16}, fit: nil,
			reasons: map[string]string{"workstation": "job needs 16 cores, but only 8 may be used here (limit set by the user; the machine has 32 threads)"}},
		{name: "fractional cores", needs: core.JobNeeds{Cores: 4.5}, fit: []string{"macbook", "workstation"},
			reasons: map[string]string{"server": "job needs 4.5 cores, but only 3 may be used"}},
		{name: "memory", needs: core.JobNeeds{MemoryBytes: 16 * gib}, fit: []string{"macbook", "workstation"},
			reasons: map[string]string{"server": "job needs 16.0 GiB memory, but only 7.0 GiB may be used here (the rest is kept free for the system; the machine has 8.0 GiB)"}},
		{name: "memory over limit", needs: core.JobNeeds{MemoryBytes: 24 * gib}, fit: nil,
			reasons: map[string]string{
				"workstation": "job needs 24.0 GiB memory, but only 16.0 GiB may be used here (limit set by the user; the machine has 64.0 GiB)",
				"macbook":     "only 16.0 GiB may be used here (default limit of half its memory",
			}},
		{name: "pinned by name", needs: core.JobNeeds{Node: "Server"}, fit: []string{"server"}},
		{name: "pinned by id", needs: core.JobNeeds{Node: "id-mac"}, fit: []string{"macbook"}},
		{name: "pinned and unfit", needs: core.JobNeeds{Node: "server", GPU: true}, fit: nil,
			reasons: map[string]string{"server": "has no GPU"}},
		{name: "several reasons", needs: core.JobNeeds{OS: "windows", KVM: true, Cores: 64}, fit: nil,
			reasons: map[string]string{"server": "os is linux, job needs windows; KVM is not usable; job needs 64 cores"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var fit []string
			lines := map[string]string{}
			for _, n := range nodes {
				if !pinned(n, tc.needs.Node) {
					continue
				}
				why := mismatches(n, tc.needs)
				if len(why) == 0 {
					fit = append(fit, n.Name)
				} else {
					lines[n.Name] = strings.Join(why, "; ")
				}
			}
			if strings.Join(fit, ",") != strings.Join(tc.fit, ",") {
				t.Errorf("fit = %v, want %v", fit, tc.fit)
			}
			for node, want := range tc.reasons {
				if !strings.Contains(lines[node], want) {
					t.Errorf("reason for %s = %q, want it to contain %q", node, lines[node], want)
				}
			}
			err := explainNoCapacity(nodes, tc.needs)
			if len(tc.fit) > 0 {
				if err != nil {
					t.Errorf("explainNoCapacity = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, core.ErrNoCapacity) {
				t.Fatalf("error %v is not ErrNoCapacity", err)
			}
			for node, want := range tc.reasons {
				if !strings.Contains(err.Error(), "- "+node+": ") || !strings.Contains(err.Error(), want) {
					t.Errorf("error text lacks %q for %s:\n%s", want, node, err)
				}
			}
		})
	}
}

func TestNoCapacityErrorText(t *testing.T) {
	nodes := schedNodes()

	err := explainNoCapacity(nodes, core.JobNeeds{OS: "linux", GPUAPIs: []string{"cuda"}, Cores: 16, MemoryBytes: 4 * gib})
	want := `no node with the required capabilities is available: job needs os=linux, gpu apis=cuda, cores=16, memory=4.0 GiB
- fresh: has never connected, so its capabilities are unknown
- macbook: os is darwin, job needs linux; no GPU with APIs cuda (it has apple "M3 Pro" with 32.0 GiB VRAM and APIs [metal]); job needs 16 cores, but only 5 may be used here (default limit of half its threads, the user can raise it; the machine has 10 threads)
- server: has no GPU; job needs 16 cores, but only 3 may be used here (the rest is kept free for the system; the machine has 4 threads)
- workstation: job needs 16 cores, but only 8 may be used here (limit set by the user; the machine has 32 threads)`
	if err == nil || err.Error() != want {
		t.Errorf("got:\n%v\nwant:\n%s", err, want)
	}

	err = explainNoCapacity(nodes, core.JobNeeds{Node: "server", KVM: true})
	want = `no node with the required capabilities is available: job needs node=server, kvm
- server: KVM is not usable`
	if err == nil || err.Error() != want {
		t.Errorf("got:\n%v\nwant:\n%s", err, want)
	}

	err = explainNoCapacity(nodes, core.JobNeeds{Node: "gamer"})
	want = `no node with the required capabilities is available: job needs node=gamer
- gamer: there is no node with this name or ID (enrolled nodes: fresh, macbook, server, workstation)`
	if err == nil || err.Error() != want {
		t.Errorf("got:\n%v\nwant:\n%s", err, want)
	}

	err = explainNoCapacity(nil, core.JobNeeds{})
	if !errors.Is(err, core.ErrNoCapacity) || !strings.Contains(err.Error(), "no nodes are enrolled") {
		t.Errorf("no nodes: %v", err)
	}

	err = explainNoCapacity(nodes[3:], core.JobNeeds{Display: true, OS: "windows"})
	if err == nil || !strings.Contains(err.Error(), "job needs os=windows, display\n- workstation: os is linux, job needs windows") {
		t.Errorf("single node: %v", err)
	}
}

// schedService builds a Service with nodes registered directly, each with a
// connection that exists only as a job table: enough for placement.
func schedService(t *testing.T, nodes ...core.Node) *Service {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	s, err := New(cfg, newMemStore(), &recBus{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.bgStop() })
	for _, n := range nodes {
		ns := newNodeState(n, "")
		if n.Online {
			ns.conn = &conn{s: s, nodeID: n.ID}
		}
		s.nodes[n.ID] = ns
	}
	return s
}

func schedJob(id string, needs core.JobNeeds) *job {
	req := core.JobRequest{ProjectID: "p", SessionID: "s", Dir: "/w", Argv: []string{"x"}, Needs: needs}
	return &job{id: id, req: req, spec: proto.JobSpec{JobID: id, WorkspaceID: workspaceID(req)},
		reserveCores: needs.Cores, reserveMem: needs.MemoryBytes}
}

func TestSchedulerPick(t *testing.T) {
	node := func(name string, threads int, mut func(*core.Node)) core.Node {
		n := core.Node{ID: "id-" + name, Name: name, Online: true, Capabilities: proto.Capabilities{
			OS: "linux", Arch: "amd64", CPU: proto.CPU{Threads: threads + 2}, MemoryBytes: 40 * gib,
		}, Limits: proto.Limits{Cores: float64(threads), MemoryBytes: 32 * gib}}
		if mut != nil {
			mut(&n)
		}
		return n
	}
	ws := workspaceID(core.JobRequest{ProjectID: "p", SessionID: "s"})
	desktop := func(n *core.Node) { n.Capabilities.OS, n.Capabilities.Displays = "darwin", []string{"quartz"} }

	cases := []struct {
		name   string
		nodes  []core.Node
		synced string             // node that already has the workspace
		busy   map[string]float64 // cores already reserved per node
		needs  core.JobNeeds
		want   string // "" = nothing available now
	}{
		{name: "most free cores", nodes: []core.Node{node("a", 8, nil), node("b", 16, nil)}, want: "b"},
		{name: "free, not total", nodes: []core.Node{node("a", 8, nil), node("b", 16, nil)}, busy: map[string]float64{"b": 12}, want: "a"},
		{name: "live load lowers rank", nodes: []core.Node{
			node("a", 8, nil), node("b", 16, func(n *core.Node) { n.Load.JobCores = 14 })}, want: "a"},
		{name: "mains before battery", nodes: []core.Node{
			node("a", 8, nil), node("b", 16, func(n *core.Node) { n.Load.OnBattery = true })}, want: "a"},
		{name: "battery if nothing else", nodes: []core.Node{
			node("b", 16, func(n *core.Node) { n.Load.OnBattery = true })}, want: "b"},
		{name: "synced workspace before a little more capacity", nodes: []core.Node{node("a", 8, nil), node("b", 10, nil)}, synced: "a", want: "a"},
		{name: "much more capacity before synced workspace", nodes: []core.Node{node("a", 8, nil), node("b", 16, nil)}, synced: "a", want: "b"},
		{name: "a display its owner keeps", nodes: []core.Node{
			node("a", 8, func(n *core.Node) {
				n.Capabilities.Displays, n.Capabilities.Isolation = []string{"x11"}, "container"
				n.Capabilities.Owner = &proto.OwnerSettings{AllowDisplay: true}
			}), node("b", 16, func(n *core.Node) {
				n.Capabilities.Displays, n.Capabilities.Isolation = []string{"x11"}, "container"
				n.Capabilities.Owner = &proto.OwnerSettings{}
			})}, needs: core.JobNeeds{Display: true}, want: "a"},
		{name: "a display of its own before a faster machine's desktop", nodes: []core.Node{
			node("a", 8, func(n *core.Node) { n.Capabilities.VirtualDisplay = true }), node("b", 16, desktop)}, needs: core.JobNeeds{Display: true}, want: "a"},
		{name: "nobody's desktop while that machine is busy", nodes: []core.Node{
			node("a", 8, func(n *core.Node) { n.Capabilities.VirtualDisplay = true }), node("b", 16, desktop)}, busy: map[string]float64{"a": 8}, needs: core.JobNeeds{Display: true}, want: ""},
		{name: "the desktop when it is named", nodes: []core.Node{
			node("a", 8, func(n *core.Node) { n.Capabilities.VirtualDisplay = true }), node("b", 16, desktop)}, needs: core.JobNeeds{Display: true, OS: "darwin"}, want: "b"},
		{name: "the desktop when there is nothing else", nodes: []core.Node{node("b", 16, desktop)}, needs: core.JobNeeds{Display: true}, want: "b"},
		{name: "mains beats synced", nodes: []core.Node{
			node("a", 8, func(n *core.Node) { n.Load.OnBattery = true }), node("b", 16, nil)}, synced: "a", want: "b"},
		{name: "paused is skipped", nodes: []core.Node{
			node("a", 8, nil), node("b", 16, func(n *core.Node) { n.Limits.Paused = true })}, want: "a"},
		{name: "refuses jobs without containers", nodes: []core.Node{
			node("a", 8, nil), node("b", 16, func(n *core.Node) {
				n.Capabilities.Isolation = "none"
				n.Capabilities.Owner = &proto.OwnerSettings{RequireIsolation: true}
			})}, want: "a"},
		{name: "containers required and there", nodes: []core.Node{
			node("a", 8, nil), node("b", 16, func(n *core.Node) {
				n.Capabilities.Isolation = "container"
				n.Capabilities.Owner = &proto.OwnerSettings{RequireIsolation: true}
			})}, want: "b"},
		{name: "all paused", nodes: []core.Node{node("a", 8, func(n *core.Node) { n.Limits.Paused = true })}, want: ""},
		{name: "offline is skipped", nodes: []core.Node{
			node("a", 8, nil), node("b", 16, func(n *core.Node) { n.Online = false })}, want: "a"},
		{name: "full node is skipped", nodes: []core.Node{node("a", 8, nil), node("b", 16, nil)},
			busy: map[string]float64{"b": 10}, needs: core.JobNeeds{Cores: 8}, want: "a"},
		{name: "nothing free", nodes: []core.Node{node("a", 8, nil)}, busy: map[string]float64{"a": 4}, needs: core.JobNeeds{Cores: 6}, want: ""},
		{name: "exact fit", nodes: []core.Node{node("a", 8, nil)}, busy: map[string]float64{"a": 2}, needs: core.JobNeeds{Cores: 6}, want: "a"},
		{name: "pin wins over rank", nodes: []core.Node{node("a", 8, nil), node("b", 16, nil)}, needs: core.JobNeeds{Node: "a"}, want: "a"},
		{name: "capabilities filter", nodes: []core.Node{
			node("a", 8, func(n *core.Node) { n.Capabilities.KVM, n.Capabilities.KVMJobs = true, true }), node("b", 16, nil)}, needs: core.JobNeeds{KVM: true}, want: "a"},
		{name: "memory limit", nodes: []core.Node{
			node("a", 8, func(n *core.Node) { n.Limits.MemoryBytes = 4 * gib }), node("b", 4, nil)}, needs: core.JobNeeds{MemoryBytes: 8 * gib}, want: "b"},
		{name: "tie broken by name", nodes: []core.Node{node("b", 8, nil), node("a", 8, nil)}, want: "a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := schedService(t, tc.nodes...)
			if tc.synced != "" {
				s.nodes["id-"+tc.synced].synced = []string{ws}
			}
			for name, cores := range tc.busy {
				s.nodes["id-"+name].jobs["busy"] = schedJob("busy", core.JobNeeds{Cores: cores})
			}
			s.mu.Lock()
			ns, _ := s.pickLocked(schedJob("j", tc.needs))
			s.mu.Unlock()
			got := ""
			if ns != nil {
				got = ns.node.Name
			}
			if got != tc.want {
				t.Fatalf("picked %q, want %q", got, tc.want)
			}
		})
	}
}

// Jobs without a core request count as one core each, so a node takes as
// many of them as its limit has cores.
func TestSchedulerDefaultReservation(t *testing.T) {
	n := core.Node{ID: "id-a", Name: "a", Online: true, Capabilities: proto.Capabilities{
		OS: "linux", CPU: proto.CPU{Threads: 8}, MemoryBytes: 8 * gib}, Limits: proto.Limits{Cores: 2}}
	s := schedService(t, n)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, want := range []bool{true, true, false} {
		j := schedJob(core.NewID(), core.JobNeeds{})
		ns, _ := s.pickLocked(j)
		if (ns != nil) != want {
			t.Fatalf("job %d: placed=%v, want %v", i, ns != nil, want)
		}
		if ns != nil {
			ns.jobs[j.id] = j
		}
	}
}

func TestEffectiveLimits(t *testing.T) {
	n := core.Node{Capabilities: proto.Capabilities{CPU: proto.CPU{Threads: 12}, MemoryBytes: 32 * gib}}
	if c, m := effectiveLimits(n); c != 6 || m != 16*gib {
		t.Fatalf("defaults: %v cores, %v bytes", c, m)
	}
	n.Limits = proto.Limits{Cores: 2.5, MemoryBytes: gib}
	if c, m := effectiveLimits(n); c != 2.5 || m != gib {
		t.Fatalf("explicit: %v cores, %v bytes", c, m)
	}
}

func TestWorkspaceIDStable(t *testing.T) {
	a := workspaceID(core.JobRequest{ProjectID: "p", SessionID: "s", Dir: "/x", Argv: []string{"a"}})
	b := workspaceID(core.JobRequest{ProjectID: "p", SessionID: "s", Dir: "/y", Argv: []string{"b"}})
	c := workspaceID(core.JobRequest{ProjectID: "p", SessionID: "t"})
	d := workspaceID(core.JobRequest{ProjectID: "ps", SessionID: ""})
	e := workspaceID(core.JobRequest{ProjectID: "p", SessionID: "s"})
	if a != b || a != e {
		t.Fatal("workspace ID must depend on project and session only")
	}
	if a == c || a == d {
		t.Fatal("different sessions must not share a workspace")
	}
	if !strings.HasPrefix(a, "ws-") || strings.ContainsAny(a, "/\\. ") {
		t.Fatalf("workspace ID %q is not path-safe", a)
	}
}

// queueJob puts a job into the queue the way Run does, without running it.
func queueJob(s *Service, session string, age time.Duration, needs core.JobNeeds) *job {
	req := core.JobRequest{ProjectID: "p", SessionID: session, Dir: "/w", Argv: []string{"x"}, Needs: needs}
	s.jobSeq++
	j := &job{
		s: s, id: fmt.Sprintf("%s-%d", session, s.jobSeq), seq: s.jobSeq, req: req,
		spec:         proto.JobSpec{WorkspaceID: workspaceID(req)},
		reserveCores: needs.Cores, reserveMem: needs.MemoryBytes,
		rec:    core.Job{SessionID: session, State: core.JobQueued, CreatedAt: s.now().Add(-age)},
		placed: make(chan struct{}),
		done:   make(chan struct{}),
		q:      newMsgQueue(1024, 0),
	}
	j.id = strings.ReplaceAll(j.id, " ", "")
	j.log = newJobLog(s.cfg.JobLogsDir(), j.id, 1024, func(error) {})
	s.jobs[j.id] = j
	s.queue = append(s.queue, j)
	return j
}

func orderIDs(s *Service) string {
	var ids []string
	for _, j := range s.queueOrderLocked(s.now()) {
		ids = append(ids, j.id)
	}
	return strings.Join(ids, " ")
}

func TestQueueOrder(t *testing.T) {
	s := schedService(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	s.mu.Lock()
	defer s.mu.Unlock()

	// One session floods the queue, two others queue one job each a moment
	// later: same age class, so the sessions take turns.
	queueJob(s, "a", 5*time.Second, core.JobNeeds{}) // a-1
	queueJob(s, "a", 5*time.Second, core.JobNeeds{}) // a-2
	queueJob(s, "a", 5*time.Second, core.JobNeeds{}) // a-3
	queueJob(s, "b", 4*time.Second, core.JobNeeds{}) // b-4
	queueJob(s, "c", 3*time.Second, core.JobNeeds{}) // c-5
	if got, want := orderIDs(s), "a-1 b-4 c-5 a-2 a-3"; got != want {
		t.Fatalf("round-robin order %q, want %q", got, want)
	}
	// Within a round the session served longest ago goes first.
	s.served["a"], s.served["b"], s.served["c"] = 3, 1, 2
	if got, want := orderIDs(s), "b-4 c-5 a-1 a-2 a-3"; got != want {
		t.Fatalf("order by last service %q, want %q", got, want)
	}
	s.served = map[string]uint64{}

	// An older age class goes first as a whole, whatever its session did.
	queueJob(s, "a", 40*time.Second, core.JobNeeds{}) // a-6, class 2
	queueJob(s, "d", 20*time.Second, core.JobNeeds{}) // d-7, class 1
	if got, want := orderIDs(s), "a-6 d-7 a-1 b-4 c-5 a-2 a-3"; got != want {
		t.Fatalf("order with age classes %q, want %q", got, want)
	}
	// The classes are capped: jobs that have waited very long are equals
	// again, so the round-robin decides and not who came first.
	s.queue = nil
	queueJob(s, "a", 10*time.Minute, core.JobNeeds{}) // a-8
	queueJob(s, "a", 9*time.Minute, core.JobNeeds{})  // a-9
	queueJob(s, "b", 2*time.Minute, core.JobNeeds{})  // b-10
	if got, want := orderIDs(s), "a-8 b-10 a-9"; got != want {
		t.Fatalf("order among long waiting jobs %q, want %q", got, want)
	}
}

// One pass places jobs in fair order and records who was served.
func TestScheduleIsFairAcrossSessions(t *testing.T) {
	n := core.Node{ID: "id-a", Name: "a", Online: true, Capabilities: proto.Capabilities{
		OS: "linux", CPU: proto.CPU{Threads: 8}, MemoryBytes: 8 * gib}, Limits: proto.Limits{Cores: 2}}
	s := schedService(t, n)
	s.mu.Lock()
	defer s.mu.Unlock()
	a1 := queueJob(s, "a", 0, core.JobNeeds{})
	a2 := queueJob(s, "a", 0, core.JobNeeds{})
	a3 := queueJob(s, "a", 0, core.JobNeeds{})
	b1 := queueJob(s, "b", 0, core.JobNeeds{})
	// Two cores: two jobs. FIFO would give both to session a.
	placed := s.scheduleLocked()
	if len(placed) != 2 || placed[0] != a1 || placed[1] != b1 {
		t.Fatalf("placed %d jobs, want a's first and b's", len(placed))
	}
	// A slot frees up: a was served before b in that pass, but b has
	// nothing queued, so a's next job runs; then its last.
	s.finishLocked(a1, core.JobDone, proto.JobExit{})
	if placed := s.scheduleLocked(); len(placed) != 1 || placed[0] != a2 {
		t.Fatalf("second pass placed %v", placed)
	}
	// A new session arrives while a still has a job waiting: it goes first.
	c1 := queueJob(s, "c", 0, core.JobNeeds{})
	s.finishLocked(b1, core.JobDone, proto.JobExit{})
	if placed := s.scheduleLocked(); len(placed) != 1 || placed[0] != c1 {
		t.Fatalf("third pass did not prefer the session that was never served")
	}
	s.finishLocked(a2, core.JobDone, proto.JobExit{})
	if placed := s.scheduleLocked(); len(placed) != 1 || placed[0] != a3 {
		t.Fatalf("last pass placed %v", placed)
	}
}

func TestMaxJobs(t *testing.T) {
	for limit, want := range map[float64]int{0.25: 1, 0.5: 1, 1: 2, 1.2: 3, 4: 8, 16: 32} {
		if got := (&Service{Tunables: defaultTunables()}).maxJobs(limit); got != want {
			t.Errorf("maxJobs(%v) = %d, want %d", limit, got, want)
		}
	}
}

// Small fractional requests fit the reservation many times over; the job cap
// derived from the core limit bounds them.
func TestSchedulerJobCap(t *testing.T) {
	n := core.Node{ID: "id-a", Name: "a", Online: true, Capabilities: proto.Capabilities{
		OS: "linux", CPU: proto.CPU{Threads: 8}, MemoryBytes: 8 * gib}, Limits: proto.Limits{Cores: 2}}
	s := schedService(t, n)
	s.mu.Lock()
	defer s.mu.Unlock()
	var jobs []*job
	for i := 0; i < 6; i++ {
		jobs = append(jobs, queueJob(s, fmt.Sprint("s", i), 0, core.JobNeeds{Cores: 0.1}))
	}
	if placed := s.scheduleLocked(); len(placed) != 4 || len(s.queue) != 2 {
		t.Fatalf("placed %d of 6 jobs of 0.1 cores on a 2-core limit, want the cap of 4", len(placed))
	}
	s.finishLocked(jobs[0], core.JobDone, proto.JobExit{})
	if placed := s.scheduleLocked(); len(placed) != 1 {
		t.Fatalf("a freed slot was not refilled: %d placed", len(placed))
	}
}

// A machine that is short of memory or disk gets no new jobs, whoever uses it
// up, and none that reserves more than it has to spare.
func TestSchedulerLeavesRoom(t *testing.T) {
	node := func(l proto.Load) core.Node {
		return core.Node{ID: "id-a", Name: "a", Online: true, Load: l, Capabilities: proto.Capabilities{
			OS: "linux", CPU: proto.CPU{Threads: 16}, MemoryBytes: 32 * gib}, Limits: proto.Limits{Cores: 16, MemoryBytes: 32 * gib}}
	}
	for _, c := range []struct {
		name     string
		load     proto.Load
		needs    core.JobNeeds
		fits     bool
		reserved bool // worth keeping free until it fits
	}{
		{"not reported", proto.Load{MemoryUsedBytes: 31 * gib}, core.JobNeeds{}, true, true},
		{"room", proto.Load{MemoryAvailableBytes: 10 * gib}, core.JobNeeds{MemoryBytes: 6 * gib}, true, true},
		{"less than the job reserves", proto.Load{MemoryAvailableBytes: 10 * gib}, core.JobNeeds{MemoryBytes: 8 * gib}, false, false},
		{"used by jobs that will end", proto.Load{MemoryAvailableBytes: 10 * gib, JobMemoryBytes: 8 * gib}, core.JobNeeds{MemoryBytes: 8 * gib}, false, true},
		{"short of memory", proto.Load{MemoryAvailableBytes: 3 * gib}, core.JobNeeds{}, false, false},
		{"short of disk", proto.Load{MemoryAvailableBytes: 20 * gib, DiskLow: true}, core.JobNeeds{}, false, false},
	} {
		s := schedService(t, node(c.load))
		s.mu.Lock()
		j := schedJob("j", c.needs)
		ns, why := s.pickLocked(j)
		if (ns != nil) != c.fits || (!c.fits && !strings.Contains(why, "a short of memory or disk space")) {
			t.Errorf("%s: placed=%v, %q", c.name, ns != nil, why)
		}
		if got := s.reservableLocked(j, s.nodes["id-a"]); got != c.reserved {
			t.Errorf("%s: reservable=%v", c.name, got)
		}
		s.mu.Unlock()
	}
	// The whole machine is never granted.
	if why := mismatches(node(proto.Load{}), core.JobNeeds{Cores: 16}); len(why) != 1 || !strings.Contains(why[0], "only 15 may be used here (the rest is kept free for the system") {
		t.Errorf("mismatches: %q", why)
	}
}

// A helper that is about to restart as a newer version waits until its node
// is empty, so nothing new is placed there meanwhile.
func TestUpdatingNodeGetsNoJobs(t *testing.T) {
	n := &core.Node{ID: "id-a", Name: "a", Online: true,
		Capabilities: proto.Capabilities{OS: "linux", Arch: "amd64", CPU: proto.CPU{Threads: 16}, MemoryBytes: 32 * gib},
		Load:         proto.Load{Updating: true}}
	s := schedService(t, *n)
	s.mu.Lock()
	defer s.mu.Unlock()
	if ns, why := s.pickLocked(schedJob("j", core.JobNeeds{})); ns != nil || !strings.Contains(why, "a about to update its helper") {
		t.Fatalf("placed=%v, %q", ns != nil, why)
	}
	s.nodes["id-a"].node.Load.Updating = false
	if ns, why := s.pickLocked(schedJob("j", core.JobNeeds{})); ns == nil {
		t.Fatal(why)
	}
}

// TestJobDisplay: a headless machine that makes displays takes jobs that need
// one, without its owner's leave, but not those that want its real one.
func TestJobDisplay(t *testing.T) {
	headless := core.Node{ID: "a", Name: "a", Online: true, Capabilities: proto.Capabilities{OS: "linux", Isolation: "container", VirtualDisplay: true, Owner: &proto.OwnerSettings{}}}
	desk := headless
	desk.Capabilities.Displays = []string{"wayland"}
	for name, n := range map[string]core.Node{"headless": headless, "with a desktop": desk} {
		if why := mismatches(n, core.JobNeeds{Display: true}); len(why) != 0 {
			t.Errorf("%s: a display of its own: %q", name, why)
		}
		if why := mismatches(n, core.JobNeeds{Display: true, RealDisplay: true}); len(why) != 1 {
			t.Errorf("%s: its real display without the owner's word: %q", name, why)
		}
	}
	desk.Capabilities.Owner = &proto.OwnerSettings{AllowDisplay: true}
	if why := mismatches(desk, core.JobNeeds{RealDisplay: true}); len(why) != 0 {
		t.Errorf("allowed real display: %q", why)
	}
	headless.Capabilities.VirtualDisplay = false
	if why := mismatches(headless, core.JobNeeds{Display: true}); len(why) != 1 || !strings.Contains(why[0], "cannot make a display") {
		t.Errorf("a helper that makes none: %q", why)
	}
}
