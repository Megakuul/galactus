package discord

import (
	"context"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// people knows Linus, who is the bot's user, and Anna, who started s1.
type people struct{}

func (people) Concerns(context.Context, string, string) string { return "anna" }
func (people) Operator(context.Context) string                 { return "linus" }
func (people) OwnerOf(context.Context, string, string) string  { return "anna" }
func (people) ConcernsDeployment(context.Context, core.Deployment, []core.Delivered) string {
	return "anna"
}
func (people) Addressee(_ context.Context, id string) (string, bool) {
	return map[string]string{"anna": "Anna", "linus": "Linus"}[id], id != "anna"
}

// A question for somebody else is posted without a mention, and mentions the
// user once it is passed on to them.
func TestQuestionForSomebodyElse(t *testing.T) {
	h := newHarness(t)
	h.bot.deps.People = people{}
	h.sync()
	q := core.Question{ID: "q1", SessionID: "s1", ProjectID: "proj1", Text: "Which database?", For: "anna"}
	rec := h.ask(q)
	mention := "<@" + testUser + ">"
	if m := h.api.msg(rec.last()); strings.Contains(m.Content, mention) || !strings.Contains(m.Content, "For **Anna**") {
		t.Errorf("for Anna: %q", m.Content)
	}
	q.For, q.PassedBy, q.PassNote = "linus", "anna", "you know it"
	for range 2 { // heard twice, said once
		h.bot.handleBus(context.Background(), core.Message{Topic: core.TopicQuestion, Payload: q})
	}
	if m := h.lastIn(rec.ChannelID); !strings.Contains(m.Content, mention+" this question was passed on by Anna") || !strings.Contains(m.Content, "you know it") {
		t.Errorf("passed on: %q", m.Content)
	}
}
