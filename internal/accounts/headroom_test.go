package accounts

import (
	"errors"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func TestKeptHeadroom(t *testing.T) {
	window, week := t0.Add(2*time.Hour), t0.Add(50*time.Hour)
	acct := func(id string, headroom int, w, k float64) core.Account {
		return core.Account{ID: id, Provider: core.AgentClaude, Headroom: headroom,
			Usage: core.Usage{WindowPercent: w, WeeklyPercent: k, WindowResets: window, WeeklyResets: week}}
	}
	for _, c := range []struct {
		name string
		a    core.Account
		want time.Time // zero: usable
	}{
		{"none kept", acct("a", 0, 99, 99), time.Time{}},
		{"below", acct("a", 20, 79, 79), time.Time{}},
		{"window reached", acct("a", 20, 80, 10), window},
		{"both reached", acct("a", 20, 85, 80), week},
		{"unknown does not block", acct("a", 90, -1, -1), time.Time{}},
	} {
		got, err := pick([]core.Account{c.a}, core.AgentClaude, "a", t0)
		var none *core.NoAccountError
		if c.want.IsZero() != (err == nil) || err != nil && (!errors.As(err, &none) || !none.Until.Equal(c.want)) {
			t.Errorf("%s: %+v, %v, want until %v", c.name, got, err, c.want)
		}
		if n := len(c.a.HeadroomResets(t0)); (n > 0) == c.want.IsZero() {
			t.Errorf("%s: %d limits at their headroom", c.name, n)
		}
	}
	// After the reset the account is free again without a new report.
	if a := acct("a", 20, 90, 10); !usable(a, core.AgentClaude, window) {
		t.Error("still blocked after the reset")
	}
	// What is kept does not count as left.
	got, err := pick([]core.Account{acct("a", 40, 30, 0), acct("b", 0, 50, 0)}, core.AgentClaude, "", t0)
	if err != nil || got.ID != "b" {
		t.Errorf("picked %s, %v; b has more to spend", got.ID, err)
	}
}

func TestSetHeadroom(t *testing.T) {
	h := newHarness(t)
	a, err := h.p.Add(t.Context(), core.AgentClaude, "x")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []int{-1, core.MaxHeadroom + 1} {
		if err := h.p.SetHeadroom(t.Context(), a.ID, bad); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%d: %v", bad, err)
		}
	}
	if err := h.p.SetHeadroom(t.Context(), a.ID, 25); err != nil {
		t.Fatal(err)
	}
	if got, err := h.p.Get(t.Context(), a.ID); err != nil || got.Headroom != 25 {
		t.Errorf("%+v, %v", got, err)
	}
}
