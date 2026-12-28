package e2e

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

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
	var up struct {
		ID string `json:"id"`
	}
	res, err := c.request(t.Context(), "POST", "/attachments?name=shot.png", []byte("a picture"), map[string]string{"Content-Type": "image/png"})
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&up) != nil || up.ID == "" {
		t.Fatalf("upload: status %d: %+v", res.StatusCode, up)
	}
	c.call("POST", "/ideas", map[string]any{"project_id": p.ID, "text": "say:from_the_idea", "files": []string{up.ID}}, &idea)
	c.call("DELETE", "/attachments/"+up.ID, nil, nil)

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
	found, path := false, ""
	for _, e := range c.waitSettled(idea.SessionID, 0, turnTimeout) {
		found = found || e.Kind == core.EventAssistant && eventText(e) == "from the idea"
		if _, files, ok := strings.Cut(eventText(e), "Attached files: "); ok && e.Kind == core.EventUser {
			path = files
		}
	}
	if !found {
		t.Error("the session did not work on the idea")
	}
	if out := c.agentSh(idea.SessionID, "cat "+path); path == "" || !strings.Contains(out, "a picture") {
		t.Errorf("the agent cannot read the idea's file at %q: %s", path, out)
	}

	// The settings survive a restart.
	s.stop()
	s.start()
	c.call("GET", "/ideas/auto", nil, &st)
	if !st.Settings.Enabled || st.Settings.WaitMinutes != 0 || len(st.Ideas) != 1 || st.Ideas[0].State != core.AutoIdeaHeld {
		t.Errorf("after a restart: %s", mustJSON(st))
	}
}

// A session that was started for an idea continues after a restart, and the
// next idea does not take its place.
func TestIdeaSessionContinuesAfterRestart(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Auto"})
	var first, second core.Idea
	c.call("POST", "/ideas", map[string]string{"project_id": p.ID, "text": "sleep"}, &first)
	c.call("PUT", "/ideas/auto", map[string]any{"enabled": true, "wait_minutes": 0, "max_parallel": 1}, nil)
	ideas := func() []core.Idea {
		var l []core.Idea
		c.call("GET", "/ideas?project="+p.ID, nil, &l)
		for _, i := range l {
			switch i.ID {
			case first.ID:
				first = i
			case second.ID:
				second = i
			}
		}
		return l
	}
	c.await("the idea to get a session", turnTimeout, func() (bool, string) { l := ideas(); return first.SessionID != "", mustJSON(l) })
	c.call("POST", "/ideas", map[string]string{"project_id": p.ID, "text": "say:second"}, &second)
	c.await("the session to work", turnTimeout, func() (bool, string) {
		var evs []core.Event
		c.call("GET", "/sessions/"+first.SessionID+"/events", nil, &evs)
		for _, e := range evs {
			if e.Kind == core.EventAssistant {
				return true, ""
			}
		}
		return false, mustJSON(evs)
	})

	s.stop()
	s.start()
	c.await("the session to continue", turnTimeout, func() (bool, string) {
		var evs []core.Event
		c.call("GET", "/sessions/"+first.SessionID+"/events", nil, &evs)
		for _, e := range evs {
			if e.Kind == core.EventUser && strings.Contains(string(e.Data), "Galactus was restarted while you were working") {
				return true, ""
			}
		}
		return false, mustJSON(evs)
	})
	// Another look, which must not start the second idea.
	c.call("PUT", "/ideas/auto", map[string]any{"wait_minutes": 0}, nil)
	time.Sleep(2 * time.Second)
	var st core.AutoIdeaStatus
	c.call("GET", "/ideas/auto", nil, &st)
	if l := ideas(); second.SessionID != "" || st.Working != 1 {
		t.Errorf("a new session took the place: %s %s", mustJSON(st), mustJSON(l))
	}
}

// While the allowance covers both, a second idea starts beside the first and
// is told about it.
func TestIdeasStartInParallel(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Auto"})
	add := func(text string) (i core.Idea) {
		c.call("POST", "/ideas", map[string]string{"project_id": p.ID, "text": text}, &i)
		return i
	}
	session := func(id string) string {
		var l []core.Idea
		c.call("GET", "/ideas?project="+p.ID, nil, &l)
		for _, i := range l {
			if i.ID == id {
				return i.SessionID
			}
		}
		return ""
	}
	first := add("sleep")
	on := map[string]any{"enabled": true, "wait_minutes": 0}
	c.call("PUT", "/ideas/auto", on, nil)
	c.await("the first idea to start", turnTimeout, func() (bool, string) { return session(first.ID) != "", "" })
	second := add("say:second")
	c.call("PUT", "/ideas/auto", on, nil) // looks again at once
	var st core.AutoIdeaStatus
	c.await("the second idea to start", turnTimeout, func() (bool, string) {
		c.call("GET", "/ideas/auto", nil, &st)
		return session(second.ID) != "", mustJSON(st)
	})
	told := false
	for _, e := range c.waitSettled(session(second.ID), 0, turnTimeout) {
		told = told || e.Kind == core.EventUser && strings.Contains(eventText(e), `"sleep" on work/`)
	}
	if !told {
		t.Error("the second session does not know about the first")
	}
}

// An idea that waits for another starts by itself only once that is done, and
// Ask can change both when it is told to.
func TestIdeasThatWaitForOthers(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Auto"})
	var first, second core.Idea
	c.call("POST", "/ideas", map[string]any{"project_id": p.ID, "text": "say:first"}, &first)
	c.call("POST", "/ideas", map[string]any{"project_id": p.ID, "text": "say:second"}, &second)
	res, err := c.request(t.Context(), "POST", "/projects/"+p.ID+"/chat", map[string]any{"text": "order:" + second.ID + ";after=" + first.ID + ";priority=high"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	ideas := func() string {
		var l []core.Idea
		c.call("GET", "/ideas?project="+p.ID, nil, &l)
		for _, i := range l {
			switch i.ID {
			case first.ID:
				first = i
			case second.ID:
				second = i
			}
		}
		return mustJSON(l)
	}
	c.await("Ask to change the idea", turnTimeout, func() (bool, string) {
		l := ideas()
		return len(second.After) == 1 && second.After[0] == first.ID && second.Priority == core.PriorityHigh, l
	})
	on := map[string]any{"enabled": true, "wait_minutes": 0}
	c.call("PUT", "/ideas/auto", on, nil)
	c.await("the first idea to start", turnTimeout, func() (bool, string) { l := ideas(); return first.SessionID != "", l })
	c.waitSettled(first.SessionID, 0, turnTimeout)
	// It delivered nothing, so the second still waits, also after another look.
	c.call("PUT", "/ideas/auto", on, nil)
	time.Sleep(2 * time.Second)
	var st core.AutoIdeaStatus
	c.call("GET", "/ideas/auto", nil, &st)
	if l := ideas(); second.SessionID != "" || len(st.Ideas) != 1 || st.Ideas[0].State != core.AutoIdeaAfter {
		t.Fatalf("it did not wait: %s %s", l, mustJSON(st))
	}
	c.call("POST", "/ideas/"+first.ID+"/done", map[string]bool{"done": true}, nil)
	c.call("PUT", "/ideas/auto", on, nil)
	c.await("the second idea to start", turnTimeout, func() (bool, string) { l := ideas(); return second.SessionID != "", l })
}
