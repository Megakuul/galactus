package session

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// A side question is answered by a branch of the conversation: the session
// records nothing of it, follow-ups stay in the branch, and closing ends it.
func TestAside(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Agent: core.AgentClaude, Prompt: "say:one"})
	h.waitState(s.ID, core.SessionIdle)
	before := h.lastSeq(s.ID)

	ask := func(aside, q string) (string, []core.AsideEvent, error) {
		var evs []core.AsideEvent
		err := h.m.Aside(context.Background(), s.ID, aside, q, func(e core.AsideEvent) { evs = append(evs, e) })
		id := ""
		if len(evs) > 0 {
			id = evs[0].Aside
		}
		return id, evs, err
	}
	text := func(evs []core.AsideEvent) string {
		var b strings.Builder
		for _, e := range evs {
			b.WriteString(e.Text)
		}
		return b.String()
	}

	id, evs, err := ask("", "say:pelican")
	if err != nil || id == "" || text(evs) != "pelican" || !evs[len(evs)-1].Done {
		t.Fatalf("first question: id %q err %v events %+v", id, err, evs)
	}
	id2, evs, err := ask(id, "say:again")
	if err != nil || id2 != id || text(evs) != "again" || !evs[len(evs)-1].Done {
		t.Fatalf("follow-up: id %q err %v events %+v", id2, err, evs)
	}
	if s2 := h.waitState(s.ID, core.SessionIdle); s2.AgentRef == id || h.lastSeq(s.ID) != before {
		t.Errorf("the session changed: ref %q (branch %q), events:\n%s", s2.AgentRef, id, h.dump(s.ID))
	}
	// The session's own conversation goes on as if nothing was asked.
	h.send(s.ID, "say:two")
	h.waitEvent(s.ID, before, core.EventAssistant, `"two"`)
	h.waitState(s.ID, core.SessionIdle)

	if err := h.m.CloseAside(context.Background(), s.ID, id); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ask(id, "say:late"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("question to a closed branch: %v, want not found", err)
	}
	if err := h.m.CloseAside(context.Background(), s.ID, id); err != nil {
		t.Errorf("closing twice: %v", err)
	}
	if _, _, err := ask("", "  "); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("empty question: %v", err)
	}

	c := h.start(core.StartSession{Agent: core.AgentCodex, Prompt: "say:one"})
	h.waitState(c.ID, core.SessionIdle)
	if err := h.m.Aside(context.Background(), c.ID, "", "say:x", func(core.AsideEvent) {}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("codex: %v, want invalid (not available)", err)
	}
}
