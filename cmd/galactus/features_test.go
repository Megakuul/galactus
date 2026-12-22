package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agentapi"
	"github.com/megakuul/galactus/internal/agentapi/agentapitest"
	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func contains(t *testing.T, what, s string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(s, w) {
			t.Errorf("%s lacks %q:\n%s", what, w, s)
		}
	}
}

// ---------------------------------------------------------------- queue

func TestRunQueueNoticeAndTimeout(t *testing.T) {
	busy := workstation()
	busy.Load.JobCores = 16
	h := newHarness(t, busy, laptop())
	h.nodes.Block = make(chan struct{})

	start := time.Now()
	code, out, errOut := h.run(t, "run", "--queue-timeout", "150ms", "--", "make")
	if code != wire.ExitNoCapacity || out != "" {
		t.Fatalf("exit %d stdout %q stderr %s", code, out, errOut)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("gave up only after %s", time.Since(start))
	}
	contains(t, "stderr", errOut, "galactus: gave up waiting: no machine became free within 150ms", "workstation is busy (0 of 16 cores", "laptop is offline", "the job did not run")
	if len(h.nodes.Placed()) != 0 {
		t.Fatal("a job ran")
	}

	// Without a timeout it waits, and says for what.
	inv := h.app("", false)
	done := make(chan int)
	go func() { done <- inv.a.main([]string{"run", "--", "make"}) }()
	waitFor(t, "queue notice", func() bool {
		return strings.Contains(inv.stderr.String(), "galactus: queued: waiting for a machine that fits: workstation is busy")
	})
	close(h.nodes.Block)
	if code := <-done; code != 0 {
		t.Fatalf("exit %d after the queue: %s", code, inv.stderr.String())
	}
}

// ---------------------------------------------------------------- matrix

func TestMatrix(t *testing.T) {
	h := newHarness(t, workstation(), winvm(), laptop())
	h.nodes.SetScript(func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		if j.Job().NodeID == "n3" {
			j.Stdout("FAIL pkg/fs ")
			j.Stdout("(path separator)\n")
			j.Stderr("exit status 1\n")
			j.Exit(1)
			return
		}
		j.Stdout("ok pkg/fs\nok pkg/net")
	})
	code, out, errOut := h.run(t, "matrix", "--os", "linux,windows,darwin", "-e", "CI=1", "--", "go", "test", "./...")
	if code != 1 {
		t.Fatalf("exit %d, want 1\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	t.Logf("\n%s", out)
	contains(t, "stdout", out,
		"[linux]   ok pkg/fs\n", "[linux]   ok pkg/net\n", // the unterminated last line is completed
		"[windows] FAIL pkg/fs (path separator)\n",
	)
	contains(t, "stderr", errOut, "[windows] exit status 1\n", "[linux]   galactus: running on workstation\n", "[darwin]  galactus: no machine can run this job", "[darwin]    laptop: offline")
	rows := map[string][]string{}
	for _, l := range strings.Split(out, "\n") {
		f := regexp.MustCompile(`\s{2,}`).Split(strings.TrimSpace(l), -1)
		if len(f) == 4 {
			rows[f[0]] = f
		}
	}
	if strings.Join(rows["MATRIX"], "|") != "MATRIX|RESULT|MACHINE|TIME" || rows["linux"][1] != "ok" || rows["linux"][2] != "workstation" ||
		rows["windows"][1] != "exit 1" || rows["windows"][2] != "winvm" || rows["darwin"][1] != "no machine" || rows["darwin"][2] != "-" {
		t.Fatalf("summary %v", rows)
	}
	var oses []string
	for _, r := range h.nodes.Reqs() {
		oses = append(oses, r.Needs.OS)
		if r.Env["CI"] != "1" || strings.Join(r.Argv, " ") != "go test ./..." {
			t.Fatalf("request %+v", r)
		}
	}
	if len(oses) != 3 {
		t.Fatalf("requests for %v", oses)
	}

	// All green, on machines named directly.
	h.nodes.SetScript(nil)
	if code, out, _ := h.run(t, "matrix", "-q", "--on", "workstation,winvm", "--", "true"); code != 0 || !strings.Contains(out, "winvm") {
		t.Fatalf("all ok: exit %d\n%s", code, out)
	}
	// No command failed, but one found no machine.
	if code, _, _ := h.run(t, "matrix", "-q", "--os", "linux,darwin", "--", "true"); code != wire.ExitNoCapacity {
		t.Fatalf("missing machine only: exit %d", code)
	}
	for _, args := range [][]string{{"matrix", "--", "true"}, {"matrix", "--os", "linux,linux", "--", "true"}, {"matrix", "--os", "linux"}} {
		if code, _, _ := h.run(t, args...); code != wire.ExitUsage {
			t.Errorf("%v: exit %d, want usage", args, code)
		}
	}
}

// ---------------------------------------------------------------- tty

type fakeTerm struct {
	mu         sync.Mutex
	cols, rows int
	raw        int // times raw mode was entered minus times it was left
	entered    int
	resized    chan struct{}
}

func (f *fakeTerm) Size() (int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cols, f.rows, nil
}

func (f *fakeTerm) Raw() (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.raw++
	f.entered++
	return func() {
		f.mu.Lock()
		f.raw--
		f.mu.Unlock()
	}, nil
}

func (f *fakeTerm) Resized() (<-chan struct{}, func()) { return f.resized, func() {} }

func (f *fakeTerm) state() (raw, entered int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.raw, f.entered
}

func TestRunTTY(t *testing.T) {
	h := newHarness(t, workstation())
	h.nodes.SetScript(func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		j.Stdout("$ ")
		j.Stdout(string(j.ReadAllStdin()))
	})
	term := &fakeTerm{cols: 90, rows: 25, resized: make(chan struct{}, 1)}
	pr, pw := io.Pipe()
	inv := h.app("", false) // a terminal on stdin is not "piped input"
	inv.a.stdin = pr
	inv.a.tty = term
	done := make(chan int)
	go func() { done <- inv.a.main([]string{"run", "-t", "--", "bash"}) }()
	waitFor(t, "prompt", func() bool { return inv.stdout.String() == "$ " })
	job := h.nodes.AllJobs()[0]
	if raw, _ := term.state(); raw != 1 {
		t.Fatal("the terminal is not in raw mode while the job runs")
	}
	if got := job.Sizes(); len(got) != 1 || got[0] != [2]int{90, 25} {
		t.Fatalf("initial size %v", got)
	}
	term.mu.Lock()
	term.cols, term.rows = 132, 43
	term.mu.Unlock()
	term.resized <- struct{}{}
	waitFor(t, "resize", func() bool { return len(job.Sizes()) == 2 })
	if got := job.Sizes()[1]; got != [2]int{132, 43} {
		t.Fatalf("resize %v", got)
	}
	pw.Write([]byte("ls\x03\r"))
	pw.Close()
	if code := <-done; code != 0 {
		t.Fatalf("exit %d: %s", code, inv.stderr.String())
	}
	if inv.stdout.String() != "$ ls\x03\r" {
		t.Fatalf("stdout %q", inv.stdout.String())
	}
	if raw, entered := term.state(); raw != 0 || entered != 1 {
		t.Fatalf("terminal left in raw mode (%d) or entered %d times", raw, entered)
	}
	if r := h.nodes.Reqs()[0]; !r.TTY || r.TTYCols != 90 || r.TTYRows != 25 {
		t.Fatalf("the job request lacks the TTY or its 90x25 size: %+v", r)
	}

	// The normal case for an agent: no terminal at all. -t still works.
	code, out, errOut := h.run(t, "run", "-t", "-q", "--", "bash")
	if code != 0 || out != "$ " || errOut != "" {
		t.Fatalf("-t without a terminal: %d %q %q", code, out, errOut)
	}
	if !h.nodes.Reqs()[1].TTY || len(h.nodes.AllJobs()[1].Sizes()) != 0 {
		t.Fatal("-t without a terminal must ask for a TTY and leave its size alone")
	}
	if code, _, _ := h.run(t, "run", "-t", "--detach", "--", "bash"); code != wire.ExitUsage {
		t.Fatalf("-t with --detach: %d", code)
	}
}

// ---------------------------------------------------------------- previews

func TestPreviewCommands(t *testing.T) {
	h := newHarness(t, workstation())
	h.nodes.Listening = map[int]bool{3000: true}
	h.nodes.SetScript(func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		<-j.Canceled()
	})
	_, out, _ := h.run(t, "run", "--detach", "-q", "--", "serve")
	job := strings.TrimSpace(out)
	defer h.run(t, "cancel", job)

	code, out, errOut := h.run(t, "preview", "--job", job, "--port", "3000")
	if code != 0 || errOut != "" {
		t.Fatalf("preview: %d %q %q", code, out, errOut)
	}
	u := strings.TrimSpace(out)
	if !regexp.MustCompile(`^https://[a-z0-9]+\.preview\.example\.com/$`).MatchString(u) {
		t.Fatalf("URL %q", u)
	}
	code, out, _ = h.run(t, "previews")
	if code != 0 {
		t.Fatal(code)
	}
	contains(t, "previews", out, u, "workstation", "3000", job)
	var list []wire.PreviewView
	_, out, _ = h.run(t, "previews", "--json")
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list) != 1 || list[0].URL != u {
		t.Fatalf("previews --json: %v %s", err, out)
	}
	if _, out, _ := h.run(t, "status"); !strings.Contains(out, u) {
		t.Fatalf("status lacks the preview:\n%s", out)
	}
	if code, _, _ := h.run(t, "preview", "--close", "nope"); code != wire.ExitNotFound {
		t.Fatalf("closing an unknown preview: %d", code)
	}
	if code, out, _ := h.run(t, "preview", "--close", list[0].ID); code != 0 || !strings.Contains(out, "closed preview "+list[0].ID) {
		t.Fatalf("close: %d %q", code, out)
	}
	if _, out, _ := h.run(t, "previews"); out != "no previews in this session\n" {
		t.Fatalf("after close: %q", out)
	}
	if code, _, _ := h.run(t, "preview"); code != wire.ExitUsage {
		t.Fatalf("preview without --port: %d", code)
	}

	h.previews.Domain = ""
	code, out, errOut = h.run(t, "preview", "--port", "3000")
	if code != wire.ExitUnavailable || out != "" {
		t.Fatalf("no preview domain: %d %q", code, out)
	}
	contains(t, "stderr", errOut, "no preview domain configured", "galactus screenshot", "test target")
}

// ---------------------------------------------------------------- deploy

func scripted(err error, lines ...string) agentapitest.DeployScript {
	return func(d *agentapitest.Deploy) error {
		d.State(core.DeployBuilding)
		for _, l := range lines {
			d.Log(l)
		}
		d.State(core.DeployActivating)
		return err
	}
}

func TestDeploy(t *testing.T) {
	h := newHarness(t, workstation())
	h.deploys.Script = scripted(nil, "building nixosConfigurations.staging", "activating", "health check passed")

	code, out, errOut := h.run(t, "deploy", "staging")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	if out != "building nixosConfigurations.staging\nactivating\nhealth check passed\n" {
		t.Fatalf("the log on stdout: %q", out)
	}
	contains(t, "stderr", errOut, "commit 0123456789ab to staging (test)", "galactus: LIVE: staging runs commit 0123456789ab")
	req := h.deploys.Requests()[0]
	if req.Ref != h.head || req.SessionID != "s1" || req.ProjectID != "p1" || req.SkipBackup {
		t.Fatalf("request %+v", req)
	}

	// Uncommitted work is not deployed, and the agent is told which.
	h.dirty = " M cmd/app/main.go\n?? notes.txt\n"
	code, out, errOut = h.run(t, "deploy", "prod")
	if code != wire.ExitUsage || out != "" || len(h.deploys.Requests()) != 1 {
		t.Fatalf("dirty tree: exit %d, %d requests\n%s", code, len(h.deploys.Requests()), errOut)
	}
	contains(t, "stderr", errOut, "would NOT be part of the deployment of 0123456789ab", "   M cmd/app/main.go\n", "  ?? notes.txt\n", "--allow-dirty", "Nothing was deployed")
	code, _, errOut = h.run(t, "deploy", "prod", "--allow-dirty")
	if code != 0 || len(h.deploys.Requests()) != 2 {
		t.Fatalf("--allow-dirty: exit %d\n%s", code, errOut)
	}
	contains(t, "stderr", errOut, "WITHOUT these uncommitted changes", "notes.txt", "to prod (production)")
	// A named ref is deployed whatever the tree looks like.
	if code, _, _ = h.run(t, "deploy", "staging", "--ref", "v1.2", "--attr", "web"); code != 0 {
		t.Fatalf("--ref: exit %d", code)
	}
	if req := h.deploys.Requests()[2]; req.Ref != "v1.2" || req.FlakeAttr != "web" {
		t.Fatalf("request %+v", req)
	}
	h.dirty = ""

	// Agents cannot skip the backup before a deploy.
	if code, _, errOut := h.run(t, "deploy", "prod", "--no-backup"); code != wire.ExitUsage || !strings.Contains(errOut, "no-backup") {
		t.Fatalf("--no-backup: %d %q", code, errOut)
	}
	if code, _, _ := h.run(t, "deploy", "nowhere"); code != wire.ExitNotFound {
		t.Fatalf("unknown target: %d", code)
	}
	if code, _, _ := h.run(t, "deploy"); code != wire.ExitUsage {
		t.Fatalf("no target: %d", code)
	}
	h.head = ""
	if code, _, errOut := h.run(t, "deploy", "staging"); code != wire.ExitUsage || !strings.Contains(errOut, "Commit first") {
		t.Fatalf("no commit yet: %d %q", code, errOut)
	}
	h.head = "0123456789abcdef0123456789abcdef01234567"

	// Each way of failing has its exit code, its reason and the log's end.
	for _, tc := range []struct {
		err   string
		code  int
		wants []string
	}{
		{"nixos-rebuild build failed: error: attribute 'web' missing", wire.ExitDeployFailed, []string{"galactus: FAILED after", "staging still runs what it ran before", "fix the cause, commit, and deploy again"}},
		{"the health check failed 5 times; the target runs the previous system /nix/store/old again", wire.ExitDeployReverted, []string{"galactus: REVERTED", "went back to the previous system by itself"}},
		{"REVERT FAILED (exit 1): the target runs /nix/store/new, not the previous system /nix/store/old. It needs attention", wire.ExitDeployAttention, []string{"could not be confirmed", "tell the user"}},
	} {
		var lines []string
		for i := 1; i <= 40; i++ {
			lines = append(lines, fmt.Sprintf("build line %d", i))
		}
		h.deploys.Script = scripted(errors.New(tc.err), lines...)
		code, out, errOut := h.run(t, "deploy", "staging")
		if code != tc.code {
			t.Errorf("%q: exit %d, want %d\n%s", tc.err, code, tc.code, errOut)
		}
		if strings.Count(out, "\n") != 40 {
			t.Errorf("stdout has %d log lines", strings.Count(out, "\n"))
		}
		contains(t, "stderr", errOut, append(tc.wants, "galactus: reason: "+tc.err, "last 15 log lines", "  build line 26\n", "  build line 40\n")...)
		if strings.Contains(errOut, "build line 25\n") {
			t.Errorf("more than the last lines repeated:\n%s", errOut)
		}
	}

	// A rejection by the control plane is printed as it is.
	h.deploys.DeployErr = fmt.Errorf("%w: galactus.json: targets.staging.health_check.retries: must be 1 to 20", core.ErrInvalid)
	code, _, errOut = h.run(t, "deploy", "staging")
	if code != wire.ExitUsage || !strings.Contains(errOut, "targets.staging.health_check.retries: must be 1 to 20") {
		t.Fatalf("rejection: %d %q", code, errOut)
	}
	h.deploys.DeployErr = errors.New("the host key of staging changed: pinned SHA256:aaa, the server presents SHA256:bbb")
	code, _, errOut = h.run(t, "deploy", "staging")
	if code != wire.ExitFailure || !strings.Contains(errOut, "pinned SHA256:aaa, the server presents SHA256:bbb") {
		t.Fatalf("host key change: %d %q", code, errOut)
	}
	h.deploys.DeployErr = nil
}

func TestDeployConflictLogsHistoryRollback(t *testing.T) {
	h := newHarness(t, workstation())
	hold := make(chan struct{})
	h.deploys.Script = func(d *agentapitest.Deploy) error {
		d.State(core.DeployBuilding)
		d.Log("building")
		<-hold
		d.Log("done: live")
		return nil
	}
	code, out, errOut := h.run(t, "deploy", "staging", "--no-wait")
	id := strings.TrimSpace(out)
	if code != 0 || id == "" || !strings.Contains(errOut, "galactus deploy-logs "+id+" -f") {
		t.Fatalf("--no-wait: %d %q %q", code, out, errOut)
	}
	// A second one while it runs: its own exit code, nothing started.
	code, out, errOut = h.run(t, "deploy", "staging")
	if code != wire.ExitConflict || out != "" {
		t.Fatalf("conflict: exit %d %q", code, out)
	}
	contains(t, "stderr", errOut, "busy", "nothing was started", "galactus deployments --target staging")
	if code, _, _ := h.run(t, "rollback", "staging"); code != wire.ExitNotFound && code != wire.ExitConflict {
		t.Fatalf("rollback while deploying: %d", code)
	}

	// Without -f: what there is so far.
	code, out, errOut = h.run(t, "deploy-logs")
	if code != 0 || out != "building\n" || !strings.Contains(errOut, "still running (building)") {
		t.Fatalf("deploy-logs: %d %q %q", code, out, errOut)
	}
	code, out, _ = h.run(t, "deployments")
	if code != 0 {
		t.Fatal(code)
	}
	contains(t, "deployments", out, id, "staging", "building", "0123456789ab", "you")

	inv := h.app("", false)
	done := make(chan int)
	go func() { done <- inv.a.main([]string{"deploy-logs", "-f", id}) }()
	waitFor(t, "followed log", func() bool { return strings.Contains(inv.stdout.String(), "building\n") })
	if !h.srv.Active("s1") {
		t.Fatal("following a deployment does not count as active")
	}
	close(hold)
	if code := <-done; code != 0 || inv.stdout.String() != "building\ndone: live\n" || !strings.Contains(inv.stderr.String(), "LIVE") {
		t.Fatalf("deploy-logs -f: %d %q %q", code, inv.stdout.String(), inv.stderr.String())
	}

	// Interrupting the follower leaves the deployment alone.
	hold2 := make(chan struct{})
	h.deploys.Script = func(d *agentapitest.Deploy) error {
		d.Log("building")
		<-hold2
		return nil
	}
	inv = h.app("", false)
	go func() { done <- inv.a.main([]string{"deploy", "prod"}) }()
	waitFor(t, "log", func() bool { return strings.Contains(inv.stdout.String(), "building\n") })
	inv.signals <- os.Interrupt
	if code := <-done; code != wire.ExitSIGINT || !strings.Contains(inv.stderr.String(), "The deployment continues and cannot be canceled") {
		t.Fatalf("interrupt: %d %q", code, inv.stderr.String())
	}
	close(hold2)
	waitFor(t, "prod live", func() bool {
		_, out, _ := h.run(t, "deployments", "--target", "prod")
		return strings.Contains(out, "live")
	})

	h.deploys.Script = scripted(nil, "switching back")
	code, out, errOut = h.run(t, "rollback", "staging")
	if code != 0 || out != "switching back\n" || !strings.Contains(errOut, "ROLLED BACK: staging runs the previous system again") {
		t.Fatalf("rollback: %d %q %q", code, out, errOut)
	}
	if code, _, _ := h.run(t, "deploy-logs", "nope"); code != wire.ExitNotFound {
		t.Fatalf("unknown deployment: %d", code)
	}
	var ds []wire.DeploymentView
	_, out, _ = h.run(t, "deployments", "--json", "--target", "staging")
	if err := json.Unmarshal([]byte(out), &ds); err != nil || len(ds) != 2 || ds[0].Outcome != wire.OutcomeRolledBack || !ds[0].ByThisSession {
		t.Fatalf("deployments --json: %v %s", err, out)
	}
}

func TestTargetsTable(t *testing.T) {
	h := newHarness(t, workstation())
	h.deploys.AddTarget(core.DeployTarget{ID: "t3", Name: "fresh", Kind: core.TargetTest, Host: "10.0.0.9"})
	h.deploys.Backups = map[string]core.BackupStatus{"t1": {Configured: true, LastSuccess: time.Now().Add(-3 * time.Hour)}}
	h.deploys.Info = map[string]core.TargetInfo{"t2": {Error: "ssh: connection timed out"}}
	if code, _, _ := h.run(t, "deploy", "staging"); code != 0 {
		t.Fatal(code)
	}
	h.deploys.Script = scripted(errors.New("build failed: syntax error"))
	h.run(t, "deploy", "staging")

	code, out, _ := h.run(t, "targets")
	if code != 0 {
		t.Fatal(code)
	}
	t.Logf("\n%s", out)
	rows := map[string][]string{}
	for _, l := range strings.Split(out, "\n") {
		f := regexp.MustCompile(`\s{2,}`).Split(strings.TrimSpace(l), -1)
		rows[f[0]] = f
	}
	if got := strings.Join(rows["NAME"], "|"); got != "NAME|KIND|HOST|SYSTEM|RUNNING|EXEC|BACKUP" {
		t.Fatalf("header %q", got)
	}
	st := rows["staging"]
	if len(st) != 7 || st[1] != "test" || st[2] != "staging.example.com" || st[3] != "x86_64-linux NixOS 26.11" || !regexp.MustCompile(`^0123456789ab live \d+s ago$`).MatchString(st[4]) || st[5] != "yes" || st[6] != "3h ago" {
		t.Fatalf("staging row %q", st)
	}
	if pr := rows["prod"]; pr[1] != "production" || pr[3] != "unreachable" || pr[4] != "nothing of this project" || pr[5] != "no" {
		t.Fatalf("prod row %q", pr)
	}
	if fr := rows["fresh"]; fr[3] != "not ready" {
		t.Fatalf("fresh row %q", fr)
	}
	contains(t, "notes", out,
		"note: fresh: never checked by the user",
		"note: prod: cannot be reached: ssh: connection timed out",
		"note: staging: the latest deployment (", "did not go live: build failed: syntax error")

	var ts []wire.TargetView
	_, out, _ = h.run(t, "targets", "--json", "--no-check")
	if err := json.Unmarshal([]byte(out), &ts); err != nil || len(ts) != 3 || ts[2].Checked || ts[2].Current == nil {
		t.Fatalf("targets --json: %v %s", err, out)
	}
	contains(t, "json field names", out, `"name"`, `"kind"`, `"host"`, `"allow_exec"`, `"ready"`, `"current"`, `"backup"`, `"outcome"`, `"commit"`)
}

func TestExecCommand(t *testing.T) {
	h := newHarness(t, workstation())
	h.deploys.ExecFn = func(tg core.DeployTarget, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		in, _ := io.ReadAll(stdin)
		fmt.Fprintf(stdout, "%s|%s|%s", tg.Name, strings.Join(argv, ","), in)
		fmt.Fprint(stderr, "unit app.service is failed\n")
		return 3, nil
	}
	inv := h.app("piped", true)
	code := inv.a.main([]string{"exec", "staging", "--", "systemctl", "status", "--no-pager", "app"})
	if code != 3 || inv.stdout.String() != "staging|systemctl,status,--no-pager,app|piped" || inv.stderr.String() != "unit app.service is failed\n" {
		t.Fatalf("exec: %d %q %q", code, inv.stdout.String(), inv.stderr.String())
	}
	// Without piped input the command reads EOF instead of hanging.
	if code, out, _ := h.run(t, "exec", "staging", "--", "cat"); code != 3 || out != "staging|cat|" {
		t.Fatalf("exec without stdin: %d %q", code, out)
	}

	code, out, errOut := h.run(t, "exec", "prod", "--", "id")
	if code != wire.ExitForbidden || out != "" {
		t.Fatalf("exec on production: %d %q", code, out)
	}
	contains(t, "stderr", errOut, "target prod does not allow remote commands for agents", "galactus deploy-logs")
	if code, _, _ := h.run(t, "exec", "nowhere", "--", "id"); code != wire.ExitNotFound {
		t.Fatalf("unknown target: %d", code)
	}
	if code, _, _ := h.run(t, "exec", "staging"); code != wire.ExitUsage {
		t.Fatalf("no command: %d", code)
	}
}

func TestBackupCommands(t *testing.T) {
	h := newHarness(t, workstation())
	h.deploys.Backups = map[string]core.BackupStatus{"t1": {Configured: true, LastSuccess: time.Now().Add(-26 * time.Hour), LastError: "no active backup timer on the target"}}
	if code, _, errOut := h.run(t, "backup", "staging"); code != wire.ExitNotFound || !strings.Contains(errOut, "no deployment") {
		t.Fatalf("backup before any deployment: %d %q", code, errOut)
	}
	h.run(t, "deploy", "staging")
	code, out, errOut := h.run(t, "backup", "staging")
	if code != 0 || !strings.Contains(out, "snapshot snap0001: 5M of commit 0123456789ab on staging") {
		t.Fatalf("backup: %d %q %q", code, out, errOut)
	}
	code, out, _ = h.run(t, "backups", "staging")
	if code != 0 {
		t.Fatal(code)
	}
	contains(t, "backups", out, "backups: configured, last success 26h ago", "last error: no active backup timer", "SNAPSHOT", "snap0001", "0123456789ab")
	var b wire.Backups
	_, out, _ = h.run(t, "backups", "staging", "--json")
	if err := json.Unmarshal([]byte(out), &b); err != nil || len(b.Snapshots) != 1 || !b.Status.Configured {
		t.Fatalf("backups --json: %v %s", err, out)
	}
	// Restoring is the user's action: there is no such command, and the
	// help says so.
	if code, _, _ := h.run(t, "restore", "staging", "snap0001"); code != wire.ExitUsage {
		t.Fatalf("restore exists: %d", code)
	}
	for _, cmd := range []string{"backup", "backups"} {
		if _, out, _ := h.run(t, cmd, "--help"); !strings.Contains(out, "no restore command") {
			t.Errorf("%s --help does not say that there is no restore", cmd)
		}
	}
}

// ---------------------------------------------------------------- fetch

type tarEntry struct {
	name string
	typ  byte
	data []byte
	link string
}

// fakeTar plays `tar -cf - -C DIR ./BASE` on a machine holding files.
func fakeTar(files map[string][]tarEntry) agentapitest.Script {
	return func(j *agentapitest.Job) {
		argv := j.Job().Argv
		if len(argv) != 6 || argv[0] != "tar" {
			j.Stdout("ran " + strings.Join(argv, " ") + "\n")
			return
		}
		key := filepath.ToSlash(filepath.Join(argv[4], argv[5]))
		entries, ok := files[key]
		if !ok {
			j.Stderr("tar: " + argv[5] + ": Cannot stat: No such file or directory\n")
			j.Exit(2)
			return
		}
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for _, e := range entries {
			hdr := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o755, Size: int64(len(e.data)), Linkname: e.link}
			tw.WriteHeader(hdr)
			tw.Write(e.data)
		}
		tw.Close()
		// In pieces, as a real stream arrives.
		for b := buf.Bytes(); len(b) > 0; {
			n := min(len(b), 700)
			j.Write("stdout", b[:n])
			b = b[n:]
		}
	}
}

func TestFetch(t *testing.T) {
	h := newHarness(t, workstation(), winvm())
	binary := make([]byte, 70000)
	for i := range binary {
		binary[i] = byte(i * 7)
	}
	h.nodes.SetScript(fakeTar(map[string][]tarEntry{
		"build/app": {{name: "./app", typ: tar.TypeReg, data: binary}},
		"dist": {
			{name: "./dist/", typ: tar.TypeDir},
			{name: "./dist/a.txt", typ: tar.TypeReg, data: []byte("alpha")},
			{name: "./dist/sub/", typ: tar.TypeDir},
			{name: "./dist/sub/b.bin", typ: tar.TypeReg, data: binary[:1000]},
			{name: "./dist/latest", typ: tar.TypeSymlink, link: "a.txt"},
			{name: "./dist/out", typ: tar.TypeSymlink, link: "../../outside"},
			{name: "./dist/out/planted", typ: tar.TypeReg, data: []byte("x")},
			{name: "./dist/../../evil", typ: tar.TypeReg, data: []byte("x")},
			{name: "./elsewhere", typ: tar.TypeReg, data: []byte("x")},
		},
	}))

	// Before any job there is no machine to ask.
	code, _, errOut := h.run(t, "fetch", "build/app")
	if code != wire.ExitUsage || !strings.Contains(errOut, "has not run a job yet") {
		t.Fatalf("fetch before a job: %d %q", code, errOut)
	}
	h.run(t, "run", "-q", "--on", "workstation", "--", "make")

	code, out, errOut := h.run(t, "fetch", "build/app")
	if code != 0 {
		t.Fatalf("fetch: %d %q", code, errOut)
	}
	local := filepath.Join(h.dir, "build", "app")
	got, err := os.ReadFile(local)
	if err != nil || !bytes.Equal(got, binary) || out != local+"\n" {
		t.Fatalf("fetched file: %v, %d bytes, stdout %q", err, len(got), out)
	}
	contains(t, "stderr", errOut, "galactus: fetched build/app from workstation: 1 file, 68K")
	reqs := h.nodes.Reqs()
	req := reqs[len(reqs)-1]
	if req.Needs.Node != "workstation" || req.Toolchain != proto.ToolchainNone || strings.Join(req.Argv, " ") != "tar -cf - -C build ./app" {
		t.Fatalf("fetch request %+v", req)
	}

	// A directory, to an explicit place outside the working tree.
	outside := t.TempDir()
	dest := filepath.Join(outside, "copy")
	code, out, errOut = h.run(t, "fetch", "-q", "dist/", dest)
	if code != 0 || out != dest+"\n" {
		t.Fatalf("fetch dir: %d %q %q", code, out, errOut)
	}
	contains(t, "stderr", errOut, "directory with 2 file(s)", "skipped")
	if b, _ := os.ReadFile(filepath.Join(dest, "a.txt")); string(b) != "alpha" {
		t.Fatalf("a.txt %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "sub", "b.bin")); !bytes.Equal(b, binary[:1000]) {
		t.Fatal("sub/b.bin differs")
	}
	if l, _ := os.Readlink(filepath.Join(dest, "latest")); l != "a.txt" {
		t.Fatalf("symlink %q", l)
	}
	// Nothing in the archive may land outside the destination.
	for _, p := range []string{filepath.Join(outside, "evil"), filepath.Join(filepath.Dir(outside), "evil"), filepath.Join(filepath.Dir(outside), "outside", "planted"), filepath.Join(outside, "outside", "planted"), filepath.Join(outside, "elsewhere")} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("the archive wrote outside the destination: %s", p)
		}
	}

	code, _, errOut = h.run(t, "fetch", "build/nope")
	if code != wire.ExitNotFound {
		t.Fatalf("missing file: %d", code)
	}
	contains(t, "stderr", errOut, "could not read build/nope on workstation", "Cannot stat", "--on")
	if _, err := os.Stat(filepath.Join(h.dir, "build", "nope")); err == nil {
		t.Fatal("a missing file left something behind")
	}

	// --on chooses the machine.
	h.run(t, "fetch", "-q", "--on", "winvm", "dist", dest)
	reqs = h.nodes.Reqs()
	if n := reqs[len(reqs)-1].Needs.Node; n != "winvm" {
		t.Fatalf("--on: asked %q", n)
	}

	for _, args := range [][]string{{"fetch"}, {"fetch", "/etc/passwd"}, {"fetch", "."}, {"fetch", "a", "b", "c"}} {
		if code, _, _ := h.run(t, args...); code != wire.ExitUsage {
			t.Errorf("%v: exit %d, want usage", args, code)
		}
	}
	// Outside the working tree, the destination has to be said.
	inv := h.app("", false)
	elsewhere := t.TempDir()
	inv.a.getwd = func() (string, error) { return elsewhere, nil }
	if code := inv.a.main([]string{"fetch", "dist"}); code != wire.ExitUsage || !strings.Contains(inv.stderr.String(), "not inside the git working tree") {
		t.Fatalf("fetch outside the tree: %d %q", code, inv.stderr.String())
	}
}

// `galactus run -- cat file > file` is the documented plain way.
func TestRunStdoutIsBinarySafe(t *testing.T) {
	h := newHarness(t, workstation())
	all := make([]byte, 256)
	for i := range all {
		all[i] = byte(i)
	}
	h.nodes.SetScript(func(j *agentapitest.Job) { j.Write("stdout", all) })
	inv := h.app("", false)
	if code := inv.a.main([]string{"run", "-q", "--", "cat", "build/app"}); code != 0 {
		t.Fatal(code)
	}
	if inv.stdout.String() != string(all) || inv.stderr.String() != "" {
		t.Fatalf("stdout %d bytes, stderr %q", len(inv.stdout.String()), inv.stderr.String())
	}
}

// ---------------------------------------------------------------- artifacts

func TestArtifactCommands(t *testing.T) {
	h := newHarnessWith(t, func(h *harness, d *agentapi.Deps) { d.ArtifactMaxFile, d.ArtifactMaxSession = 4096, 6000 }, workstation())
	os.WriteFile(filepath.Join(h.dir, "app"), bytes.Repeat([]byte{0, 1, 2, 3}, 500), 0o755)
	os.WriteFile(filepath.Join(h.dir, "huge"), make([]byte, 5000), 0o644)
	os.Mkdir(filepath.Join(h.dir, "dist"), 0o755)

	code, out, errOut := h.run(t, "artifact", "app", "--name", "app-v1-linux")
	if code != 0 || !regexp.MustCompile(`^stored artifact app-v1-linux \(2K, sha256 [0-9a-f]{64}\); the user can download it`).MatchString(out) {
		t.Fatalf("artifact: %d %q %q", code, out, errOut)
	}
	stored, err := h.srv.Artifacts("s1")
	if err != nil || len(stored) != 1 || stored[0].Name != "app-v1-linux" || stored[0].Size != 2000 {
		t.Fatalf("server side: %v %+v", err, stored)
	}
	if msgs := h.bus.Topic(agentapi.TopicArtifact); len(msgs) != 1 {
		t.Fatalf("bus: %+v", msgs)
	}
	code, out, _ = h.run(t, "artifacts")
	if code != 0 || !strings.Contains(out, "app-v1-linux") || !strings.Contains(out, stored[0].SHA256) {
		t.Fatalf("artifacts:\n%s", out)
	}
	var list []wire.Artifact
	_, out, _ = h.run(t, "artifacts", "--json")
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list) != 1 || !reflect.DeepEqual(list[0], stored[0]) {
		t.Fatalf("artifacts --json: %v %s", err, out)
	}

	code, _, errOut = h.run(t, "artifact", "huge")
	if code != wire.ExitUsage || !strings.Contains(errOut, "more than the 4K allowed per artifact") {
		t.Fatalf("too large: %d %q", code, errOut)
	}
	os.WriteFile(filepath.Join(h.dir, "second"), make([]byte, 4050), 0o644)
	code, _, errOut = h.run(t, "artifact", "second")
	if code != wire.ExitUsage || !strings.Contains(errOut, "allowed per session") {
		t.Fatalf("session cap: %d %q", code, errOut)
	}
	if code, _, errOut := h.run(t, "artifact", "missing"); code != wire.ExitNotFound || !strings.Contains(errOut, "galactus fetch") {
		t.Fatalf("missing file: %d %q", code, errOut)
	}
	if code, _, errOut := h.run(t, "artifact", "dist"); code != wire.ExitUsage || !strings.Contains(errOut, "tar -czf") {
		t.Fatalf("directory: %d %q", code, errOut)
	}
	if code, _, errOut := h.run(t, "artifact", "app", "--name", "bad name"); code != wire.ExitUsage || !strings.Contains(errOut, "--name") {
		t.Fatalf("bad name: %d %q", code, errOut)
	}
	if stored, _ := h.srv.Artifacts("s1"); len(stored) != 1 {
		t.Fatalf("refused uploads were stored: %+v", stored)
	}
}

// ---------------------------------------------------------------- sync, status, doctor

func TestSyncCommand(t *testing.T) {
	h := newHarness(t, workstation())
	code, out, errOut := h.run(t, "sync")
	if code != wire.ExitUnavailable || out != "" || !strings.Contains(errOut, "sync is not available") {
		t.Fatalf("sync without the capability: %d %q %q", code, out, errOut)
	}

	var sp *agentapitest.SyncProjects
	h = newHarnessWith(t, func(h *harness, d *agentapi.Deps) {
		sp = &agentapitest.SyncProjects{Projects: h.projects, Result: core.SyncResult{DefaultBranch: "main", Fetched: true, NewCommits: 3}}
		d.Projects = sp
	}, workstation())
	code, out, _ = h.run(t, "sync")
	if code != 0 {
		t.Fatal(code)
	}
	contains(t, "sync", out, "origin/main has 3 new commit(s)", "git merge origin/main", "git rebase origin/main")
	if calls := sp.SyncCalls(); len(calls) != 1 || calls[0] != [2]string{"p1", "s1"} {
		t.Fatalf("calls %v", calls)
	}
	sp.Result.NewCommits = 0
	if _, out, _ := h.run(t, "sync"); !strings.Contains(out, "origin/main is up to date") {
		t.Fatalf("nothing new: %q", out)
	}
	var res wire.SyncResult
	_, out, _ = h.run(t, "sync", "--json")
	if err := json.Unmarshal([]byte(out), &res); err != nil || res.Ref != "origin/main" {
		t.Fatalf("sync --json: %v %s", err, out)
	}
}

func TestStatusShowsTheSessionAsItIs(t *testing.T) {
	h := newHarness(t, workstation())
	_, out, _ := h.run(t, "status")
	contains(t, "status", out, "session    s1 \"demo work\" (claude)", "state      running\n", "project    Demo (demo), github.com/u/demo", "branch     galactus/s1 (pull requests target main)", "questions  0 open", "jobs       0 active, 0 total")

	h.bus.Publish(core.TopicSessionState, core.Session{ID: "s1", ProjectID: "p1", Branch: "galactus/s1", Agent: core.AgentClaude, State: core.SessionWaiting, QueuedMessages: 2, Model: "opus"})
	waitFor(t, "live state", func() bool {
		_, out, _ = h.run(t, "status")
		return strings.Contains(out, "state      waiting; 2 message(s) from the user arrive when this turn ends")
	})
	contains(t, "status", out, "(claude, opus)")
	var st wire.Status
	_, out, _ = h.run(t, "status", "--json")
	if err := json.Unmarshal([]byte(out), &st); err != nil || st.Session.State != core.SessionWaiting {
		t.Fatalf("status --json: %v %s", err, out)
	}
}

func TestDoctorCommand(t *testing.T) {
	h := newHarness(t, workstation(), laptop())
	h.dirty = " M main.go\n"
	code, out, _ := h.run(t, "doctor")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	t.Logf("\n%s", out)
	status := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) >= 2 && !strings.HasPrefix(f[0], "->") {
			status[f[0]] = f[1]
		}
	}
	for name, want := range map[string]string{"socket": "ok", "session": "ok", "run": "ok", "preview": "warn", "deploy": "ok", "artifact": "ok", "sync": "unavailable", "tree": "ok"} {
		if status[name] != want {
			t.Errorf("%s is %q, want %q", name, status[name], want)
		}
	}
	contains(t, "doctor", out, "usable: workstation; not now: laptop (offline, last seen 3h ago)", "staging (test), prod (production)", "1 uncommitted path(s)", "-> galactus run uses them")

	var rep wire.Doctor
	_, out, _ = h.run(t, "doctor", "--json")
	if err := json.Unmarshal([]byte(out), &rep); err != nil || len(rep.Checks) != 8 || rep.Checks[0].Name != "socket" {
		t.Fatalf("doctor --json: %v %s", err, out)
	}

	// Without a control plane it still says what is wrong, and fails.
	inv := h.app("", false)
	inv.a.getenv = func(string) string { return "" }
	if code := inv.a.main([]string{"doctor"}); code != wire.ExitFailure || !strings.Contains(inv.stdout.String(), "GALACTUS_SOCKET is not set") {
		t.Fatalf("no socket: %d %q", code, inv.stdout.String())
	}
	inv = h.app("", false)
	inv.a.getenv = func(string) string { return "/nonexistent/g.sock" }
	if code := inv.a.main([]string{"doctor"}); code != wire.ExitFailure || !strings.Contains(inv.stdout.String(), "cannot connect to /nonexistent/g.sock") {
		t.Fatalf("dead socket: %d %q", code, inv.stdout.String())
	}
}

// ---------------------------------------------------------------- help

func TestHelpIsABriefing(t *testing.T) {
	lines := strings.Split(strings.TrimRight(helpText, "\n"), "\n")
	if len(lines) > 75 {
		t.Errorf("the top-level help has %d lines; the budget is about 70. Move detail into the command's own help", len(lines))
	}
	for i, l := range lines {
		if len(l) > 80 && !strings.HasPrefix(l, "  galactus ") {
			t.Errorf("line %d is %d columns wide: %s", i+1, len(l), l)
		}
	}
	for name := range commands {
		if !regexp.MustCompile(`(^|[\s,])` + regexp.QuoteMeta(name) + `($|[\s,])`).MatchString(helpText) {
			t.Errorf("command %q is not in the top-level help", name)
		}
	}
	h := newHarness(t)
	for name := range commands {
		_, out, _ := h.run(t, name, "--help")
		for i, l := range strings.Split(out, "\n") {
			if len(l) > 100 && !strings.HasPrefix(l, "  ") {
				t.Errorf("%s --help line %d is %d columns wide", name, i+1, len(l))
			}
		}
	}
	// What an agent must learn from the deploy help.
	_, out, _ := h.run(t, "deploy", "--help")
	contains(t, "deploy --help", out, "real data and real users", "reverted", "galactus.json", "nixosConfigurations", `"version": 1`, "docs/deployments.md", "host key", "cannot be skipped")
	if _, out, _ := h.run(t, "help", "deploy"); !strings.HasPrefix(out, "usage: galactus deploy") {
		t.Errorf("galactus help deploy: %q", out)
	}
}

// Every listing prints JSON with --json, also when it is empty.
func TestEveryListingHasJSON(t *testing.T) {
	h := newHarness(t, workstation())
	h.run(t, "deploy", "staging")
	h.deploys.Backups = map[string]core.BackupStatus{"t1": {Configured: true}}
	for _, args := range [][]string{
		{"nodes"}, {"jobs"}, {"questions"}, {"previews"}, {"artifacts"}, {"targets"}, {"deployments"},
		{"backups", "staging"}, {"status"}, {"models"}, {"doctor"},
	} {
		code, out, errOut := h.run(t, append(args, "--json")...)
		var v any
		if err := json.Unmarshal([]byte(out), &v); code != 0 || err != nil {
			t.Errorf("%v --json: exit %d, %v\n%s%s", args, code, err, out, errOut)
		}
		if strings.TrimSpace(out) == "null" {
			t.Errorf("%v --json prints null for an empty list", args)
		}
		_, help, _ := h.run(t, append(args[:1], "--help")...)
		if !strings.Contains(help, "--json") {
			t.Errorf("%s --help does not mention --json", args[0])
		}
	}
}
