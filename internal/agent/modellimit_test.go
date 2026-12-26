package agent

import (
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// The limit of one model is told apart from the account's. The type of the
// report and the wordings are in the binaries of Claude Code 2.1.354 and Codex
// 0.179.0; none of them was seen from a real used-up account.
func TestLimitNamesItsModel(t *testing.T) {
	report := func(kind string) string {
		return `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":4102444800,"rateLimitType":"` + kind + `","unifiedWindows":{"seven_day":{"utilization":0.36,"resetsAt":4102000000},"` + kind + `":{"utilization":1,"resetsAt":4102444800}}}}`
	}
	result := func(msg string) string {
		return `{"type":"result","is_error":true,"api_error_status":429,"result":"` + msg + `"}`
	}
	for _, c := range []struct {
		name, running string
		lines         []string
		want          string
		week          float64
	}{
		{"opus", "claude-opus-5-6", []string{report("seven_day_opus"), result("You've hit your limit")}, "Opus", 36},
		{"overage, by the model that ran", "claude-fable-5-2", []string{report("seven_day_overage_included"), result("You've hit your limit")}, "Fable", 36},
		{"the week", "claude-opus-5-6", []string{report("seven_day"), result("You've hit your limit")}, "", 100},
		{"something unknown", "claude-opus-5-6", []string{report("seven_day_cowork"), result("You've hit your limit")}, "", 100},
		{"only the text", "claude-fable-5-2", []string{result("You've reached your Fable limit for this week.")}, "Fable", -1},
		{"the text of the account's", "claude-opus-5-6", []string{result("You've hit your 5-hour limit")}, "", -1},
	} {
		p := Claude{}.NewParser()
		p.Line([]byte(`{"type":"system","subtype":"init","session_id":"s","model":"` + c.running + `"}`))
		var end *TurnEnd
		var usage *core.Usage
		for _, l := range c.lines {
			out := p.Line([]byte(l))
			if out.Turn != nil {
				end = out.Turn
			}
			if out.Usage != nil {
				usage = out.Usage
			}
		}
		if end == nil || end.Limit == nil || end.Limit.Model != c.want {
			t.Errorf("%s: %+v", c.name, end)
			continue
		}
		if c.week < 0 {
			continue
		}
		if usage == nil || usage.WeeklyPercent != c.week || usage.LimitedUntil.IsZero() != (c.want != "") ||
			c.want != "" && (len(usage.Models) != 1 || usage.Models[0].Name != c.want || usage.Models[0].WeeklyPercent != 100) {
			t.Errorf("%s: %+v", c.name, usage)
		}
	}

	for msg, want := range map[string]string{
		"You’ve hit your usage limit for GPT-6.1-Spark. Switch to another model now, or try again at 11:15 PM.": "GPT-6.1-Spark",
		"You’ve hit your usage limit. Try again at 11:15 PM.":                                                   "",
	} {
		if l := codexLimit(msg); l == nil || l.Model != want {
			t.Errorf("%q: %+v", msg, l)
		}
	}
	u, ok := codexRateLimits{LimitID: "spark", LimitName: "GPT-6.1-Spark", Primary: &codexWindow{UsedPercent: 90, WindowMinutes: 300}}.usage()
	if !ok || u.WindowPercent != -1 || len(u.Models) != 1 || u.Models[0].WindowPercent != 90 || !u.Models[0].Own {
		t.Errorf("a snapshot of one model's limit: %+v", u)
	}
}
