package api

import (
	"context"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

func (f *fakeSessions) AtLimit(context.Context) (core.AtLimit, error) {
	if f.atLimit != nil {
		return *f.atLimit, nil
	}
	return core.DefaultAtLimit, nil
}

func (f *fakeSessions) SetAtLimit(_ context.Context, set core.AtLimit) error {
	f.atLimit = &set
	return nil
}

func (f *fakeSessions) FreeAccount(ctx context.Context, _ string) (*core.FreeAccount, error) {
	if allow := core.AccountFilter(ctx); allow != nil && !allow("a1") {
		return nil, nil
	}
	return &core.FreeAccount{ID: "a1", Label: "Work", Provider: core.AgentClaude, Left: 73}, nil
}

func (f *fakeSessions) MoveOn(_ context.Context, sessionID, accountID string) (core.Session, error) {
	return core.Session{ID: sessionID, AccountID: accountID}, f.rec.call("Sessions.MoveOn %s %s", sessionID, accountID)
}

func TestAtLimit(t *testing.T) {
	e := newEnv(t)
	e.loginAs(e.admin())
	bob := e.user("Bob", access.RoleMember)
	e.share(access.Project, "p1", map[string]access.Level{bob.ID: access.Use})

	if body := wantStatus(t, e.do("GET", "/api/v1/accounts/at-limit", ""), 200); !strings.Contains(body, `"claude":true`) {
		t.Errorf("%s", body)
	}
	if body := wantStatus(t, e.do("PUT", "/api/v1/accounts/at-limit", `{"claude":false}`), 200); !strings.Contains(body, `"claude":false`) {
		t.Errorf("%s", body)
	}
	if body := wantStatus(t, e.do("GET", "/api/v1/sessions/s1/free-account", ""), 200); !strings.Contains(body, `"label":"Work"`) {
		t.Errorf("%s", body)
	}
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/move", `{"account_id":"a1"}`), 200)

	// A member steers the shared session, but an account that is not theirs
	// is neither named to them nor used by them.
	e.loginAs(bob)
	wantStatus(t, e.do("PUT", "/api/v1/accounts/at-limit", `{"claude":true}`), 403)
	if body := wantStatus(t, e.do("GET", "/api/v1/sessions/s1/free-account", ""), 200); !strings.Contains(body, `"account":null`) {
		t.Errorf("a member is told of %s", body)
	}
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/move", `{"account_id":"a1"}`), 404)
}
