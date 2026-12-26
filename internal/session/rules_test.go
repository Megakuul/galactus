package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// Changed rules reach a session that is open with its next message, once and in
// the same conversation: the CLIs keep the instructions one started with.
func TestChangedRulesReachOpenSessions(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.shutdown(h.m)
	rules := "OLD RULES"
	h.projects.text = "GALACTUS. OLD RULES"
	h.projectsDep = withRules{withInstructions{h.projects}, &rules, nil}
	h.open()
	open := map[string]core.Session{
		"claude-a": h.start(core.StartSession{Prompt: "say:hi"}),
		"codex-a":  h.start(core.StartSession{Agent: core.AgentCodex, Prompt: "say:hi"}),
		"agy-a":    h.start(core.StartSession{Agent: core.AgentAntigravity, Prompt: "say:hi"}),
	}
	// The fake agents say what a prompt tells them to, so the rules show in
	// the answer when they came with the message.
	has := func(when, id, word string, want bool) {
		t.Helper()
		evs, _ := h.store.EventsOfKinds(ctx, id, core.EventAssistant)
		h.send(id, "say:"+word)
		h.waitEvent(id, 0, core.EventAssistant, word)
		h.waitState(id, core.SessionIdle)
		all, _ := h.store.EventsOfKinds(ctx, id, core.EventAssistant)
		got := ""
		for _, e := range all[len(evs):] {
			got += string(e.Data)
		}
		if strings.Contains(got, "british") != want {
			t.Errorf("%s, the answer is %s", when, got)
		}
	}
	for _, s := range open {
		h.waitState(s.ID, core.SessionIdle)
		has("without a change", s.ID, "one", false)
	}
	before, _ := h.m.Get(ctx, open["claude-a"].ID)
	rules, h.projects.text = "say:british", "GALACTUS. British spelling."
	h.m.RefreshInstructions()
	for _, s := range open {
		has("changed", s.ID, "two", true)
		has("after that", s.ID, "three", false)
	}
	if b, _ := os.ReadFile(filepath.Join(h.cfg.SessionsDir(), before.ID, "ro", "claude-instructions.md")); !strings.Contains(string(b), "British") {
		t.Errorf("claude's file: %q", b)
	}
	if after, _ := h.m.Get(ctx, before.ID); after.AgentRef != before.AgentRef || after.AgentRef == "" {
		t.Errorf("another conversation: %q, then %q", before.AgentRef, after.AgentRef)
	}
	calls := h.invocations("codex-a")
	if !hasSeq(calls[len(calls)-1], "-c", `developer_instructions="GALACTUS. British spelling."`) {
		t.Errorf("codex: %v", calls[len(calls)-1])
	}
	// What the user wrote is shown as they wrote it.
	if e := h.waitEvent(before.ID, 0, core.EventUser, "say:two"); strings.Contains(string(e.Data), "Galactus") {
		t.Errorf("the conversation shows %s", e.Data)
	}

	// Changed while galactusd was down, or right before it went.
	h.shutdown(h.m)
	rules = "say:british and more"
	h.open()
	has("after a restart", before.ID, "four", true)
	has("after that", before.ID, "five", false)
}

// What a conversation is told, over changes and failures of the repository.
func TestRulesGiven(t *testing.T) {
	var g rulesGiven
	step := func(name, rules string, partly bool, want string) {
		t.Helper()
		var note string
		note, g = g.next(rules, partly)
		if (note == "") != (want == "") || !strings.Contains(note, want) {
			t.Errorf("%s: %q, want %q", name, note, want)
		}
	}
	step("no rules", "", false, "")
	step("nothing can be read", "", true, "")
	step("the first", "A", false, "have changed")
	step("the same", "A", false, "")
	step("with a repository", "A+repo", false, "have changed")
	step("it fails, the console has nothing", "", true, "")
	step("it fails, the console has a new one", "B", true, "stay in force")
	step("still", "B", true, "")
	step("it is back", "B+repo", false, "have changed")
	step("still", "B+repo", false, "")
	step("it fails again", "B", true, "stay in force")
	step("it was given up", "B", false, "")
	step("a new one while it fails", "C", true, "stay in force")
	step("all removed", "", false, "removed their rules")
	step("still", "", false, "")
}

func TestWithRulesKeepsCommands(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:hi"})
	h.waitState(s.ID, core.SessionIdle)
	r := h.m.lookup(s.ID)
	r.mu.Lock()
	r.rules = &sessionRules{text: "Be brief."}
	r.mu.Unlock()
	give := func(prompt string) string {
		got, has := r.withRules(prompt)
		has()
		return got
	}
	if got := give("/compact"); got != "/compact" {
		t.Errorf("a command: %q", got)
	}
	if got := give("x"); !strings.Contains(got, "Be brief.") || !strings.HasSuffix(got, "\n\nx") {
		t.Errorf("the message after it: %q", got)
	}
}

// The console's rules arrive while the repository cannot be read, and the
// repository's follow by themselves.
func TestRulesWithoutTheRepository(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.shutdown(h.m)
	rules, broken := "", error(nil)
	h.projects.text = "GALACTUS"
	h.projectsDep = withRules{withInstructions{h.projects}, &rules, &broken}
	h.open()
	s := h.start(core.StartSession{Prompt: "say:hi"})
	h.waitState(s.ID, core.SessionIdle)
	if _, err := h.ask(ctx, "say:hi"); err != nil {
		t.Fatal(err)
	}
	n := 0
	both := func(when, word string, want bool) {
		t.Helper()
		n++
		mark := "turn" + string(rune('a'+n))
		evs, _ := h.store.EventsOfKinds(ctx, s.ID, core.EventAssistant)
		h.send(s.ID, "say:"+mark)
		h.waitEvent(s.ID, 0, core.EventAssistant, mark)
		h.waitState(s.ID, core.SessionIdle)
		all, _ := h.store.EventsOfKinds(ctx, s.ID, core.EventAssistant)
		got := ""
		for _, e := range all[len(evs):] {
			got += string(e.Data)
		}
		if strings.Contains(got, word) != want {
			t.Errorf("%s, the session: %s", when, got)
		}
		if _, err := h.ask(ctx, "say:"+mark); err != nil {
			t.Fatal(err)
		}
		if got := last(h.chat(ctx)).Text; strings.Contains(got, word) != want {
			t.Errorf("%s, Ask: %s", when, got)
		}
	}
	rules, broken = "say:british", errors.New("galactus.json: a stray comma")
	h.m.RefreshInstructions()
	both("written while it is broken", "british", true)
	processes := len(h.invocations("claude-a"))
	both("still broken", "british", false)
	both("still broken", "british", false)
	if got := len(h.invocations("claude-a")); got != processes {
		t.Errorf("%d processes, then %d: it was replaced without a change", processes, got)
	}
	rules, broken = "say:british say:tabs", nil
	both("repaired, nobody saved again", "tabs", true)
	both("after that", "tabs", false)
}

// Ask and side questions have the rules too, the chat once per conversation.
func TestRulesInTheProjectChat(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.shutdown(h.m)
	rules := "No paid service say:ruled"
	h.projectsDep = withRules{withInstructions{h.projects}, &rules, nil}
	h.open()
	ask := func(q string) string {
		t.Helper()
		if _, err := h.ask(ctx, q); err != nil {
			t.Fatal(err)
		}
		return last(h.chat(ctx)).Text
	}
	if got := ask("say:one"); !strings.Contains(got, "ruled") {
		t.Errorf("the first answer: %q", got)
	}
	if got := ask("say:two"); strings.Contains(got, "ruled") {
		t.Errorf("given again: %q", got)
	}
	rules = "Changed say:anew"
	if got := ask("say:three"); !strings.Contains(got, "anew") {
		t.Errorf("after a change: %q", got)
	}
}
