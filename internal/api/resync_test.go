package api

import (
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/access"
)

func TestResync(t *testing.T) {
	e := newEnv(t)
	e.admin()
	bob, eve := e.user("Bob", access.RoleMember), e.user("Eve", access.RoleMember)
	e.share(access.Project, "p1", map[string]access.Level{bob.ID: access.Use, eve.ID: access.Read})
	e.loginAs(bob)
	if body := wantStatus(t, e.do("POST", "/api/v1/projects/p1/resync", ""), 200); !strings.Contains(body, `"id":"s-resync"`) || !strings.Contains(body, `"started":true`) {
		t.Errorf("got %s", body)
	}
	if u := e.srv.access.SessionActor(t.Context(), "s-resync"); u != bob.ID {
		t.Errorf("the session works for %q", u)
	}
	e.loginAs(eve)
	wantStatus(t, e.do("POST", "/api/v1/projects/p1/resync", ""), 403)
}

func TestResyncWithoutSandbox(t *testing.T) {
	e := newEnv(t, func(s *envSetup) { s.cfg.Sandbox.Disabled = true })
	e.admin()
	bob := e.user("Bob", access.RoleMember)
	e.share(access.Project, "p1", map[string]access.Level{bob.ID: access.Use})
	e.loginAs(bob)
	wantStatus(t, e.do("POST", "/api/v1/projects/p1/resync", ""), 403)
}
