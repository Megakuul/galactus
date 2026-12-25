package api

import (
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/access"
)

func TestResync(t *testing.T) {
	t.Run("resync", func(t *testing.T) { testOwnSession(t, "resync") })
	t.Run("memory", func(t *testing.T) { testOwnSession(t, "memory") })
}

func testOwnSession(t *testing.T, what string) {
	e := newEnv(t)
	e.admin()
	bob, eve := e.user("Bob", access.RoleMember), e.user("Eve", access.RoleMember)
	e.share(access.Project, "p1", map[string]access.Level{bob.ID: access.Use, eve.ID: access.Read})
	e.loginAs(bob)
	if body := wantStatus(t, e.do("POST", "/api/v1/projects/p1/"+what, ""), 200); !strings.Contains(body, `"id":"s-`+what+`"`) || !strings.Contains(body, `"started":true`) {
		t.Errorf("got %s", body)
	}
	if u := e.srv.access.SessionActor(t.Context(), "s-"+what); u != bob.ID {
		t.Errorf("the session works for %q", u)
	}
	e.loginAs(eve)
	wantStatus(t, e.do("POST", "/api/v1/projects/p1/"+what, ""), 403)
}

func TestResyncWithoutSandbox(t *testing.T) {
	e := newEnv(t, func(s *envSetup) { s.cfg.Sandbox.Disabled = true })
	e.admin()
	bob := e.user("Bob", access.RoleMember)
	e.share(access.Project, "p1", map[string]access.Level{bob.ID: access.Use})
	e.loginAs(bob)
	wantStatus(t, e.do("POST", "/api/v1/projects/p1/resync", ""), 403)
}
