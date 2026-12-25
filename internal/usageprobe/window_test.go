package usageprobe

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

type windowRunner struct {
	out  string
	code int
	argv []string
	env  map[string]string
}

func (r *windowRunner) Run(_ context.Context, argv []string, env map[string]string, _ []byte) ([]byte, []byte, int, error) {
	r.argv, r.env = argv, env
	return []byte(r.out), nil, r.code, nil
}

func TestClaudeStartWindow(t *testing.T) {
	acct := core.Account{ConfigDir: "/acct"}
	for _, c := range []struct {
		out  string
		code int
		ok   bool
	}{
		{`{"type":"result","subtype":"success","is_error":false,"result":"OK"}`, 0, true},
		{`{"type":"result","subtype":"success","is_error":true,"result":"You've hit your limit"}`, 1, false},
		{`{"type":"result","is_error":true}`, 0, false},
		{`Invalid API key`, 1, false},
	} {
		r := &windowRunner{out: c.out, code: c.code}
		err := Claude{Bin: "/bin/claude"}.StartWindow(context.Background(), acct, r)
		if (err == nil) != c.ok {
			t.Errorf("%s (exit %d): %v", c.out, c.code, err)
		}
		if r.argv[0] != "/bin/claude" || !slices.Contains(r.argv, "haiku") || r.env["CLAUDE_CONFIG_DIR"] != "/acct" {
			t.Errorf("argv %q env %v", r.argv, r.env)
		}
	}
	if _, ok := WindowStarterFor(core.AgentAntigravity, ""); ok {
		t.Error("Google does not support automatic requests")
	}
}

func TestCodexStartWindow(t *testing.T) {
	models := []core.Model{{ID: "gpt-6.3-astra"}, {ID: "gpt-6-luna"}, {ID: "gpt-5.6-luna"}}
	for _, c := range []struct {
		out  string
		code int
		ok   bool
	}{
		{`{"type":"turn.started"}
{"type":"turn.completed","usage":{"input_tokens":11179,"output_tokens":5}}`, 0, true},
		{`{"type":"turn.failed","error":{"message":"You've hit your usage limit"}}`, 1, false},
		{`{"type":"turn.started"}`, 0, false},
	} {
		r := &windowRunner{out: c.out, code: c.code}
		err := Codex{Bin: "/bin/codex"}.StartWindow(context.Background(), core.Account{ConfigDir: "/acct", Info: core.AgentInfo{Models: models}}, r)
		if (err == nil) != c.ok {
			t.Errorf("%s (exit %d): %v", c.out, c.code, err)
		}
		if r.argv[0] != "/bin/codex" || !slices.Contains(r.argv, "gpt-6-luna") || r.env["CODEX_HOME"] != "/acct" {
			t.Errorf("argv %q env %v", r.argv, r.env)
		}
	}
	r := &windowRunner{out: `{"type":"turn.completed"}`}
	if err := (Codex{}).StartWindow(context.Background(), core.Account{}, r); err != nil || slices.Contains(r.argv, "-m") {
		t.Errorf("without a catalogue the CLI chooses: %v %q", err, r.argv)
	}
}

func TestWindowRunning(t *testing.T) {
	now := time.Now()
	u := func(pct float64, resets, read time.Duration) core.Usage {
		return core.Usage{WindowPercent: pct, WindowResets: now.Add(resets), UpdatedAt: now.Add(read)}
	}
	for name, c := range map[string]struct {
		u    core.Usage
		want bool
	}{
		"used":                         {u(3, time.Hour, -time.Minute), true},
		"started a while ago, unused":  {u(0, 4*time.Hour, -time.Minute), true},
		"counted from the question":    {u(0, 4*time.Hour, -time.Hour), false},
		"over":                         {u(50, -time.Second, -time.Hour), false},
		"nothing known":                {core.Usage{WindowPercent: -1}, false},
		"plan without a 5-hour window": {core.Usage{NoWindow: true, WindowResets: now.Add(time.Hour)}, false},
	} {
		if got := WindowRunning(c.u, now); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
