package agent

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agent/fakecli"
	"github.com/megakuul/galactus/internal/core"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func TestMain(m *testing.M) {
	if os.Getenv(fakecli.Env) != "" {
		fakecli.Main()
	}
	os.Exit(m.Run())
}

// fixedNow makes the parsers' clock and time zone deterministic.
func fixedNow(t *testing.T) time.Time {
	t.Helper()
	at := time.Date(2026, 12, 21, 20, 0, 0, 0, time.UTC)
	old, oldLocal := now, time.Local
	now = func() time.Time { return at }
	time.Local = time.UTC
	t.Cleanup(func() { now, time.Local = old, oldLocal })
	return at
}

// TestParsersGolden feeds samples in the CLIs' documented and recorded
// output formats (testdata/<cli>/*.jsonl) through the parsers and compares
// everything they report with the .golden file next to the sample.
func TestParsersGolden(t *testing.T) {
	fixedNow(t)
	samples, err := filepath.Glob("testdata/*/*.jsonl")
	if err != nil || len(samples) == 0 {
		t.Fatalf("no samples: %v", err)
	}
	for _, sample := range samples {
		kind := core.AgentKind(filepath.Base(filepath.Dir(sample)))
		t.Run(string(kind)+"/"+strings.TrimSuffix(filepath.Base(sample), ".jsonl"), func(t *testing.T) {
			a, err := For(kind)
			if err != nil {
				t.Fatal(err)
			}
			in, err := os.Open(sample)
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			var got bytes.Buffer
			p := a.NewParser()
			write := func(out Output) {
				if out.TurnStart {
					fmt.Fprintf(&got, "%-11s\n", "TURN-START")
				}
				for _, d := range out.Deltas {
					b, _ := json.Marshal(d)
					fmt.Fprintf(&got, "%-11s %s\n", "DELTA", b)
				}
				if out.Tasks != nil {
					b, _ := json.Marshal(*out.Tasks)
					fmt.Fprintf(&got, "%-11s %s\n", "TASKS", b)
				}
				for _, n := range out.Notices {
					b, _ := json.Marshal(n.Data)
					fmt.Fprintf(&got, "%-11s %s %s\n", "NOTICE", n.Detail, b)
				}
				for _, e := range out.Events {
					if !json.Valid(e.Data) {
						t.Errorf("event data is not JSON: %s", e.Data)
					}
					fmt.Fprintf(&got, "%-11s %s\n", e.Kind, e.Data)
				}
				if out.Ref != "" {
					fmt.Fprintf(&got, "%-11s %s\n", "REF", out.Ref)
				}
				if out.Usage != nil {
					b, _ := json.Marshal(out.Usage)
					fmt.Fprintf(&got, "%-11s %s\n", "USAGE", b)
				}
				if out.Turn != nil {
					b, _ := json.Marshal(out.Turn)
					fmt.Fprintf(&got, "%-11s %s\n", "TURN-END", b)
				}
			}
			lines := 0
			if err := ReadLines(in, MaxLine, func(line []byte, truncated bool) {
				lines++
				if raw := RawEvent(line, truncated); !bytes.Equal(raw.Data, line) {
					t.Errorf("line %d is not kept unmodified as the raw event", lines)
				}
				write(p.Line(line))
			}); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&got, "-- process exits 0 --\n")
			write(p.Exit(0, "", false))

			golden := strings.TrimSuffix(sample, ".jsonl") + ".golden"
			if *update {
				if err := os.WriteFile(golden, got.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("%v (run with -update to create it)", err)
			}
			if !bytes.Equal(got.Bytes(), want) {
				t.Errorf("parser output differs from %s:\n--- got\n%s--- want\n%s", golden, got.Bytes(), want)
			}
		})
	}
}

func TestParsersIgnoreNoise(t *testing.T) {
	for _, kind := range []core.AgentKind{core.AgentClaude, core.AgentCodex, core.AgentGemini} {
		a, _ := For(kind)
		p := a.NewParser()
		for _, line := range []string{"", "plain text from a wrapper", "{", `"a string"`, `[1,2]`, `{"type":"something_new","x":1}`, `{"no_type":true}`, `{"type":"assistant"}`, `{"type":"item.completed"}`, `{"type":"result"}`} {
			out := p.Line([]byte(line))
			if line != `{"type":"result"}` && (out.Turn != nil || out.Ref != "") {
				t.Errorf("%s: %q produced %+v", kind, line, out)
			}
		}
	}
}

func TestParserExit(t *testing.T) {
	fixedNow(t)
	cases := []struct {
		kind        core.AgentKind
		code        int
		stderr      string
		interrupted bool
		check       func(*TurnEnd) bool
	}{
		{core.AgentClaude, 143, "", true, func(e *TurnEnd) bool { return e.Interrupted }},
		{core.AgentClaude, 1, "No conversation found with session ID: x\n", false, func(e *TurnEnd) bool {
			return e.Failed && strings.Contains(e.Message, "No conversation found")
		}},
		{core.AgentCodex, 1, "", true, func(e *TurnEnd) bool { return e.Interrupted }},
		{core.AgentCodex, 1, "Error: thread/resume: thread/resume failed: no rollout found for thread id x (code -32600)\n", false, func(e *TurnEnd) bool {
			return e.Failed && strings.Contains(e.Message, "no rollout found") && e.Limit == nil
		}},
		{core.AgentCodex, 1, "ERROR: You’ve hit your usage limit. Try again at 11:15 PM.\n", false, func(e *TurnEnd) bool {
			return e.Failed && e.Limit != nil && e.Limit.Until.Equal(time.Date(2026, 12, 21, 23, 15, 0, 0, time.UTC))
		}},
		{core.AgentGemini, 0, "", true, func(e *TurnEnd) bool { return e.Interrupted }},
		{core.AgentGemini, 0, "", false, func(e *TurnEnd) bool { return e.Failed }},
		{core.AgentGemini, 41, "Manual authorization is required but the current session is non-interactive.\n", false, func(e *TurnEnd) bool {
			return e.Failed && strings.Contains(e.Message, "not logged in") && e.Limit == nil
		}},
		{core.AgentGemini, 173, "RESOURCE_EXHAUSTED: quota\n", false, func(e *TurnEnd) bool { return e.Failed && e.Limit != nil }},
	}
	for i, c := range cases {
		a, _ := For(c.kind)
		out := a.NewParser().Exit(c.code, c.stderr, c.interrupted)
		if out.Turn == nil || !c.check(out.Turn) {
			t.Errorf("case %d (%s, exit %d): unexpected %+v", i, c.kind, c.code, out.Turn)
		}
	}
}

func TestCodexResetTime(t *testing.T) {
	ref := time.Date(2026, 12, 21, 20, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"9:32 PM":                time.Date(2026, 12, 21, 21, 32, 0, 0, time.UTC),
		"1:05 AM":                time.Date(2026, 12, 22, 1, 5, 0, 0, time.UTC), // already past today: tomorrow
		"Dec 22nd, 2026 3:05 AM": time.Date(2026, 12, 22, 3, 5, 0, 0, time.UTC),
		"Jan 1st, 2027 12:00 PM": time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC),
		"soon":                   {},
	} {
		if got := parseCodexTime(in, ref); !got.Equal(want) {
			t.Errorf("%q: got %v, want %v", in, got, want)
		}
	}
}

func TestReadLinesBoundsMemory(t *testing.T) {
	long := strings.Repeat("x", 300_000)
	in := "short\r\n" + long + "\n\n" + `{"a":1}` + "\nno newline at end"
	type rec struct {
		line      string
		truncated bool
	}
	var got []rec
	if err := ReadLines(strings.NewReader(in), 100_000, func(line []byte, truncated bool) {
		got = append(got, rec{string(line), truncated})
	}); err != nil {
		t.Fatal(err)
	}
	want := []rec{{"short", false}, {long[:100_000], true}, {"", false}, {`{"a":1}`, false}, {"no newline at end", false}}
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d: got (%d bytes, truncated=%v), want (%d bytes, truncated=%v)", i, len(got[i].line), got[i].truncated, len(want[i].line), want[i].truncated)
		}
	}
	raw := RawEvent([]byte(long[:100_000]), true)
	var data struct {
		Truncated bool `json:"truncated"`
		Bytes     int  `json:"bytes"`
	}
	if err := json.Unmarshal(raw.Data, &data); err != nil || !data.Truncated || data.Bytes != 100_000 || len(raw.Data) > 70_000 {
		t.Errorf("a cut line must be recorded as a small marker, got %d bytes: %v", len(raw.Data), err)
	}
	if raw := RawEvent([]byte("not json"), false); string(raw.Data) != `{"text":"not json"}` {
		t.Errorf("got %s", raw.Data)
	}
}

// --------------------------------------------------------------- commands

func testSession(t *testing.T, kind string) Session {
	t.Helper()
	root := t.TempDir()
	s := Session{
		WorkDir:    filepath.Join(root, "work"),
		ConfigDir:  filepath.Join(root, "account"),
		InstallDir: filepath.Join(root, "install"),
		StateDir:   filepath.Join(root, "state"),
	}
	for _, d := range []string{s.WorkDir, s.ConfigDir, s.InstallDir, s.StateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bin, err := fakecli.Install(root, kind, os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	s.Bin = bin
	return s
}

func TestCommandLines(t *testing.T) {
	has := func(argv []string, seq ...string) bool {
		for i := 0; i+len(seq) <= len(argv); i++ {
			if strings.Join(argv[i:i+len(seq)], "\x00") == strings.Join(seq, "\x00") {
				return true
			}
		}
		return false
	}
	envHas := func(env []string, kv string) bool { return has(env, kv) }

	t.Run("claude", func(t *testing.T) {
		s := testSession(t, "claude")
		a := Claude{}
		if err := a.Install(s); err != nil {
			t.Fatal(err)
		}
		s.Ref, s.RefAssigned = a.NewRef(), true
		c, err := a.Headless(s, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, seq := range [][]string{{"--print"}, {"--input-format", "stream-json"}, {"--output-format", "stream-json"}, {"--verbose"},
			{"--permission-mode", "bypassPermissions"}, {"--settings", filepath.Join(s.InstallDir, "claude-settings.json")}, {"--session-id", s.Ref}} {
			if !has(c.Argv, seq...) {
				t.Errorf("headless command lacks %v: %v", seq, c.Argv)
			}
		}
		for _, v := range []string{"DISABLE_ERROR_REPORTING=1", "DISABLE_FEEDBACK_COMMAND=1", "CLAUDE_CODE_DISABLE_FEEDBACK_SURVEY=1"} {
			if !envHas(c.Env, v) {
				t.Errorf("%s is missing: %q", v, c.Env)
			}
		}
		if !envHas(c.Env, "CLAUDE_CONFIG_DIR="+s.ConfigDir) || c.CloseStdin {
			t.Errorf("env %v, close stdin %v", c.Env, c.CloseStdin)
		}
		s.RefAssigned = false
		c, _ = a.Headless(s, "")
		if !has(c.Argv, "--resume", s.Ref) || has(c.Argv, "--session-id") {
			t.Errorf("a conversation that exists must be resumed: %v", c.Argv)
		}
		at, _ := a.Attach(s)
		if has(at.Argv, "--print") || !has(at.Argv, "--resume", s.Ref) || !has(at.Argv, "--permission-mode", "bypassPermissions") {
			t.Errorf("attach: %v", at.Argv)
		}
		lg, _ := a.Login(s)
		if !has(lg.Argv, "auth", "login") || !envHas(lg.Env, "CLAUDE_CONFIG_DIR="+s.ConfigDir) {
			t.Errorf("login: %v %v", lg.Argv, lg.Env)
		}
		var settings struct {
			Hooks map[string][]struct {
				Hooks []struct{ Type, Command string }
			}
			Skip bool `json:"skipDangerousModePermissionPrompt"`
		}
		b, _ := os.ReadFile(filepath.Join(s.InstallDir, "claude-settings.json"))
		if err := json.Unmarshal(b, &settings); err != nil || len(settings.Hooks["Stop"]) != 1 || !settings.Skip ||
			!strings.Contains(settings.Hooks["Stop"][0].Hooks[0].Command, "hook.sh' stop block") {
			t.Errorf("settings: %s (%v)", b, err)
		}
		in, _ := a.Input("line one\nline \"two\"")
		var msg struct {
			Type    string
			Message struct{ Role, Content string }
		}
		if err := json.Unmarshal(in, &msg); err != nil || msg.Type != "user" || msg.Message.Role != "user" || msg.Message.Content != "line one\nline \"two\"" ||
			bytes.Count(in, []byte("\n")) != 1 || in[len(in)-1] != '\n' {
			t.Errorf("input must be exactly one JSON line: %q", in)
		}
		if i := a.InterruptInput(); !json.Valid(i) || !bytes.Contains(i, []byte(`"subtype":"interrupt"`)) {
			t.Errorf("interrupt: %q", i)
		}
	})

	t.Run("codex", func(t *testing.T) {
		s := testSession(t, "codex")
		a := Codex{}
		if err := a.Install(s); err != nil {
			t.Fatal(err)
		}
		c, err := a.Headless(s, "do it")
		if err != nil {
			t.Fatal(err)
		}
		if c.Argv[1] != "exec" || c.Argv[len(c.Argv)-1] != "-" || string(c.Stdin) != "do it" || !c.CloseStdin {
			t.Errorf("the prompt goes through stdin: %v", c.Argv)
		}
		for _, seq := range [][]string{{"--json"}, {"-C", s.WorkDir}, {"--dangerously-bypass-approvals-and-sandbox"}, {"--dangerously-bypass-hook-trust"}} {
			if !has(c.Argv, seq...) {
				t.Errorf("headless command lacks %v", seq)
			}
		}
		if has(c.Argv, "resume") {
			t.Error("first turn must not resume")
		}
		if !slices.Contains(c.Argv, "analytics.enabled=false") || !slices.Contains(c.Argv, "feedback.enabled=false") || !slices.Contains(c.Argv, `history.persistence="none"`) {
			t.Errorf("analytics, feedback and the prompt history must be off: %q", c.Argv)
		}
		if !envHas(c.Env, "CODEX_HOME="+s.ConfigDir) {
			t.Errorf("env %v", c.Env)
		}
		hook := ""
		for _, a := range c.Argv {
			if strings.HasPrefix(a, "hooks.Stop=") {
				hook = a
			}
		}
		if !strings.Contains(hook, `type="command"`) || !strings.Contains(hook, "stop block") {
			t.Errorf("stop hook override: %q", hook)
		}
		if !slices.ContainsFunc(c.Argv, func(a string) bool {
			return strings.HasPrefix(a, `hooks.PreToolUse=[{matcher="^apply_patch$"`) && strings.Contains(a, "edit codex")
		}) {
			t.Errorf("no hook before edits: %q", c.Argv)
		}
		s.Ref = "01a29a13-7016-77e1-807d-3c809af9cbea"
		c, _ = a.Headless(s, "more")
		n := len(c.Argv)
		if c.Argv[n-3] != "resume" || c.Argv[n-2] != s.Ref || c.Argv[n-1] != "-" {
			t.Errorf("resume: %v", c.Argv)
		}
		for i, arg := range c.Argv {
			if arg == "-C" && i > n-3 {
				t.Error("`codex exec resume` rejects -C after the subcommand")
			}
		}
		if _, err := a.Headless(s, " "); err == nil {
			t.Error("an empty prompt must be refused")
		}
		at, _ := a.Attach(s)
		if at.Argv[1] != "resume" || at.Argv[len(at.Argv)-1] != s.Ref {
			t.Errorf("attach: %v", at.Argv)
		}
		s.Ref = ""
		if _, err := a.Attach(s); err == nil {
			t.Error("attach without a thread must fail explicitly")
		}
		lg, _ := a.Login(s)
		if !has(lg.Argv, "login", "--device-auth") {
			t.Errorf("login: %v", lg.Argv)
		}
		if _, err := a.Input("x"); err == nil {
			t.Error("codex has no stdin protocol in exec mode")
		}
	})

	t.Run("gemini", func(t *testing.T) {
		s := testSession(t, "gemini")
		a := Gemini{}
		if err := a.Install(s); err != nil {
			t.Fatal(err)
		}
		s.Ref, s.RefAssigned = a.NewRef(), true
		c, err := a.Headless(s, "do it")
		if err != nil {
			t.Fatal(err)
		}
		for _, seq := range [][]string{{"--output-format", "stream-json"}, {"--approval-mode", "yolo"}, {"--skip-trust"}, {"--session-id", s.Ref}, {"--prompt", "do it"}} {
			if !has(c.Argv, seq...) {
				t.Errorf("headless command lacks %v: %v", seq, c.Argv)
			}
		}
		for _, kv := range []string{"GEMINI_CLI_HOME=" + s.ConfigDir, "GEMINI_CLI_TRUST_WORKSPACE=true", "GEMINI_SANDBOX=false", "GEMINI_CLI_NO_RELAUNCH=true",
			"GEMINI_CLI_SYSTEM_SETTINGS_PATH=" + filepath.Join(s.InstallDir, "gemini-settings.json")} {
			if !envHas(c.Env, kv) {
				t.Errorf("env lacks %s", kv)
			}
		}
		if !c.CloseStdin || len(c.Stdin) != 0 {
			t.Error("stdin must be closed empty, or gemini waits for it")
		}
		s.RefAssigned = false
		c, _ = a.Headless(s, strings.Repeat("long ", 40_000))
		if !has(c.Argv, "--resume", s.Ref) || len(c.Stdin) != 200_000 {
			t.Errorf("a prompt beyond the argument size limit goes through stdin (%d bytes on stdin)", len(c.Stdin))
		}
		for _, arg := range c.Argv {
			if len(arg) > maxArg {
				t.Error("argument too long for execve")
			}
		}
		var settings struct {
			Hooks map[string][]struct {
				Hooks []struct{ Type, Command string }
			}
		}
		b, _ := os.ReadFile(filepath.Join(s.InstallDir, "gemini-settings.json"))
		if err := json.Unmarshal(b, &settings); err != nil || len(settings.Hooks["AfterAgent"]) != 1 ||
			!strings.Contains(settings.Hooks["AfterAgent"][0].Hooks[0].Command, "stop deny") {
			t.Errorf("settings: %s (%v)", b, err)
		}
		if !bytes.Contains(b, []byte(`"usageStatisticsEnabled": false`)) {
			t.Errorf("usage statistics must be off: %s", b)
		}
	})

	t.Run("nothing is written outside the install directory", func(t *testing.T) {
		for _, kind := range []core.AgentKind{core.AgentClaude, core.AgentCodex, core.AgentGemini} {
			s := testSession(t, string(kind))
			a, _ := For(kind)
			if err := a.Install(s); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{s.WorkDir, s.ConfigDir} {
				if entries, _ := os.ReadDir(dir); len(entries) != 0 {
					t.Errorf("%s: Install wrote into %s", kind, dir)
				}
			}
		}
	})
}

// ------------------------------------------------------------------- hook

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func gitRepo(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	git(t, dir, "init", "-q", "-b", "work")
	os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored/\n"), 0o644)
	os.MkdirAll(filepath.Join(dir, "docs"), 0o755)
	os.WriteFile(filepath.Join(dir, "docs", "STATUS.md"), []byte("# Status\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644)
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "initial")
}

func TestMemoryHook(t *testing.T) {
	s := testSession(t, "claude")
	gitRepo(t, s.WorkDir)
	if err := (Claude{}).Install(s); err != nil {
		t.Fatal(err)
	}
	hook := func(mode ...string) string {
		t.Helper()
		argv := append(HookArgv(s, mode[0]), mode[1:]...)
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = s.WorkDir
		cmd.Stdin = strings.NewReader(`{"hook_event_name":"Stop","stop_hook_active":false}`)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("hook %v: %v", mode, err)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(path, content string) {
		t.Helper()
		full := filepath.Join(s.WorkDir, path)
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s: got %q, want %q", what, got, want)
		}
	}

	hook("base")
	expect("nothing changed", hook("check"), "ok")

	write("main.go", "package main // edited\n")
	expect("code changed, memory untouched", hook("check"), "nag")
	expect("the reminder is given once per turn", hook("check"), "ok")

	hook("base")
	write("main.go", "package main // edited again\n")
	write("docs/STATUS.md", "# Status\n\nedited\n")
	expect("code and memory changed", hook("check"), "ok")

	hook("base")
	write("new/untracked.go", "package x\n")
	expect("a new untracked file is a change", hook("check"), "nag")

	hook("base")
	write("ignored/build.o", "binary")
	expect("ignored files do not count", hook("check"), "ok")

	hook("base")
	write("main.go", "package main // committed\n")
	git(t, s.WorkDir, "add", "-A")
	git(t, s.WorkDir, "commit", "-q", "-m", "work")
	expect("a change that was committed during the turn still counts", hook("check"), "nag")

	hook("base")
	write("docs/DECISIONS.md", "# Decisions\n")
	expect("only memory changed", hook("check"), "ok")

	// A brief that is due holds back edits and, once, the end of the turn.
	editWith := func(cli string, call any) string {
		t.Helper()
		cmd := exec.Command("/bin/sh", filepath.Join(s.InstallDir, "hook.sh"), "edit", cli)
		cmd.Dir = s.WorkDir
		in, _ := json.Marshal(call)
		cmd.Stdin = bytes.NewReader(in)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	edit := func(path string) string {
		t.Helper()
		return editWith("claude", map[string]any{"tool_name": "Write", "tool_input": map[string]string{"file_path": path, "content": `x "_path":"y`}})
	}
	// Codex names files in its patch, Antigravity in an argument, both mostly
	// relative to the working tree.
	patch := func(path string) string {
		return editWith("codex", map[string]any{"tool_name": "apply_patch", "tool_input": map[string]string{"command": "*** Begin Patch\n*** Update File: " + path + "\n@@\n-a\n+b\n*** End Patch"}})
	}
	agy := func(path string) string {
		return editWith("antigravity", map[string]any{"toolCall": map[string]any{"name": "write_file", "args": map[string]string{"Path": path, "Content": "x"}}})
	}
	inTree := filepath.Join(s.WorkDir, "main.go")
	expect("no brief is due", edit(inTree), "")
	hook("base", "due")
	if out := edit(inTree); !strings.Contains(out, `"permissionDecision":"deny"`) || !json.Valid([]byte(out)) {
		t.Errorf("an edit before the brief: %q", out)
	}
	expect("a file outside the tree", edit("/tmp/notes.md"), "")
	for _, path := range []string{inTree, "main.go"} {
		if out := patch(path); !strings.Contains(out, `"permissionDecision":"deny"`) {
			t.Errorf("codex edits %s before the brief: %q", path, out)
		}
		if out := agy(path); !strings.Contains(out, `"decision":"deny"`) || !strings.Contains(out, "galactus brief") {
			t.Errorf("antigravity edits %s before the brief: %q", path, out)
		}
	}
	expect("codex, a file outside the tree", patch("/tmp/notes.md"), "")
	expect("antigravity, a file outside the tree", strings.TrimSpace(agy("/tmp/notes.md")), "{}")
	expect("nothing changed for a question", hook("check"), "ok")
	write("main.go", "package main // by a command\n")
	write("docs/STATUS.md", "# Status\n\nand the memory\n")
	if out := hook("stop", "block"); !strings.Contains(out, "galactus brief") {
		t.Errorf("a turn that changed files without a brief ends with %q", out)
	}
	expect("told once", hook("stop", "block"), "{}")
	hook("base")
	if edit(inTree) == "" {
		t.Error("Galactus's own prompt made the brief unnecessary")
	}
	if err := BriefFiled(s.StateDir); err != nil {
		t.Fatal(err)
	}
	expect("filed", edit(inTree), "")
	expect("filed, codex", patch("main.go"), "")
	expect("filed, antigravity", strings.TrimSpace(agy("main.go")), "{}")
	if err := BriefFiled(s.StateDir); err != nil {
		t.Errorf("filing twice: %v", err)
	}

	// Files of others that a merge brings in are not the agent's.
	main := strings.TrimSpace(git(t, s.WorkDir, "rev-parse", "--abbrev-ref", "HEAD"))
	git(t, s.WorkDir, "add", "-A")
	git(t, s.WorkDir, "commit", "-q", "-m", "all")
	git(t, s.WorkDir, "checkout", "-q", "-b", "other")
	write("docs/STATUS.md", "# Status\n\nof somebody else\n")
	write("theirs.go", "package x\n")
	git(t, s.WorkDir, "add", "-A")
	git(t, s.WorkDir, "commit", "-q", "-m", "other")
	git(t, s.WorkDir, "checkout", "-q", main)
	write("mine.go", "package x\n")
	git(t, s.WorkDir, "add", "-A")
	git(t, s.WorkDir, "commit", "-q", "-m", "mine")
	hook("base")
	git(t, s.WorkDir, "merge", "-q", "-m", "merge", "other")
	expect("only a merge", hook("check"), "ok")
	write("mine.go", "package x // edited\n")
	expect("a merge touched memory, the agent did not", hook("check"), "nag")

	// The hook must not disturb the user's index: a file the agent left
	// unstaged stays unstaged.
	hook("base")
	write("unstaged.go", "package x\n")
	hook("check")
	if st := git(t, s.WorkDir, "status", "--porcelain", "--", "unstaged.go"); !strings.HasPrefix(st, "??") {
		t.Errorf("the hook staged files in the real index: %q", st)
	}

	// The CLI-facing mode answers in the hook protocol and leaves a marker.
	hook("base")
	if HookRan(s) {
		t.Error("base must clear the marker")
	}
	write("main.go", "package main // once more\n")
	var decision struct{ Decision, Reason string }
	out := hook("stop", "block")
	if err := json.Unmarshal([]byte(out), &decision); err != nil || decision.Decision != "block" || decision.Reason != MemoryReminder {
		t.Errorf("stop hook answer: %q (%v)", out, err)
	}
	if !HookRan(s) {
		t.Error("the stop hook must leave its marker")
	}
	expect("second stop of the same turn lets the agent stop", hook("stop", "block"), "{}")
}

func TestMemoryHookOutsideGit(t *testing.T) {
	s := testSession(t, "gemini")
	if err := (Gemini{}).Install(s); err != nil {
		t.Fatal(err)
	}
	for _, mode := range [][]string{{"base"}, {"check"}, {"stop", "deny"}} {
		argv := append(HookArgv(s, mode[0]), mode[1:]...)
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = s.WorkDir
		// Not a repository even if the temp dir is inside one.
		cmd.Env = append(os.Environ(), "GIT_CEILING_DIRECTORIES="+filepath.Dir(s.WorkDir))
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("hook %v must not fail outside a repository: %v", mode, err)
		}
		if got := strings.TrimSpace(string(out)); mode[0] != "base" && got != "ok" && got != "{}" {
			t.Errorf("hook %v outside a repository: %q", mode, got)
		}
	}
}

// ------------------------------------------------------- process handling

// proc runs an adapter's command against the fake CLI the way the session
// manager does, without a sandbox.
type proc struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	outs   chan Output
	parser Parser
	stderr bytes.Buffer
	raw    int
}

func start(t *testing.T, a Adapter, s Session, c Command) *proc {
	t.Helper()
	cmd := exec.Command(c.Argv[0], c.Argv[1:]...)
	cmd.Dir = s.WorkDir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + s.StateDir}, c.Env...)
	if err := LinkHome(a, s, s.StateDir); err != nil {
		t.Fatal(err)
	}
	p := &proc{t: t, cmd: cmd, outs: make(chan Output, 256), parser: a.NewParser()}
	cmd.Stderr = &p.stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p.stdin = stdin
	if len(c.Stdin) > 0 {
		stdin.Write(c.Stdin)
	}
	if c.CloseStdin {
		stdin.Close()
	}
	go func() {
		ReadLines(bufio.NewReader(stdout), MaxLine, func(line []byte, truncated bool) {
			p.raw++
			p.outs <- p.parser.Line(line)
		})
		close(p.outs)
	}()
	t.Cleanup(func() { cmd.Process.Kill() })
	return p
}

type turnResult struct {
	events []core.Event
	ref    string
	end    *TurnEnd
	usage  *core.Usage
}

func (r turnResult) texts(kind core.EventKind) []string {
	var out []string
	for _, e := range r.events {
		if e.Kind == kind {
			var d struct{ Text, Message string }
			json.Unmarshal(e.Data, &d)
			out = append(out, d.Text+d.Message)
		}
	}
	return out
}

func (r turnResult) count(kind core.EventKind) int {
	n := 0
	for _, e := range r.events {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// turn collects output until the turn ends or the process exits.
func (p *proc) turn(interrupted bool) turnResult {
	p.t.Helper()
	var r turnResult
	timeout := time.After(20 * time.Second)
	for {
		select {
		case out, ok := <-p.outs:
			if !ok {
				err := p.cmd.Wait()
				code := 0
				if ee, isExit := err.(*exec.ExitError); isExit {
					code = ee.ExitCode()
				}
				out := p.parser.Exit(code, p.stderr.String(), interrupted)
				r.events = append(r.events, out.Events...)
				r.end = out.Turn
				return r
			}
			r.events = append(r.events, out.Events...)
			if out.Ref != "" {
				r.ref = out.Ref
			}
			if out.Usage != nil {
				r.usage = out.Usage
			}
			if out.Turn != nil {
				r.end = out.Turn
				return r
			}
		case <-timeout:
			p.t.Fatalf("turn did not end; stderr: %s", p.stderr.String())
		}
	}
}

func (p *proc) waitFor(kind core.EventKind, text string) {
	p.t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		select {
		case out, ok := <-p.outs:
			if !ok {
				p.t.Fatalf("process ended before %q; stderr: %s", text, p.stderr.String())
			}
			for _, e := range out.Events {
				if e.Kind == kind && strings.Contains(string(e.Data), text) {
					return
				}
			}
		case <-timeout:
			p.t.Fatalf("never saw %q", text)
		}
	}
}

func TestClaudeProcess(t *testing.T) {
	a := Claude{}
	s := testSession(t, "claude")
	if err := a.Install(s); err != nil {
		t.Fatal(err)
	}
	s.Ref, s.RefAssigned = a.NewRef(), true
	c, _ := a.Headless(s, "")
	p := start(t, a, s, c)
	send := func(text string) {
		in, _ := a.Input(text)
		if _, err := p.stdin.Write(in); err != nil {
			t.Fatal(err)
		}
	}

	send("think say:hello write:a.txt")
	r := p.turn(false)
	if r.ref != s.Ref {
		t.Errorf("the CLI must run on the session ID Galactus assigned: got %q", r.ref)
	}
	if r.end == nil || r.end.Failed || r.end.Interrupted {
		t.Fatalf("turn 1: %+v", r.end)
	}
	if got := r.texts(core.EventAssistant); len(got) != 1 || got[0] != "hello" {
		t.Errorf("assistant texts %v", got)
	}
	if r.count(core.EventThinking) != 1 || r.count(core.EventToolUse) != 1 || r.count(core.EventToolResult) != 1 {
		t.Errorf("events: %+v", r.events)
	}
	if r.usage == nil || r.usage.WindowPercent != 37 || r.usage.WeeklyPercent != 42 || r.usage.WindowResets.IsZero() || !r.usage.LimitedUntil.IsZero() {
		t.Errorf("usage from rate_limit_event: %+v", r.usage)
	}
	if _, err := os.Stat(filepath.Join(s.WorkDir, "a.txt")); err != nil {
		t.Error("the tool did not run in the working tree")
	}

	// Same process, next turn: the conversation continues.
	send("second")
	if r = p.turn(false); len(r.texts(core.EventAssistant)) != 1 || !strings.HasPrefix(r.texts(core.EventAssistant)[0], "ack 2:") {
		t.Errorf("turn 2: %v", r.texts(core.EventAssistant))
	}

	// Interrupt through the control protocol: the turn ends, the process stays.
	send("sleep")
	p.waitFor(core.EventAssistant, "working")
	if _, err := p.stdin.Write(a.InterruptInput()); err != nil {
		t.Fatal(err)
	}
	if r = p.turn(true); r.end == nil || !r.end.Interrupted {
		t.Fatalf("interrupted turn: %+v", r.end)
	}
	send("after the interrupt")
	if r = p.turn(false); r.end.Failed || !strings.HasPrefix(r.texts(core.EventAssistant)[0], "ack 4:") {
		t.Errorf("the process must survive an interrupt with its conversation: %+v %v", r.end, r.texts(core.EventAssistant))
	}

	send("limit")
	r = p.turn(false)
	if r.end == nil || r.end.Limit == nil || time.Until(r.end.Limit.Until) < time.Hour || time.Until(r.end.Limit.Until) > 3*time.Hour {
		t.Fatalf("limit: %+v", r.end)
	}
	if r.usage == nil || r.usage.LimitedUntil.IsZero() || r.usage.WindowPercent != 100 {
		t.Errorf("usage at the limit: %+v", r.usage)
	}

	// Closing stdin ends the process.
	p.stdin.Close()
	if r = p.turn(false); r.end == nil {
		t.Error("Exit must classify the end of the process")
	}

	// A new process resumes the conversation by its ID.
	s.RefAssigned = false
	c, _ = a.Headless(s, "")
	p = start(t, a, s, c)
	in, _ := a.Input("resumed")
	p.stdin.Write(in)
	if r = p.turn(false); r.ref != s.Ref || !strings.HasPrefix(r.texts(core.EventAssistant)[0], "ack 6:") {
		t.Errorf("resume: ref %q, %v", r.ref, r.texts(core.EventAssistant))
	}
	p.stdin.Close()

	// Resuming a conversation that does not exist is reported, not hidden.
	s.Ref = a.NewRef()
	c, _ = a.Headless(s, "")
	p = start(t, a, s, c)
	if r = p.turn(false); r.end == nil || !r.end.Failed || !strings.Contains(r.end.Message, "No conversation found") {
		t.Errorf("unknown session: %+v", r.end)
	}
}

func TestClaudeStopHookEndToEnd(t *testing.T) {
	a := Claude{}
	s := testSession(t, "claude")
	gitRepo(t, s.WorkDir)
	if err := a.Install(s); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(s.ConfigDir, "fake-run-hooks"), nil, 0o644)
	base := exec.Command(HookArgv(s, "base")[0], HookArgv(s, "base")[1:]...)
	base.Dir = s.WorkDir
	if err := base.Run(); err != nil {
		t.Fatal(err)
	}
	s.Ref, s.RefAssigned = a.NewRef(), true
	c, _ := a.Headless(s, "")
	p := start(t, a, s, c)
	in, _ := a.Input("write:feature.go")
	p.stdin.Write(in)
	r := p.turn(false)
	p.stdin.Close()
	if r.end == nil || r.end.Failed {
		t.Fatalf("turn: %+v; stderr %s", r.end, p.stderr.String())
	}
	if !HookRan(s) {
		t.Fatal("the CLI did not run the installed Stop hook")
	}
	feedback := false
	for _, e := range r.events {
		if e.Kind == core.EventUser && strings.Contains(string(e.Data), "Stop hook feedback") && strings.Contains(string(e.Data), `"synthetic":true`) {
			feedback = true
		}
	}
	if !feedback {
		t.Errorf("the hook's reminder must show up in the stream: %+v", r.events)
	}
	if b, _ := os.ReadFile(filepath.Join(s.WorkDir, "docs", "STATUS.md")); !strings.Contains(string(b), "updated by the fake") {
		t.Error("the reminder did not make the agent update the memory file")
	}
}

func TestCodexProcess(t *testing.T) {
	a := Codex{}
	s := testSession(t, "codex")
	if err := a.Install(s); err != nil {
		t.Fatal(err)
	}
	c, err := a.Headless(s, "think say:hello write:a.txt")
	if err != nil {
		t.Fatal(err)
	}
	r := start(t, a, s, c).turn(false)
	if r.end == nil || r.end.Failed || r.ref == "" {
		t.Fatalf("turn 1: %+v ref %q", r.end, r.ref)
	}
	if got := r.texts(core.EventAssistant); len(got) != 1 || got[0] != "hello" {
		t.Errorf("assistant texts %v", got)
	}
	if r.count(core.EventThinking) != 1 || r.count(core.EventToolUse) != 1 || r.count(core.EventToolResult) != 1 || r.count(core.EventUsage) != 1 {
		t.Errorf("events: %+v", r.events)
	}
	s.Ref = r.ref
	if u, ok := a.Usage(s); !ok || u.WindowPercent != 12.5 || u.WeeklyPercent != 40 || u.WindowResets.IsZero() || u.WeeklyResets.IsZero() {
		t.Errorf("usage from the rollout file: %+v %v", u, ok)
	}

	c, _ = a.Headless(s, "second")
	r = start(t, a, s, c).turn(false)
	if r.ref != s.Ref || !strings.HasPrefix(r.texts(core.EventAssistant)[0], "ack 2:") {
		t.Errorf("resume: ref %q %v", r.ref, r.texts(core.EventAssistant))
	}

	c, _ = a.Headless(s, "sleep")
	p := start(t, a, s, c)
	p.waitFor(core.EventAssistant, "working")
	p.cmd.Process.Signal(syscall.SIGINT)
	if r = p.turn(true); r.end == nil || !r.end.Interrupted {
		t.Errorf("interrupt: %+v", r.end)
	}

	c, _ = a.Headless(s, "limit")
	r = start(t, a, s, c).turn(false)
	if r.end == nil || r.end.Limit == nil || time.Until(r.end.Limit.Until) < time.Hour || time.Until(r.end.Limit.Until) > 3*time.Hour {
		t.Errorf("limit: %+v", r.end)
	}

	c, _ = a.Headless(s, "crash")
	r = start(t, a, s, c).turn(false)
	if r.end == nil || !r.end.Failed || !strings.Contains(r.end.Message, "crashing as asked") {
		t.Errorf("crash: %+v", r.end)
	}

	s.Ref = "00000000-0000-4000-8000-000000000000"
	c, _ = a.Headless(s, "x")
	r = start(t, a, s, c).turn(false)
	if r.end == nil || !r.end.Failed || !strings.Contains(r.end.Message, "no rollout found") {
		t.Errorf("unknown thread: %+v", r.end)
	}
	if _, ok := a.Usage(s); ok {
		t.Error("no usage for an unknown thread")
	}
}

func TestGeminiProcess(t *testing.T) {
	a := Gemini{}
	s := testSession(t, "gemini")
	if err := a.Install(s); err != nil {
		t.Fatal(err)
	}
	s.Ref, s.RefAssigned = a.NewRef(), true
	c, _ := a.Headless(s, "say:hello_world write:a.txt")
	r := start(t, a, s, c).turn(false)
	if r.end == nil || r.end.Failed || r.ref != s.Ref {
		t.Fatalf("turn 1: %+v ref %q", r.end, r.ref)
	}
	if got := r.texts(core.EventAssistant); len(got) != 1 || got[0] != "hello world" {
		t.Errorf("deltas must be joined into one message: %v", got)
	}
	if r.count(core.EventToolUse) != 1 || r.count(core.EventToolResult) != 1 || r.count(core.EventUser) != 0 {
		t.Errorf("events: %+v", r.events)
	}

	s.RefAssigned = false
	c, _ = a.Headless(s, "second")
	r = start(t, a, s, c).turn(false)
	if r.ref != s.Ref || !strings.HasPrefix(r.texts(core.EventAssistant)[0], "ack 2:") {
		t.Errorf("resume: %q %v", r.ref, r.texts(core.EventAssistant))
	}

	c, _ = a.Headless(s, strings.Repeat("filler ", 20_000)+" say:long")
	r = start(t, a, s, c).turn(false)
	if got := r.texts(core.EventAssistant); len(got) != 1 || got[0] != "long" {
		t.Errorf("long prompt through stdin: %v", got)
	}

	c, _ = a.Headless(s, "sleep")
	p := start(t, a, s, c)
	// The text arrives as deltas and is only flushed at the next event, so
	// wait for the process to be in its turn before signalling.
	time.Sleep(300 * time.Millisecond)
	p.cmd.Process.Signal(syscall.SIGINT)
	r = p.turn(true)
	if r.end == nil || !r.end.Interrupted {
		t.Errorf("interrupt: %+v", r.end)
	}
	if got := r.texts(core.EventAssistant); len(got) != 1 || got[0] != "working" {
		t.Errorf("text held back when the process ended must not be lost: %v", got)
	}

	c, _ = a.Headless(s, "limit")
	r = start(t, a, s, c).turn(false)
	if r.end == nil || r.end.Limit == nil || time.Until(r.end.Limit.Until) < time.Hour || time.Until(r.end.Limit.Until) > 2*time.Hour {
		t.Errorf("limit: %+v", r.end)
	}

	c, _ = a.Headless(s, "fail")
	r = start(t, a, s, c).turn(false)
	if r.end == nil || !r.end.Failed || r.end.Limit != nil || !strings.Contains(r.end.Message, "API Error") {
		t.Errorf("fail: %+v", r.end)
	}
}

// The agent can write to its config directory: a rollout "file" that is a
// symlink out of it or a FIFO is not read (and does not hang Usage).
func TestCodexUsageHostileRolloutFiles(t *testing.T) {
	const ref = "11111111-1111-4111-8111-111111111111"
	line := `{"payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":12.5,"window_minutes":300,"resets_at":4102444800}}}}` + "\n"
	outside := filepath.Join(t.TempDir(), "outside.jsonl")
	if err := os.WriteFile(outside, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, plant := range map[string]func(path string) error{
		"regular": func(p string) error { return os.WriteFile(p, []byte(line), 0o600) },
		"symlink": func(p string) error { return os.Symlink(outside, p) },
		"fifo":    func(p string) error { return exec.Command("mkfifo", p).Run() },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			day := filepath.Join(dir, "sessions", "2026", "01", "02")
			if err := os.MkdirAll(day, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := plant(filepath.Join(day, "rollout-2026-01-02T03-04-05-"+ref+".jsonl")); err != nil {
				t.Skip(err)
			}
			done := make(chan bool, 1)
			go func() {
				_, ok := Codex{}.Usage(Session{Ref: ref, ConfigDir: dir})
				done <- ok
			}()
			select {
			case ok := <-done:
				if ok != (name == "regular") {
					t.Fatalf("Usage reported %v", ok)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Usage hangs")
			}
		})
	}
}
