package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

func TestFollowUps(t *testing.T) {
	e := newEnv(t)
	e.loginAs(e.admin())
	bob := e.user("Bob", access.RoleMember)
	e.share(access.Project, "p1", map[string]access.Level{bob.ID: access.Read})

	body := wantStatus(t, e.do("PUT", "/api/v1/sessions/follow-ups", `{"wait_minutes":60}`), 200)
	var st core.FollowUpStatus
	if err := json.Unmarshal([]byte(body), &st); err != nil || st.Settings != (core.FollowUpSettings{Enabled: true, WaitMinutes: 60}) || len(st.Sessions) != 2 {
		t.Fatalf("%s %v", body, err)
	}
	wantStatus(t, e.do("PUT", "/api/v1/sessions/follow-ups", `{"wait_minutes":-1}`), 400)

	// A member sees what is shared with them and changes nothing.
	e.loginAs(bob)
	body = wantStatus(t, e.do("GET", "/api/v1/sessions/follow-ups", ""), 200)
	if !strings.Contains(body, `"s1"`) || strings.Contains(body, "s9") {
		t.Errorf("a member sees %s", body)
	}
	wantStatus(t, e.do("PUT", "/api/v1/sessions/follow-ups", `{"enabled":false}`), 403)
}
