package usageprobe

import (
	"context"
	"slices"
	"testing"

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
	if _, ok := WindowStarterFor(core.AgentCodex, ""); ok {
		t.Error("codex has no starter")
	}
}
