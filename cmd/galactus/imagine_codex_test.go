package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agentapi"
	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
)

// Codex makes the pictures when it is asked for by name or no Google account
// is signed in. A refusal of Google does not lead to it without the user.
func TestImagineWithCodex(t *testing.T) {
	pool := &googleAccounts{as: []core.Account{
		{ID: "g", Provider: core.AgentAntigravity, Label: "Main"},
		{ID: "o", Provider: core.AgentCodex, Label: "Main"},
	}}
	h := newHarnessWith(t, func(_ *harness, d *agentapi.Deps) { d.Accounts = pool }, workstation())
	s := &studio{accounts: pool}
	h.srv.SetDelegates(s)
	paint := func(dir string) func(string) string {
		return func(string) string {
			os.WriteFile(filepath.Join(h.dir, dir, "1.png"), []byte(pngData), 0o644)
			return "done"
		}
	}
	last := func() core.StartSession { return s.starts[len(s.starts)-1] }

	s.paint = paint("a")
	if code, _, errOut := h.run(t, "imagine", "--agent", "codex", "-n", "1", "--out", "a", "a tank"); code != 0 || last().Agent != core.AgentCodex {
		t.Fatalf("by name: exit %d with %s: %s", code, last().Agent, errOut)
	}
	s.paint = paint("b")
	if code, _, errOut := h.run(t, "imagine", "-n", "1", "--out", "b", "a tank"); code != 0 || last().Agent != core.AgentAntigravity || !strings.Contains(errOut, `Google account "Main"`) {
		t.Fatalf("by itself: exit %d with %s: %s", code, last().Agent, errOut)
	}
	if code, _, _ := h.run(t, "imagine", "--agent", "claude", "a tank"); code != wire.ExitUsage {
		t.Errorf("--agent claude: exit %d", code)
	}

	// Google refuses: the user is asked, and may pick the Codex account.
	s.paint = func(string) string { return "IMAGE ERROR: image quota exceeded, resets in 2 days" }
	n := len(s.starts)
	if code, _, errOut := h.run(t, "imagine", "-n", "1", "--out", "c", "a tank"); code != wire.ExitNotAnswered || len(s.starts) != n+1 {
		t.Fatalf("refused: exit %d after %d starts: %s", code, len(s.starts)-n, errOut)
	}
	qs, _ := h.inbox.Open(context.Background(), "p1")
	if len(qs) != 1 || !slices.Equal(qs[0].Options, []string{"Main (Codex)", wire.PicturesWithout}) {
		t.Fatalf("questions: %+v", qs)
	}
	h.inbox.Answer(context.Background(), qs[0].ID, "Main (Codex)")
	s.paint = paint("c")
	if code, _, errOut := h.run(t, "imagine", "--resume", "c", "--question", qs[0].ID); code != 0 || last().Agent != core.AgentCodex || last().AccountID != "o" {
		t.Fatalf("picked: exit %d with %+v: %s", code, last(), errOut)
	}

	// At its usage limit it is the same question; the answer holds, and a no too.
	limit := time.Now().Add(26 * time.Hour)
	pool.as[0].Usage = core.Usage{LimitedUntil: limit}
	n = len(s.starts)
	code, _, errOut := h.run(t, "imagine", "-n", "1", "--out", "e", "a tank")
	qs, _ = h.inbox.Open(context.Background(), "p1")
	if code != wire.ExitNotAnswered || len(s.starts) != n+1 || !strings.Contains(errOut, "usage limit") || len(qs) != 1 || !slices.Equal(qs[0].Options, []string{"Main (Codex)", wire.PicturesWithout}) {
		t.Fatalf("limited: exit %d, questions %+v: %s", code, qs, errOut)
	}
	if code, _, _ := h.run(t, "imagine", "--resume", "e"); code != wire.ExitNotAnswered || len(s.starts) != n+1 {
		t.Fatalf("limited, not answered yet: exit %d", code)
	}
	h.inbox.Answer(context.Background(), qs[0].ID, "Main (Codex)")
	s.paint = paint("e")
	if code, _, errOut := h.run(t, "imagine", "--resume", "e", "--question", qs[0].ID); code != 0 || last().AccountID != "o" {
		t.Fatalf("limited, picked: exit %d with %+v: %s", code, last(), errOut)
	}
	h.inbox.Answer(context.Background(), qs[0].ID, wire.PicturesWithout)
	// The limit is found out by the start, or while the pictures are made.
	reach := func() {
		pool.mu.Lock()
		defer pool.mu.Unlock()
		pool.as[0].Usage = core.Usage{LimitedUntil: limit}
	}
	for i, c := range []func(){
		func() { s.fresh = reach },
		func() { s.limited, s.paint = true, func(string) string { reach(); return "" } },
	} {
		limit = limit.Add(time.Hour) // another limit is another question
		pool.as[0].Usage = core.Usage{}
		c()
		code, _, errOut := h.run(t, "imagine", "-n", "1", "--out", fmt.Sprintf("late%d", i), "a tank")
		qs, _ := h.inbox.Open(context.Background(), "p1")
		if code != wire.ExitNotAnswered || len(qs) != 1 || !slices.Contains(qs[0].Options, "Main (Codex)") {
			t.Fatalf("limit found late (%d): exit %d, questions %+v: %s", i, code, qs, errOut)
		}
		h.inbox.Answer(context.Background(), qs[0].ID, wire.PicturesWithout)
		s.fresh, s.limited = nil, false
	}
	// With no other account it is only said when pictures are possible again.
	pool.as[1].Usage = core.Usage{LimitedUntil: limit}
	if code, _, errOut := h.run(t, "imagine", "-n", "1", "--out", "f", "a tank"); code != wire.ExitUnavailable {
		t.Errorf("both limited: exit %d: %s", code, errOut)
	}
	if qs, _ := h.inbox.Open(context.Background(), "p1"); len(qs) != 0 {
		t.Errorf("asked with nothing to choose: %+v", qs)
	}
	pool.as[0].Usage, pool.as[1].Usage = core.Usage{}, core.Usage{}

	// ChatGPT's free plan has no image tool: it is neither offered nor used.
	plan := pool.as[1].Info.Plan
	pool.as[1].Info.Plan = "free"
	n = len(s.starts)
	if code, _, errOut := h.run(t, "imagine", "--agent", "codex", "a tank"); code != wire.ExitUnavailable || len(s.starts) != n || !strings.Contains(errOut, "free plan") {
		t.Errorf("free plan: exit %d after %d starts: %s", code, len(s.starts)-n, errOut)
	}
	pool.as[1].Info.Plan = plan

	// Nobody is signed in at Google.
	pool.as[0].Usage, pool.as[0].NeedsLogin = core.Usage{}, true
	s.paint = paint("d")
	if code, _, errOut := h.run(t, "imagine", "-n", "1", "--out", "d", "a tank"); code != 0 || last().Agent != core.AgentCodex {
		t.Fatalf("no Google account: exit %d with %s: %s", code, last().Agent, errOut)
	}
}
