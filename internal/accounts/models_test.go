package accounts

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func TestModelLimitInPool(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	a, _ := h.p.Add(ctx, core.AgentClaude, "a")
	b, _ := h.p.Add(ctx, core.AgentClaude, "b")
	report := func(id string, u core.Usage) {
		t.Helper()
		if err := h.p.ReportUsage(ctx, id, u); err != nil {
			t.Fatal(err)
		}
	}
	get := func(id string) core.Account {
		t.Helper()
		got, err := h.p.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	pick := func(model string) string {
		t.Helper()
		got, err := h.p.Pick(core.WithModel(ctx, model), core.AgentClaude, "")
		if err != nil {
			t.Fatal(err)
		}
		return got.ID
	}
	monday := t0.Add(48 * time.Hour)
	fable := func(pct float64) core.ModelLimit {
		return core.ModelLimit{Name: "Fable", Models: []string{"fable"}, WindowPercent: -1, NoWindow: true, WeeklyPercent: pct, WeeklyResets: monday}
	}
	full := func(week, pct float64) core.Usage {
		return core.Usage{WindowPercent: -1, NoWindow: true, WeeklyPercent: week, WeeklyResets: monday, Models: []core.ModelLimit{fable(pct)}, ModelsKnown: true}
	}
	report(a.ID, full(10, 100))
	report(b.ID, full(60, 20))
	if got := pick("claude-sonnet-5-6"); got != a.ID {
		t.Error("a used-up Fable keeps Sonnet from the account with the most left")
	}
	if got := pick("claude-fable-5-2"); got != b.ID {
		t.Error("Fable was sent to the account where it is used up")
	}
	got, _ := h.p.Pick(core.WithModel(ctx, "claude-fable-5-2"), core.AgentClaude, "")
	if got.Usage.WeeklyPercent != 60 || len(got.Usage.Models) != 1 {
		t.Errorf("the account comes back as the model sees it: %+v", got.Usage)
	}
	report(b.ID, full(60, 100))
	var none *core.NoAccountError
	if _, err := h.p.Pick(core.WithModel(ctx, "claude-fable-5-2"), core.AgentClaude, ""); !errors.As(err, &none) || !none.Until.Equal(monday) {
		t.Errorf("%v", err)
	}

	// A report about the account alone leaves the model's limit, a full one
	// without it drops it.
	report(a.ID, core.Usage{WindowPercent: -1, WeeklyPercent: 12})
	if u := get(a.ID).Usage; u.WeeklyPercent != 12 || len(u.Models) != 1 || u.Models[0].WeeklyPercent != 100 {
		t.Errorf("%+v", u)
	}
	gone := full(12, 0)
	gone.Models = nil
	report(a.ID, gone)
	if u := get(a.ID).Usage; len(u.Models) != 0 {
		t.Errorf("%+v", u)
	}

	// A limit somebody ran into outlives a report that may be from before it.
	hit := get(a.ID).LimitReport("claude-fable-5-2", "Fable", monday)
	report(a.ID, hit)
	report(a.ID, gone)
	if u := get(a.ID).Usage; len(u.Models) != 1 || !u.Models[0].LimitedUntil.Equal(monday) || !u.LimitedUntil.IsZero() {
		t.Errorf("%+v", u)
	}
	// Only its own model shows that it is over.
	worked := core.Usage{WindowPercent: -1, WeeklyPercent: -1, WorkedSince: t0.Add(time.Minute), WorkedModel: "sonnet"}
	h.clk.set(t0.Add(2 * time.Minute))
	report(a.ID, worked)
	if u := get(a.ID).Usage; u.Models[0].LimitedUntil.IsZero() {
		t.Error("Sonnet took the limit off Fable")
	}
	worked.WorkedModel = "claude-fable-5-2"
	report(a.ID, worked)
	if u := get(a.ID).Usage; !u.Models[0].LimitedUntil.IsZero() {
		t.Error("the limit stays although Fable has worked")
	}

	// It lifts by itself, and that is told.
	report(b.ID, get(b.ID).LimitReport("claude-fable-5-2", "Fable", t0.Add(time.Hour)))
	h.clk.set(monday.Add(time.Second))
	if u := get(b.ID).Usage; u.Models[0].WeeklyPercent != 0 || !u.Models[0].LimitedUntil.IsZero() {
		t.Errorf("%+v", u)
	}
	if err := h.p.ReportUsage(ctx, a.ID, core.Usage{Models: []core.ModelLimit{{Name: "x"}}}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("a limit of no model: %v", err)
	}
}

// Antigravity's two quotas: work on the one says nothing about the other.
func TestQuotaApartInPool(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	a, _ := h.p.Add(ctx, core.AgentAntigravity, "g")
	until := t0.Add(50 * time.Hour)
	for _, model := range []string{"gemini-3.5-pro", "claude-opus-5-5"} {
		acc, _ := h.p.Get(ctx, a.ID)
		if err := h.p.ReportUsage(ctx, a.ID, acc.LimitReport(model, "", until)); err != nil {
			t.Fatal(err)
		}
	}
	h.clk.set(t0.Add(time.Minute))
	if err := h.p.ReportUsage(ctx, a.ID, core.Usage{WindowPercent: -1, WeeklyPercent: -1, WorkedSince: t0.Add(time.Second), WorkedModel: "claude-opus-5-5"}); err != nil {
		t.Fatal(err)
	}
	acc, _ := h.p.Get(ctx, a.ID)
	if blocked, _ := acc.For("claude-opus-5-5").Usage.Blocked(h.clk.now()); blocked {
		t.Error("Claude has worked and is still limited")
	}
	if blocked, _ := acc.For("gemini-3.5-pro").Usage.Blocked(h.clk.now()); !blocked {
		t.Error("Claude took the limit off Gemini")
	}
}

// Work that several models can do goes to an account where one has room.
func TestAnyModelInPool(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	a, _ := h.p.Add(ctx, core.AgentAntigravity, "a")
	own := core.ThirdPartyModels()
	own.WeeklyPercent, own.WeeklyResets = 5, t0.Add(48*time.Hour)
	if err := h.p.ReportUsage(ctx, a.ID, core.Usage{WindowPercent: -1, WeeklyPercent: 100, WeeklyResets: t0.Add(48 * time.Hour), Models: []core.ModelLimit{own}, ModelsKnown: true}); err != nil {
		t.Fatal(err)
	}
	pick := func(models ...string) error {
		_, err := h.p.Pick(core.WithAnyModel(ctx, func(core.Account) []string { return models }), core.AgentAntigravity, "")
		return err
	}
	if err := pick("", "claude-opus-5-5"); err != nil {
		t.Error(err)
	}
	if err := pick("", "gemini-3.5-pro"); !errors.Is(err, core.ErrNoAccount) {
		t.Errorf("%v", err)
	}
	// What its owner keeps is not taken while another model has room.
	got, _ := h.p.Get(ctx, a.ID)
	got.Headroom, got.Usage.WeeklyPercent = 20, 90
	if x, ok := got.ModelWithRoom([]string{"", "claude-opus-5-5"}, t0); !ok || x != "claude-opus-5-5" {
		t.Errorf("%q, %v", x, ok)
	}
}
