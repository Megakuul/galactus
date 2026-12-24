package agent

import (
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// A lost login is a failure of its own, wherever a CLI says it, and nothing
// else is taken for one.
func TestNotLoggedIn(t *testing.T) {
	for _, c := range []struct {
		name   string
		kind   core.AgentKind
		lines  []string
		code   int
		stderr string
		want   bool
	}{
		{"claude result", core.AgentClaude, []string{`{"type":"result","is_error":true,"terminal_reason":"api_error","result":"Not logged in · Please run /login"}`}, 0, "", true},
		{"claude 401", core.AgentClaude, []string{`{"type":"result","is_error":true,"api_error_status":401,"result":"something new"}`}, 0, "", true},
		{"claude revoked", core.AgentClaude, []string{`{"type":"result","is_error":true,"api_error_status":403,"result":"Failed to authenticate. API Error: 403 OAuth token has been revoked."}`}, 0, "", true},
		{"claude named by the message only", core.AgentClaude, []string{
			`{"type":"assistant","is_api_error_message":true,"error":"authentication_failed","message":{"content":[{"type":"text","text":"Changed wording"}]}}`,
			`{"type":"result","is_error":true,"result":"Changed wording"}`}, 0, "", true},
		{"claude exit", core.AgentClaude, nil, 1, "warning: x\nNot logged in · Please run /login", true},
		{"claude 403 of a proxy", core.AgentClaude, []string{`{"type":"result","is_error":true,"api_error_status":403,"result":"Failed to authenticate. API Error: 403 Request not allowed"}`}, 0, "", false},
		{"claude quotes it", core.AgentClaude, []string{`{"type":"result","is_error":true,"result":"The log says: Not logged in · Please run /login"}`}, 0, "", false},
		{"claude overloaded", core.AgentClaude, []string{`{"type":"result","is_error":true,"api_error_status":529,"result":"API Error: 529 Overloaded"}`}, 0, "", false},
		{"claude limit", core.AgentClaude, []string{`{"type":"result","is_error":true,"api_error_status":429,"result":"You've hit your limit"}`}, 0, "", false},
		{"claude crash", core.AgentClaude, nil, 137, "Killed", false},

		{"codex 401", core.AgentCodex, []string{`{"type":"turn.failed","error":{"message":"unexpected status 401 Unauthorized: Missing bearer"}}`}, 1, "", true},
		{"codex invalidated", core.AgentCodex, []string{`{"type":"turn.failed","error":{"message":"Your authentication token has been invalidated. Please try signing in again."}}`}, 1, "", true},
		{"codex exit", core.AgentCodex, nil, 1, "Not logged in", true},
		{"codex stream", core.AgentCodex, []string{`{"type":"turn.failed","error":{"message":"stream disconnected before completion"}}`}, 1, "", false},
		{"codex crash", core.AgentCodex, nil, 101, "thread main panicked", false},

		{"agy result", core.AgentAntigravity, []string{`{"event":"result","result":{"status":"ERROR","error":"authentication failed or timed out"}}`}, 1, "", true},
		{"agy exit", core.AgentAntigravity, nil, 1, "Error: Please sign in to continue.", true},
		{"agy structured", core.AgentAntigravity, nil, 3, `AGY_ERROR: {"short_error":"Request had invalid authentication credentials","status":"UNAUTHENTICATED","error_code":401}`, true},
		{"agy other", core.AgentAntigravity, []string{`{"event":"result","result":{"status":"ERROR","error":"Error 400, Status: INVALID_ARGUMENT"}}`}, 3, "", false},
		{"agy quota", core.AgentAntigravity, nil, 3, `AGY_ERROR: {"short_error":"Error 429","status":"RESOURCE_EXHAUSTED","error_code":429}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, err := For(c.kind)
			if err != nil {
				t.Fatal(err)
			}
			p := a.NewParser()
			var end *TurnEnd
			for _, l := range c.lines {
				if out := p.Line([]byte(l)); out.Turn != nil {
					end = out.Turn
				}
			}
			if out := p.Exit(c.code, c.stderr, false); end == nil {
				end = out.Turn
			}
			if end == nil || !end.Failed {
				t.Fatalf("the turn did not fail: %+v", end)
			}
			if end.NotLoggedIn != c.want {
				t.Errorf("NotLoggedIn = %v, want %v: %+v", end.NotLoggedIn, c.want, end)
			}
			if end.NotLoggedIn && (!end.NoRetry || end.Limit != nil || end.Message == "") {
				t.Errorf("a lost login must not be retried or taken for a limit: %+v", end)
			}
		})
	}
}
