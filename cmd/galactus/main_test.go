package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agentapi"
	"github.com/megakuul/galactus/internal/agentapi/agentapitest"
	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// TestMain doubles as the real binary for subprocess tests, so they exercise
// actual signals and pipes.
func TestMain(m *testing.M) {
	if os.Getenv("GALACTUS_TEST_AS_CLI") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type harness struct {
	srv      *agentapi.Server
	nodes    *agentapitest.Nodes
	inbox    *agentapitest.Inbox
	projects *agentapitest.Projects
	previews *agentapitest.Previews
	deploys  *agentapitest.Deployments
	bus      *agentapitest.Bus
	sock     string
	dir      string
	// head and dirty are what the fake git reports for the working tree.
	head  string
	dirty string
}

func workstation() core.Node {
	return core.Node{
		ID: "n1", Name: "workstation", Online: true,
		Capabilities: proto.Capabilities{
			OS: "linux", Arch: "amd64", MemoryBytes: 64 << 30, Isolation: "container", Nix: "2.24", KVM: true, KVMJobs: true,
			CPU:      proto.CPU{Model: "AMD Ryzen 9 7950X 16-Core Processor", Cores: 16, Threads: 32, Speed: 1.74, SpeedAll: 24.6, Flags: []string{"sse4_2", "avx2", "avx512f"}},
			GPUs:     []proto.GPU{{Vendor: "nvidia", Model: "NVIDIA GeForce RTX 4090", VRAMBytes: 24 << 30, APIs: map[string]string{"vulkan": "1.3", "cuda": "12.4"}}},
			Displays: []string{"wayland"},
		},
		Limits: proto.Limits{Cores: 16, MemoryBytes: 32 << 30},
		Load:   proto.Load{CPUPercent: 7, JobCores: 4, JobMemoryBytes: 8 << 30, RunningJobs: 1},
	}
}

func laptop() core.Node {
	return core.Node{
		ID: "n2", Name: "laptop", Online: false, LastSeen: time.Now().Add(-3 * time.Hour),
		Capabilities: proto.Capabilities{OS: "darwin", Arch: "arm64", MemoryBytes: 16 << 30, CPU: proto.CPU{Model: "Apple M2", Cores: 8, Threads: 8, Flags: []string{"neon"}}, HasBattery: true},
	}
}

func winvm() core.Node {
	return core.Node{ID: "n3", Name: "winvm", Online: true, Capabilities: proto.Capabilities{OS: "windows", Arch: "amd64", MemoryBytes: 8 << 30, CPU: proto.CPU{Cores: 4, Threads: 4}}}
}

func newHarness(t *testing.T, nodes ...core.Node) *harness {
	t.Helper()
	return newHarnessWith(t, nil, nodes...)
}

// newHarnessWith lets a test change the dependencies before the server is
// built.
func newHarnessWith(t *testing.T, tweak func(h *harness, d *agentapi.Deps), nodes ...core.Node) *harness {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "gc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	h := &harness{
		nodes:    agentapitest.NewNodes(nodes...),
		inbox:    agentapitest.NewInbox(),
		projects: agentapitest.NewProjects(core.Project{ID: "p1", Slug: "demo", Name: "Demo", GitHubRepo: "u/demo", DefaultBranch: "main", Delivery: core.DeliveryPullRequest}),
		previews: &agentapitest.Previews{Domain: "preview.example.com"},
		deploys:  agentapitest.NewDeployments(agentapitest.NewCluster("staging"), agentapitest.NewCluster("prod")),
		bus:      &agentapitest.Bus{},
		dir:      t.TempDir(),
		head:     "0123456789abcdef0123456789abcdef01234567",
	}
	// The CLI looks for the enclosing git working tree.
	if err := os.Mkdir(filepath.Join(h.dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	deps := agentapi.Deps{
		Nodes: h.nodes, Inbox: h.inbox, Projects: h.projects, Bus: h.bus,
		Deployments: h.deploys, Previews: h.previews,
		SocketDir: sockDir, ArtifactsDir: t.TempDir(),
	}
	if tweak != nil {
		tweak(h, &deps)
	}
	h.srv = agentapi.New(deps)
	t.Cleanup(func() { h.srv.Close() })
	sock, closeFn, err := h.srv.Open(context.Background(), core.Session{ID: "s1", ProjectID: "p1", Branch: "galactus/s1", Agent: core.AgentClaude, Title: "demo work", State: core.SessionRunning}, h.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeFn() })
	h.sock = sock
	return h
}

type invocation struct {
	a       *app
	stdout  *syncBuf
	stderr  *syncBuf
	signals chan os.Signal
}

func (h *harness) app(stdin string, forward bool) *invocation {
	inv := &invocation{stdout: &syncBuf{}, stderr: &syncBuf{}, signals: make(chan os.Signal, 2)}
	inv.a = &app{
		stdin:        strings.NewReader(stdin),
		forwardStdin: forward,
		stdout:       inv.stdout,
		stderr:       inv.stderr,
		getenv: func(k string) string {
			if k == wire.EnvSocket {
				return h.sock
			}
			return ""
		},
		getwd:   func() (string, error) { return h.dir, nil },
		signals: func() (<-chan os.Signal, func()) { return inv.signals, func() {} },
		git: func(dir string, args ...string) (string, error) {
			switch args[0] {
			case "rev-parse":
				if h.head == "" {
					return "", errors.New("fatal: needed a single revision")
				}
				return h.head + "\n", nil
			case "status":
				return h.dirty, nil
			}
			return "", errors.New("unexpected git " + strings.Join(args, " "))
		},
	}
	return inv
}

func (h *harness) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	inv := h.app("", false)
	code := inv.a.main(args)
	return code, inv.stdout.String(), inv.stderr.String()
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

// ---------------------------------------------------------------- run

func TestRunExitCodeAndStreams(t *testing.T) {
	h := newHarness(t, workstation())
	h.nodes.SetScript(func(j *agentapitest.Job) {
		j.Phase(proto.PhaseSyncing, "")
		j.Phase(proto.PhasePreparing, "nix develop")
		j.Phase(proto.PhaseRunning, "")
		j.Stdout("ok 1\n")
		j.Stderr("FAIL: TestX\n")
		j.ExitWith(proto.JobExit{ExitCode: 3, WallSeconds: 2})
	})
	code, out, errOut := h.run(t, "run", "--gpu-api", "cuda", "--memory", "8G", "-e", "CI=1", "-C", "web", "--", "go", "test", "./...")
	if code != 3 {
		t.Fatalf("exit %d, want 3; stderr:\n%s", code, errOut)
	}
	if out != "ok 1\n" {
		t.Fatalf("stdout %q", out)
	}
	for _, want := range []string{
		"galactus: syncing working tree to workstation\n",
		"galactus: preparing toolchain on workstation (nix develop)\n",
		"galactus: running on workstation\n",
		"FAIL: TestX\n",
		"galactus: exit code 3 on workstation after 2s\n",
	} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}
	req := h.nodes.Reqs()[0]
	if !req.Needs.GPU || req.Needs.GPUAPIs[0] != "cuda" || req.Needs.MemoryBytes != 8<<30 || req.Env["CI"] != "1" || req.Subdir != "web" || strings.Join(req.Argv, " ") != "go test ./..." {
		t.Fatalf("request %+v", req)
	}

	// -q removes progress lines but keeps the command's stderr.
	code, _, errOut = h.run(t, "run", "-q", "--", "go", "test")
	if code != 3 || strings.Contains(errOut, "galactus:") || errOut != "FAIL: TestX\n" {
		t.Fatalf("quiet: code %d stderr %q", code, errOut)
	}
}

func TestRunLargeInterleavedOutput(t *testing.T) {
	h := newHarness(t, workstation())
	var wantOut, wantErr bytes.Buffer
	big := bytes.Repeat([]byte("0123456789abcdef"), 3<<20/16) // 3 MiB, beyond one frame
	var chunks []struct {
		stream string
		data   []byte
	}
	for i := 0; i < 4000; i++ {
		stream := "stdout"
		if i%3 == 0 {
			stream = "stderr"
		}
		d := []byte(fmt.Sprintf("%s line %06d %s\n", stream, i, strings.Repeat("x", i%97)))
		if i == 2000 {
			d = big
		}
		chunks = append(chunks, struct {
			stream string
			data   []byte
		}{stream, d})
		if stream == "stdout" {
			wantOut.Write(d)
		} else {
			wantErr.Write(d)
		}
	}
	h.nodes.SetScript(func(j *agentapitest.Job) {
		for _, c := range chunks {
			j.Write(c.stream, c.data)
		}
	})
	code, out, errOut := h.run(t, "run", "-q", "--", "gen")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if out != wantOut.String() {
		t.Fatalf("stdout differs: got %d bytes, want %d", len(out), wantOut.Len())
	}
	if errOut != wantErr.String() {
		t.Fatalf("stderr differs: got %d bytes, want %d", len(errOut), wantErr.Len())
	}
}

func TestRunStdin(t *testing.T) {
	h := newHarness(t, workstation())
	h.nodes.SetScript(func(j *agentapitest.Job) {
		j.Stdout(strings.ToUpper(string(j.ReadAllStdin())))
	})
	payload := strings.Repeat("piped input\n", 20000)
	inv := h.app(payload, true)
	if code := inv.a.main([]string{"run", "-q", "--", "tr", "a-z", "A-Z"}); code != 0 {
		t.Fatalf("exit %d: %s", code, inv.stderr.String())
	}
	if inv.stdout.String() != strings.ToUpper(payload) {
		t.Fatalf("stdout has %d bytes, want %d", len(inv.stdout.String()), len(payload))
	}

	// A terminal on stdin is not forwarded: the command sees EOF at once.
	inv = h.app("typed", false)
	if code := inv.a.main([]string{"run", "-q", "--", "cat"}); code != 0 || inv.stdout.String() != "" {
		t.Fatalf("no-forward: exit %d stdout %q", code, inv.stdout.String())
	}
}

func TestRunSignalCancels(t *testing.T) {
	for _, tc := range []struct {
		sig  os.Signal
		code int
	}{{os.Interrupt, 130}, {syscall.SIGTERM, 143}} {
		h := newHarness(t, workstation())
		h.nodes.SetScript(func(j *agentapitest.Job) {
			j.Phase(proto.PhaseRunning, "")
			j.Stdout("started\n")
			<-j.Canceled()
			j.Stderr("interrupted\n")
			j.Exit(-1)
		})
		inv := h.app("", false)
		done := make(chan int)
		go func() { done <- inv.a.main([]string{"run", "--", "sleep", "1000"}) }()
		waitFor(t, "job running", func() bool { return strings.Contains(inv.stdout.String(), "started") })
		inv.signals <- tc.sig
		code := <-done
		if code != tc.code {
			t.Fatalf("%v: exit %d, want %d; stderr %s", tc.sig, code, tc.code, inv.stderr.String())
		}
		if !h.nodes.AllJobs()[0].IsCanceled() {
			t.Fatal("job not canceled")
		}
		if !strings.Contains(inv.stderr.String(), "interrupted\n") {
			t.Fatalf("output after cancel lost: %q", inv.stderr.String())
		}
	}
}

func TestRunDetachLogsCancel(t *testing.T) {
	h := newHarness(t, workstation())
	h.nodes.Listening = map[int]bool{3000: true}
	h.nodes.SetScript(func(j *agentapitest.Job) {
		j.Phase(proto.PhaseSyncing, "")
		j.Phase(proto.PhaseRunning, "")
		j.Stdout("listening on :3000\n")
		j.Stderr("warn: dev mode\n")
		<-j.Canceled()
		j.Exit(143)
	})
	code, out, errOut := h.run(t, "run", "--detach", "--", "npm", "run", "dev")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	id := strings.TrimSpace(out)
	job := h.nodes.FindJob(id)
	if job == nil {
		t.Fatalf("stdout %q is not a job ID", out)
	}
	if !strings.Contains(errOut, "galactus logs "+id) {
		t.Fatalf("no hint on stderr: %s", errOut)
	}
	waitFor(t, "logs", func() bool {
		_, o, e := h.run(t, "logs", id)
		return o == "listening on :3000\n" && e == "warn: dev mode\n"
	})
	if job.IsCanceled() {
		t.Fatal("detached job canceled after run returned")
	}
	_, _, logErr := h.run(t, "logs", id)
	if logErr != "warn: dev mode\n" {
		t.Fatalf("logs stderr %q", logErr)
	}

	code, out, _ = h.run(t, "jobs")
	if code != 0 || !strings.Contains(out, id) || !strings.Contains(out, "detached") || !strings.Contains(out, "npm run dev") {
		t.Fatalf("jobs:\n%s", out)
	}
	code, out, errOut = h.run(t, "preview", "--port", "3000")
	if code != 0 || !regexp.MustCompile(`^https://pv\d+\.preview\.example\.com/\n$`).MatchString(out) || errOut != "" {
		t.Fatalf("preview: %d %q %q", code, out, errOut)
	}

	// logs -f ends with the job's exit code once it is canceled.
	inv := h.app("", false)
	done := make(chan int)
	go func() { done <- inv.a.main([]string{"logs", "-f", id}) }()
	if code, _, _ := h.run(t, "cancel", id); code != 0 {
		t.Fatalf("cancel exit %d", code)
	}
	if code := <-done; code != 143 {
		t.Fatalf("logs -f exit %d, want 143", code)
	}
	if code, _, _ := h.run(t, "cancel", "nonexistent"); code != wire.ExitNotFound {
		t.Fatalf("cancel of unknown job: %d", code)
	}
}

func TestRunNoCapacity(t *testing.T) {
	h := newHarness(t, laptop())
	code, out, errOut := h.run(t, "run", "--os", "linux", "--", "make")
	if code != wire.ExitNoCapacity {
		t.Fatalf("exit %d, want %d; stderr %s", code, wire.ExitNoCapacity, errOut)
	}
	if out != "" {
		t.Fatalf("stdout %q", out)
	}
	for _, want := range []string{"no machine can run this job", "laptop: offline, last seen 3h ago; os is darwin, need linux", "galactus ask"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}
}

func TestRunJobCouldNotStart(t *testing.T) {
	h := newHarness(t, workstation())
	h.nodes.SetScript(func(j *agentapitest.Job) {
		j.ExitWith(proto.JobExit{ExitCode: -1, Error: "nix develop failed: flake.nix: syntax error"})
	})
	code, _, errOut := h.run(t, "run", "--", "make")
	if code != wire.ExitFailure || !strings.Contains(errOut, "could not run on workstation: nix develop failed") {
		t.Fatalf("exit %d stderr %s", code, errOut)
	}
}

func TestNoSocket(t *testing.T) {
	inv := (&harness{}).app("", false)
	inv.a.getenv = func(string) string { return "" }
	code := inv.a.main([]string{"nodes"})
	if code != wire.ExitFailure || !strings.Contains(inv.stderr.String(), "GALACTUS_SOCKET is not set") {
		t.Fatalf("exit %d stderr %q", code, inv.stderr.String())
	}
	inv.a.getenv = func(string) string { return "/nonexistent/galactus.sock" }
	if code := inv.a.main([]string{"status"}); code != wire.ExitFailure || !strings.Contains(inv.stderr.String(), "cannot reach the control plane") {
		t.Fatalf("exit %d stderr %q", code, inv.stderr.String())
	}
}

// ---------------------------------------------------------------- inbox

func TestAskBlocks(t *testing.T) {
	h := newHarness(t, workstation())
	go func() {
		q, err := h.inbox.WaitAsked(context.Background(), "Which database?")
		if err != nil {
			return
		}
		time.Sleep(30 * time.Millisecond)
		h.inbox.Answer(context.Background(), q.ID, "SQLite")
	}()
	code, out, errOut := h.run(t, "ask", "Which", "database?", "--option", "Postgres", "--option", "SQLite | nothing to run", "--recommend", "SQLite", "--details", "One writer.")
	if code != 0 || out != "SQLite\n" {
		t.Fatalf("exit %d stdout %q stderr %q", code, out, errOut)
	}
	q, _ := h.inbox.WaitAsked(context.Background(), "Which database?")
	if strings.Join(q.Options, ",") != "Postgres,SQLite" || q.SessionID != "s1" ||
		strings.Join(q.OptionNotes, ",") != ",nothing to run" || q.Recommended != "SQLite" || q.Details != "One writer." {
		t.Fatalf("question %+v", q)
	}
}

// What makes a question long is refused, with what to do instead.
func TestAskShort(t *testing.T) {
	h := newHarness(t, workstation())
	two := []string{"--option", "A", "--option", "B"}
	for want, args := range map[string][]string{
		"which option you would pick": two,
		"none of the options":         append([]string{"--recommend", "C"}, two...),
		"goes into --details":         {strings.Repeat("ä", 301)},
		"one to five words":           {"--option", strings.Repeat("x", 61)},
		"note of option 1":            {"--option", "A | " + strings.Repeat("x", 121)},
		"options are too many":        {"--recommend", "none", "--option", "A", "--option", "B", "--option", "C", "--option", "D", "--option", "E"},
		"there twice":                 {"--recommend", "A", "--option", "A", "--option", "A | again"},
		"details are too long":        {"--details", strings.Repeat("x", 2001)},
	} {
		if code, _, errOut := h.run(t, append(append([]string{"ask", "--no-wait"}, args...), "Which?")...); code == 0 || !strings.Contains(errOut, want) {
			t.Errorf("want %q: exit %d %q", want, code, errOut)
		}
	}
	if open, _ := h.inbox.Open(t.Context(), ""); len(open) != 0 {
		t.Errorf("%d questions were filed", len(open))
	}
	if code, _, errOut := h.run(t, append([]string{"ask", "--no-wait", strings.Repeat("ä", 300), "--recommend", "none"}, two...)...); code != 0 {
		t.Errorf("exit %d %q", code, errOut)
	}
}

func TestAskNoWaitAnswerQuestions(t *testing.T) {
	h := newHarness(t, workstation())
	code, out, _ := h.run(t, "ask", "--no-wait", "Need a Stripe test key")
	id := strings.TrimSpace(out)
	if code != 0 || id == "" {
		t.Fatalf("exit %d stdout %q", code, out)
	}
	if code, out, errOut := h.run(t, "answer", id); code != wire.ExitNotAnswered || out != "" || !strings.Contains(errOut, "not answered yet") {
		t.Fatalf("open answer: %d %q %q", code, out, errOut)
	}
	if code, out, _ := h.run(t, "questions"); code != 0 || !strings.Contains(out, id) || !strings.Contains(out, "Need a Stripe test key") {
		t.Fatalf("questions: %d\n%s", code, out)
	}
	if code, _, _ := h.run(t, "answer", id, "--wait", "--timeout", "30ms"); code != wire.ExitNotAnswered {
		t.Fatalf("answer --wait --timeout: %d", code)
	}
	if code, _, _ := h.run(t, "ask", "--timeout", "30ms", "Still there?"); code != wire.ExitNotAnswered {
		t.Fatalf("ask --timeout: %d", code)
	}

	h.inbox.Answer(context.Background(), id, "added as STRIPE_KEY")
	if code, out, _ := h.run(t, "answer", id); code != 0 || out != "added as STRIPE_KEY\n" {
		t.Fatalf("answer: %d %q", code, out)
	}
	if code, out, _ := h.run(t, "questions"); code != 0 || strings.Contains(out, id) {
		t.Fatalf("answered question still listed:\n%s", out)
	}
	if code, _, _ := h.run(t, "answer", "someone-elses"); code != wire.ExitNotFound {
		t.Fatalf("unknown question: %d", code)
	}
}

func TestAskInterrupted(t *testing.T) {
	h := newHarness(t, workstation())
	inv := h.app("", false)
	done := make(chan int)
	go func() { done <- inv.a.main([]string{"ask", "Proceed?"}) }()
	if _, err := h.inbox.WaitAsked(context.Background(), "Proceed?"); err != nil {
		t.Fatal(err)
	}
	inv.signals <- os.Interrupt
	if code := <-done; code != 130 || !strings.Contains(inv.stderr.String(), "stays open") {
		t.Fatalf("exit %d stderr %q", code, inv.stderr.String())
	}
}

// ---------------------------------------------------------------- the rest

func TestNodesTable(t *testing.T) {
	h := newHarness(t, workstation(), laptop())
	code, out, _ := h.run(t, "nodes")
	if code != 0 {
		t.Fatal(code)
	}
	t.Logf("\n%s", out)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		t.Fatalf("want header and 2 rows:\n%s", out)
	}
	ws := regexp.MustCompile(`\s{2,}`).Split(lines[1], -1)
	want := []string{"workstation", "online", "linux/amd64", "AMD Ryzen 9 7950X 16c/32t avx2,avx512f", "1.7/24.6", "12/16", "24G/32G", "GeForce RTX 4090 24G cuda,vulkan", "display:wayland no-screenshots kvm isolation:container nix", "cpu 7%, jobs 1"}
	if strings.Join(ws, "|") != strings.Join(want, "|") {
		t.Fatalf("workstation row\n got %q\nwant %q", ws, want)
	}
	if !strings.HasPrefix(lines[2], "laptop") || !strings.Contains(lines[2], "offline 3h") || !strings.Contains(lines[2], "-/4") {
		t.Fatalf("laptop row %q", lines[2])
	}
	code, out, _ = h.run(t, "nodes", "--json")
	if code != 0 || !strings.Contains(out, `"effective_limits"`) || !strings.Contains(out, `"vram_bytes": 25769803776`) {
		t.Fatalf("json:\n%s", out)
	}
}

func TestPRStatusScreenshot(t *testing.T) {
	h := newHarness(t, workstation())
	h.nodes.PNG = []byte("\x89PNG")
	body := filepath.Join(t.TempDir(), "body.md")
	os.WriteFile(body, []byte("## Summary\n"), 0o644)
	code, out, errOut := h.run(t, "pr", "--title", "Add cache", "--body-file", body)
	if code != 0 || out != "https://github.com/u/demo/pull/1\n" {
		t.Fatalf("pr: %d %q %q", code, out, errOut)
	}
	if code, _, _ := h.run(t, "pr"); code != wire.ExitUsage {
		t.Fatalf("pr without title: %d", code)
	}
	// ship is the same command; in a pull request project it prints the URL.
	if code, out, errOut := h.run(t, "ship", "--title", "Add cache, again"); code != 0 || out != "https://github.com/u/demo/pull/2\n" {
		t.Fatalf("ship in pull request mode: %d %q %q", code, out, errOut)
	}

	code, out, _ = h.run(t, "status")
	for _, want := range []string{"session    s1 \"demo work\" (claude)", "project    Demo (demo), github.com/u/demo", "branch     galactus/s1 (pull requests target main)", "delivery   pull_request: galactus ship opens or updates the pull request against main", "questions  0 open"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}

	// Screen capture needs the owner's consent and a job of this session there.
	if code, _, errOut := h.run(t, "screenshot", "--node", "workstation"); code != wire.ExitForbidden || !strings.Contains(errOut, "not enabled screen capture") {
		t.Fatalf("screenshot without consent: %d %s", code, errOut)
	}
	ws := workstation()
	ws.Capabilities.Screenshots = "on"
	h.nodes.SetNode(ws)
	if code, _, errOut := h.run(t, "screenshot", "--node", "workstation"); code != wire.ExitForbidden || !strings.Contains(errOut, "has not run a job there") {
		t.Fatalf("screenshot without a job: %d %s", code, errOut)
	}
	h.run(t, "run", "--", "true")
	file := filepath.Join(t.TempDir(), "s.png")
	code, out, errOut = h.run(t, "screenshot", "-o", file)
	got, _ := os.ReadFile(file)
	if code != 0 || out != file+"\n" || string(got) != "\x89PNG" {
		t.Fatalf("screenshot: %d %q %q", code, out, errOut)
	}
}

func TestHelpAndUsage(t *testing.T) {
	h := newHarness(t)
	code, out, _ := h.run(t, "--help")
	if code != 0 || !strings.Contains(out, "EXIT CODES") || !strings.Contains(out, "galactus ship") {
		t.Fatalf("help: %d", code)
	}
	for name := range commands {
		code, out, _ := h.run(t, name, "--help")
		if code != 0 || !strings.HasPrefix(out, "usage: galactus "+name) {
			t.Errorf("%s --help: %d %q", name, code, out)
		}
	}
	if code, _, errOut := h.run(t, "run"); code != wire.ExitUsage || !strings.Contains(errOut, "no command given") {
		t.Fatalf("run without command: %d %q", code, errOut)
	}
	if code, _, _ := h.run(t, "frobnicate"); code != wire.ExitUsage {
		t.Fatalf("unknown command: %d", code)
	}
	if code, _, _ := h.run(t, "run", "--memory", "lots", "--", "x"); code != wire.ExitUsage {
		t.Fatalf("bad size: %d", code)
	}
}

// TestBinarySignalAndPipe runs the real process: stdin from a pipe, output
// through pipes, and a real SIGINT.
func TestBinarySignalAndPipe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no SIGINT delivery to child processes on windows")
	}
	h := newHarness(t, workstation())
	h.nodes.SetScript(func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		in := j.ReadAllStdin()
		j.Stdout("got " + string(in) + "\n")
		select {
		case <-j.Canceled():
			j.Exit(-1)
		case <-time.After(10 * time.Second):
			j.Exit(0)
		}
	})
	cmd := exec.Command(os.Args[0], "run", "--", "cat")
	cmd.Env = append(os.Environ(), "GALACTUS_TEST_AS_CLI=1", wire.EnvSocket+"="+h.sock)
	cmd.Dir = h.dir
	cmd.Stdin = strings.NewReader("from a pipe")
	var stdout, stderr syncBuf
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "output", func() bool { return strings.Contains(stdout.String(), "got from a pipe") })
	cmd.Process.Signal(os.Interrupt)
	err := cmd.Wait()
	if cmd.ProcessState.ExitCode() != 130 {
		t.Fatalf("exit %v, want 130; stderr:\n%s", err, stderr.String())
	}
	if !h.nodes.AllJobs()[0].IsCanceled() {
		t.Fatal("job not canceled")
	}
}

// TestShipPushMode: in a project that pushes (the default) ship and its
// older name pr report the commit and the branch, need no title, and a
// default branch that moved is exit code 12 with the instruction.
func TestShipPushMode(t *testing.T) {
	h := newHarness(t, workstation())
	h.projects.SetDelivery("p1", core.DeliveryPush, nil)
	code, out, errOut := h.run(t, "ship")
	if code != 0 || out != "pushed 0000000000 to main\nhttps://github.com/u/demo/commit/0000000000000000000000000000000000000001\n" {
		t.Fatalf("ship: %d %q %q", code, out, errOut)
	}
	code, out, _ = h.run(t, "pr", "--title", "More", "--json")
	for _, want := range []string{`"mode": "push"`, `"branch": "main"`, `"commit": "0000000000000000000000000000000000000002"`, `"url": "https://github.com/u/demo/commit/`} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("pr --json in push mode lacks %s: %d\n%s", want, code, out)
		}
	}
	if len(h.projects.PRs) != 0 {
		t.Fatalf("push mode opened pull requests: %+v", h.projects.PRs)
	}
	code, out, _ = h.run(t, "status")
	if code != 0 || !strings.Contains(out, "delivery   push: galactus ship puts your commits on main (fast-forward only)") || strings.Contains(out, "pull requests target") {
		t.Fatalf("status in push mode:\n%s", out)
	}

	h.projects.SetDelivery("p1", core.DeliveryPush, fmt.Errorf("%w: nothing was pushed: main has moved. Run `galactus sync`, then rebase", core.ErrConflict))
	code, out, errOut = h.run(t, "ship", "--title", "Late")
	if code != wire.ExitConflict || out != "" || !strings.Contains(errOut, "main has moved") || !strings.Contains(errOut, "galactus sync") {
		t.Fatalf("ship onto a moved default branch: %d %q %q", code, out, errOut)
	}
}
