package usageprobe

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func modelByID(t *testing.T, info core.AgentInfo, id string) core.Model {
	t.Helper()
	for _, m := range info.Models {
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("no model %q in %+v", id, info.Models)
	return core.Model{}
}

// The fixture is the answer of Claude Code 2.1.347 with a Max subscription,
// captured on 2026-12-22 (identity replaced).
func TestClaudeInfoSubscription(t *testing.T) {
	now := utc(2026, 12, 22, 12, 0)
	run := &fakeRunner{stdout: read(t, "claude/init_subscription.jsonl")}
	info, err := Claude{Bin: "/bin/claude", Now: func() time.Time { return now }}.Info(context.Background(), core.Account{ConfigDir: "/acct"}, run)
	if err != nil {
		t.Fatal(err)
	}
	if !info.LoggedIn || info.Plan != "Claude Max" || info.CLIVersion != "2.1.347" || !info.CheckedAt.Equal(now) || info.Error != "" {
		t.Fatalf("info = %+v", info)
	}
	if len(info.Models) != 13 {
		t.Fatalf("%d models, want 13", len(info.Models))
	}
	def := modelByID(t, info, "default")
	if !def.Default || def.Name != "Opus 5.5" || def.Resolved != "claude-opus-5-5" || def.Description != "For complex work and everyday tasks" {
		t.Errorf("default = %+v", def)
	}
	fable := modelByID(t, info, "claude-fable-5-2")
	if fable.Name != "Fable 5.2" || fable.Resolved != "" || fable.Legacy || !slices.Equal(fable.Efforts, []string{"low", "medium", "high", "xhigh", "max"}) || !slices.Contains(fable.Features, "fast mode") {
		t.Errorf("fable = %+v", fable)
	}
	if m := modelByID(t, info, "opus"); m.Resolved != "claude-opus-5-5" {
		t.Errorf("opus = %+v", m)
	}
	// A model without effort levels, listed apart from the current ones.
	if m := modelByID(t, info, "claude-haiku-4-5-20251001"); len(m.Efforts) != 0 || !m.Legacy {
		t.Errorf("haiku 4.5 = %+v", m)
	}

	c := run.calls[0]
	if c.argv[0] != "/bin/claude" || !slices.Contains(c.argv, "--no-session-persistence") || c.env["CLAUDE_CONFIG_DIR"] != "/acct" {
		t.Errorf("call = %+v", c)
	}
	if !strings.Contains(string(c.stdin), `"subtype":"initialize"`) {
		t.Errorf("stdin = %q", c.stdin)
	}
}

func TestClaudeInfoSignedOut(t *testing.T) {
	info, err := ParseClaudeInit(read(t, "claude/init_signed_out.jsonl"), utc(2026, 12, 22, 12, 0))
	if err != nil {
		t.Fatal(err)
	}
	if info.LoggedIn || info.Plan != "" || info.Error == "" || len(info.Models) != 5 {
		t.Fatalf("info = %+v", info)
	}
}

func TestClaudeInfoNoAnswer(t *testing.T) {
	_, err := Claude{}.Info(context.Background(), core.Account{}, &fakeRunner{stdout: []byte("Invalid API key\n"), code: 1})
	if !errors.Is(err, ErrNoData) {
		t.Fatalf("err = %v", err)
	}
}

// The fixture is the answer of Codex 0.177.4, signed out, captured on
// 2026-12-22.
func TestCodexInfoLoggedOut(t *testing.T) {
	run := &fakeRunner{stdout: read(t, "codex/appserver_info_logged_out.jsonl")}
	info, err := Codex{Bin: "/bin/codex"}.Info(context.Background(), core.Account{ConfigDir: "/acct"}, run)
	if err != nil {
		t.Fatal(err)
	}
	if info.LoggedIn || info.Error == "" || info.CLIVersion != "0.177.4" {
		t.Fatalf("info = %+v", info)
	}
	if len(info.Models) != 12 {
		t.Fatalf("%d models, want 12", len(info.Models))
	}
	m := info.Models[0]
	if m.ID != "gpt-6.3-astra" || m.Name != "GPT-6.3-Astra" || !m.Default || m.DefaultEffort != "low" ||
		!slices.Contains(m.Efforts, "xhigh") || !slices.Contains(m.Features, "image input") || !slices.Contains(m.Features, "fast mode") {
		t.Errorf("first model = %+v", m)
	}
	c := run.calls[0]
	if c.env["CODEX_HOME"] != "/acct" || !slices.Equal(c.argv[len(c.argv)-4:], []string{"/bin/codex", "app-server", "-c", "analytics.enabled=false"}) {
		t.Errorf("call = %+v", c)
	}
}

// The account object is from the schema the CLI generates, not from a run.
func TestCodexInfoAccount(t *testing.T) {
	out := `{"id":"galactus-init","result":{"userAgent":"galactus/0.177.4 (Linux)"}}
{"id":"galactus-info-models","result":{"data":[{"id":"a","model":"a","hidden":false},{"id":"b","model":"b","hidden":true}]}}
{"id":"galactus-info-account","result":{"account":{"type":"chatgpt","email":"x@example.org","planType":"pro"},"requiresOpenaiAuth":true}}
`
	info, err := ParseCodexInfo([]byte(out), utc(2026, 12, 22, 12, 0))
	if err != nil {
		t.Fatal(err)
	}
	if !info.LoggedIn || info.Plan != "pro" || info.Error != "" || len(info.Models) != 1 || info.Models[0].ID != "a" {
		t.Fatalf("info = %+v", info)
	}
	if _, err := ParseCodexInfo([]byte(`{"id":"galactus-init","result":{}}`), utc(2026, 12, 22, 12, 0)); !errors.Is(err, ErrNoData) {
		t.Fatalf("without an answer: %v", err)
	}
}

func TestAntigravityInfoSignedOut(t *testing.T) {
	// Seen with 1.5.29.
	run := &fakeRunner{stdout: []byte("Fetching available models...\n"), stderr: []byte("Error: Please sign in to view available models. Launch the CLI without arguments to sign in.\n")}
	info, err := Antigravity{}.Info(context.Background(), core.Account{}, run)
	if err != nil {
		t.Fatal(err)
	}
	if info.LoggedIn || info.Error == "" || len(info.Models) != 0 || info.CheckedAt.IsZero() {
		t.Fatalf("info = %+v", info)
	}
}

// The layout of a signed-in `agy models` was never seen; these are the
// shapes the parser is meant to survive.
func TestParseAntigravityModels(t *testing.T) {
	cases := []struct {
		name, in string
		ids      []string
		def      string
	}{
		{"plain", "Fetching available models...\nAvailable models:\n  gemini-3.5-pro\n  gemini-3.5-flash\n", []string{"gemini-3.5-pro", "gemini-3.5-flash"}, ""},
		{"bullets and default", "Available models:\n* gemini-3.5-pro (default)\n- claude-opus-5-5\n", []string{"gemini-3.5-pro", "claude-opus-5-5"}, "gemini-3.5-pro"},
		{"columns", "ID                NAME\n----------------  ----------\ngemini-3.5-pro    Gemini 3.5 Pro\ngpt-oss-120b      GPT-OSS 120B\n", []string{"gemini-3.5-pro", "gpt-oss-120b"}, ""},
		{"names only", "Gemini 3.5 Pro\nGemini 3.5 Flash\n", []string{"Gemini 3.5 Pro", "Gemini 3.5 Flash"}, ""},
		{"colour and duplicates", "\x1b[1mgemini-3.5-pro\x1b[0m\ngemini-3.5-pro\n", []string{"gemini-3.5-pro"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ParseAntigravityModels([]byte(c.in))
			var ids []string
			def := ""
			for _, m := range got {
				ids = append(ids, m.ID)
				if m.Default {
					def = m.ID
				}
			}
			if !slices.Equal(ids, c.ids) || def != c.def {
				t.Fatalf("ids = %q default = %q, want %q %q (%+v)", ids, def, c.ids, c.def, got)
			}
		})
	}
	if m := ParseAntigravityModels([]byte("gemini-3.5-pro    Gemini 3.5 Pro\n"))[0]; m.Name != "Gemini 3.5 Pro" {
		t.Errorf("name = %q", m.Name)
	}
}

// The answer of Claude Code 2.1.347 to /usage with a Max subscription,
// captured on 2026-12-22: the structured report the documentation describes.
func TestClaudeUsageReportReal(t *testing.T) {
	u, err := ParseClaudeUsage(read(t, "claude/usage_report_real.jsonl"), utc(2026, 12, 22, 12, 0))
	if err != nil {
		t.Fatal(err)
	}
	if u.WindowPercent != 65 || !u.WindowResets.Equal(utc(2026, 12, 22, 14, 10)) {
		t.Errorf("window = %v until %v", u.WindowPercent, u.WindowResets)
	}
	// The fuller of the weekly limits counts: Fable at 17%, all models at 9%.
	if u.WeeklyPercent != 17 || !u.WeeklyResets.Equal(utc(2026, 12, 28, 22, 0)) {
		t.Errorf("week = %v until %v", u.WeeklyPercent, u.WeeklyResets)
	}
}

// shellTerminal runs commands for real, without a terminal.
type shellTerminal struct{ fakeRunner }

func (s *shellTerminal) RunTerminal(ctx context.Context, argv []string, env map[string]string) ([]byte, error) {
	return exec.CommandContext(ctx, argv[0], argv[1:]...).Output()
}

func TestAntigravityPlan(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell")
	}
	// Calls the status line like agy 1.6.2: first without the plan.
	bin := filepath.Join(t.TempDir(), "agy")
	script := `#!/bin/sh
cmd=$(printf '%s' "$2" | sed 's/.*"command":"\([^"]*\)".*/\1/')
echo '{"agent_state":"authenticating"}' | "$cmd"
printf '%s' '{"quota":{},"plan_tier":"Google AI Pro","email":"somebody@example.com"}' | "$cmd"
printf '%s' '{"quota":{},"plan_tier":"Google AI Pro","email":"somebody@example.com"}' | "$cmd"
exec sleep 20
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	run := &shellTerminal{fakeRunner{stdout: []byte("gemini-4-neon-high  Gemini Neon (High)\n")}}
	info, err := Antigravity{Bin: bin}.Info(context.Background(), core.Account{}, run)
	if err != nil || info.Plan != "Google AI Pro" || !info.LoggedIn {
		t.Fatalf("%+v, %v", info, err)
	}
}
