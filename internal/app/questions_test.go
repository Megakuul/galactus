package app

import (
	"context"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

// Questions of a blocked user's session leave the inbox and return with the
// user.
func TestQuestionsOfABlockedUser(t *testing.T) {
	a, _ := startApp(t, testConfig(t), nil)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	u, err := a.Access.CreateUser(ctx, "Bob", access.RoleMember, nil)
	must(err)
	now := time.Now()
	s := core.Session{ID: core.NewID(), ProjectID: "p", Agent: core.AgentClaude, AccountID: "x", State: core.SessionIdle, CreatedAt: now, UpdatedAt: now}
	must(a.Store.PutSession(ctx, s))
	must(a.Access.SetSessionUser(ctx, s.ID, u.ID))
	_, err = a.Inbox.Ask(ctx, core.Question{ProjectID: "p", SessionID: s.ID, Text: "Which one?"})
	must(err)
	check := func(what string, want int) {
		t.Helper()
		if open, err := a.Inbox.Open(ctx, ""); err != nil || len(open) != want {
			t.Errorf("%s: %d open questions (%v), want %d", what, len(open), err, want)
		}
	}
	check("active", 1)
	_, err = a.Access.Block(ctx, u.ID, access.Block{At: now, Reason: "test"})
	must(err)
	check("blocked", 0)
	_, err = a.Access.Unblock(ctx, u.ID)
	must(err)
	check("unblocked", 1)
}
