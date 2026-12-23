package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

func TestCleanup(t *testing.T) {
	e := newEnv(t, nil)
	e.loginAs(e.admin())
	bob := e.user("Bob", access.RoleMember)
	e.share(access.Project, "p1", map[string]access.Level{bob.ID: access.Read})

	// Fields that are not named keep their value.
	body := wantStatus(t, e.do("PUT", "/api/v1/sessions/cleanup", `{"intervened_minutes":60}`), 200)
	want := core.DefaultCleanupSettings
	want.IntervenedMinutes = 60
	var st core.CleanupStatus
	if err := json.Unmarshal([]byte(body), &st); err != nil || st.Settings != want || len(st.Sessions) != 2 {
		t.Fatalf("%s %v", body, err)
	}
	if strings.Contains(body, "0001-01-01") {
		t.Errorf("zero times are sent: %s", body)
	}
	wantStatus(t, e.do("PUT", "/api/v1/sessions/cleanup", `{"idea_minutes":-1}`), 400)

	// A member sees what is shared with them and changes nothing.
	e.loginAs(bob)
	body = wantStatus(t, e.do("GET", "/api/v1/sessions/cleanup", ""), 200)
	if !strings.Contains(body, `"s1"`) || strings.Contains(body, "s9") {
		t.Errorf("a member sees %s", body)
	}
	wantStatus(t, e.do("PUT", "/api/v1/sessions/cleanup", `{"enabled":false}`), 403)
}
