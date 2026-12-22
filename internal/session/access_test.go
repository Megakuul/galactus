package session

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

type fakeAccess struct {
	mu       sync.Mutex
	may      map[string]bool // "user kind id"
	sessions map[string]string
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
