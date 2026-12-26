package usageprobe

import (
	"math"
	"reflect"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// The limits of single models, from what the CLIs really printed where that is
// known (the documented Codex answer, with a name a model has).
func TestLimitsOfModels(t *testing.T) {
	week := func(name string, pct float64) core.ModelLimit {
		return core.ModelLimit{Name: name, Models: core.LimitWords(name), WindowPercent: -1, NoWindow: true, WeeklyPercent: pct}
	}
	fable, sonnet := week("Fable", 17), week("Sonnet", 11)
	fable.WeeklyResets, sonnet.WeeklyResets = utc(2026, 12, 28, 22, 0), utc(2026, 12, 25, 9, 0)
	third := core.ThirdPartyModels()
	third.WindowPercent, third.WeeklyPercent = 0, 0
	spark := core.ModelLimit{Name: "GPT-6-Spark", Models: []string{"gpt-6-spark"}, Own: true, WindowPercent: 42, WeeklyPercent: -1, NoWeekly: true}

	claude := func(b []byte) (core.Usage, error) { return ParseClaudeUsage(b, testNow) }
	codex := func(b []byte) (core.Usage, error) { return ParseCodexRateLimits(b, testNow) }
	agy := func(b []byte) (core.Usage, error) { return ParseAntigravityUsage(b, testNow) }
	window := `{"usedPercent":42,"windowDurationMins":60}`
	for _, c := range []struct {
		name   string
		in     []byte
		parse  func([]byte) (core.Usage, error)
		weekly float64
		want   []core.ModelLimit
	}{
		{"claude, structured", read(t, "claude/usage_report_real.jsonl"), claude, 9, []core.ModelLimit{fable}},
		{"claude, text", read(t, "claude/usage_text.jsonl"), claude, 42, []core.ModelLimit{sonnet}},
		{"claude, none", read(t, "claude/usage_limit_reached.txt"), claude, 42, nil},
		{"claude, a week of something else", []byte("Current week (all models): 10% used\nCurrent week (cowork): 30% used"), claude, 30, nil},
		{"antigravity", read(t, "antigravity/usage_pro.json"), agy, (1 - 0.9651585221290588) * 100, []core.ModelLimit{third}},
		{"antigravity, free", read(t, "antigravity/usage_free.json"), agy, (1 - 0.44160398840904236) * 100, nil},
		{"codex, a feature is no model", read(t, "codex/appserver_docs_example.jsonl"), codex, -1, nil},
		{"codex", []byte(`{"id":"galactus-usage","result":{"rateLimitsByLimitId":{"codex":{"primary":{"usedPercent":5,"windowDurationMins":10080}},"spark":{"limitName":"GPT-6-Spark","primary":` + window + `}}}}`),
			codex, 5, []core.ModelLimit{spark}},
	} {
		u, err := c.parse(c.in)
		for i := range u.Models { // the zone's name is of no interest
			u.Models[i].WeeklyResets = u.Models[i].WeeklyResets.UTC()
		}
		if err != nil || !u.ModelsKnown || math.Abs(u.WeeklyPercent-c.weekly) > 1e-9 || !reflect.DeepEqual(u.Models, c.want) {
			t.Errorf("%s: %+v, %v\nwant %+v", c.name, u, err, c.want)
		}
	}
}
