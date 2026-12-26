package core

import (
	"testing"
	"time"
)

func TestAccountForModel(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	monday, friday := now.Add(48*time.Hour), now.Add(6*24*time.Hour)
	week := func(name string, pct float64) ModelLimit {
		return ModelLimit{Name: name, Models: LimitWords(name), WindowPercent: -1, NoWindow: true, WeeklyPercent: pct, WeeklyResets: monday}
	}
	models := []Model{{ID: "default", Resolved: "claude-opus-5-6", Default: true}, {ID: "opus", Resolved: "claude-opus-5-6"}, {ID: "claude-fable-5-2"}}
	claude := func(weekly float64, headroom int, ls ...ModelLimit) Account {
		return Account{ID: "c", Provider: AgentClaude, Headroom: headroom, Info: AgentInfo{Plan: "Claude Max", Models: models},
			Usage: Usage{WindowPercent: -1, NoWindow: true, WeeklyPercent: weekly, WeeklyResets: friday, Models: ls}}
	}
	agy := func(gemini, others float64) Account {
		third := ThirdPartyModels()
		third.WeeklyPercent, third.WeeklyResets, third.NoWindow = others, monday, true
		return Account{ID: "g", Provider: AgentAntigravity, Usage: Usage{WindowPercent: -1, NoWindow: true, WeeklyPercent: gemini, WeeklyResets: friday, Models: []ModelLimit{third}}}
	}
	unlisted := claude(36, 0, week("Fable", 100))
	unlisted.Info.Models = nil
	var free time.Time
	for _, c := range []struct {
		name  string
		a     Account
		model string
		until time.Time
	}{
		{"the used-up model", claude(36, 0, week("Fable", 100)), "claude-fable-5-2", monday},
		{"with a larger context", claude(36, 0, week("Fable", 100)), "claude-fable-5-2[1m]", monday},
		{"another model", claude(36, 0, week("Fable", 100)), "sonnet", free},
		{"the default is another model", claude(36, 0, week("Fable", 100)), "", free},
		{"the default is the used-up model", claude(36, 0, week("Opus", 100)), "", monday},
		{"nobody knows what the default is", unlisted, "", monday},
		{"an alias", claude(36, 0, week("Opus", 100)), "opus", monday},
		{"plans with one, works with the other", claude(36, 0, week("Sonnet", 100)), "opusplan", monday},
		{"the account's week is used up too", claude(100, 0, week("Fable", 100)), "claude-fable-5-2", friday},
		{"the account's week stops every model", claude(100, 0, week("Fable", 10)), "sonnet", friday},
		{"what the owner keeps free counts for the model", claude(36, 20, week("Fable", 85)), "claude-fable-5-2", monday},
		{"and only for it", claude(36, 20, week("Fable", 85)), "sonnet", free},
		{"gemini used up", agy(100, 10), "gemini-3.5-pro", friday},
		{"claude works on", agy(100, 10), "claude-opus-5-5", free},
		{"claude used up", agy(10, 100), "claude-opus-5-5", monday},
		{"gemini works on", agy(10, 100), "gemini-3.5-pro", free},
		{"agy picks gemini itself", agy(10, 100), "", free},
	} {
		if _, until := c.a.For(c.model).Spendable(now).Blocked(now); !until.Equal(c.until) {
			t.Errorf("%s: until %v, want %v", c.name, until, c.until)
		}
	}
	if u := claude(9, 0, week("Fable", 17)).For("claude-fable-5-2").Usage; u.WeeklyPercent != 17 || !u.WeeklyResets.Equal(monday) {
		t.Errorf("the fuller limit counts: %+v", u)
	}
	if got := agy(100, 10).For("claude-opus-5-5").KnownSize(); got != agy(100, 10).KnownSize() {
		t.Errorf("the plan has changed its size: %v", got)
	}
	if a := claude(36, 0, week("Fable", 100)); a.LimitGroup("sonnet") == a.LimitGroup("claude-fable-5-2") || a.LimitGroup("sonnet") != a.LimitGroup("haiku") {
		t.Error("limit groups")
	}
	for name, c := range map[string]struct {
		a    Account
		want int
	}{
		"used up": {claude(36, 0, week("Fable", 100), week("Opus", 40)), 1}, "blocked with the account anyway": {claude(100, 0, week("Fable", 100)), 0},
		"its owner keeps the rest": {claude(36, 20, week("Fable", 85)), 1}, "a quota apart": {agy(100, 100), 1},
	} {
		if got := c.a.UsedUpModels(now); len(got) != c.want || c.want == 1 && !got[0].LimitedUntil.Equal(monday) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// Whoever ran into a limit waits for it: whatever the CLI said, the report
// blocks the session it came from, or the session would try again at once.
func TestLimitReportBlocks(t *testing.T) {
	now := time.Now()
	until := now.Add(50 * time.Hour)
	models := []Model{{ID: "default", Resolved: "claude-opus-5-6", Default: true}}
	for _, c := range []struct {
		name         string
		provider     AgentKind
		model, limit string
		one          bool   // it counts for that model only
		other        string // which works on then
	}{
		{"the account's own", AgentClaude, "claude-opus-5-6", "", false, ""},
		{"of the session's model", AgentClaude, "claude-opus-5-6", "Opus", true, "sonnet"},
		{"of the default", AgentClaude, "", "Opus", true, "sonnet"},
		{"of another model", AgentClaude, "claude-opus-5-6", "Sonnet", false, ""},
		{"codex names its model", AgentCodex, "gpt-6-spark", "GPT-6-Spark", true, "gpt-6.3-astra"},
		{"codex names another", AgentCodex, "gpt-6.3-astra", "GPT-6-Spark", false, ""},
		{"codex default", AgentCodex, "", "GPT-6-Spark", false, ""},
		{"antigravity, not Google's", AgentAntigravity, "claude-opus-5-5", "", true, "gemini-3.5-pro"},
		{"antigravity, Google's", AgentAntigravity, "gemini-3.5-pro", "", false, ""},
		{"antigravity default", AgentAntigravity, "", "", false, ""},
	} {
		a := Account{Provider: c.provider, Usage: Usage{WindowPercent: -1, WeeklyPercent: -1}}
		if c.provider == AgentClaude {
			a.Info.Models = models
		}
		u := a.LimitReport(c.model, c.limit, until)
		if (len(u.Models) == 1) != c.one || u.LimitedUntil.IsZero() != c.one {
			t.Errorf("%s: %+v", c.name, u)
		}
		a.Usage = u
		if _, got := a.For(c.model).Usage.Blocked(now); !got.Equal(until) {
			t.Errorf("%s: the session does not wait: %+v", c.name, u)
		}
		if blocked, _ := a.For(c.other).Usage.Blocked(now); c.one && blocked {
			t.Errorf("%s: %s is stopped too", c.name, c.other)
		}
	}
}
