package agentapi_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agentapi"
	"github.com/megakuul/galactus/internal/agentapi/agentapitest"
	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

type fixture struct {
	srv      *agentapi.Server
	nodes    *agentapitest.Nodes
	inbox    *agentapitest.Inbox
	projects *agentapitest.Projects
	bus      *agentapitest.Bus
	previews *agentapitest.Previews
	deploys  *agentapitest.Deployments
	dir      string
	sockDir  string
	artDir   string
}

func workstation() core.Node {
	return core.Node{
		ID: "n1", Name: "workstation", Online: true,
		Capabilities: proto.Capabilities{
			OS: "linux", Arch: "amd64", MemoryBytes: 64 << 30,
			CPU:      proto.CPU{Model: "AMD Ryzen 9 7950X 16-Core Processor", Cores: 16, Threads: 32, Flags: []string{"avx2", "avx512f"}},
			GPUs:     []proto.GPU{{Vendor: "amd", Model: "Radeon RX 7900 XTX", VRAMBytes: 24 << 30, APIs: map[string]string{"vulkan": "1.3"}}},
			Displays: []string{"wayland"},
		},
		Limits: proto.Limits{Cores: 16, MemoryBytes: 32 << 30},
		Load:   proto.Load{JobCores: 4, JobMemoryBytes: 8 << 30, MemoryUsedBytes: 20 << 30},
	}
}

func laptop() core.Node {
	return core.Node{
		ID: "n2", Name: "laptop", Online: false, LastSeen: time.Now().Add(-3 * time.Hour),
		Capabilities: proto.Capabilities{OS: "darwin", Arch: "arm64", MemoryBytes: 16 << 30, CPU: proto.CPU{Cores: 8, Threads: 8}},
	}
}

func staging() core.ClusterView { return agentapitest.NewCluster("staging") }

func prod() core.ClusterView { return agentapitest.NewCluster("prod") }

func newFixture(t *testing.T, nodes ...core.Node) *fixture {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "ga")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	f := &fixture{
		nodes:    agentapitest.NewNodes(nodes...),
		inbox:    agentapitest.NewInbox(),
		projects: agentapitest.NewProjects(core.Project{ID: "p1", Slug: "demo", Name: "Demo", GitHubRepo: "u/demo", DefaultBranch: "main", Delivery: core.DeliveryPullRequest}, core.Project{ID: "p2", Slug: "other", Name: "Other"}),
		bus:      &agentapitest.Bus{},
		previews: &agentapitest.Previews{Domain: "preview.example.com"},
		deploys:  agentapitest.NewDeployments(staging(), prod()),
		dir:      t.TempDir(),
		sockDir:  sockDir,
		artDir:   t.TempDir(),
	}
	f.projects.Bus = f.bus
	f.srv = agentapi.New(f.deps())
	t.Cleanup(func() { f.srv.Close() })
	return f
}

func (f *fixture) deps() agentapi.Deps {
	return agentapi.Deps{
		Nodes: f.nodes, Inbox: f.inbox, Projects: f.projects, Bus: f.bus,
		Deployments: f.deploys, Previews: f.previews,
		SocketDir: f.sockDir, ArtifactsDir: f.artDir,
	}
}

func (f *fixture) open(t *testing.T, id, project string) (string, func() error) {
	t.Helper()
	return f.openSession(t, core.Session{ID: id, ProjectID: project, Branch: "galactus/" + id, Agent: core.AgentClaude, State: core.SessionRunning})
}

func (f *fixture) openSession(t *testing.T, s core.Session) (string, func() error) {
	t.Helper()
	path, closeFn, err := f.srv.Open(context.Background(), s, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeFn() })
	return path, closeFn
}

// ---------------------------------------------------------------- a tiny client

type cl struct{ sock string }

func (c cl) http() *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", c.sock)
	}}}
}

func (c cl) do(t *testing.T, method, path string, body, out any) int {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, "http://x"+path, rd)
	resp, err := c.http().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode/100 == 2 {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode
}

type runStream struct {
	conn net.Conn
	br   *bufio.Reader
}

func (c cl) run(t *testing.T, req wire.RunRequest) *runStream {
	t.Helper()
	conn, err := net.Dial("unix", c.sock)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(req)
	hreq, _ := http.NewRequest("POST", "http://x"+wire.PathRun, bytes.NewReader(b))
	hreq.Header.Set("Connection", "Upgrade")
	hreq.Header.Set("Upgrade", wire.RunUpgrade)
	if err := hreq.Write(conn); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, hreq)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("run: %s %s", resp.Status, b)
	}
	return &runStream{conn: conn, br: br}
}

// collect reads frames until exit or error.
type result struct {
	stdout, stderr bytes.Buffer
	phases         []proto.JobPhase
	notices        []string
	job            wire.JobInfo
	exit           *proto.JobExit
	err            *wire.Error
}

func (s *runStream) next(t *testing.T) (byte, []byte) {
	t.Helper()
	typ, p, err := wire.ReadFrame(s.br)
	if err != nil {
		t.Fatalf("read frame: %v", err)
	}
	return typ, p
}

func (s *runStream) collect(t *testing.T) result {
	t.Helper()
	var r result
	for {
		typ, p := s.next(t)
		switch typ {
		case wire.FrameStdout:
			r.stdout.Write(p)
		case wire.FrameStderr:
			r.stderr.Write(p)
		case wire.FrameState:
			var st proto.JobStateUpdate
			json.Unmarshal(p, &st)
			r.phases = append(r.phases, st.Phase)
			if st.Notice {
				r.notices = append(r.notices, st.Detail)
			}
		case wire.FrameJob:
			json.Unmarshal(p, &r.job)
		case wire.FrameExit:
			r.exit = &proto.JobExit{}
			json.Unmarshal(p, r.exit)
			return r
		case wire.FrameError:
			r.err = &wire.Error{}
			json.Unmarshal(p, r.err)
			return r
		}
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// ---------------------------------------------------------------- tests

func TestOpenSocket(t *testing.T) {
	f := newFixture(t, workstation())
	path, closeFn := f.open(t, "s1", "p1")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v, want socket 0600", fi.Mode())
	}
	if _, _, err := f.srv.Open(context.Background(), core.Session{ID: "s1", ProjectID: "p1"}, f.dir); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("second Open: %v, want ErrConflict", err)
	}
	if err := closeFn(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket still there after close: %v", err)
	}
	if err := closeFn(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	// The session can be opened again after closing.
	f.open(t, "s1", "p1")
}

func TestSocketPathFitsLimit(t *testing.T) {
	f := newFixture(t)
	// Long enough that "<26-char id>.sock" does not fit but a short hash does.
	long := filepath.Join(f.sockDir, strings.Repeat("d", 80-len(f.sockDir)))
	deps := f.deps()
	deps.SocketDir = long
	srv := agentapi.New(deps)
	id := core.NewID()
	path, closeFn, err := srv.Open(context.Background(), core.Session{ID: id, ProjectID: "p1"}, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	if len(path) > 103 {
		t.Fatalf("socket path is %d bytes", len(path))
	}
	if code := (cl{path}).do(t, "GET", wire.PathNodes, nil, nil); code != 200 {
		t.Fatalf("nodes: %d", code)
	}

	tooLong := filepath.Join(f.sockDir, strings.Repeat("d", 100))
	deps.SocketDir = tooLong
	if _, _, err := agentapi.New(deps).Open(context.Background(), core.Session{ID: id, ProjectID: "p1"}, f.dir); err == nil {
		t.Fatal("expected an error for a socket dir that is too long")
	}
}

func TestNodesView(t *testing.T) {
	f := newFixture(t, workstation(), laptop())
	path, _ := f.open(t, "s1", "p1")
	var nodes []wire.NodeView
	if code := (cl{path}).do(t, "GET", wire.PathNodes, nil, &nodes); code != 200 {
		t.Fatal(code)
	}
	if len(nodes) != 2 {
		t.Fatalf("%d nodes", len(nodes))
	}
	ws := nodes[0]
	if ws.Free.Cores != 12 || ws.Free.MemoryBytes != 24<<30 {
		t.Fatalf("workstation free = %+v, want 12 cores 24G", ws.Free)
	}
	lp := nodes[1]
	if lp.EffectiveLimits.Cores != 4 || lp.EffectiveLimits.MemoryBytes != 8<<30 || lp.Free.Cores != 0 {
		t.Fatalf("laptop limits %+v free %+v: want defaults half/half and nothing free while offline", lp.EffectiveLimits, lp.Free)
	}
}

func TestRunStreamsAndExits(t *testing.T) {
	f := newFixture(t, workstation())
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseSyncing, "")
		j.Phase(proto.PhaseRunning, "")
		j.Stdout("out1\n")
		j.Stderr("err1\n")
		j.Stdout("out2\n")
		j.ExitWith(proto.JobExit{ExitCode: 3, WallSeconds: 1.5})
	}
	path, _ := f.open(t, "s1", "p1")
	s := (cl{path}).run(t, wire.RunRequest{Argv: []string{"make", "test"}, Cwd: filepath.Join(f.dir, "sub"), Subdir: "pkg"})
	r := s.collect(t)
	if r.exit == nil || r.exit.ExitCode != 3 {
		t.Fatalf("exit %+v err %+v", r.exit, r.err)
	}
	if r.stdout.String() != "out1\nout2\n" || r.stderr.String() != "err1\n" {
		t.Fatalf("stdout %q stderr %q", r.stdout.String(), r.stderr.String())
	}
	if r.job.NodeName != "workstation" || r.job.ID == "" {
		t.Fatalf("job frame %+v", r.job)
	}
	req := f.nodes.Reqs()[0]
	if req.SessionID != "s1" || req.ProjectID != "p1" || req.Dir != f.dir || req.Subdir != "sub/pkg" {
		t.Fatalf("job request %+v", req)
	}

	var jobs []wire.JobInfo
	(cl{path}).do(t, "GET", wire.PathJobs, nil, &jobs)
	if len(jobs) != 1 || jobs[0].State != core.JobDone || jobs[0].Exit.ExitCode != 3 {
		t.Fatalf("jobs %+v", jobs)
	}
}

// A job limited to one system is told of a faster free machine, once, and a
// job on a platform the toolchain is not declared for is told that.
func TestRunNamesFasterMachine(t *testing.T) {
	ws := workstation()
	ws.Capabilities.CPU.Speed, ws.Capabilities.CPU.SpeedAll = 1, 9
	mini := core.Node{ID: "n3", Name: "mini", Online: true,
		Capabilities: proto.Capabilities{OS: "darwin", Arch: "arm64", MemoryBytes: 16 << 30, CPU: proto.CPU{Model: "Apple M4", Threads: 10, Speed: 2.2, SpeedAll: 12}},
		Limits:       proto.Limits{Cores: 10, MemoryBytes: 16 << 30}}
	f := newFixture(t, ws, mini)
	f.nodes.Script = func(j *agentapitest.Job) { j.ExitWith(proto.JobExit{}) }
	path, _ := f.open(t, "s1", "p1")
	run := func(req wire.RunRequest) string {
		t.Helper()
		req.Argv, req.Cwd = []string{"make"}, f.dir
		r := (cl{path}).run(t, req).collect(t)
		if r.exit == nil {
			t.Fatalf("err %+v", r.err)
		}
		return strings.Join(r.notices, "\n")
	}
	linux := core.JobNeeds{OS: "linux"}
	if got := run(wire.RunRequest{Needs: linux, NoHints: true}); got != "" {
		t.Fatalf("hint although none was wanted: %q", got)
	}
	if got := run(wire.RunRequest{}); got != "" {
		t.Fatalf("hint for a job without limits: %q", got)
	}
	if got := run(wire.RunRequest{Needs: linux}); !strings.Contains(got, "mini (darwin/arm64, Apple M4) is free") {
		t.Fatalf("no hint: %q", got)
	}
	if got := run(wire.RunRequest{Needs: linux}); got != "" {
		t.Fatalf("hint repeated: %q", got)
	}
	got := run(wire.RunRequest{Needs: core.JobNeeds{Node: "mini"}, Unprepared: []string{"darwin/arm64"}})
	if !strings.Contains(got, "mini is darwin/arm64, which the project's toolchain is not declared for") {
		t.Fatalf("notice about the platform: %q", got)
	}
}

func TestRunRejectsDirOutsideTree(t *testing.T) {
	f := newFixture(t, workstation())
	path, _ := f.open(t, "s1", "p1")
	for _, req := range []wire.RunRequest{
		{Argv: []string{"ls"}, Cwd: f.dir, Subdir: "../.."},
		{Argv: []string{"ls"}, Cwd: f.dir, Subdir: "/etc"},
		{Argv: []string{"ls"}, Cwd: "/elsewhere", GitRel: "../x"},
		{Argv: nil, Cwd: f.dir},
	} {
		if code := (cl{path}).do(t, "POST", wire.PathRun, req, nil); code != http.StatusBadRequest {
			t.Errorf("%+v: status %d, want 400", req, code)
		}
	}
	// A sandbox mounting the tree elsewhere falls back to the git-relative path.
	f.nodes.Script = func(j *agentapitest.Job) {}
	(cl{path}).run(t, wire.RunRequest{Argv: []string{"ls"}, Cwd: "/work/a/b", GitRel: "a/b"}).collect(t)
	if got := f.nodes.Reqs()[len(f.nodes.Reqs())-1].Subdir; got != "a/b" {
		t.Fatalf("subdir %q, want a/b", got)
	}
}

func TestRunStdin(t *testing.T) {
	f := newFixture(t, workstation())
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Stdout(strings.ToUpper(string(j.ReadAllStdin())))
	}
	path, _ := f.open(t, "s1", "p1")
	s := (cl{path}).run(t, wire.RunRequest{Argv: []string{"cat"}, Cwd: f.dir})
	typ, _ := s.next(t)
	if typ != wire.FrameJob {
		t.Fatalf("first frame %c, want job", typ)
	}
	wire.WriteFrame(s.conn, wire.FrameStdin, []byte("hello "))
	wire.WriteFrame(s.conn, wire.FrameStdin, []byte("world"))
	wire.WriteFrame(s.conn, wire.FrameStdinEOF, nil)
	r := s.collect(t)
	if r.stdout.String() != "HELLO WORLD" {
		t.Fatalf("stdout %q", r.stdout.String())
	}
}

func TestRunDisconnectCancels(t *testing.T) {
	f := newFixture(t, workstation())
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		<-j.Canceled()
		j.Exit(130)
	}
	path, _ := f.open(t, "s1", "p1")
	s := (cl{path}).run(t, wire.RunRequest{Argv: []string{"sleep", "100"}, Cwd: f.dir})
	s.next(t) // job
	s.next(t) // running
	s.conn.Close()
	waitFor(t, "cancel", func() bool { return f.nodes.AllJobs()[0].IsCanceled() })
	<-f.nodes.AllJobs()[0].Done()
	var jobs []wire.JobInfo
	waitFor(t, "canceled state", func() bool {
		(cl{path}).do(t, "GET", wire.PathJobs, nil, &jobs)
		return jobs[0].State == core.JobCanceled
	})
}

// When galactusd goes down, neither the end of the agent nor the signal its
// command gets on the way cancels a running job. Closing the session does,
// also for a job that no stream belongs to any more.
func TestStoppingKeepsJobs(t *testing.T) {
	f := newFixture(t, workstation())
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		<-j.Canceled()
		j.Exit(130)
	}
	path, closeFn := f.open(t, "s1", "p1")
	s := (cl{path}).run(t, wire.RunRequest{Argv: []string{"sleep", "100"}, Cwd: f.dir})
	s.next(t) // job
	s.next(t) // running
	f.srv.Stopping()
	wire.WriteFrame(s.conn, wire.FrameCancel, nil)
	s.conn.Close()
	if err := closeFn(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	j := f.nodes.AllJobs()[0]
	if j.IsCanceled() {
		t.Fatal("the job was canceled")
	}

	next := agentapi.New(f.deps()) // the next galactusd
	defer next.Close()
	f.bus.Publish(core.TopicSessionState, core.Session{ID: "s2", ProjectID: "p1", State: core.SessionClosed})
	f.bus.Publish(core.TopicSessionState, core.Session{ID: "s1", ProjectID: "p1", State: core.SessionIdle})
	time.Sleep(50 * time.Millisecond)
	if j.IsCanceled() {
		t.Fatal("canceled although its session is open")
	}
	f.bus.Publish(core.TopicSessionState, core.Session{ID: "s1", ProjectID: "p1", State: core.SessionClosed})
	waitFor(t, "cancel", j.IsCanceled)
}

func TestRunCancelFrame(t *testing.T) {
	f := newFixture(t, workstation())
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		<-j.Canceled()
		j.Stderr("terminated\n")
		j.Exit(143)
	}
	path, _ := f.open(t, "s1", "p1")
	s := (cl{path}).run(t, wire.RunRequest{Argv: []string{"sleep", "100"}, Cwd: f.dir})
	s.next(t)
	s.next(t)
	wire.WriteFrame(s.conn, wire.FrameCancel, nil)
	r := s.collect(t)
	if r.exit == nil || r.stderr.String() != "terminated\n" {
		t.Fatalf("after cancel: exit %+v stderr %q", r.exit, r.stderr.String())
	}
}

func TestCancelWhileQueued(t *testing.T) {
	f := newFixture(t, workstation())
	f.nodes.Block = make(chan struct{})
	path, _ := f.open(t, "s1", "p1")
	s := (cl{path}).run(t, wire.RunRequest{Argv: []string{"true"}, Cwd: f.dir})
	typ, p := s.next(t)
	var st proto.JobStateUpdate
	json.Unmarshal(p, &st)
	if typ != wire.FrameState || st.Phase != wire.PhaseQueued {
		t.Fatalf("frame %c %s, want queued state", typ, p)
	}
	wire.WriteFrame(s.conn, wire.FrameCancel, nil)
	r := s.collect(t)
	if r.err == nil || len(f.nodes.Placed()) != 0 || f.nodes.AllJobs()[0].Job().State != core.JobCanceled {
		t.Fatalf("want an error frame and no job, got %+v, %d jobs", r, len(f.nodes.AllJobs()))
	}
}

func TestDetachSurvivesDisconnectAndClose(t *testing.T) {
	f := newFixture(t, workstation())
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		for i := 0; ; i++ {
			select {
			case <-j.Canceled():
				j.Exit(143)
				return
			case <-time.After(time.Millisecond):
			}
			if i < 5 {
				j.Stdout(fmt.Sprintf("line %d\n", i))
			}
		}
	}
	path, closeFn := f.open(t, "s1", "p1")
	c := cl{path}
	s := c.run(t, wire.RunRequest{Argv: []string{"serve"}, Cwd: f.dir, Detach: true})
	s.next(t)
	s.next(t)
	s.conn.Close()

	job := f.nodes.AllJobs()[0]
	waitFor(t, "output in logs", func() bool {
		resp, err := c.http().Get("http://x" + strings.Replace(wire.PathJobLogs, "{id}", job.Job().ID, 1))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out bytes.Buffer
		for {
			typ, p, err := wire.ReadFrame(resp.Body)
			if err != nil {
				break
			}
			if typ == wire.FrameStdout {
				out.Write(p)
			}
		}
		return strings.Contains(out.String(), "line 4\n")
	})
	if job.IsCanceled() {
		t.Fatal("detached job was canceled on disconnect")
	}

	// A second, attached job is canceled by Close; the detached one is not.
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		<-j.Canceled()
		j.Exit(143)
	}
	s2 := c.run(t, wire.RunRequest{Argv: []string{"sleep", "1000"}, Cwd: f.dir})
	s2.next(t)
	s2.next(t)
	attached := f.nodes.AllJobs()[1]
	closeFn()
	waitFor(t, "attached job canceled", attached.IsCanceled)
	time.Sleep(20 * time.Millisecond)
	if job.IsCanceled() {
		t.Fatal("detached job was canceled on session close")
	}
	job.Cancel()
	<-job.Done()
}

func TestNoCapacityExplains(t *testing.T) {
	ws := workstation()
	f := newFixture(t, ws, laptop())
	f.nodes.RunErr = fmt.Errorf("%w: no node has kvm", core.ErrNoCapacity)
	path, _ := f.open(t, "s1", "p1")
	r := (cl{path}).run(t, wire.RunRequest{Argv: []string{"x"}, Cwd: f.dir, Needs: core.JobNeeds{OS: "linux", KVM: true, GPUAPIs: []string{"cuda"}, GPU: true}}).collect(t)
	if r.err == nil || r.err.Code != wire.CodeNoCapacity {
		t.Fatalf("want no_capacity, got %+v", r)
	}
	got := fmt.Sprint(r.err.Excluded)
	for _, want := range []string{"workstation", "no kvm", "cuda", "laptop", "offline, last seen 3h ago", "os is darwin, need linux"} {
		if !strings.Contains(got, want) {
			t.Errorf("explanation %s lacks %q", got, want)
		}
	}
	if !strings.Contains(r.err.Message, "no node has kvm") {
		t.Errorf("scheduler message lost: %q", r.err.Message)
	}

	// An unknown --on machine is explained too.
	f.nodes.RunErr = core.ErrNotFound
	r = (cl{path}).run(t, wire.RunRequest{Argv: []string{"x"}, Cwd: f.dir, Needs: core.JobNeeds{Node: "nope"}}).collect(t)
	if r.err == nil || r.err.Code != wire.CodeNoCapacity || !strings.Contains(fmt.Sprint(r.err.Excluded), "known: workstation, laptop") {
		t.Fatalf("unknown node: %+v", r.err)
	}
}

// After a handoff the successor can read the answers to the questions its
// predecessors asked, and nobody else can.
func TestQuestionsFollowHandoff(t *testing.T) {
	f := newFixture(t, workstation())
	known := map[string]core.Session{"s1": {ID: "s1", ProjectID: "p1"}, "s2": {ID: "s2", ProjectID: "p1", HandoffFrom: "s1"}}
	deps := f.deps()
	deps.Session = func(_ context.Context, id string) (core.Session, error) {
		if s, ok := known[id]; ok {
			return s, nil
		}
		return core.Session{}, core.ErrNotFound
	}
	f.srv.Close()
	f.srv = agentapi.New(deps)
	path1, _ := f.openSession(t, core.Session{ID: "s1", ProjectID: "p1", Agent: core.AgentClaude})
	path3, _ := f.openSession(t, core.Session{ID: "s3", ProjectID: "p1", Agent: core.AgentCodex, HandoffFrom: "s2"})
	pathX, _ := f.openSession(t, core.Session{ID: "sx", ProjectID: "p1", Agent: core.AgentCodex, HandoffFrom: "deleted"})
	var q core.Question
	cl{path1}.do(t, "POST", wire.PathQuestions, wire.AskRequest{Text: "Which?"}, &q)
	var open []core.Question
	cl{path3}.do(t, "GET", wire.PathQuestions, nil, &open)
	if len(open) != 1 || open[0].ID != q.ID {
		t.Errorf("the successor's open questions: %+v", open)
	}
	f.inbox.Answer(context.Background(), q.ID, "That one")
	var got core.Question
	if code := (cl{path3}).do(t, "GET", "/v1/questions/"+q.ID, nil, &got); code != 200 || got.Answer != "That one" {
		t.Errorf("the successor reads the answer: %d %+v", code, got)
	}
	if code := (cl{pathX}).do(t, "GET", "/v1/questions/"+q.ID, nil, nil); code != 404 {
		t.Errorf("another session reads the answer: %d", code)
	}
}

func TestQuestionsAndScoping(t *testing.T) {
	f := newFixture(t, workstation())
	pathA, _ := f.open(t, "sA", "p1")
	pathB, _ := f.open(t, "sB", "p1")
	a, b := cl{pathA}, cl{pathB}

	var q core.Question
	if code := a.do(t, "POST", wire.PathQuestions, wire.AskRequest{Text: "Postgres or SQLite?", Options: []string{"Postgres", "SQLite"}}, &q); code != 200 {
		t.Fatal(code)
	}
	if q.SessionID != "sA" || q.ProjectID != "p1" || q.ID == "" {
		t.Fatalf("question %+v", q)
	}
	var open []core.Question
	a.do(t, "GET", wire.PathQuestions, nil, &open)
	if len(open) != 1 {
		t.Fatalf("A sees %d open questions", len(open))
	}
	b.do(t, "GET", wire.PathQuestions, nil, &open)
	if len(open) != 0 {
		t.Fatalf("B sees A's question")
	}
	if code := b.do(t, "GET", "/v1/questions/"+q.ID, nil, nil); code != 404 {
		t.Fatalf("B reading A's question: %d", code)
	}

	// Waiting with a timeout returns the open question.
	var got core.Question
	a.do(t, "GET", "/v1/questions/"+q.ID+"?wait=1&timeout=50ms", nil, &got)
	if got.Answered {
		t.Fatal("answered?")
	}
	// Waiting blocks until the answer arrives.
	go func() {
		time.Sleep(50 * time.Millisecond)
		f.inbox.Answer(context.Background(), q.ID, "SQLite")
	}()
	a.do(t, "GET", "/v1/questions/"+q.ID+"?wait=1", nil, &got)
	if !got.Answered || got.Answer != "SQLite" {
		t.Fatalf("after wait: %+v", got)
	}

	// Jobs, logs and cancel are scoped as well.
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		<-j.Canceled()
		j.Exit(1)
	}
	s := a.run(t, wire.RunRequest{Argv: []string{"serve"}, Cwd: f.dir, Detach: true})
	s.next(t)
	jobID := f.nodes.AllJobs()[0].Job().ID
	var jobs []wire.JobInfo
	b.do(t, "GET", wire.PathJobs, nil, &jobs)
	if len(jobs) != 0 {
		t.Fatalf("B sees A's jobs: %+v", jobs)
	}
	if code := b.do(t, "POST", "/v1/jobs/"+jobID+"/cancel", nil, nil); code != 404 {
		t.Fatalf("B canceling A's job: %d", code)
	}
	if code := b.do(t, "GET", "/v1/jobs/"+jobID+"/logs", nil, nil); code != 404 {
		t.Fatalf("B reading A's logs: %d", code)
	}
	if code := b.do(t, "POST", wire.PathPreviews, wire.PreviewRequest{Port: 80, Job: jobID}, nil); code != 404 {
		t.Fatalf("B previewing A's job: %d", code)
	}
	if f.nodes.AllJobs()[0].IsCanceled() {
		t.Fatal("job canceled by another session")
	}
	if code := a.do(t, "POST", "/v1/jobs/"+jobID+"/cancel", nil, nil); code != 200 {
		t.Fatalf("A canceling its job: %d", code)
	}
	waitFor(t, "cancel", f.nodes.AllJobs()[0].IsCanceled)
	s.conn.Close()
}

func TestLogsFollow(t *testing.T) {
	f := newFixture(t, workstation())
	release := make(chan struct{})
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		j.Stdout("a\n")
		<-release
		j.Stderr("b\n")
		j.Exit(4)
	}
	path, _ := f.open(t, "s1", "p1")
	c := cl{path}
	s := c.run(t, wire.RunRequest{Argv: []string{"x"}, Cwd: f.dir, Detach: true})
	s.next(t)
	s.next(t)
	s.conn.Close()
	id := f.nodes.AllJobs()[0].Job().ID
	resp, err := c.http().Get("http://x/v1/jobs/" + url.PathEscape(id) + "/logs?follow=1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var seq []string
	for {
		typ, p, err := wire.ReadFrame(resp.Body)
		if err != nil {
			t.Fatalf("logs ended without exit: %v (%v)", err, seq)
		}
		seq = append(seq, string(typ)+":"+string(p))
		if typ == wire.FrameStdout {
			close(release)
		}
		if typ == wire.FrameExit {
			break
		}
	}
	if len(seq) != 3 || seq[0] != "o:a\n" || seq[1] != "e:b\n" || !strings.Contains(seq[2], `"exit_code":4`) {
		t.Fatalf("logs %q", seq)
	}
}

// A job killed at its memory limit is run again with more memory, as long as a
// machine may give it more.
func TestRunAgainWithMoreMemory(t *testing.T) {
	small := workstation()
	small.ID, small.Name, small.Limits.MemoryBytes = "n3", "small", 4<<30
	off := workstation()
	off.ID, off.Name, off.Online, off.Limits.MemoryBytes = "n4", "off", false, 60<<30
	f := newFixture(t, small, workstation(), off)
	var needs atomic.Uint64 // what the command needs to finish
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		reqs := f.nodes.Reqs()
		limit := reqs[len(reqs)-1].Needs.MemoryBytes
		if limit == 0 {
			limit = 3 << 30
		}
		if limit < needs.Load() {
			j.ExitWith(proto.JobExit{ExitCode: 137, Reason: core.JobReasonOOM, PeakMemoryBytes: limit})
			return
		}
		j.Exit(0)
	}
	path, _ := f.open(t, "s1", "p1")
	asked := func(from int) (out []uint64) {
		for _, r := range f.nodes.Reqs()[from:] {
			out = append(out, r.Needs.MemoryBytes>>30)
		}
		return out
	}
	for _, c := range []struct {
		name  string
		needs uint64
		req   wire.RunRequest
		asked []uint64
		ok    bool
	}{
		{"twice as much is enough", 5 << 30, wire.RunRequest{}, []uint64{0, 6}, true},
		{"the third run is the last", 40 << 30, wire.RunRequest{}, []uint64{0, 6, 12}, false},
		{"not more than the largest machine online gives", 31 << 30, wire.RunRequest{Needs: core.JobNeeds{MemoryBytes: 20 << 30}}, []uint64{20, 32}, true},
		{"nobody has more", 40 << 30, wire.RunRequest{Needs: core.JobNeeds{MemoryBytes: 30 << 30}}, []uint64{30}, false},
		{"pinned to a small machine", 40 << 30, wire.RunRequest{Needs: core.JobNeeds{Node: "small"}}, []uint64{0, 4}, false},
		{"asked to run once", 5 << 30, wire.RunRequest{NoRerun: true}, []uint64{0}, false},
	} {
		before := len(f.nodes.Reqs())
		needs.Store(c.needs)
		c.req.Argv, c.req.Cwd = []string{"make"}, f.dir
		r := (cl{path}).run(t, c.req).collect(t)
		if got := asked(before); !slices.Equal(got, c.asked) {
			t.Errorf("%s: memory asked for per run %v GiB, want %v", c.name, got, c.asked)
		}
		if r.exit == nil || (r.exit.Reason == "") != c.ok {
			t.Errorf("%s: exit %+v err %+v", c.name, r.exit, r.err)
		}
	}
}

// A job ended because its machine ran short of memory runs again and reserves
// what it held and half more, up to what a machine may give.
func TestRunAgainAfterLowMemory(t *testing.T) {
	f := newFixture(t, workstation())
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		if len(f.nodes.Reqs()) == 1 {
			j.ExitWith(proto.JobExit{ExitCode: 137, Reason: core.JobReasonLowMemory, PeakMemoryBytes: 4 << 30})
			return
		}
		j.Exit(0)
	}
	path, _ := f.open(t, "s1", "p1")
	r := (cl{path}).run(t, wire.RunRequest{Argv: []string{"make"}, Cwd: f.dir}).collect(t)
	reqs := f.nodes.Reqs()
	if len(reqs) != 2 || reqs[1].Needs.MemoryBytes != 6<<30 || r.exit == nil || r.exit.Reason != "" {
		t.Fatalf("requests %+v, exit %+v", reqs, r.exit)
	}
}

// The second run goes to the machine that was asked for, also when it got
// another name meanwhile.
func TestRunAgainOnARenamedNode(t *testing.T) {
	f := newFixture(t, workstation())
	node := workstation()
	var runs atomic.Int32
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		if runs.Add(1) == 1 {
			if err := f.nodes.Rename(context.Background(), node.ID, "renamed"); err != nil {
				t.Error(err)
			}
			j.ExitWith(proto.JobExit{ExitCode: -1, Reason: core.JobReasonNodeLost, Error: "gone"})
			return
		}
		j.Exit(0)
	}
	path, _ := f.open(t, "s1", "p1")
	r := (cl{path}).run(t, wire.RunRequest{Argv: []string{"make"}, Cwd: f.dir, Needs: core.JobNeeds{Node: node.Name}}).collect(t)
	if r.exit == nil || r.exit.ExitCode != 0 || r.exit.Reason != "" {
		t.Fatalf("exit %+v err %+v, want the second run's", r.exit, r.err)
	}
	if reqs := f.nodes.Reqs(); len(reqs) != 2 || reqs[1].Needs.Node != node.ID {
		t.Fatalf("requests %+v, want the second one pinned to %s", reqs, node.ID)
	}
}

// A job whose machine is lost for good is run again from the start as a new
// job; one that must not happen twice, or that read input, is not.
func TestRunAgainAfterNodeLost(t *testing.T) {
	lost := proto.JobExit{ExitCode: -1, Reason: core.JobReasonNodeLost, Error: "connection lost and did not reconnect within 1m0s"}
	f := newFixture(t, workstation())
	var runs atomic.Int32
	var always atomic.Bool
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		if runs.Add(1) == 1 || always.Load() {
			j.Stdout("half\n")
			j.ExitWith(lost)
			return
		}
		j.Stdout("whole\n")
		j.Exit(0)
	}
	path, _ := f.open(t, "s1", "p1")
	r := (cl{path}).run(t, wire.RunRequest{Argv: []string{"make"}, Cwd: f.dir}).collect(t)
	if r.exit == nil || r.exit.ExitCode != 0 || r.exit.Reason != "" {
		t.Fatalf("exit %+v err %+v, want the second run's", r.exit, r.err)
	}
	if got := r.stdout.String(); got != "half\nwhole\n" {
		t.Fatalf("stdout %q", got)
	}
	if n := len(f.nodes.Reqs()); n != 2 {
		t.Fatalf("%d placements, want 2", n)
	}

	// Every run loses its machine: it ends after the allowed attempts.
	always.Store(true)
	r = (cl{path}).run(t, wire.RunRequest{Argv: []string{"make"}, Cwd: f.dir}).collect(t)
	if r.exit == nil || r.exit.Reason != core.JobReasonNodeLost {
		t.Fatalf("exit %+v err %+v, want node_lost", r.exit, r.err)
	}
	if n := len(f.nodes.Reqs()); n != 5 {
		t.Fatalf("%d placements, want 2 + 3", n)
	}

	// Asked to run once.
	r = (cl{path}).run(t, wire.RunRequest{Argv: []string{"./deploy"}, Cwd: f.dir, NoRerun: true}).collect(t)
	if r.exit == nil || r.exit.Reason != core.JobReasonNodeLost || len(f.nodes.Reqs()) != 6 {
		t.Fatalf("exit %+v after %d placements, want node_lost after 6", r.exit, len(f.nodes.Reqs()))
	}

	// Input cannot be given a second time.
	f.nodes.Script = func(j *agentapitest.Job) {
		j.ReadAllStdin()
		j.ExitWith(lost)
	}
	s := (cl{path}).run(t, wire.RunRequest{Argv: []string{"cat"}, Cwd: f.dir})
	if typ, _ := s.next(t); typ != wire.FrameJob {
		t.Fatalf("first frame %c, want job", typ)
	}
	wire.WriteFrame(s.conn, wire.FrameStdin, []byte("once"))
	wire.WriteFrame(s.conn, wire.FrameStdinEOF, nil)
	r = s.collect(t)
	if r.exit == nil || r.exit.Reason != core.JobReasonNodeLost || len(f.nodes.Reqs()) != 7 {
		t.Fatalf("exit %+v after %d placements, want node_lost after 7", r.exit, len(f.nodes.Reqs()))
	}
}
