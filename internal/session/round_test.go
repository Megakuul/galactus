package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// The sessions of a preset have its skill with every agent, are told of it, and
// are held to its limits until a user writes to them.
func TestPresetOfASession(t *testing.T) {
	size, since := &core.WorkSize{Head: "c1", Files: 1, Lines: 20}, map[string]int{}
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.shutdown(h.m)
	h.projectsDep = withWork{h.projects, size, since}
	h.agentPolicy = func(context.Context, string) (AgentPolicy, error) { return AgentPolicy{}, nil }
	h.ownIdea = func(_ context.Context, _, idea string) (core.OwnPreset, string) {
		return core.OwnPreset(idea), "THE WISH\n"
	}
	for _, p := range []core.OwnPreset{core.OwnBuild, core.OwnPolish, core.OwnFree} {
		h.inbox.ideas = append(h.inbox.ideas, core.Idea{ID: string(p), ProjectID: "p1", Text: "say:hi", UserID: "owner"})
	}
	h.open()
	begin := func(kind core.AgentKind, own core.OwnWork, p core.OwnPreset) (core.Session, string) {
		t.Helper()
		s := h.start(core.StartSession{Agent: kind, Prompt: "say:hi", Own: own, Preset: p, IdeaID: string(p)})
		h.waitEvent(s.ID, 0, core.EventAssistant, "")
		h.waitState(s.ID, core.SessionIdle)
		told := ""
		for _, e := range h.store.events[s.ID] {
			if e.Kind == core.EventUser && told == "" {
				told = string(e.Data)
			}
		}
		return s, told
	}
	for kind, dir := range map[core.AgentKind]string{core.AgentClaude: "config/skills", core.AgentCodex: "config/skills", core.AgentAntigravity: "home/.agents/skills"} {
		s, told := begin(kind, core.OwnIdea, core.OwnBuild)
		if b, err := os.ReadFile(filepath.Join(h.cfg.SessionsDir(), s.ID, dir, "galactus-build-idea", "SKILL.md")); err != nil || !strings.Contains(string(b), "name: galactus-build-idea") {
			t.Errorf("%s has no skill: %v", kind, err)
		}
		if !strings.Contains(told, "THE WISH") || !strings.Contains(told, "the skill `galactus-build-idea`") || !strings.Contains(told, "galactus-build-idea.md") {
			t.Errorf("%s is told: %s", kind, told)
		}
	}
	if _, told := begin(core.AgentClaude, core.OwnRound, core.OwnPolish); !strings.Contains(told, "galactus-polish-round") {
		t.Errorf("a round is told: %s", told)
	}
	if _, told := begin(core.AgentClaude, core.OwnIdea, core.OwnFree); strings.Contains(told, "skill") {
		t.Errorf("a preset without a method names one: %s", told)
	}

	s, _ := begin(core.AgentClaude, core.OwnIdea, core.OwnPolish)
	small := core.Brief{Goal: "a smoother list", Small: true}
	h.brief(s.ID, small, false)
	h.refuses(s.ID, "", "nobody but you") // small, and checked all the same
	size.Lines = 151
	h.refuses(s.ID, "I want to", "more than one small change")
	if _, err := h.m.PrepareCheck(ctx, s.ID); err == nil || !strings.Contains(err.Error(), "allows 150") {
		t.Errorf("too much is checked: %v", err)
	}
	size.Lines = 100
	if c, err := h.m.PrepareCheck(ctx, s.ID); err != nil || !strings.Contains(c.Prompt, "Compare before and after yourself") {
		t.Errorf("the checker does not know the preset: %v", err)
	}
	h.check(s.ID, "Verdict: pass", nil)
	since["c1"] = 0
	h.ships(s.ID, "")
	// Nor in pieces.
	size.Head, since["c1"] = "c2", 60
	h.refuses(s.ID, "", "160 changed lines")

	if err := h.m.MayAsk(ctx, s.ID, false); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("a question without a recommendation: %v", err)
	}
	if err := h.m.MayAsk(ctx, s.ID, true); err != nil {
		t.Error(err)
	}
	h.inbox.ask(s.ID)
	if err := h.m.MayAsk(ctx, s.ID, true); !errors.Is(err, core.ErrConflict) {
		t.Errorf("a second question: %v", err)
	}

	// The user wants more here: that is theirs to decide.
	h.send(s.ID, "say:more")
	h.waitEvent(s.ID, 0, core.EventAssistant, "more")
	h.waitState(s.ID, core.SessionIdle)
	h.brief(s.ID, small, false)
	h.refuses(s.ID, "", "no small change")
}
