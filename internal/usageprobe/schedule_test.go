package usageprobe

import (
	"reflect"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func acct(id string, provider core.AgentKind, u core.Usage) core.Account {
	return core.Account{ID: id, Provider: provider, Usage: u}
}

func usage(window, weekly float64, updated time.Time) core.Usage {
	return core.Usage{WindowPercent: window, WeeklyPercent: weekly, UpdatedAt: updated}
}

func TestSchedule(t *testing.T) {
	now := testNow
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	in := func(d time.Duration) time.Time { return now.Add(d) }
	never := core.Usage{WindowPercent: -1, WeeklyPercent: -1}

	nearlyFull := usage(92, 40, ago(time.Hour))
	nearlyFull.WindowResets = in(30 * time.Minute)
	halfFull := usage(50, 40, ago(time.Hour))
	halfFull.WindowResets = in(30 * time.Minute)
	limited := usage(100, 40, ago(10*time.Minute))
	limited.LimitedUntil = in(2 * time.Hour)
	limited.WindowResets = in(2 * time.Hour)
	resetPassedUnseen := usage(95, 40, ago(3*time.Hour))
	resetPassedUnseen.WindowResets = ago(time.Hour)
	resetSeen := usage(0, 40, ago(10*time.Minute))
	resetSeen.WindowResets = ago(time.Hour)
	weeklyFull := usage(10, 99, ago(time.Hour))
	weeklyFull.WeeklyResets = in(48 * time.Hour)
	weeklyFull.WindowResets = in(time.Hour)
	justPassed := usage(95, 40, ago(time.Minute))
	justPassed.WindowResets = ago(30 * time.Second)

	disabled := acct("off", core.AgentClaude, never)
	disabled.Disabled = true

	tests := []struct {
		name     string
		accts    []core.Account
		attempts map[string]time.Time
		want     []Due
	}{
		{name: "nothing to do", accts: []core.Account{acct("a", core.AgentClaude, usage(10, 20, ago(time.Hour)))}},
		{name: "new account is due at once",
			accts: []core.Account{acct("a", core.AgentClaude, never)},
			want:  []Due{{"a", now, ReasonUnknown}}},
		{name: "a report without numbers is still unknown",
			accts: []core.Account{acct("a", core.AgentCodex, usage(-1, -1, ago(time.Hour)))},
			want:  []Due{{"a", now, ReasonUnknown}}},
		{name: "only a limit known is known",
			accts: []core.Account{acct("a", core.AgentCodex, core.Usage{WindowPercent: -1, WeeklyPercent: -1, LimitedUntil: ago(2 * time.Hour), UpdatedAt: ago(time.Hour)})}},
		{name: "disabled, antigravity, gemini and unknown providers are never polled in the background",
			accts: []core.Account{disabled, acct("g", core.AgentAntigravity, never), acct("old", core.AgentGemini, never), acct("x", "nope", never)}},
		{name: "a failed attempt backs off",
			accts:    []core.Account{acct("a", core.AgentClaude, never)},
			attempts: map[string]time.Time{"a": ago(5 * time.Minute)},
			want:     []Due{{"a", now.Add(25 * time.Minute), ReasonUnknown}}},
		{name: "nearly full window: confirm after its reset",
			accts: []core.Account{acct("a", core.AgentClaude, nearlyFull)},
			want:  []Due{{"a", in(31 * time.Minute), ReasonReset}}},
		{name: "half full window: the pool ages it out alone",
			accts: []core.Account{acct("a", core.AgentClaude, halfFull)}},
		{name: "limited: after the limit lifts, once",
			accts: []core.Account{acct("a", core.AgentCodex, limited)},
			want:  []Due{{"a", in(2*time.Hour + time.Minute), ReasonReset}}},
		{name: "reset passed and nobody looked: now",
			accts: []core.Account{acct("a", core.AgentClaude, resetPassedUnseen)},
			want:  []Due{{"a", ago(59 * time.Minute), ReasonReset}}},
		{name: "reset passed and a report came after it: done",
			accts: []core.Account{acct("a", core.AgentClaude, resetSeen)}},
		{name: "weekly reset, the earlier window is not worth a probe",
			accts: []core.Account{acct("a", core.AgentClaude, weeklyFull)},
			want:  []Due{{"a", in(48*time.Hour + time.Minute), ReasonReset}}},
		{name: "the floor holds after a reset that follows a report closely",
			accts: []core.Account{acct("a", core.AgentClaude, justPassed)},
			want:  []Due{{"a", in(time.Minute), ReasonReset}}},
		{name: "a failed reset probe backs off, a successful attempt only floors",
			accts:    []core.Account{acct("a", core.AgentClaude, resetPassedUnseen), acct("b", core.AgentClaude, never)},
			attempts: map[string]time.Time{"a": ago(time.Minute)},
			want:     []Due{{"b", now, ReasonUnknown}, {"a", in(29 * time.Minute), ReasonReset}}},
		{name: "sorted by time, then ID",
			accts: []core.Account{acct("c", core.AgentClaude, never), acct("b", core.AgentCodex, nearlyFull), acct("a", core.AgentCodex, never)},
			want:  []Due{{"a", now, ReasonUnknown}, {"c", now, ReasonUnknown}, {"b", in(31 * time.Minute), ReasonReset}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ScheduleAttempts(tt.accts, now, tt.attempts)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got  %v\nwant %v", got, tt.want)
			}
			if tt.attempts == nil {
				if plain := Schedule(tt.accts, now); !reflect.DeepEqual(plain, tt.want) {
					t.Errorf("Schedule: got %v", plain)
				}
			}
		})
	}
}

func TestOnSessionStart(t *testing.T) {
	now := testNow
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	never := core.Usage{WindowPercent: -1, WeeklyPercent: -1}
	afterReset := usage(60, 40, ago(3*time.Minute))
	afterReset.WindowResets = ago(time.Minute)
	resetAhead := usage(60, 40, ago(3*time.Minute))
	resetAhead.WindowResets = now.Add(time.Hour)
	off := acct("off", core.AgentClaude, never)
	off.Disabled = true

	accts := []core.Account{
		acct("fresh", core.AgentClaude, usage(10, 20, ago(3*time.Minute))),
		acct("stale", core.AgentClaude, usage(10, 20, ago(5*time.Minute))),
		acct("new", core.AgentClaude, never),
		acct("reset", core.AgentClaude, afterReset),
		acct("ahead", core.AgentClaude, resetAhead),
		acct("tried", core.AgentClaude, never),
		acct("floor", core.AgentClaude, usage(-1, -1, ago(time.Minute))),
		off,
		acct("codex", core.AgentCodex, never),
		acct("agy-fresh", core.AgentAntigravity, usage(10, 20, ago(12*time.Minute))),
		acct("agy-stale", core.AgentAntigravity, usage(10, 20, ago(15*time.Minute))),
	}
	attempts := map[string]time.Time{"tried": ago(90 * time.Second), "stale": ago(time.Hour)}

	got := OnSessionStart(accts, core.AgentClaude, now, attempts)
	want := []Due{{"new", now, ReasonUnknown}, {"reset", now, ReasonReset}, {"stale", now, ReasonStale}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("claude: got %v\nwant %v", got, want)
	}
	got = OnSessionStart(accts, core.AgentAntigravity, now, nil)
	if want := []Due{{"agy-stale", now, ReasonStale}}; !reflect.DeepEqual(got, want) {
		t.Errorf("antigravity: got %v", got)
	}
	if got := OnSessionStart(accts, core.AgentGemini, now, nil); got != nil {
		t.Errorf("gemini: got %v", got)
	}
}

func TestAfterTurn(t *testing.T) {
	now := testNow
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	tests := []struct {
		name    string
		a       core.Account
		attempt time.Time
		want    bool
	}{
		{"the CLI reported during the turn", acct("a", core.AgentClaude, usage(10, 20, ago(20*time.Second))), time.Time{}, false},
		{"nothing since before the floor", acct("a", core.AgentCodex, usage(10, 20, ago(2*time.Minute))), time.Time{}, true},
		{"never reported", acct("a", core.AgentAntigravity, core.Usage{WindowPercent: -1, WeeklyPercent: -1}), time.Time{}, true},
		{"antigravity has a longer floor", acct("a", core.AgentAntigravity, usage(10, 20, ago(9*time.Minute))), time.Time{}, false},
		{"antigravity after its floor", acct("a", core.AgentAntigravity, usage(10, 20, ago(10*time.Minute))), time.Time{}, true},
		{"a failed attempt counts for the floor only", acct("a", core.AgentAntigravity, usage(10, 20, ago(time.Hour))), ago(5 * time.Minute), false},
		{"a failed attempt long ago", acct("a", core.AgentAntigravity, usage(10, 20, ago(time.Hour))), ago(10 * time.Minute), true},
		{"no probe for the provider", acct("a", core.AgentGemini, usage(10, 20, ago(time.Hour))), time.Time{}, false},
	}
	for _, tt := range tests {
		due, ok := AfterTurn(tt.a, now, map[string]time.Time{"a": tt.attempt})
		if ok != tt.want {
			t.Errorf("%s: got %v", tt.name, ok)
		}
		if ok && (due != Due{"a", now, ReasonTurn}) {
			t.Errorf("%s: got %v", tt.name, due)
		}
	}
	off := acct("a", core.AgentClaude, usage(10, 20, ago(time.Hour)))
	off.Disabled = true
	if _, ok := AfterTurn(off, now, nil); ok {
		t.Error("disabled account is probed")
	}
}

func TestPolicyFor(t *testing.T) {
	for _, k := range []core.AgentKind{core.AgentClaude, core.AgentCodex, core.AgentAntigravity} {
		p, ok := PolicyFor(k)
		if !ok || p.Floor < time.Minute || p.StaleAfter < p.Floor {
			t.Errorf("%s: %+v %v", k, p, ok)
		}
	}
	if p, _ := PolicyFor(core.AgentAntigravity); p.Background {
		t.Error("antigravity must not be polled in the background")
	}
	if _, ok := PolicyFor(core.AgentGemini); ok {
		t.Error("gemini has no probe")
	}
}

func TestDuringWork(t *testing.T) {
	now := testNow
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for _, c := range []struct {
		name     string
		kind     core.AgentKind
		headroom int
		u        core.Usage
		attempt  time.Time
		want     bool
	}{
		{"nothing kept", core.AgentClaude, 0, usage(90, 10, ago(time.Hour)), time.Time{}, false},
		{"far away and fresh", core.AgentClaude, 20, usage(30, 10, ago(3*time.Minute)), time.Time{}, false},
		{"far away and old", core.AgentClaude, 20, usage(30, 10, ago(5*time.Minute)), time.Time{}, true},
		{"near", core.AgentClaude, 20, usage(70, 10, ago(3*time.Minute)), time.Time{}, true},
		{"near within the floor", core.AgentClaude, 20, usage(70, 10, ago(time.Minute)), time.Time{}, false},
		{"failed a moment ago", core.AgentCodex, 20, usage(70, 10, ago(time.Hour)), ago(5 * time.Minute), false},
		{"no background requests", core.AgentAntigravity, 20, usage(70, 10, ago(time.Hour)), time.Time{}, false},
	} {
		a := acct("a", c.kind, c.u)
		a.Headroom = c.headroom
		if _, got := DuringWork(a, now, map[string]time.Time{"a": c.attempt}); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
