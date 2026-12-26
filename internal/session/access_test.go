package session

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

type fakeAccess struct {
	mu       sync.Mutex
	may      map[string]bool // "user kind id"
	sessions map[string]string
	writers  map[string][]string
}

func (f *fakeAccess) MayUse(_ context.Context, userID, kind, id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return userID == "" || f.may[userID+" "+kind+" "+id]
}
func (f *fakeAccess) SessionActor(_ context.Context, sessionID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessions[sessionID]
}
func (f *fakeAccess) BindSession(_ context.Context, sessionID, userID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if userID != "" {
		f.sessions[sessionID] = userID
	}
	return nil
}
func (f *fakeAccess) SessionWriters(_ context.Context, sessionID string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writers[sessionID]
}
func (f *fakeAccess) WroteTo(_ context.Context, sessionID string, userIDs []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writers == nil {
		f.writers = map[string][]string{}
	}
	f.writers[sessionID] = userIDs
	return nil
}
func (f *fakeAccess) Own(context.Context, string, string, string) error { return nil }

// A session works for the user who started it, on that user's accounts; its
// successor after a handoff works for the same user.
func TestSessionsAreScopedToTheirUser(t *testing.T) {
	requireGit(t)
	h := newHarness(t, config.Sandbox{Disabled: true})
	acc := &fakeAccess{sessions: map[string]string{}, may: map[string]bool{
		"bob project p1":       true,
		"bob account claude-b": true,
		"bob account codex-a":  true,
	}}
	h.m.deps.Access = acc
	bob := core.WithActor(ctx, "bob")
	eve := core.WithActor(ctx, "eve")

	if _, err := h.m.Start(eve, core.StartSession{ProjectID: "p1", Prompt: "say:x"}); !errors.Is(err, core.ErrForbidden) {
		t.Fatalf("a session in a project the user may not work in: %v", err)
	}
	if _, err := h.m.Start(bob, core.StartSession{ProjectID: "p1", AccountID: "claude-a", Prompt: "say:x"}); !errors.Is(err, core.ErrForbidden) {
		t.Fatalf("a session on somebody else's account: %v", err)
	}
	s, err := h.m.Start(bob, core.StartSession{ProjectID: "p1", AccountID: "claude-b", Prompt: "say:started"})
	if err != nil {
		t.Fatal(err)
	}
	if got := acc.SessionActor(ctx, s.ID); got != "bob" {
		t.Fatalf("the session works for %q, want bob", got)
	}
	h.waitState(s.ID, core.SessionIdle)

	// The installation hands the session over (no user in the context):
	// the successor is still bob's, and stays on bob's accounts.
	if _, err := h.m.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: "gemini-a"}); !errors.Is(err, core.ErrForbidden) {
		t.Fatalf("handoff to an account the session's user may not use: %v", err)
	}
	ns, err := h.m.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: "codex-a"})
	if err != nil {
		t.Fatal(err)
	}
	if got := acc.SessionActor(ctx, ns.ID); got != "bob" {
		t.Fatalf("the successor works for %q, want bob", got)
	}

	// No user: not restricted, as before there were users.
	if _, err := h.m.Start(ctx, core.StartSession{ProjectID: "p1", AccountID: "claude-a", Prompt: "say:x"}); err != nil {
		t.Fatalf("a session of the installation itself: %v", err)
	}
}

// What bounds a session is who wrote to it last: with a message, with the
// answer to a question, and through a session it started.
func TestSessionIsBoundToWhoWrote(t *testing.T) {
	requireGit(t)
	h := newHarness(t, config.Sandbox{Disabled: true})
	acc := &fakeAccess{sessions: map[string]string{}, may: map[string]bool{}}
	for _, u := range []string{"ann", "bob"} {
		acc.may[u+" project p1"], acc.may[u+" account claude-a"] = true, true
	}
	h.m.deps.Access = acc
	ann, bob := core.WithActor(ctx, "ann"), core.WithActor(ctx, "bob")
	s, err := h.m.Start(ann, core.StartSession{ProjectID: "p1", AccountID: "claude-a", Prompt: "say:one"})
	if err != nil {
		t.Fatal(err)
	}
	want := func(what, session string, users ...string) {
		t.Helper()
		h.waitState(session, core.SessionIdle)
		if got := acc.SessionWriters(ctx, session); !slices.Equal(got, users) || acc.SessionActor(ctx, session) != "ann" {
			t.Errorf("%s: %q wrote to %q's session, want %q", what, got, acc.SessionActor(ctx, session), users)
		}
	}
	send := func(c context.Context, text string) {
		t.Helper()
		if err := h.m.Send(c, s.ID, "say:"+text); err != nil {
			t.Fatal(err)
		}
		h.waitEvent(s.ID, 0, core.EventAssistant, text)
	}
	want("the start", s.ID, "ann")
	send(bob, "two")
	want("a message", s.ID, "bob")
	d, err := h.m.StartDelegate(ctx, s.ID, core.StartSession{Title: "x", Prompt: "say:delegated"})
	if err != nil {
		t.Fatal(err)
	}
	want("what the session delegates", d.ID, "bob")
	h.shutdown(h.m)
	h.open()
	h.m.deps.Access = acc
	send(ann, "three")
	want("her own", s.ID, "ann")
	answered := func(user string) string {
		t.Helper()
		q, err := h.inbox.Ask(ctx, core.Question{SessionID: s.ID, ProjectID: "p1", Text: "Deploy?"})
		if err != nil {
			t.Fatal(err)
		}
		h.inbox.mu.Lock()
		q.Answered, q.Answer, q.AnsweredAt, q.AnsweredBy = true, "yes", time.Now(), user
		h.inbox.qs[q.ID] = q
		h.inbox.mu.Unlock()
		if err := h.m.AnswerRead(ctx, s.ID, q.ID); err != nil {
			t.Fatal(err)
		}
		return q.ID
	}
	bobs := answered("bob")
	want("an answer", s.ID, "ann", "bob")
	send(ann, "four")
	want("her own again", s.ID, "ann")
	if err := h.m.AnswerRead(ctx, s.ID, bobs); err != nil {
		t.Fatal(err)
	}
	want("an old answer", s.ID, "ann")
	send(bob, "five")
	answered("ann")
	want("her answer to what he asked for", s.ID, "bob", "ann")
	send(ann, "six")
	if ok, err := h.m.nudge(ctx, h.waitState(s.ID, core.SessionIdle), message{Text: "say:seven", Answer: true, Others: []string{"bob"}}); !ok || err != nil {
		t.Fatalf("%v, %v", ok, err)
	}
	h.waitEvent(s.ID, 0, core.EventAssistant, "seven")
	want("an answer that is sent", s.ID, "ann", "bob")

	// She starts what he wrote.
	i, err := h.m.Start(core.WithAuthor(ann, "bob"), core.StartSession{ProjectID: "p1", AccountID: "claude-a", Prompt: "say:idea"})
	if err != nil {
		t.Fatal(err)
	}
	want("his idea", i.ID, "ann", "bob")

	// Somebody goes on in the session of a user who is gone.
	c, err := h.m.Start(bob, core.StartSession{ProjectID: "p1", AccountID: "claude-a", Prompt: "say:his"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(c.ID, core.SessionIdle)
	_ = acc.BindSession(ctx, c.ID, "ann")
	if err := h.m.lookup(c.ID).placeGitConfig(); err != nil {
		t.Fatal(err)
	}
	want("adopted", c.ID, "ann")
}
