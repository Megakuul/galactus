package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/node/nodetest"
	"github.com/megakuul/galactus/internal/proto"
)

// The tests drive the real binary, built once, without cgo like a release.
var binary string

func TestMain(m *testing.M) {
	if os.Getenv("GALACTUS_TEST_SLEEP") != "" {
		time.Sleep(5 * time.Minute)
		return
	}
	// A binary built elsewhere, to test exactly what will be handed out.
	if binary = os.Getenv("GALACTUS_NODE_BINARY"); binary != "" {
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "galactus-node-test-")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "galactus-node")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		os.Stderr.Write(out)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func run(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(binary, args...)
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return so.String(), se.String(), code
}

func TestProbeCommand(t *testing.T) {
	state := t.TempDir()
	out, errOut, code := run(t, "probe", "--state-dir", state, "--mode", "native")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var caps proto.Capabilities
	if err := json.Unmarshal([]byte(out), &caps); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if caps.OS != runtime.GOOS || caps.Arch != runtime.GOARCH || caps.CPU.Threads < 1 || caps.MemoryBytes == 0 || caps.Isolation != "none" {
		t.Fatalf("%+v", caps)
	}
	// Probing needs no enrolment and leaves no identity behind.
	if _, err := os.Stat(filepath.Join(state, "node.key")); err == nil {
		t.Fatal("probe created an identity")
	}
}

func TestCommandErrors(t *testing.T) {
	state := t.TempDir()
	if _, errOut, code := run(t, "run", "--state-dir", state); code != 1 || !strings.Contains(errOut, "not enrolled") {
		t.Fatalf("run without enrolment: %d %q", code, errOut)
	}
	if _, errOut, code := run(t, "frobnicate"); code != 2 || !strings.Contains(errOut, "unknown command") {
		t.Fatalf("unknown command: %d %q", code, errOut)
	}
	if _, errOut, code := run(t); code != 2 || !strings.Contains(errOut, "Usage:") {
		t.Fatalf("no command: %d %q", code, errOut)
	}
	if _, errOut, code := run(t, "enrol", "--state-dir", state); code != 1 || !strings.Contains(errOut, "--url and --token are required") {
		t.Fatalf("enrol without arguments: %d %q", code, errOut)
	}
	if _, errOut, code := run(t, "enrol", "--state-dir", state, "--url", "http://insecure.example", "--token", "x"); code != 1 || !strings.Contains(errOut, "https") {
		t.Fatalf("enrol over http: %d %q", code, errOut)
	}
	out, _, code := run(t, "status", "--state-dir", state, "--mode", "native")
	if code != 0 || !strings.Contains(out, "not enrolled") || !strings.Contains(out, "jobs run:") {
		t.Fatalf("status: %d %q", code, out)
	}
}

// TestEnrolRunShutdown is the helper's life from the command line: enrol
// with a one-time token, connect, run a job, and on SIGTERM kill the job
// and still deliver its exit before disconnecting.
func TestEnrolRunShutdown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh and SIGTERM")
	}
	cp := nodetest.New(t)
	cp.Limits = proto.Limits{Cores: 2, MemoryBytes: 1 << 30}
	src := filepath.Join(cp.Src, "ws")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "file.txt"), []byte("synced\n"), 0o644)
	state := t.TempDir()

	enrolErrors(t, cp)
	// --server is accepted as an alias of --url.
	out, errOut, code := run(t, "enrol", "--state-dir", state, "--server", cp.Srv.URL, "--token", cp.NewToken(), "--name", "cli-node")
	if _, fp := cp.CAFingerprint(); code != 0 || !strings.Contains(out, "Enrolled as node node-1") || !strings.Contains(out, fp) {
		t.Fatalf("enrol: %d %q %q", code, out, errOut)
	}
	if fi, err := os.Stat(filepath.Join(state, "node.key")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key: %v %v", fi, err)
	}
	// Enrolling spells out what the owner allows, in the output and in the
	// file, and says how to go on.
	if !strings.Contains(out, "screenshots:     off") || !strings.Contains(out, "isolation:       auto") || !strings.Contains(out, " run ") || !strings.Contains(out, " service install ") {
		t.Fatalf("enrol output:\n%s", out)
	}
	if b, _ := os.ReadFile(filepath.Join(state, "config.json")); !strings.Contains(string(b), `"allow_screenshots": false`) || !strings.Contains(string(b), `"allow_local_tunnels": false`) ||
		!strings.Contains(string(b), `"allow_display": false`) || !strings.Contains(string(b), `"require_isolation": false`) {
		t.Fatalf("config.json after enrol:\n%s", b)
	}
	if _, errOut, code := run(t, "enrol", "--state-dir", state, "--url", cp.Srv.URL, "--token", "tok-2"); code != 1 || !strings.Contains(errOut, "already enrolled") {
		t.Fatalf("second enrol: %d %q", code, errOut)
	}

	cmd := exec.Command(binary, "run", "--state-dir", state, "--mode", "native", "--limiter", "soft")
	// A directory on the helper's PATH into which a tool is "installed" later.
	late := t.TempDir()
	cmd.Env = append(os.Environ(), "PATH="+late+string(os.PathListSeparator)+os.Getenv("PATH"))
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	defer func() {
		cmd.Process.Kill()
		if t.Failed() {
			t.Logf("helper log:\n%s", log.String())
		}
	}()

	c := cp.Conn(t, 30*time.Second)
	if c.Hello.Capabilities.OS != runtime.GOOS || c.Hello.Capabilities.CPU.Threads < 1 || c.Hello.Capabilities.Isolation != "none" || len(c.Hello.Jobs) != 0 {
		t.Fatalf("hello: %+v", c.Hello)
	}
	// The report explains itself: why limits are soft on this node.
	if n := c.Hello.Capabilities.Notes; len(n) == 0 || !strings.Contains(n[0], "best effort") {
		t.Errorf("notes in the hello: %q", n)
	}
	// A tool installed while the helper runs is reported without a
	// restart: at the next periodic check, or at once on SIGUSR1.
	if _, had := c.Hello.Capabilities.Tools["bazel"]; !had {
		os.WriteFile(filepath.Join(late, "bazel"), []byte("#!/bin/sh\necho bazel 7.1.0\n"), 0o755)
		reprobeNow(cmd.Process)
		e := c.Next(t, 60*time.Second, "capabilities after a tool was installed", func(e proto.Envelope) bool { return e.Type == proto.MsgCapabilities })
		var caps proto.Capabilities
		json.Unmarshal(e.Payload, &caps)
		if caps.Tools["bazel"] != "7.1.0" || caps.Hostname != c.Hello.Capabilities.Hostname {
			t.Fatalf("capabilities after the change: tools %v", caps.Tools)
		}
	}
	ownerConsentCLI(t, c, state, cmd.Process)
	// A second helper on the same state directory is refused.
	if _, errOut, code := run(t, "run", "--state-dir", state, "--mode", "native"); code != 1 || !strings.Contains(errOut, "already runs") {
		t.Fatalf("second helper: %d %q", code, errOut)
	}
	c.Send(proto.MsgJobStart, "j1", proto.JobSpec{JobID: "j1", WorkspaceID: "ws", Toolchain: proto.ToolchainNone, Argv: []string{"sh", "-c", "cat file.txt"}})
	if r := c.Job(t, "j1", 30*time.Second); r.Stdout != "synced\n" || r.Exit.ExitCode != 0 {
		t.Fatalf("job: %+v", r)
	}
	out, _, _ = run(t, "status", "--state-dir", state, "--mode", "native")
	if !strings.Contains(out, "connected since") || !strings.Contains(out, "2.00 cores") {
		t.Errorf("status while running:\n%s", out)
	}

	// A long job, then the user stops the helper.
	// The job is this test, which only sleeps: macOS hides the environment of
	// its own programs, by which a helper knows the jobs of an earlier one.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "pid")
	c.Send(proto.MsgJobStart, "long", proto.JobSpec{JobID: "long", WorkspaceID: "ws", Toolchain: proto.ToolchainNone,
		Argv: []string{"sh", "-c", "echo $$ > " + marker + `; echo up; GALACTUS_TEST_SLEEP=1 exec "` + self + `"`}})
	c.Next(t, 30*time.Second, "job output", func(e proto.Envelope) bool { return e.Type == proto.MsgJobOutput && e.ID == "long" })
	// Looking at the node, or starting a helper that is refused, leaves the
	// job alone: it still ends by the signal below.
	for _, args := range [][]string{{"status", "--mode", "native"}, {"probe", "--mode", "native"}, {"run", "--mode", "native"}} {
		run(t, append(args, "--state-dir", state)...)
	}
	cmd.Process.Signal(syscall.SIGTERM)
	r := c.Job(t, "long", 30*time.Second)
	if r.Exit.Reason != "shutdown" || r.Exit.Error != "" {
		t.Fatalf("exit of the job at shutdown: %+v", r.Exit)
	}
	select {
	case <-exited:
	case <-time.After(30 * time.Second):
		t.Fatal("helper did not exit after SIGTERM")
	}
	if cmd.ProcessState.ExitCode() != 0 {
		t.Errorf("helper exit code %d", cmd.ProcessState.ExitCode())
	}
	pid, _ := os.ReadFile(marker)
	if p := strings.TrimSpace(string(pid)); p != "" {
		if _, err := os.Stat("/proc/" + p); err == nil && runtime.GOOS == "linux" {
			if b, _ := os.ReadFile("/proc/" + p + "/cmdline"); strings.Contains(string(b), self) {
				t.Errorf("the job's process %s survived the helper", p)
			}
		}
	}
	out, _, _ = run(t, "status", "--state-dir", state, "--mode", "native")
	if !strings.Contains(out, "not running") {
		t.Errorf("status after stop:\n%s", out)
	}
	// The helper said at its start what its owner allows and that jobs are
	// not isolated in this mode.
	if l := log.String(); !strings.Contains(l, "owner setting: screenshots:     off") || !strings.Contains(l, "owner setting: isolation:       auto") || !strings.Contains(l, "WARNING: jobs are NOT isolated") {
		t.Errorf("the start of the helper's log lacks the owner settings or the warning:\n%s", l)
	}
}

// TestRunContainerJob runs the released form of the helper, a static
// binary, in its default mode where a rootless container runtime works: the
// same binary is what serves as init inside the job's container.
func TestRunContainerJob(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("containers are a Linux feature")
	}
	state := t.TempDir()
	out, _, _ := run(t, "status", "--state-dir", state)
	if !strings.Contains(out, `isolation "container"`) {
		t.Skipf("no working rootless container runtime here:\n%s", out)
	}
	cp := nodetest.New(t)
	src := filepath.Join(cp.Src, "ws")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "file.txt"), []byte("synced\n"), 0o644)
	if out, errOut, code := run(t, "enrol", "--state-dir", state, "--url", cp.Srv.URL, "--token", cp.NewToken()); code != 0 || !strings.Contains(out, "its CA is pinned") || !strings.Contains(out, "sha256:") {
		t.Fatalf("enrol: %s", errOut)
	}
	cmd := exec.Command(binary, "run", "--state-dir", state)
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	defer func() {
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			cmd.Process.Kill()
		}
		if t.Failed() {
			t.Logf("helper log:\n%s", log.String())
		}
	}()
	c := cp.Conn(t, 60*time.Second)
	caps := c.Hello.Capabilities
	if caps.Isolation != "container" || caps.ContainerRT == "" {
		t.Fatalf("hello: isolation %q, runtime %q", caps.Isolation, caps.ContainerRT)
	}
	for i, id := range []string{"c1", "c2"} {
		start := time.Now()
		c.Send(proto.MsgJobStart, id, proto.JobSpec{JobID: id, WorkspaceID: "ws", Toolchain: proto.ToolchainNone, Argv: []string{"sh", "-c", "cat file.txt; id -u"}})
		r := c.Job(t, id, 60*time.Second)
		t.Logf("container job %d: round trip %v, %+v", i+1, time.Since(start).Round(time.Millisecond), r.Exit)
		if r.Exit.ExitCode != 0 || !strings.HasPrefix(r.Stdout, "synced\n") {
			t.Fatalf("%+v", r)
		}
		if r.Exit.PeakMemoryBytes == 0 || r.Exit.CPUSeconds == 0 {
			t.Errorf("no usage for a container job: %+v", r.Exit)
		}
	}
}

// enrolErrors checks what a person enrolling sees when it does not work.
func enrolErrors(t *testing.T, cp *nodetest.ControlPlane) {
	t.Helper()
	// A token without a fingerprint: refused before anything is sent.
	sent := cp.EnrolRequests()
	_, errOut, code := run(t, "enrol", "--state-dir", t.TempDir(), "--url", cp.Srv.URL, "--token", "bare")
	if code != 1 || !strings.Contains(errOut, "carries no CA fingerprint") || !strings.Contains(errOut, "--ca-fingerprint or --ca-file") || cp.EnrolRequests() != sent {
		t.Fatalf("token without fingerprint: %d %q", code, errOut)
	}
	// With the CA named, by file or by fingerprint, the server can be
	// verified and is asked; it answers that the token is incomplete.
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, cp.CAPEM, 0o644)
	_, fp := cp.CAFingerprint()
	for _, how := range [][]string{{"--ca-file", ca}, {"--ca-fingerprint", fp}} {
		args := append([]string{"enrol", "--state-dir", t.TempDir(), "--url", cp.Srv.URL, "--token", "bare"}, how...)
		if _, errOut, code := run(t, args...); code != 1 || !strings.HasPrefix(errOut, "incomplete: ") || !strings.Contains(errOut, "HTTP 401") {
			t.Fatalf("%s: %d %q", how[0], code, errOut)
		}
	}
	if cp.EnrolRequests() != sent+2 {
		t.Fatalf("%d requests arrived, want 2", cp.EnrolRequests()-sent)
	}
	// The control plane's refusals are shown in its own words.
	spent := cp.NewToken()
	if _, errOut, code := run(t, "enrol", "--state-dir", t.TempDir(), "--url", cp.Srv.URL, "--token", spent, "--name", "first"); code != 0 {
		t.Fatalf("enrol: %q", errOut)
	}
	_, errOut, code = run(t, "enrol", "--state-dir", t.TempDir(), "--url", cp.Srv.URL, "--token", spent, "--name", "second")
	if code != 1 || !strings.HasPrefix(errOut, "this enrolment token is unknown, expired or already used\n") || !strings.Contains(errOut, "HTTP 401") {
		t.Fatalf("spent token: %d %q", code, errOut)
	}
	_, errOut, code = run(t, "enrol", "--state-dir", t.TempDir(), "--url", cp.Srv.URL, "--token", cp.NewToken(), "--name", "first")
	if code != 1 || !strings.HasPrefix(errOut, "a node named \"first\" is already enrolled; choose another name with --name\n") || !strings.Contains(errOut, "HTTP 409") {
		t.Fatalf("taken name: %d %q", code, errOut)
	}
	// A token of another control plane never reaches this one.
	other := nodetest.New(t)
	sent = cp.EnrolRequests()
	if _, errOut, code := run(t, "enrol", "--state-dir", t.TempDir(), "--url", cp.Srv.URL, "--token", other.NewToken()); code != 1 || cp.EnrolRequests() != sent || !strings.Contains(errOut, "did not present the CA certificate the token names") {
		t.Fatalf("foreign token: %d %q", code, errOut)
	}
}

// TestBareInvocationUnderSystemd: a unit that names only the binary means
// "run"; anywhere else a bare invocation prints the usage.
func TestBareInvocationUnderSystemd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("systemd")
	}
	cmd := exec.Command("sh", "-c", `SYSTEMD_EXEC_PID=$$ exec "$0"`, binary)
	cmd.Env = append(os.Environ(), "XDG_STATE_HOME="+t.TempDir())
	out, err := cmd.CombinedOutput()
	// It went on to run, which without an enrolment fails as run does.
	if err == nil || !strings.Contains(string(out), "not enrolled") || strings.Contains(string(out), "Usage:") {
		t.Fatalf("bare invocation under systemd: %v %q", err, out)
	}
	cmd = exec.Command("sh", "-c", `SYSTEMD_EXEC_PID=1 exec "$0"`, binary)
	if out, _ := cmd.CombinedOutput(); !strings.Contains(string(out), "Usage:") {
		t.Fatalf("bare invocation elsewhere: %q", out)
	}
}

// TestGCAndCatCommands: `galactus-node gc` on a work directory, and the
// artifact command a person can also run by hand.
func TestGCAndCatCommands(t *testing.T) {
	state := t.TempDir()
	for i, ws := range []string{"old", "mid", "new"} {
		dir := filepath.Join(state, "work", ws)
		os.MkdirAll(filepath.Join(dir, "tree"), 0o755)
		os.WriteFile(filepath.Join(dir, "tree", "blob"), make([]byte, 1<<20), 0o644)
		when := time.Now().Add(time.Duration(i-5) * time.Hour)
		os.WriteFile(filepath.Join(dir, "last-used"), nil, 0o600)
		os.Chtimes(filepath.Join(dir, "last-used"), when, when)
	}
	out, errOut, code := run(t, "gc", "--state-dir", state, "--budget", "1500K", "--dry-run")
	if code != 0 || strings.Count(out, "would remove") != 2 {
		t.Fatalf("dry run: %d %q %q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(state, "work", "old")); err != nil {
		t.Fatal("dry run removed a workspace")
	}
	out, _, code = run(t, "gc", "--state-dir", state, "--budget", "2500K")
	if code != 0 || !strings.Contains(out, "removed") {
		t.Fatalf("gc: %d %q", code, out)
	}
	for ws, want := range map[string]bool{"old": false, "mid": true, "new": true} {
		if _, err := os.Stat(filepath.Join(state, "work", ws)); (err == nil) != want {
			t.Errorf("after gc: workspace %s exists=%v, want %v\n%s", ws, err == nil, want, out)
		}
	}
	if _, errOut, code := run(t, "gc", "--state-dir", state, "--budget", "many"); code != 1 || !strings.Contains(errOut, "not a size") {
		t.Fatalf("bad budget: %d %q", code, errOut)
	}
	if out, _, code := run(t, "gc", "--state-dir", state, "--all"); code != 0 || strings.Count(out, "removed") != 2 {
		t.Fatalf("gc --all: %q", out)
	}

	f := filepath.Join(t.TempDir(), "artifact.bin")
	data := []byte{0, 1, 2, 0xff, '\n', 0}
	os.WriteFile(f, data, 0o644)
	if out, _, code := run(t, "cat", f, f); code != 0 || out != string(data)+string(data) {
		t.Fatalf("cat: %d %q", code, out)
	}
	if _, errOut, code := run(t, "cat", filepath.Join(t.TempDir(), "missing")); code != 1 || !strings.Contains(errOut, "missing") {
		t.Fatalf("cat of a missing file: %d %q", code, errOut)
	}
}

// ownerConsentCLI: with the defaults a running helper refuses screenshots
// and local tunnels and says so in its report; `galactus-node config` on
// the machine changes that for the running helper, which announces it.
func ownerConsentCLI(t *testing.T, c *nodetest.Conn, state string, helper *os.Process) {
	t.Helper()
	if s := c.Hello.Capabilities.Screenshots; s != "off" {
		t.Fatalf("screenshots are reported as %q by default", s)
	}
	// Every setting is reported, not only what was switched on.
	if o := c.Hello.Capabilities.Owner; o == nil || *o != (proto.OwnerSettings{LiveScreen: proto.LiveScreenOff, Isolation: proto.IsolationAuto}) {
		t.Fatalf("owner settings in the hello: %+v", o)
	}
	shot := func(id string) proto.Screenshot {
		c.Send(proto.MsgScreenshot, id, nil)
		e := c.Next(t, 60*time.Second, "screenshot result", func(e proto.Envelope) bool { return e.Type == proto.MsgScreenshotResult && e.ID == id })
		var s proto.Screenshot
		json.Unmarshal(e.Payload, &s)
		return s
	}
	if s := shot("r1"); len(s.PNG) != 0 || !strings.Contains(s.Error, "--allow-screenshots") {
		t.Fatalf("screenshot by default: %d bytes, %q", len(s.PNG), s.Error)
	}
	c.Send(proto.MsgTunnelOpen, "local", proto.TunnelOpen{Port: 22})
	e := c.Next(t, 30*time.Second, "tunnel refusal", func(e proto.Envelope) bool { return e.ID == "local" })
	if e.Type != proto.MsgTunnelClose || !strings.Contains(string(e.Payload), "--allow-local-tunnels") {
		t.Fatalf("tunnel to the node's sshd port by default: %s %s", e.Type, e.Payload)
	}
	out, _, _ := run(t, "status", "--state-dir", state, "--mode", "native")
	if !strings.Contains(out, "screenshots:     off") || !strings.Contains(out, "local tunnels:   off") {
		t.Fatalf("status does not show the owner's settings:\n%s", out)
	}
	// The owner switches screenshots on, on the machine.
	out, errOut, code := run(t, "config", "--state-dir", state, "--allow-screenshots", "--max-cores", "1.5")
	if code != 0 || !strings.Contains(out, "screenshots:     on") || !strings.Contains(out, "1.50 cores") {
		t.Fatalf("config: %d %q %q", code, out, errOut)
	}
	reprobeNow(helper)
	e = c.Next(t, 60*time.Second, "the changed setting to be announced", func(e proto.Envelope) bool { return e.Type == proto.MsgCapabilities })
	var caps proto.Capabilities
	json.Unmarshal(e.Payload, &caps)
	if caps.Screenshots != "on" || !strings.Contains(strings.Join(caps.Notes, "\n"), "cores 1.50") {
		t.Fatalf("announced: screenshots %q, notes %q", caps.Screenshots, caps.Notes)
	}
	// The request now gets as far as the screen: a picture, or the reason
	// this machine has none to give, but no longer the refusal.
	if s := shot("r2"); strings.Contains(s.Error, "--allow-screenshots") {
		t.Fatalf("still refused after the owner allowed it: %q", s.Error)
	}
	// And off again; the stored setting is what counts, not the flag's absence.
	if out, _, code := run(t, "config", "--state-dir", state, "--allow-screenshots=false"); code != 0 || !strings.Contains(out, "screenshots:     off") {
		t.Fatalf("revoking: %q", out)
	}
	if s := shot("r3"); !strings.Contains(s.Error, "--allow-screenshots") {
		t.Fatalf("screenshot after revoking: %d bytes, %q", len(s.PNG), s.Error)
	}
	if out, _, _ := run(t, "config", "--state-dir", state); !strings.Contains(out, "screenshots:     off") || !strings.Contains(out, "1.50 cores") {
		t.Fatalf("config without flags must show the stored settings: %q", out)
	}

	// Containers only, on a helper that has none (--mode native): every job
	// is refused with the reason, and the control plane is told so.
	if out, _, code := run(t, "config", "--state-dir", state, "--require-isolation"); code != 0 || !strings.Contains(out, "isolation:       standard") {
		t.Fatalf("config --require-isolation: %q", out)
	}
	c.Send(proto.MsgJobStart, "strict", proto.JobSpec{JobID: "strict", WorkspaceID: "ws", Toolchain: proto.ToolchainNone, Argv: []string{"sh", "-c", "echo ran"}})
	if r := c.Job(t, "strict", 30*time.Second); r.Stdout != "" || r.Exit.Reason != "start_failed" || !strings.Contains(r.Exit.Error, "only runs isolated jobs") || !strings.Contains(r.Exit.Error, "--isolation=") {
		t.Fatalf("job on a node that requires isolation and has none: %+v", r)
	}
	reprobeNow(helper)
	e = c.Next(t, 60*time.Second, "the requirement to be announced", func(e proto.Envelope) bool {
		var caps proto.Capabilities
		return e.Type == proto.MsgCapabilities && json.Unmarshal(e.Payload, &caps) == nil && caps.Owner != nil && caps.Owner.RequireIsolation
	})
	caps = proto.Capabilities{}
	json.Unmarshal(e.Payload, &caps)
	if len(caps.Notes) == 0 || !strings.HasPrefix(caps.Notes[0], "NO JOBS RUN ON THIS NODE") || caps.Owner.MaxCores != 1.5 || caps.Owner.AllowScreenshots {
		t.Fatalf("announced: owner %+v, notes %q", caps.Owner, caps.Notes)
	}
	if out, _, _ := run(t, "status", "--state-dir", state, "--mode", "native"); !strings.Contains(out, "NO JOBS RUN HERE") {
		t.Fatalf("status does not say that jobs are refused:\n%s", out)
	}
	if out, _, code := run(t, "config", "--state-dir", state, "--require-isolation=false"); code != 0 || !strings.Contains(out, "isolation:       auto") {
		t.Fatalf("revoking --require-isolation: %q", out)
	}
	if out, _, _ := run(t, "status", "--state-dir", state, "--mode", "native"); !strings.Contains(out, "WARNING: jobs are NOT isolated") {
		t.Fatalf("status does not warn that jobs are not isolated:\n%s", out)
	}
}

// TestRunFlagsPersistConsent: --allow-* given to `run` are stored, so the
// next start without them keeps the owner's decision.
func TestRunFlagsPersistConsent(t *testing.T) {
	state := t.TempDir()
	// Not enrolled: run fails, and must not have stored anything either.
	if _, errOut, code := run(t, "run", "--state-dir", state, "--allow-screenshots"); code != 1 || !strings.Contains(errOut, "not enrolled") {
		t.Fatalf("%d %q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(state, "config.json")); err == nil {
		t.Fatal("a failed start stored settings")
	}
	if out, _, code := run(t, "config", "--state-dir", state, "--allow-local-tunnels", "--allow-display", "--max-memory", "2GiB"); code != 0 || !strings.Contains(out, "local tunnels:   on") || !strings.Contains(out, "real display:    on") || !strings.Contains(out, "2.0 GiB") {
		t.Fatalf("config: %q", out)
	}
	if fi, err := os.Stat(filepath.Join(state, "config.json")); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Fatalf("config file: %v %v", fi, err)
	}
	os.WriteFile(filepath.Join(state, "config.json"), []byte("{broken"), 0o600)
	if _, errOut, code := run(t, "config", "--state-dir", state); code != 1 || !strings.Contains(errOut, "config.json") {
		t.Fatalf("broken config: %d %q", code, errOut)
	}
	if _, errOut, code := run(t, "config", "--state-dir", state, "--max-memory", "lots"); code != 1 {
		t.Fatalf("bad size: %q", errOut)
	}
}
