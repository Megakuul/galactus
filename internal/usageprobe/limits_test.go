package usageprobe

import (
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// A full answer without one of the limits says the plan does not have it; an
// answer with something unreadable in it says nothing about what is missing.
func TestMissingLimits(t *testing.T) {
	claude := func(s string) (core.Usage, error) { return ParseClaudeUsage([]byte(s), testNow) }
	codex := func(s string) (core.Usage, error) {
		return ParseCodexRateLimits([]byte(`{"id":"galactus-usage","result":{"rateLimits":`+s+`}}`), testNow)
	}
	agy := func(s string) (core.Usage, error) { return ParseAntigravityUsage([]byte(s), testNow) }
	report := func(limits string) string {
		return `{"type":"assistant","message":{"content":[]},"usage_report":{"rate_limits":{"limits":[` + limits + `]}}}`
	}
	for _, c := range []struct {
		name               string
		parse              func(string) (core.Usage, error)
		in                 string
		noWindow, noWeekly bool
	}{
		{"claude both", claude, report(`{"kind":"session","percent":5},{"kind":"weekly_all","percent":9}`), false, false},
		{"claude session only", claude, report(`{"kind":"session","percent":5}`), false, true},
		{"claude session and an unknown kind", claude, report(`{"kind":"session","percent":5},{"kind":"monthly","percent":9}`), false, true},
		{"claude weekly unreadable", claude, report(`{"kind":"session","percent":5},{"kind":"weekly_all","percent":-1}`), false, false},
		{"claude weekly only", claude, report(`{"kind":"weekly_all","percent":9}`), true, false},
		{"claude text, session only", claude, "Current session: 37% used", false, true},
		{"claude text, weekly row in new wording", claude, "Current session: 37% used\nCurrent week (all models): about half", false, false},
		{"codex five hours only", codex, `{"primary":{"usedPercent":61,"windowDurationMins":300},"secondary":null}`, false, true},
		{"codex weekly only", codex, `{"primary":{"usedPercent":61,"windowDurationMins":10080}}`, true, false},
		{"codex second window without length", codex, `{"primary":{"usedPercent":61,"windowDurationMins":300},"secondary":{"usedPercent":3}}`, false, false},
		{"agy five hours only", agy, `{"quota":{"gemini-5h":{"remaining_fraction":0.5}}}`, false, true},
		{"agy free account", agy, string(read(t, "antigravity/usage_free.json")), true, false},
		{"agy paid account", agy, string(read(t, "antigravity/usage_pro.json")), false, false},
		{"agy with a bucket nobody can place", agy, `{"quota":{"gemini-5h":{"remaining_fraction":0.5},"gemini-pro":{"remaining_fraction":0.2}}}`, false, false},
	} {
		u, err := c.parse(c.in)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if u.NoWindow != c.noWindow || u.NoWeekly != c.noWeekly {
			t.Errorf("%s: no window %v, no weekly %v; want %v, %v", c.name, u.NoWindow, u.NoWeekly, c.noWindow, c.noWeekly)
		}
	}
}
