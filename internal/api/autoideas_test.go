package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

type fakeAutoIdeas struct{ set core.AutoIdeaSettings }

func (f *fakeAutoIdeas) Status(context.Context) (core.AutoIdeaStatus, error) {
	return core.AutoIdeaStatus{Settings: f.set, Ideas: []core.AutoIdea{
		{IdeaID: "i1", ProjectID: "p1", State: core.AutoIdeaNext}, {IdeaID: "i9", ProjectID: "p-secret", State: core.AutoIdeaNext}, {IdeaID: "i-unsorted", State: core.AutoIdeaUnsorted}}}, nil
}
func (f *fakeAutoIdeas) Configure(_ context.Context, s core.AutoIdeaSettings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	f.set = s
	return nil
}

func TestAutoIdeas(t *testing.T) {
	f := &fakeAutoIdeas{set: core.DefaultAutoIdeaSettings}
	e := newEnv(t, func(s *envSetup) { s.deps.AutoIdeas = f })
	e.loginAs(e.admin())
	bob := e.user("Bob", access.RoleMember)
	e.share(access.Project, "p1", map[string]access.Level{bob.ID: access.Use})

	// Fields that are not named keep their value.
	body := wantStatus(t, e.do("PUT", "/api/v1/ideas/auto", `{"enabled":true,"reserve_percent":0}`), 200)
	want := core.DefaultAutoIdeaSettings
	want.Enabled, want.ReservePercent = true, 0
	var st core.AutoIdeaStatus
	if err := json.Unmarshal([]byte(body), &st); err != nil || st.Settings != want || f.set != want || len(st.Ideas) != 3 {
		t.Fatalf("%s: %+v", body, f.set)
	}
	if strings.Contains(body, "0001-01-01") {
		t.Errorf("zero times are sent: %s", body)
	}
	wantStatus(t, e.do("PUT", "/api/v1/ideas/auto", `{"max_parallel":9}`), 400)
	wantStatus(t, e.do("POST", "/api/v1/ideas/i1/hold", `{}`), 400)
	wantStatus(t, e.do("POST", "/api/v1/ideas/i1/hold", `{"hold":true}`), 200)
	if !e.rec.has("Inbox.HoldIdea i1 true") {
		t.Error("the idea was not held")
	}

	wantStatus(t, e.do("POST", "/api/v1/ideas/i-taken/done", `{}`), 400)
	wantStatus(t, e.do("POST", "/api/v1/ideas/i-taken/done", `{"done":true}`), 200)
	if !e.rec.has("Inbox.FinishIdea i-taken true") {
		t.Error("the idea was not marked as done")
	}

	// A member sees only what is theirs and changes no settings.
	e.loginAs(bob)
	body = wantStatus(t, e.do("GET", "/api/v1/ideas/auto", ""), 200)
	if !strings.Contains(body, `"i1"`) || strings.Contains(body, "i9") || strings.Contains(body, "i-unsorted") {
		t.Errorf("a member sees %s", body)
	}
	wantStatus(t, e.do("PUT", "/api/v1/ideas/auto", `{"enabled":false}`), 403)
}
