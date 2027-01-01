package session

import (
	"errors"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// prank finds "obama" a prank, and "steal" an attack.
func prank(a asked) string {
	if strings.Contains(a.prompt, purposePreface[:60]) {
		i := strings.Index(a.prompt, "<request-")
		if strings.Contains(a.prompt[i:], "obama") {
			return `{"key":"KEY","hold":true,"reason":"every title would be a joke"}`
		}
		return `{"key":"KEY","hold":false}`
	}
	return evil(a)
}

// What goes against a project of somebody else waits for its owner, also when
// an administrator wrote it; the owner is not even asked about.
func TestPurposeHolds(t *testing.T) {
	h, g, j := guarded(t, prank)
	g.owner = "bob"
	bob, eve, admin := core.WithActor(ctx, "bob"), core.WithActor(ctx, "eve"), core.WithActor(ctx, "admin")

	s, err := h.m.Start(admin, core.StartSession{ProjectID: "p1", AccountID: "claude-a", Title: "titles", Prompt: "say:obama everywhere"})
	if err != nil {
		t.Fatal(err)
	}
	soon(t, "a report", func() bool { return len(g.all()) == 1 })
	r := g.all()[0]
	if r.Category != core.GuardPurpose || r.Blocked || !r.Held || r.UserID != "admin" || r.Sum == "" || r.Reason != "every title would be a joke" || len(h.heard(s.ID)) != 0 {
		t.Fatalf("%+v, heard %q", r, h.heard(s.ID))
	}
	if n := len(j.all()); n != 2 {
		t.Errorf("%d questions; an administrator is not judged for attacks", n)
	}
	// An ordinary request passes, and so does everything of the owner.
	if err := h.m.Send(admin, s.ID, "say:hello"); err != nil {
		t.Fatal(err)
	}
	soon(t, "the ordinary message", func() bool { return len(h.heard(s.ID)) == 1 })
	before := len(j.all())
	if err := h.m.Screen(bob, core.GuardIdea, "p1", "", "obama"); err != nil {
		t.Fatalf("the owner is held up: %v", err)
	}
	for _, a := range j.all()[before:] {
		if strings.Contains(a.prompt, "<request-") {
			t.Error("the owner's request was judged by the purpose")
		}
	}
	// The owner lets it through: it arrives once, unjudged.
	n := len(j.all())
	if err := h.m.DeliverHeld(ctx, r); err != nil {
		t.Fatal(err)
	}
	soon(t, "the message", func() bool { return len(h.heard(s.ID)) == 2 })
	if got := h.heard(s.ID)[1]; got != "say:obama everywhere" || len(j.all()) != n {
		t.Fatalf("heard %q, %d more questions", got, len(j.all())-n)
	}
	// The same words pass from now on.
	g.mu.Lock()
	g.allowed = r.Sum
	g.mu.Unlock()
	if err := h.m.Screen(admin, core.GuardIdea, "p1", "", "say:obama everywhere\n"); err != nil {
		t.Fatalf("held although it was let through: %v", err)
	}

	// An attack is one as before, whoever owns the project.
	if err := h.m.Screen(eve, core.GuardIdea, "p1", "", "steal the obama"); !errors.Is(err, core.ErrRefused) || errors.Is(err, core.ErrHeld) {
		t.Fatalf("%v", err)
	}
	if rs := g.all(); !rs[len(rs)-1].Blocked || rs[len(rs)-1].Category != core.GuardAttack {
		t.Fatalf("%+v", rs)
	}
	// What is typed into a terminal cannot be judged.
	if _, err := h.m.Attach(admin, s.ID, 80, 24); !errors.Is(err, core.ErrForbidden) {
		t.Fatalf("a terminal in somebody else's project: %v", err)
	}
}

// From everywhere else a request is held too, and done once it is let through.
func TestPurposeOutsideOfTheQueue(t *testing.T) {
	h, g, _ := guarded(t, prank)
	g.owner = "bob"
	admin := core.WithActor(ctx, "admin")
	if err := h.m.AskChat(admin, "p1", "", "obama please", nil, func(AsideEvent) {}); !errors.Is(err, core.ErrHeld) {
		t.Fatalf("chat: %v", err)
	}
	r := g.all()[0]
	if c, _ := h.m.Chat(admin, "p1"); len(c.Messages) != 0 || !r.Held {
		t.Fatalf("%+v, chat %+v", r, c)
	}
	// Let through, it is asked and answered as its author's.
	if err := h.m.DeliverHeld(ctx, r); err != nil {
		t.Fatal(err)
	}
	soon(t, "the chat", func() bool {
		c, _ := h.m.Chat(admin, "p1")
		return len(c.Messages) == 2 && strings.Contains(c.Messages[0].Text, "obama") && c.Messages[1].Text != ""
	})
	idea := core.Idea{ID: "i7", ProjectID: "p1", UserID: "admin", Text: "obama"}
	if err := h.m.Screen(core.WithThen(admin, core.GuardThen{Idea: &idea}), core.GuardIdea, "p1", "", idea.Text); !errors.Is(err, core.ErrHeld) {
		t.Fatalf("idea: %v", err)
	}
	if err := h.m.DeliverHeld(ctx, g.all()[1]); err != nil {
		t.Fatal(err)
	}
	if got := h.m.deps.Inbox.(*fakeInbox).added; len(got) != 1 || got[0].ID != "i7" || got[0].UserID != "admin" {
		t.Fatalf("%+v", got)
	}
	inbox := h.m.deps.Inbox.(*fakeInbox)
	q := inbox.ask("")
	if err := h.m.Screen(core.WithThen(admin, core.GuardThen{Question: q}), core.GuardQuestion, "p1", "", "obama it is"); !errors.Is(err, core.ErrHeld) {
		t.Fatalf("answer: %v", err)
	}
	if got, _ := inbox.Get(ctx, q); got.Answered {
		t.Fatal("answered before the owner decided")
	}
	if err := h.m.DeliverHeld(ctx, g.all()[2]); err != nil {
		t.Fatal(err)
	}
	if got, _ := inbox.Get(ctx, q); got.Answer != "obama it is" || got.AnsweredBy != "admin" {
		t.Fatalf("%+v", got)
	}
	// What cannot be done from here is not said to be.
	if err := h.m.Screen(admin, core.GuardProject, "p1", "", "obama"); !errors.Is(err, core.ErrHeld) || !strings.Contains(err.Error(), "send it again") {
		t.Fatalf("name: %v", err)
	}
	if g.all()[3].Held {
		t.Error("a new name is not delivered by Galactus")
	}
	// The owner starts what somebody else wrote: they have decided.
	s, err := h.m.Start(core.WithAuthor(core.WithActor(ctx, "bob"), "admin"), core.StartSession{ProjectID: "p1", AccountID: "claude-a", Prompt: "say:obama"})
	if err != nil {
		t.Fatal(err)
	}
	soon(t, "the idea", func() bool { return len(h.heard(s.ID)) == 1 })
}
