package e2e

import (
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// An idea starts by itself once the user has switched that on, and the one
// kept for later does not.
func TestIdeaStartsByItself(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Auto"})
	var later, idea core.Idea
	c.call("POST", "/ideas", map[string]string{"project_id": p.ID, "text": "say:not_now"}, &later)
	c.call("POST", "/ideas/"+later.ID+"/hold", map[string]bool{"hold": true}, nil)
	c.call("POST", "/ideas", map[string]string{"project_id": p.ID, "text": "say:from_the_idea"}, &idea)

	var st core.AutoIdeaStatus
	c.call("GET", "/ideas/auto", nil, &st)
	if st.Settings != core.DefaultAutoIdeaSettings || len(st.Ideas) != 0 {
		t.Fatalf("before it is switched on: %s", mustJSON(st))
	}
	c.call("PUT", "/ideas/auto", map[string]any{"enabled": true, "wait_minutes": 0}, &st)

	c.await("the idea to get a session", turnTimeout, func() (bool, string) {
		var ideas []core.Idea
		c.call("GET", "/ideas/auto", nil, &st)
		c.call("GET", "/ideas?project="+p.ID, nil, &ideas)
		for _, i := range ideas {
			if i.ID == later.ID && i.SessionID != "" {
				t.Fatal("the idea that was kept for later was started")
			}
			if i.ID == idea.ID {
				idea = i
			}
		}
		return idea.SessionID != "", mustJSON(st) + mustJSON(ideas)
	})
	if !idea.Auto || idea.UserID == "" {
		t.Errorf("the idea does not say who wrote it and that it started by itself: %s", mustJSON(idea))
	}
	found := false
	for _, e := range c.waitSettled(idea.SessionID, 0, turnTimeout) {
		found = found || e.Kind == core.EventAssistant && eventText(e) == "from the idea"
	}
	if !found {
		t.Error("the session did not work on the idea")
	}

	// The settings survive a restart.
	s.stop()
	s.start()
	c.call("GET", "/ideas/auto", nil, &st)
	if !st.Settings.Enabled || st.Settings.WaitMinutes != 0 || len(st.Ideas) != 1 || st.Ideas[0].State != core.AutoIdeaHeld {
		t.Errorf("after a restart: %s", mustJSON(st))
	}
}
