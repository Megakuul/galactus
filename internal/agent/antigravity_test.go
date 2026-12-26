package agent

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agent/fakecli"
	"github.com/megakuul/galactus/internal/core"
)

// agySession lays the session out so that the hook folder sorts after the
// working tree (hook loaded) or before it (hook left out).
func agySession(t *testing.T, hookSafe bool) Session {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	install := "a-install"
	if hookSafe {
		install = "z-install"
	}
	s := Session{
		WorkDir:    filepath.Join(root, "work"),
		ConfigDir:  filepath.Join(root, "account"),
		InstallDir: filepath.Join(root, install),
		StateDir:   filepath.Join(root, "state"),
	}
	for _, d := range []string{s.WorkDir, s.ConfigDir, s.InstallDir, s.StateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if s.Bin, err = fakecli.Install(root, "antigravity", os.Args[0]); err != nil {
		t.Fatal(err)
	}
	return s
}

func argvHas(argv []string, seq ...string) bool {
	for i := 0; i+len(seq) <= len(argv); i++ {
		if strings.Join(argv[i:i+len(seq)], "\x00") == strings.Join(seq, "\x00") {
			return true
		}
	}
	return false
}

func TestAntigravityCommandLines(t *testing.T) {
	a := Antigravity{}
	if got, err := For(core.AgentAntigravity); err != nil || got.Kind() != core.AgentAntigravity {
		t.Fatalf("For: %v %v", got, err)
	}
	if a.LongLived() || a.NewRef() != "" || a.InterruptInput() != nil {
		t.Error("agy runs one process per turn, assigns its own IDs and is interrupted with SIGINT")
	}
	if _, err := a.Input("x"); !errors.Is(err, ErrNotSupported) {
		t.Errorf("Input: %v", err)
	}

	s := agySession(t, true)
	if err := a.Install(s); err != nil {
		t.Fatal(err)
	}
	// Nothing may be written to the project or to the account directory.
	for _, dir := range []string{s.WorkDir, s.ConfigDir} {
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("Install wrote into %s: %v", dir, entries)
		}
	}
	var settings map[string]any
	b, _ := os.ReadFile(filepath.Join(s.InstallDir, agySettingsFile))
	if json.Unmarshal(b, &settings) != nil || settings["enableTerminalSandbox"] != false || settings["agentMode"] != "" {
		t.Errorf("settings: %s", b)
	}
	var hooks map[string]struct {
		Stop []struct {
			Type, Command string
			Timeout       int
		}
		PreToolUse []struct {
			Matcher string
			Hooks   []struct{ Command string }
		}
	}
	hookDir := filepath.Join(s.InstallDir, agyHookDir)
	b, _ = os.ReadFile(filepath.Join(hookDir, ".agents", "hooks.json"))
	if json.Unmarshal(b, &hooks) != nil || len(hooks["galactus-memory"].Stop) != 1 {
		t.Fatalf("hooks.json: %s", b)
	}
	stop := hooks["galactus-memory"].Stop[0]
	if !strings.HasPrefix(stop.Command, "cd '"+s.WorkDir+"' && /bin/sh ") || !strings.HasSuffix(stop.Command, " stop continue") || stop.Type != "command" {
		t.Errorf("hook command: %+v", stop)
	}

	if e := hooks["galactus-memory"].PreToolUse; len(e) != 1 || e[0].Matcher != "write_file|edit_file" || !strings.HasSuffix(e[0].Hooks[0].Command, " edit antigravity") {
		t.Errorf("hook before edits: %+v", e)
	}

	c, err := a.Headless(s, "--weird prompt")
	if err != nil {
		t.Fatal(err)
	}
	// The CLI is started directly; its files reach the account's directory
	// through the link in the session's home.
	if c.Argv[0] != s.Bin || !argvHas(c.Argv, s.Bin, "--print", "--weird prompt", "--output-format", "stream-json") {
		t.Errorf("headless argv: %q", c.Argv)
	}
	if links := a.HomeLinks(s); len(links) != 1 || links[".gemini"] != filepath.Join(s.ConfigDir, ".gemini") {
		t.Errorf("home links: %v", links)
	}
	for _, seq := range [][]string{{"--dangerously-skip-permissions"}, {"--settings", filepath.Join(s.InstallDir, agySettingsFile)}, {"--add-dir", hookDir}} {
		if !argvHas(c.Argv, seq...) {
			t.Errorf("headless argv lacks %v: %q", seq, c.Argv)
		}
	}
	if argvHas(c.Argv, "--conversation") || !c.CloseStdin || len(c.Stdin) != 0 {
		t.Errorf("first turn: %+v", c)
	}
	if !argvHas(c.Env, "AGY_CLI_DISABLE_AUTO_UPDATE=true") {
		t.Errorf("env: %v", c.Env)
	}
	if _, err := a.Headless(s, " \n"); err == nil {
		t.Error("an empty prompt must be refused")
	}

	if _, err := a.Attach(s); !errors.Is(err, ErrNotSupported) {
		t.Errorf("attach without a conversation: %v", err)
	}
	s.Ref = "8603b820-e0c6-48f6-8832-1a002bd909b2"
	c, _ = a.Headless(s, "next")
	if !argvHas(c.Argv, "--conversation", s.Ref) {
		t.Errorf("resume argv: %q", c.Argv)
	}
	c, err = a.Attach(s)
	if err != nil || argvHas(c.Argv, "--print") || argvHas(c.Argv, "--output-format") ||
		!argvHas(c.Argv, s.Bin, "--dangerously-skip-permissions") || !argvHas(c.Argv, "--conversation", s.Ref) || !argvHas(c.Argv, "--add-dir", hookDir) {
		t.Errorf("attach: %q %v", c.Argv, err)
	}
	c, err = a.Login(Session{Bin: s.Bin, ConfigDir: s.ConfigDir})
	if err != nil || !argvHas(c.Argv, s.Bin, "login", "--no-browser") || len(c.Argv) != 3 {
		t.Errorf("login: %q %v", c.Argv, err)
	}
	if _, err := a.Login(Session{Bin: s.Bin}); err == nil {
		t.Error("login without an account directory must fail")
	}

	// A prompt too long for an argument goes through the stream input.
	long := strings.Repeat("filler ", 20_000)
	c, _ = a.Headless(s, long)
	var in struct {
		Event   string
		Message struct{ Content string }
	}
	if argvHas(c.Argv, "--print") || !argvHas(c.Argv, "--input-format", "stream-json", "--output-format", "stream-json") ||
		json.Unmarshal(c.Stdin, &in) != nil || in.Event != "user" || in.Message.Content != long || !c.CloseStdin || c.Stdin[len(c.Stdin)-1] != '\n' {
		t.Errorf("long prompt: argv %q stdin %.80q", c.Argv[:8], c.Stdin)
	}
	for _, arg := range c.Argv {
		if len(arg) > maxArg {
			t.Error("an argument exceeds the kernel's limit")
		}
	}

	// A hook folder that sorts before the working tree would become the
	// folder the agent's commands run in: it must not be added.
	u := agySession(t, false)
	if err := a.Install(u); err != nil {
		t.Fatal(err)
	}
	c, _ = a.Headless(u, "x")
	if argvHas(c.Argv, "--add-dir") {
		t.Errorf("unsafe hook folder was added: %q", c.Argv)
	}
	if _, err := os.Stat(filepath.Join(u.InstallDir, hookFile)); err != nil {
		t.Error("the hook script is needed by the session manager's own check either way")
	}
	if err := a.Install(Session{InstallDir: u.InstallDir, StateDir: u.StateDir}); err == nil {
		t.Error("Install without a working tree must fail")
	}
}

func TestAntigravityParserNoise(t *testing.T) {
	p := Antigravity{}.NewParser()
	for _, line := range []string{"", "root agent idle; waiting for 1 background task(s) to finish", "{", `"a string"`, `[1,2]`,
		`{"event":"something_new","x":1}`, `{"type":"result"}`, `{"event":"step_update"}`, `{"event":"result"}`, `{"event":"init"}`,
		`{"event":"command_result","command":{"name":"model"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c","step_index":4,"state":"DONE","step_type":"checkpoint"}}`} {
		if out := p.Line([]byte(line)); out.Turn != nil || out.Ref != "" || len(out.Events) != 0 {
			t.Errorf("%q produced %+v", line, out)
		}
	}
}

func TestAntigravityExit(t *testing.T) {
	fixedNow(t)
	const quota = `error: agent executor error: generating and executing: Error 429, Message: quota, Status: RESOURCE_EXHAUSTED, Details: [map[@type:type.googleapis.com/google.rpc.RetryInfo retryDelay:7200s]]
AGY_ERROR: {"short_error":"agent executor error: generating and executing: Error 429, Message: quota, Status: RESOURCE_EXHAUSTED, Details: [map[@type:type.googleapis.com/google.rpc.RetryInfo retryDelay:7200s]]","status":"RESOURCE_EXHAUSTED","error_code":429,"code_kind":"http","retryable":true,"error_id":"x-1"}
`
	cases := []struct {
		name        string
		code        int
		stderr      string
		interrupted bool
		check       func(*TurnEnd) bool
	}{
		{"interrupted", 1, "error: interrupted\n", true, func(e *TurnEnd) bool { return e.Interrupted && !e.Failed }},
		{"killed", 143, "", true, func(e *TurnEnd) bool { return e.Interrupted }},
		{"silent success", 0, "", false, func(e *TurnEnd) bool { return e.Failed && strings.Contains(e.Message, "without reporting a result") }},
		{"crash", 2, "panic: boom\n", false, func(e *TurnEnd) bool { return e.Failed && e.Message == "panic: boom" && e.Limit == nil }},
		{"no output", 7, "", false, func(e *TurnEnd) bool { return e.Failed && strings.Contains(e.Message, "status 7") }},
		// Observed: what a logged-out run leaves on stderr after its minute.
		{"logged out", 1, "Authentication required. Please visit the URL to log in:\n  https://accounts.google.com/o/oauth2/auth?x\n\nWaiting for authentication (timeout 60s)...\nError: authentication timed out.\nerror: authentication failed or timed out\n", false, func(e *TurnEnd) bool {
			return e.Failed && strings.HasPrefix(e.Message, "antigravity is not logged in for this account") && e.Limit == nil
		}},
		{"quota on stderr only", 3, quota, false, func(e *TurnEnd) bool {
			return e.Failed && e.Limit != nil && e.Limit.Until.Equal(time.Date(2026, 12, 21, 22, 0, 0, 0, time.UTC)) && strings.HasPrefix(e.Message, "agent executor error")
		}},
		{"structured status only", 3, `AGY_ERROR: {"short_error":"the model is unavailable","status":"RESOURCE_EXHAUSTED","error_code":429}` + "\n", false, func(e *TurnEnd) bool {
			return e.Failed && e.Limit != nil && e.Limit.Until.IsZero() && e.Message == "the model is unavailable"
		}},
		{"other model error", 3, `AGY_ERROR: {"short_error":"mock says no","status":"INVALID_ARGUMENT","error_code":400}` + "\n", false, func(e *TurnEnd) bool {
			return e.Failed && e.Limit == nil && e.Message == "mock says no"
		}},
	}
	for _, c := range cases {
		out := Antigravity{}.NewParser().Exit(c.code, c.stderr, c.interrupted)
		if out.Turn == nil || !c.check(out.Turn) {
			t.Errorf("%s: unexpected %+v", c.name, out.Turn)
		}
	}

	// A turn that reported its end is not judged again by the exit status.
	p := Antigravity{}.NewParser()
	if out := p.Line([]byte(`{"event":"result","result":{"conversation_id":"c","status":"SUCCESS","response":"ok\n"}}`)); out.Turn == nil || out.Turn.Failed {
		t.Fatalf("result: %+v", out)
	}
	if out := p.Exit(1, "noise", false); out.Turn != nil {
		t.Errorf("exit after a result: %+v", out.Turn)
	}
}

// The wording a subscription gets when its quota is used up was not
// observed (no logged-in run). These sentences are the format strings found
// in the 1.5.29 binary, filled in with what /usage prints as a countdown.
func TestAntigravityLimitWording(t *testing.T) {
	at := fixedNow(t)
	cases := []struct {
		msg   string
		limit bool
		until time.Time
	}{
		{"You've reached your quota limit. Resets in 3h 12m.", true, at.Add(3*time.Hour + 12*time.Minute)},
		{"You've reached your quota limit. Resets in 2d 1h 5m.", true, at.Add(49*time.Hour + 5*time.Minute)},
		{"You've reached your quota limit. Resets 2026-12-22T01:00:00Z.", true, time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC)},
		{"You've reached your quota limit. Resets tomorrow at 9.", true, time.Time{}},
		{"You've reached your quota limit.", true, time.Time{}},
		{"You have exhausted your quota on this model.", true, time.Time{}},
		{"Your AI credits balance is too low to continue.", true, time.Time{}},
		{"Your organization's prepaid balance is insufficient. Contact your administrator to add funds.", true, time.Time{}},
		{"agent executor error: generating and executing: Error 400, Message: mock says no, Status: INVALID_ARGUMENT, Details: []", false, time.Time{}},
		{"conversation \"x\" not found", false, time.Time{}},
		{"interrupted", false, time.Time{}},
	}
	for _, c := range cases {
		l := agyLimit(c.msg)
		if (l != nil) != c.limit || (l != nil && !l.Until.Equal(c.until)) {
			t.Errorf("%q: %+v", c.msg, l)
		}
	}
}

func TestAntigravityProcess(t *testing.T) {
	a := Antigravity{}
	s := agySession(t, true)
	if err := a.Install(s); err != nil {
		t.Fatal(err)
	}
	c, _ := a.Headless(s, "say:hello_world write:a.txt think")
	p := start(t, a, s, c)
	r := p.turn(false)
	if r.end == nil || r.end.Failed || r.ref == "" {
		t.Fatalf("turn 1: %+v ref %q; stderr %s", r.end, r.ref, p.stderr.String())
	}
	if got := r.texts(core.EventAssistant); len(got) != 1 || got[0] != "hello world" {
		t.Errorf("deltas must be joined into one message without the CLI's newline: %q", got)
	}
	if r.count(core.EventToolUse) != 1 || r.count(core.EventToolResult) != 1 || r.count(core.EventUsage) != 1 || r.count(core.EventError) != 0 {
		t.Errorf("events: %+v", r.events)
	}
	// The CLI's files are in the account's directory: $HOME/.gemini is a
	// link into it, the rest of the home is the session's own.
	if _, err := os.Stat(filepath.Join(s.ConfigDir, ".gemini", "antigravity-cli", "fake-sessions", r.ref+".log")); err != nil {
		t.Errorf("the conversation is not in the account directory: %v", err)
	}
	if target, err := os.Readlink(filepath.Join(s.StateDir, ".gemini")); err != nil || target != filepath.Join(s.ConfigDir, ".gemini") {
		t.Errorf("$HOME/.gemini must be a link into the account directory: %q %v", target, err)
	}

	s.Ref = r.ref
	c, _ = a.Headless(s, "second")
	r = start(t, a, s, c).turn(false)
	if r.ref != s.Ref || len(r.texts(core.EventAssistant)) != 1 || !strings.HasPrefix(r.texts(core.EventAssistant)[0], "ack 2:") {
		t.Errorf("resume: %q %v", r.ref, r.texts(core.EventAssistant))
	}

	c, _ = a.Headless(s, strings.Repeat("filler ", 20_000)+" say:long")
	r = start(t, a, s, c).turn(false)
	if got := r.texts(core.EventAssistant); len(got) != 1 || got[0] != "long" {
		t.Errorf("long prompt through the stream input: %v", got)
	}

	c, _ = a.Headless(s, "sleep")
	p = start(t, a, s, c)
	p.waitFor(core.EventAssistant, "working")
	p.cmd.Process.Signal(syscall.SIGINT)
	r = p.turn(true)
	if r.end == nil || !r.end.Interrupted || r.end.Failed {
		t.Errorf("interrupt: %+v", r.end)
	}

	c, _ = a.Headless(s, "limit")
	r = start(t, a, s, c).turn(false)
	if r.end == nil || !r.end.Failed || r.end.Limit == nil || time.Until(r.end.Limit.Until) < time.Hour || time.Until(r.end.Limit.Until) > 2*time.Hour {
		t.Errorf("limit: %+v", r.end)
	}

	c, _ = a.Headless(s, "fail")
	r = start(t, a, s, c).turn(false)
	if r.end == nil || !r.end.Failed || r.end.Limit != nil || !strings.Contains(r.end.Message, "Error 400") || r.count(core.EventError) != 1 {
		t.Errorf("fail: %+v %+v", r.end, r.events)
	}

	c, _ = a.Headless(s, "crash")
	p = start(t, a, s, c)
	r = p.turn(false)
	if r.end == nil || !r.end.Failed || !strings.Contains(r.end.Message, "crashing as asked") {
		t.Errorf("crash: %+v", r.end)
	}

	gone := s
	gone.Ref = "00000000-0000-4000-8000-000000000000"
	c, _ = a.Headless(gone, "x")
	r = start(t, a, gone, c).turn(false)
	if r.end == nil || !r.end.Failed || !strings.Contains(r.end.Message, "not found") || r.ref != "" {
		t.Errorf("unknown conversation: %+v ref %q", r.end, r.ref)
	}
}

func TestAntigravityStopHookEndToEnd(t *testing.T) {
	a := Antigravity{}
	s := agySession(t, true)
	gitRepo(t, s.WorkDir)
	if err := a.Install(s); err != nil {
		t.Fatal(err)
	}
	// Where the fake looks for its markers: the CLI's home is the account.
	home := filepath.Join(s.ConfigDir, ".gemini", "antigravity-cli")
	os.MkdirAll(home, 0o755)
	os.WriteFile(filepath.Join(home, "fake-run-hooks"), nil, 0o644)
	base := exec.Command(HookArgv(s, "base")[0], HookArgv(s, "base")[1:]...)
	base.Dir = s.WorkDir
	if err := base.Run(); err != nil {
		t.Fatal(err)
	}
	c, _ := a.Headless(s, "write:feature.go")
	p := start(t, a, s, c)
	r := p.turn(false)
	if r.end == nil || r.end.Failed {
		t.Fatalf("turn: %+v; stderr %s", r.end, p.stderr.String())
	}
	if !HookRan(s) {
		t.Fatal("the CLI did not run the installed Stop hook")
	}
	if b, _ := os.ReadFile(filepath.Join(s.WorkDir, "docs", "STATUS.md")); !strings.Contains(string(b), "updated by the fake") {
		t.Error("the reminder did not make the agent update the memory file")
	}
	// One turn for Galactus: the reminder is answered inside it.
	if r.count(core.EventToolUse) != 2 {
		t.Errorf("both the user's and the reminder's work belong to the turn: %+v", r.events)
	}
}

// TestAntigravityRealCLI drives the real agy binary through the adapter. It
// needs the binary and a stand-in for the Gemini API, so it only runs when
// asked to: GALACTUS_AGY_BIN is the path of agy, GALACTUS_AGY_GEMINI_URL the
// base URL of a server that answers streamGenerateContent (the CLI is put in
// API-key mode for this; a subscription login is not involved). It is how
// docs/spikes/agent-clis.md is re-checked when the CLI is upgraded.
func TestAntigravityRealCLI(t *testing.T) {
	bin, url := os.Getenv("GALACTUS_AGY_BIN"), os.Getenv("GALACTUS_AGY_GEMINI_URL")
	if bin == "" || url == "" {
		t.Skip("set GALACTUS_AGY_BIN and GALACTUS_AGY_GEMINI_URL to run against the real CLI")
	}
	a := Antigravity{}
	s := agySession(t, true)
	s.Bin = bin
	gitRepo(t, s.WorkDir)
	if err := a.Install(s); err != nil {
		t.Fatal(err)
	}
	// Test only: send model requests to the stand-in instead of an account.
	path := filepath.Join(s.InstallDir, agySettingsFile)
	var settings map[string]any
	b, _ := os.ReadFile(path)
	json.Unmarshal(b, &settings)
	settings["modelProvider"] = "gemini"
	b, _ = json.Marshal(settings)
	os.WriteFile(path, b, 0o644)
	extra := []string{"GEMINI_API_KEY=not-a-key", "GOOGLE_GEMINI_BASE_URL=" + url, "TERM=dumb"}

	base := exec.Command(HookArgv(s, "base")[0], HookArgv(s, "base")[1:]...)
	base.Dir = s.WorkDir
	if err := base.Run(); err != nil {
		t.Fatal(err)
	}
	c, err := a.Headless(s, "MOCKTOOL: run the tool")
	if err != nil {
		t.Fatal(err)
	}
	c.Env = append(c.Env, extra...)
	p := start(t, a, s, c)
	r := p.turn(false)
	if r.end == nil || r.end.Failed || r.ref == "" {
		t.Fatalf("turn 1: %+v ref %q; stderr %s", r.end, r.ref, p.stderr.String())
	}
	if r.count(core.EventToolUse) != 1 || r.count(core.EventToolResult) != 1 || r.count(core.EventAssistant) == 0 {
		t.Errorf("events: %+v", r.events)
	}
	if _, err := os.Stat(filepath.Join(s.WorkDir, "mock_tool.txt")); err != nil {
		t.Errorf("the agent's command did not run in the working tree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.ConfigDir, ".gemini", "antigravity-cli", "conversations", r.ref+".db")); err != nil {
		t.Errorf("the conversation is not in the account directory: %v", err)
	}
	if !HookRan(s) {
		t.Error("the CLI did not run the installed Stop hook")
	}

	s.Ref = r.ref
	c, _ = a.Headless(s, strings.Repeat("filler ", 20_000))
	c.Env = append(c.Env, extra...)
	p = start(t, a, s, c)
	r = p.turn(false)
	if r.end == nil || r.end.Failed || r.ref != s.Ref {
		t.Errorf("resume with a long prompt: %+v ref %q; stderr %s", r.end, r.ref, p.stderr.String())
	}

	// New conversations: the stand-in decides by the last user text it is
	// sent, and a resumed conversation ends with text of the CLI.
	s.Ref = ""
	c, _ = a.Headless(s, "MOCKLIMIT")
	c.Env = append(c.Env, extra...)
	r = start(t, a, s, c).turn(false)
	if r.end == nil || r.end.Limit == nil || r.end.Limit.Until.IsZero() {
		t.Errorf("limit: %+v", r.end)
	}

	c, _ = a.Headless(s, "MOCKSLOW")
	c.Env = append(c.Env, extra...)
	p = start(t, a, s, c)
	time.Sleep(3 * time.Second)
	p.cmd.Process.Signal(syscall.SIGINT)
	r = p.turn(true)
	if r.end == nil || !r.end.Interrupted {
		t.Errorf("interrupt: %+v", r.end)
	}
}
