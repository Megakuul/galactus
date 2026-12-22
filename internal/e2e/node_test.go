package e2e

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	pathpkg "path"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// Scenario 5: a machine joins.
func TestNodeEnrolment(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()

	h := s.startHelper(c, "bench")
	n := h.waitOnline(c)

	// The capability report matches this machine.
	caps := n.Capabilities
	host, _ := os.Hostname()
	if caps.Hostname != host {
		t.Errorf("hostname %q, this machine is %q", caps.Hostname, host)
	}
	if caps.OS != runtime.GOOS || caps.Arch != runtime.GOARCH {
		t.Errorf("os/arch %s/%s, this machine is %s/%s", caps.OS, caps.Arch, runtime.GOOS, runtime.GOARCH)
	}
	if caps.CPU.Threads != runtime.NumCPU() {
		t.Errorf("cpu threads %d, this machine has %d", caps.CPU.Threads, runtime.NumCPU())
	}
	if caps.CPU.Cores < 1 || caps.CPU.Cores > caps.CPU.Threads || caps.CPU.Model == "" {
		t.Errorf("cpu: %+v", caps.CPU)
	}
	if kernel, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil && caps.Kernel != strings.TrimSpace(string(kernel)) {
		t.Errorf("kernel %q, this machine runs %q", caps.Kernel, strings.TrimSpace(string(kernel)))
	}
	if total := memTotal(t); caps.MemoryBytes != total {
		t.Errorf("memory %d bytes, /proc/meminfo says %d", caps.MemoryBytes, total)
	}
	flags := cpuFlags(t)
	have := map[string]bool{}
	for _, f := range caps.CPU.Flags {
		have[f] = true
	}
	for _, f := range []string{"sse2", "avx", "avx2", "aes"} {
		if flags[f] != have[f] {
			t.Errorf("cpu flag %s: reported %v, /proc/cpuinfo says %v", f, have[f], flags[f])
		}
	}
	if caps.Isolation != "none" {
		t.Errorf("a helper started with --mode native reports isolation %q, want none", caps.Isolation)
	}
	if len(caps.Disks) == 0 {
		t.Errorf("no disk reported (at least the one holding the work directory is required)")
	}
	if _, err := exec.LookPath("nix"); err == nil && caps.Nix == "" {
		t.Errorf("nix is installed but the report says it is not")
	}
	if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); (err == nil) != caps.CgroupV2 {
		t.Errorf("cgroup_v2 reported %v, /sys/fs/cgroup says %v", caps.CgroupV2, err == nil)
	}
	if n.HelperVersion == "" || n.EnrolledAt.IsZero() {
		t.Errorf("node record lacks helper_version or enrolled_at: %s", mustJSON(n))
	}
	// What the helper itself prints is what the control plane shows.
	var probed proto.Capabilities
	out, err := exec.Command(nodeBin, "probe", "--state-dir", h.StateDir, "--mode", "native").Output()
	if err != nil {
		t.Fatalf("galactus-node probe: %v", err)
	}
	if err := jsonUnmarshalStrict(out, &probed); err != nil {
		t.Fatalf("galactus-node probe output: %v", err)
	}
	if probed.CPU.Model != caps.CPU.Model || probed.MemoryBytes != caps.MemoryBytes || len(probed.GPUs) != len(caps.GPUs) || probed.Isolation != caps.Isolation {
		t.Errorf("`galactus-node probe` and the node record disagree:\n  probe  %s\n  record %s", clip(mustJSON(probed), 600), clip(mustJSON(caps), 600))
	}

	// Load arrives.
	c.await("a load report", nodeTimeout, func() (bool, string) {
		n, _ := c.node("bench")
		return !n.Load.Time.IsZero() && n.Load.MemoryUsedBytes > 0, mustJSON(n.Load)
	})

	// Limits set in the control panel reach the helper.
	st := h.status()
	if !strings.Contains(st, "connected since") || !strings.Contains(st, "half the threads (default)") {
		t.Errorf("`galactus-node status` before limits were set:\n%s", st)
	}
	c.want(200, "PUT", "/nodes/"+n.ID+"/limits", proto.Limits{Cores: 1.5, MemoryBytes: 3 << 30})
	if got, _ := c.node("bench"); got.Limits.Cores != 1.5 || got.Limits.MemoryBytes != 3<<30 {
		t.Errorf("limits on the node record after PUT: %+v", got.Limits)
	}
	// The helper writes its status file when the message arrives; there is
	// no event to wait for on this side, so poll its own status command.
	waitStatus := func(want string) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			st = h.status()
			if strings.Contains(st, want) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("`galactus-node status` does not show %q after the limits were changed in the API:\n%s", want, st)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	waitStatus("limits:          1.50 cores, 3.0 GiB")
	c.want(200, "PUT", "/nodes/"+n.ID+"/limits", proto.Limits{Cores: 1.5, MemoryBytes: 3 << 30, Paused: true})
	waitStatus("PAUSED")
	c.want(200, "PUT", "/nodes/"+n.ID+"/limits", proto.Limits{Cores: 2})
	waitStatus("limits:          2.00 cores, half the memory (default)")

	// Limits survive a helper restart: the control plane sends them again.
	if !h.Stop() {
		t.Errorf("the helper did not stop on SIGTERM within 30s")
	}
	h.waitOffline(c)
	h.Start()
	h.waitOnline(c)
	waitStatus("limits:          2.00 cores")

	// An enrolment token works once.
	var tok struct {
		Token string `json:"token"`
	}
	c.call("POST", "/nodes/enrol-token", map[string]int{"ttl_minutes": 5}, &tok)
	enrol := func(dir string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), nodeTimeout)
		defer cancel()
		out, err := exec.CommandContext(ctx, nodeBin, "enrol", "--state-dir", dir, "--url", s.cfg.NodeURL, "--token", tok.Token, "--name", "twice").CombinedOutput()
		return string(out), err
	}
	if out, err := enrol(s.dir + "/node-twice-a"); err != nil {
		t.Fatalf("enrol: %v\n%s", err, out)
	}
	if out, err := enrol(s.dir + "/node-twice-b"); err == nil {
		t.Errorf("an enrolment token was accepted a second time:\n%s", out)
	}
	// And a made-up one not at all.
	parts := strings.SplitN(tok.Token, ".", 2)
	if len(parts) == 2 {
		ctx, cancel := context.WithTimeout(context.Background(), nodeTimeout)
		defer cancel()
		if out, err := exec.CommandContext(ctx, nodeBin, "enrol", "--state-dir", s.dir+"/node-forged", "--url", s.cfg.NodeURL, "--token", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA."+parts[1], "--name", "forged").CombinedOutput(); err == nil {
			t.Errorf("a made-up enrolment token was accepted:\n%s", out)
		}
	}

	// Removing the node ends its access.
	c.want(200, "DELETE", "/nodes/"+n.ID, nil)
	c.await("the removed node to disappear", nodeTimeout, func() (bool, string) {
		_, ok := c.node("bench")
		return !ok, "still listed"
	})
	time.Sleep(1500 * time.Millisecond) // the helper retries; it must stay out
	if _, ok := c.node("bench"); ok {
		t.Errorf("a removed node came back by reconnecting with its old certificate")
	}
}

func jsonUnmarshalStrict(b []byte, v any) error { return json.Unmarshal(b, v) }

func memTotal(t *testing.T) uint64 {
	t.Helper()
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "MemTotal:"); ok {
			kb, _ := strconv.ParseUint(strings.Fields(rest)[0], 10, 64)
			return kb << 10
		}
	}
	t.Fatal("no MemTotal in /proc/meminfo")
	return 0
}

func cpuFlags(t *testing.T) map[string]bool {
	t.Helper()
	b, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, "flags"); ok {
			if _, v, ok := strings.Cut(rest, ":"); ok {
				for _, f := range strings.Fields(v) {
					out[f] = true
				}
				return out
			}
		}
	}
	return out
}

var syncLineRE = regexp.MustCompile(`workspace (\S+): (\d+) files, (\d+) downloaded \((\d+) bytes\), (\d+) copied, (\d+) deleted`)

type syncStat struct {
	workspace                                 string
	files, downloaded, bytes, copied, deleted int
}

// syncs parses the helper's log for the workspace syncs it performed.
func (h *Helper) syncs() []syncStat {
	var out []syncStat
	for _, m := range syncLineRE.FindAllStringSubmatch(h.Log(), -1) {
		n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
		out = append(out, syncStat{m[1], n(2), n(3), n(4), n(5), n(6)})
	}
	return out
}

func (c *Client) jobs(sessionID string) []core.Job {
	c.s.t.Helper()
	var jobs []core.Job
	c.call("GET", "/sessions/"+sessionID+"/jobs", nil, &jobs)
	return jobs
}

// waitJob waits for a job of the session that satisfies match.
func (c *Client) waitJob(sessionID, what string, timeout time.Duration, match func(core.Job) bool) core.Job {
	c.s.t.Helper()
	var found core.Job
	c.await(what, timeout, func() (bool, string) {
		jobs := c.jobs(sessionID)
		for _, j := range jobs {
			if match(j) {
				found = j
				return true, ""
			}
		}
		return false, "jobs: " + mustJSON(jobs)
	})
	return found
}

func (c *Client) jobLog(jobID string) string {
	c.s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), httpTimeout)
	defer cancel()
	res, err := c.request(ctx, "GET", "/jobs/"+jobID+"/logs", nil, nil)
	if err != nil {
		c.s.t.Fatalf("job log: %v", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 200 {
		c.s.t.Fatalf("job log: status %d, %v: %s", res.StatusCode, err, clip(string(b), 300))
	}
	return string(b)
}

// Scenario 6: the core loop. The agent edits on the control plane and runs
// on a node.
func TestCoreLoop(t *testing.T) {
	for _, sandbox := range []bool{false, true} {
		t.Run(map[bool]string{false: "nosandbox", true: "bubblewrap"}[sandbox], func(t *testing.T) {
			s := newStack(t, Opts{Sandbox: sandbox})
			c := s.login()
			c.addAccount(core.AgentClaude, "one")
			p := c.createProject(core.CreateProject{Name: "Loop"})
			h := s.startHelper(c, "bench")
			se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
			c.waitSettled(se.ID, 0, turnTimeout)

			// First run: uncommitted files travel, output and exit code
			// come back, stdout and stderr stay apart.
			out := c.agentSh(se.ID, `
T=$HOME
galactus nodes > $T/nodes.txt; echo nodes_rc=$?
galactus nodes --json > $T/nodes.json; echo nodes_json_rc=$?
grep -c bench $T/nodes.txt | sed 's/^/nodes_mention=/'
mkdir -p src/deep
for i in 1 2 3 4 5 6 7 8; do echo "file $i $(date +%N)" > src/deep/f$i.txt; done
echo "payload $(date +%s%N)" > data.txt
echo local=$(sha256sum data.txt | cut -d' ' -f1)
galactus run --no-nix -- sh -c 'echo remote=$(sha256sum data.txt | cut -d" " -f1); ls src/deep | wc -l | sed "s/^/deep=/"; echo to-stderr >&2; exit 7' > $T/run.out 2> $T/run.err
echo run_rc=$?
cat $T/run.out
grep -c to-stderr $T/run.err | sed 's/^/stderr_lines=/'
grep -c to-stderr $T/run.out | sed 's/^/stderr_in_stdout=/'
git status --porcelain | grep -c data.txt | sed 's/^/uncommitted=/'
`)
			if field(out, "nodes_rc") != "0" || field(out, "nodes_json_rc") != "0" || field(out, "nodes_mention") == "0" {
				t.Errorf("`galactus nodes` inside the session: %s", out)
			}
			if field(out, "run_rc") != "7" {
				t.Errorf("`galactus run` exit code: %q, want the command's 7\n%s", field(out, "run_rc"), out)
			}
			if field(out, "local") == "" || field(out, "remote") != field(out, "local") {
				t.Errorf("the file the agent just wrote did not reach the node unchanged: local=%s remote=%s\n%s", field(out, "local"), field(out, "remote"), out)
			}
			if field(out, "deep") != "8" || field(out, "uncommitted") != "1" {
				t.Errorf("uncommitted working tree on the node: %s", out)
			}
			if field(out, "stderr_lines") != "1" || field(out, "stderr_in_stdout") != "0" {
				t.Errorf("stderr of the remote command did not come back on stderr only: %s", out)
			}
			syncs := h.syncs()
			if len(syncs) != 1 {
				t.Fatalf("helper log shows %d workspace syncs after one run, want 1:\n%s", len(syncs), tail(h.Log(), 2000))
			}
			first := syncs[0]
			if first.files < 10 || first.downloaded+first.copied != first.files {
				t.Errorf("first sync: %+v; the tree has at least 10 files", first)
			}

			// Second run after a small edit: only that file travels.
			out = c.agentSh(se.ID, `
echo "edited $(date +%s%N)" > src/deep/f3.txt
echo local=$(sha256sum src/deep/f3.txt | cut -d' ' -f1)
galactus run --no-nix -- sh -c 'echo remote=$(sha256sum src/deep/f3.txt | cut -d" " -f1)'
echo run_rc=$?
`)
			if field(out, "run_rc") != "0" || field(out, "local") == "" || field(out, "remote") != field(out, "local") {
				t.Errorf("second run: %s", out)
			}
			syncs = h.syncs()
			if len(syncs) != 2 {
				t.Fatalf("helper log shows %d workspace syncs after two runs:\n%s", len(syncs), tail(h.Log(), 2000))
			}
			second := syncs[1]
			if second.workspace != first.workspace {
				t.Errorf("the second run of the session used workspace %s, the first %s: build caches would not survive", second.workspace, first.workspace)
			}
			// The turn in between also updated docs/STATUS.md (the memory
			// reminder), so up to two files changed.
			if second.downloaded < 1 || second.downloaded > 2 || second.files != first.files {
				t.Errorf("second sync after editing one file: %+v (first: %+v); want 1 or 2 files downloaded out of the same tree", second, first)
			}
			t.Logf("sync: first %d files / %d downloaded / %d bytes; after one edit %d downloaded / %d bytes", first.files, first.downloaded, first.bytes, second.downloaded, second.bytes)

			// A deleted file disappears on the node, a file the job made
			// stays.
			out = c.agentSh(se.ID, `
galactus run --no-nix -- sh -c 'echo built > build-output.txt'
rm src/deep/f8.txt
galactus run --no-nix -- sh -c 'ls src/deep | wc -l | sed "s/^/deep=/"; cat build-output.txt | sed "s/^/kept=/"'
echo run_rc=$?
`)
			if field(out, "deep") != "7" || field(out, "kept") != "built" || field(out, "run_rc") != "0" {
				t.Errorf("after deleting a file locally and building one remotely: %s", out)
			}

			// Needs nobody satisfies: exit 75 and the reason.
			out = c.agentSh(se.ID, `
galactus run --no-nix --os windows -- cmd /c ver > $HOME/no.out 2> $HOME/no.err
echo rc=$?
echo "stderr: $(cat $HOME/no.err)"
`)
			if field(out, "rc") != "75" {
				t.Errorf("`galactus run --os windows` with only a Linux node: exit %q, want 75\n%s", field(out, "rc"), out)
			}
			if !strings.Contains(out, "bench") || !strings.Contains(strings.ToLower(out), "windows") {
				t.Errorf("the explanation for exit 75 does not name the node and the unmet need: %s", out)
			}

			// The session's jobs are listed with their exit codes.
			jobs := c.jobs(se.ID)
			exits := map[int]int{}
			for _, j := range jobs {
				if j.State != core.JobDone || j.Exit == nil || j.NodeID != h.NodeID {
					t.Errorf("job %s: state %s exit %v node %s", j.ID, j.State, j.Exit, j.NodeID)
					continue
				}
				exits[j.Exit.ExitCode]++
			}
			if len(jobs) != 4 || exits[7] != 1 || exits[0] != 3 {
				t.Errorf("jobs of the session: %d with exit codes %v, want 4 (one exit 7, three exit 0): %s", len(jobs), exits, mustJSON(jobs))
			}

			// Interrupting the session cancels the job it waits for.
			after := lastSeq(c.events(se.ID, 0))
			c.call("POST", "/sessions/"+se.ID+"/messages", map[string]any{"text": shPrompt(`galactus run --no-nix -- sh -c 'echo started; exec sleep 600'; echo run_rc=$?`)}, nil)
			running := c.waitJob(se.ID, "the sleeping job to run", jobTimeout, func(j core.Job) bool {
				return j.State == core.JobRunning && strings.Contains(strings.Join(j.Argv, " "), "sleep 600")
			})
			c.await("the job's process on the node", jobTimeout, func() (bool, string) {
				return len(h.jobProcesses()) > 0, "no process under the helper's state directory"
			})
			began := time.Now()
			c.want(200, "POST", "/sessions/"+se.ID+"/interrupt", nil)
			c.waitJob(se.ID, "the job to be canceled after the session was interrupted", jobTimeout, func(j core.Job) bool {
				return j.ID == running.ID && j.State == core.JobCanceled
			})
			t.Logf("job canceled %.1fs after the interrupt", time.Since(began).Seconds())
			c.await("the job's process on the node to be gone", jobTimeout, func() (bool, string) {
				ps := h.jobProcesses()
				return len(ps) == 0, fmt.Sprint(ps)
			})
			evs := c.waitSettled(se.ID, after, turnTimeout)
			if st := c.session(se.ID).State; st != core.SessionIdle {
				t.Errorf("session after the interrupt: %s, want idle:%s", st, describeEvents(lastN(evs, 8)))
			}
			// And it still works.
			if out := c.agentSh(se.ID, "galactus run --no-nix -- echo alive"); !strings.Contains(out, "alive") {
				t.Errorf("run after an interrupted turn: %s", out)
			}
		})
	}
}

// Scenario 15: build on the node, bring the result back, hand it to the user.
func TestFetchAndArtifacts(t *testing.T) {
	s := newStack(t, Opts{Sandbox: haveBwrap})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Build"})
	s.startHelper(c, "bench")
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)

	out := c.agentSh(se.ID, `
galactus run --no-nix -- sh -c 'mkdir -p dist/sub && head -c 5242880 /dev/urandom > dist/app.bin && echo small > dist/sub/note.txt && echo remote=$(sha256sum dist/app.bin | cut -d" " -f1)'
echo run_rc=$?
test -e dist/app.bin && echo before_fetch=present || echo before_fetch=absent
galactus fetch dist/app.bin; echo fetch_rc=$?
echo local=$(sha256sum dist/app.bin | cut -d' ' -f1)
echo size=$(stat -c %s dist/app.bin)
galactus fetch dist out-dir; echo fetch_dir_rc=$?
echo note=$(cat out-dir/sub/note.txt 2>/dev/null || cat out-dir/dist/sub/note.txt 2>/dev/null)
galactus fetch dist/missing.bin 2>/dev/null; echo fetch_missing_rc=$?
galactus artifact dist/app.bin; echo artifact_rc=$?
galactus artifact --name notes.txt out-dir/sub/note.txt 2>/dev/null || galactus artifact --name notes.txt out-dir/dist/sub/note.txt; echo artifact2_rc=$?
galactus artifacts; echo artifacts_rc=$?
`)
	if field(out, "run_rc") != "0" || field(out, "before_fetch") != "absent" {
		t.Fatalf("building on the node: %s", out)
	}
	remote := field(out, "remote")
	if field(out, "fetch_rc") != "0" || remote == "" || field(out, "local") != remote || field(out, "size") != "5242880" {
		t.Errorf("`galactus fetch` did not bring the 5 MiB file back intact: %s", out)
	}
	if field(out, "fetch_dir_rc") != "0" || field(out, "note") != "small" {
		t.Errorf("`galactus fetch` of a directory: %s", out)
	}
	if rc := field(out, "fetch_missing_rc"); rc == "0" || rc == "" {
		t.Errorf("`galactus fetch` of a file that does not exist exits %q", rc)
	}
	if field(out, "artifact_rc") != "0" || field(out, "artifact2_rc") != "0" || field(out, "artifacts_rc") != "0" {
		t.Errorf("`galactus artifact`: %s", out)
	}

	// The user sees and downloads it.
	var arts []map[string]any
	c.call("GET", "/sessions/"+se.ID+"/artifacts", nil, &arts)
	names := map[string]bool{}
	for _, a := range arts {
		if n, ok := a["name"].(string); ok {
			names[n] = true
		}
	}
	if len(arts) != 2 || !names["app.bin"] || !names["notes.txt"] {
		t.Fatalf("GET artifacts: %s", mustJSON(arts))
	}
	res, err := c.request(t.Context(), "GET", "/sessions/"+se.ID+"/artifacts/app.bin", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	n, err := io.Copy(hash, res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("artifact download: status %d, %v", res.StatusCode, err)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != remote || n != 5242880 {
		t.Errorf("the downloaded artifact (%d bytes, sha256 %s) is not what the node built (sha256 %s)", n, got, remote)
	}
	if cd := res.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") || !strings.Contains(cd, "app.bin") {
		t.Errorf("artifact Content-Disposition %q, want an attachment named app.bin", cd)
	}
	if ct := res.Header.Get("Content-Type"); ct != "application/octet-stream" || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("artifact Content-Type %q nosniff %q", ct, res.Header.Get("X-Content-Type-Options"))
	}
	// Range requests work (resuming a download on a phone).
	res, err = c.request(t.Context(), "GET", "/sessions/"+se.ID+"/artifacts/app.bin", nil, map[string]string{"Range": "bytes=1048576-1048591"})
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 206 || len(part) != 16 {
		t.Errorf("range request on an artifact: status %d, %d bytes; want 206 and 16", res.StatusCode, len(part))
	}
	c.want(404, "GET", "/sessions/"+se.ID+"/artifacts/nope.bin", nil)
	// Not without a login.
	if code, _ := s.newClient().try("GET", "/sessions/"+se.ID+"/artifacts/app.bin", nil, nil); code != 401 {
		t.Errorf("artifact download without login: status %d, want 401", code)
	}
}

// Scenario 13: the network between helper and control plane drops while a
// job runs.
func TestNetworkBlip(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Blip"})

	// The helper reaches the control plane through a proxy the test can cut.
	proxy := newTCPProxy(t, s.nodeAddr)
	h := s.enrolHelper(c, "far", "https://"+proxy.addr())
	h.Start()
	h.waitOnline(c)

	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)

	const lines = 80
	after := lastSeq(c.events(se.ID, 0))
	c.call("POST", "/sessions/"+se.ID+"/messages", map[string]any{"text": shPrompt(fmt.Sprintf(
		`galactus run --no-nix -- sh -c 'i=0; while [ $i -lt %d ]; do echo line-$i; i=$((i+1)); sleep 0.1; done; echo finished' > $HOME/blip.out 2> $HOME/blip.err
echo run_rc=$?
echo "count=$(grep -c ^line- $HOME/blip.out)"
echo "uniq=$(grep ^line- $HOME/blip.out | sort -u | wc -l)"
echo "ordered=$(grep ^line- $HOME/blip.out | cut -d- -f2 | sort -n -c 2>&1 | wc -l)"
echo "finished=$(grep -c ^finished $HOME/blip.out)"
echo "stderr=$(cat $HOME/blip.err | tr '\n' '|')"`, lines))}, nil)

	job := c.waitJob(se.ID, "the job to run", jobTimeout, func(j core.Job) bool { return j.State == core.JobRunning })
	c.await("some output of the job", jobTimeout, func() (bool, string) {
		log := c.jobLog(job.ID)
		return strings.Contains(log, "line-10\n"), clip(log, 200)
	})

	// The network goes away for a while: both ends see their connection die
	// and the helper cannot reconnect.
	conns := proxy.connections()
	proxy.block()
	h.waitOffline(c)
	during := c.waitJob(se.ID, "the job after the drop", jobTimeout, func(j core.Job) bool { return j.ID == job.ID })
	if during.State != core.JobRunning {
		t.Errorf("job state while its node is unreachable: %s (%s); a job survives a short drop", during.State, during.Detail)
	}
	time.Sleep(1500 * time.Millisecond) // the outage itself; nothing to wait for
	c.call("GET", "/jobs/"+job.ID, nil, &during)
	t.Run("job-says-its-node-is-unreachable", func(t *testing.T) {
		finding(t, during.State == core.JobRunning && during.Detail == "", "nodes",
			"while the node of a running job is disconnected (1.5 s into the outage, node shown offline) the job is still listed as plain \"running\" with an empty detail; core.Job.Detail is documented to say \"node lost, waiting for it to reconnect\", so the UI cannot tell the user why output stopped")
		if during.Detail == "" {
			t.Errorf("job during the outage: %s", mustJSON(during))
		}
	})
	proxy.unblock()
	h.waitOnline(c)
	if proxy.connections() == conns {
		t.Fatalf("the helper did not open a new connection after the drop")
	}

	evs := c.waitSettled(se.ID, after, 90*time.Second)
	out, _ := shOutput(evs)
	if field(out, "run_rc") != "0" {
		t.Errorf("`galactus run` across a network drop: exit %q\n%s", field(out, "run_rc"), out)
	}
	if field(out, "count") != strconv.Itoa(lines) || field(out, "uniq") != strconv.Itoa(lines) || field(out, "ordered") != "0" || field(out, "finished") != "1" {
		t.Errorf("output of the job across a network drop is not complete, unique and ordered (want %d lines): %s", lines, out)
	}
	// The stored log agrees with what the agent saw.
	log := c.jobLog(job.ID)
	var want strings.Builder
	for i := 0; i < lines; i++ {
		fmt.Fprintf(&want, "line-%d\n", i)
	}
	want.WriteString("finished\n")
	if log != want.String() {
		t.Errorf("stored job log across a network drop differs from what the job printed: %d bytes, want %d; first lines: %q", len(log), want.Len(), clip(log, 300))
	}
	final := c.waitJob(se.ID, "the job to end", jobTimeout, func(j core.Job) bool { return j.ID == job.ID && j.State == core.JobDone })
	if final.Exit == nil || final.Exit.ExitCode != 0 {
		t.Errorf("job exit after the drop: %s", mustJSON(final))
	}
}

// `galactus doctor` is what an agent runs when something is odd. On a stack
// where everything is configured and a node is online it must find nothing.
func TestDoctor(t *testing.T) {
	s := newStack(t, Opts{Preview: true, Sandbox: haveBwrap})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Doctor", CreateRemote: true})
	s.startHelper(c, "bench")
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)
	out := c.agentSh(se.ID, `galactus doctor; echo doctor_rc=$?; galactus --help > /dev/null; echo help_rc=$?; galactus nonsense 2>/dev/null; echo unknown_rc=$?`)
	t.Logf("galactus doctor:\n%s", out)
	if field(out, "doctor_rc") != "0" {
		t.Errorf("`galactus doctor` reports problems on a healthy stack (exit %s)", field(out, "doctor_rc"))
	}
	if field(out, "help_rc") != "0" || field(out, "unknown_rc") != "2" {
		t.Errorf("`galactus --help` / unknown command exit codes: %s", out)
	}
}

// The default `galactus run`, without --no-nix, enters the project's Nix
// devShell. For a project Galactus created that is its starter flake, which
// makes nix fetch nixpkgs: the test needs the network (or a warm store) and
// minutes, so it only runs when asked for with GALACTUS_E2E_NIX=1.
func TestRunInProjectFlake(t *testing.T) {
	if os.Getenv("GALACTUS_E2E_NIX") == "" {
		t.Skip("needs nix and the network; set GALACTUS_E2E_NIX=1 to run it")
	}
	s := newStack(t, Opts{Sandbox: haveBwrap})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Flake"})
	s.startHelper(c, "bench")
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)
	began := time.Now()
	after := lastSeq(c.events(se.ID, 0))
	c.call("POST", "/sessions/"+se.ID+"/messages", map[string]any{"text": shPrompt(`cat flake.nix; galactus run -- sh -c 'echo in-devshell; echo "IN_NIX_SHELL=$IN_NIX_SHELL"' 2>&1; echo run_rc=$?`)}, nil)
	evs := c.waitSettled(se.ID, after, 15*time.Minute)
	out, _ := shOutput(evs)
	t.Logf("first `galactus run` in the starter flake took %v:\n%s", time.Since(began).Round(time.Second), out)
	if field(out, "run_rc") != "0" || !strings.Contains(out, "in-devshell") || field(out, "IN_NIX_SHELL") == "" {
		t.Errorf("`galactus run` in the project's devShell: exit %s", field(out, "run_rc"))
	}
}

// cgroupLimits reads what the kernel enforces on a process: the tightest
// cpu.max (in cores) and memory.max (bytes) on the path from its cgroup to
// the root, and whether it is frozen. Zero means no limit on the path.
func cgroupLimits(pid int) (path string, cores float64, memory uint64, frozen bool, err error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return "", 0, 0, false, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, "0::"); ok {
			path = rest
		}
	}
	if path == "" {
		return "", 0, 0, false, fmt.Errorf("pid %d is in no cgroup v2 group", pid)
	}
	for p := path; p != "/" && p != "." && p != ""; p = pathpkg.Dir(p) {
		dir := "/sys/fs/cgroup" + p
		if v, e := os.ReadFile(dir + "/cpu.max"); e == nil {
			f := strings.Fields(string(v))
			if len(f) == 2 && f[0] != "max" {
				q, _ := strconv.ParseFloat(f[0], 64)
				per, _ := strconv.ParseFloat(f[1], 64)
				if per > 0 && (cores == 0 || q/per < cores) {
					cores = q / per
				}
			}
		}
		if v, e := os.ReadFile(dir + "/memory.max"); e == nil {
			if s := strings.TrimSpace(string(v)); s != "max" {
				n, _ := strconv.ParseUint(s, 10, 64)
				if memory == 0 || n < memory {
					memory = n
				}
			}
		}
		if v, e := os.ReadFile(dir + "/cgroup.freeze"); e == nil && strings.TrimSpace(string(v)) == "1" {
			frozen = true
		}
	}
	return path, cores, memory, frozen, nil
}

// Requirement R7.3: the user changes how much the agent may use on a node
// while a job runs, and the kernel enforces it without restarting the job.
func TestLiveLimits(t *testing.T) {
	s := newStack(t, Opts{Sandbox: haveBwrap})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Limits"})
	h := s.startHelper(c, "bench")
	n := h.waitOnline(c)
	if !n.Capabilities.HardLimits {
		t.Skipf("the helper reports no kernel-enforced limits on this machine (%v)", n.Capabilities.Notes)
	}
	c.want(200, "PUT", "/nodes/"+h.NodeID+"/limits", proto.Limits{Cores: 2, MemoryBytes: 2 << 30})
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)
	jobID := field(c.agentSh(se.ID, `JOB=$(galactus run --detach --no-nix -- sleep 300); echo job=$JOB`), "job")
	if jobID == "" {
		t.Fatalf("no job started")
	}
	defer func() {
		c.try("POST", "/jobs/"+jobID+"/cancel", nil, nil)
		c.await("the job's process to be gone", jobTimeout, func() (bool, string) {
			ps := h.jobProcesses()
			return len(ps) == 0, fmt.Sprint(ps)
		})
	}()
	pid := 0
	c.await("the job's process on the node", jobTimeout, func() (bool, string) {
		for _, p := range h.jobProcesses() {
			if strings.HasSuffix(p.cmdline, "sleep 300") && !strings.Contains(p.cmdline, "galactus-node") {
				pid = p.pid
				return true, ""
			}
		}
		return false, fmt.Sprint(h.jobProcesses())
	})
	path, cores, mem, _, err := cgroupLimits(pid)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("job process %d runs in cgroup %s: %.2f cores, %d MiB", pid, path, cores, mem>>20)
	if cores == 0 || cores > 2.001 || mem == 0 || mem > 2<<30 {
		t.Errorf("node limits 2 cores / 2 GiB, the job's cgroup enforces %.2f cores / %d MiB (0 = unlimited)", cores, mem>>20)
	}

	// Lowered while the job runs.
	c.want(200, "PUT", "/nodes/"+h.NodeID+"/limits", proto.Limits{Cores: 0.5, MemoryBytes: 1 << 30})
	waitLimits := func(what string, ok func(cores float64, mem uint64, frozen bool) bool) {
		t.Helper()
		// The kernel's files are the only place to see this; no event.
		deadline := time.Now().Add(15 * time.Second)
		for {
			_, cores, mem, frozen, err := cgroupLimits(pid)
			if err != nil {
				t.Fatalf("%s: the job's process is gone (limits must apply without restarting it): %v", what, err)
			}
			if ok(cores, mem, frozen) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: 15 s after the change the job's cgroup enforces %.2f cores / %d MiB, frozen=%v", what, cores, mem>>20, frozen)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	waitLimits("limits lowered to 0.5 cores / 1 GiB", func(cores float64, mem uint64, _ bool) bool {
		return cores > 0 && cores <= 0.501 && mem > 0 && mem <= 1<<30
	})
	// Paused: running jobs freeze.
	c.want(200, "PUT", "/nodes/"+h.NodeID+"/limits", proto.Limits{Cores: 0.5, MemoryBytes: 1 << 30, Paused: true})
	waitLimits("node paused", func(_ float64, _ uint64, frozen bool) bool { return frozen })
	c.want(200, "PUT", "/nodes/"+h.NodeID+"/limits", proto.Limits{Cores: 3, MemoryBytes: 4 << 30})
	waitLimits("node resumed with 3 cores / 4 GiB", func(cores float64, mem uint64, frozen bool) bool {
		return !frozen && cores > 2.9 && cores <= 3.001 && mem > 3<<30 && mem <= 4<<30
	})
	if !processAlive(pid) {
		t.Errorf("the job's process did not survive the limit changes")
	}
	var job core.Job
	c.call("GET", "/jobs/"+jobID, nil, &job)
	if job.State != core.JobRunning {
		t.Errorf("job state after the limit changes: %s (%s)", job.State, job.Detail)
	}
}
