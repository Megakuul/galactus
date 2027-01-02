package e2e

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// "Go on your own": a round starts by itself, what it hands in with the real
// CLI becomes an idea that is built like any other, and the next round can say
// that the project is finished.
func TestGoesOnByItself(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Own"})
	path := "/projects/" + p.ID + "/onward"
	var o struct {
		core.Onward
		AutoStart bool `json:"auto_start"`
	}
	c.call("GET", path, nil, &o)
	if o.Enabled || o.State != core.OnwardOff {
		t.Fatalf("it is not off by default: %s", mustJSON(o))
	}
	c.call("PUT", path, map[string]bool{"enabled": true}, &o)
	if o.AutoStart || len(o.Rounds) != 0 {
		t.Fatalf("something starts although ideas do not: %s", mustJSON(o))
	}
	c.call("PUT", "/ideas/auto", map[string]any{"enabled": true, "wait_minutes": 0}, nil)
	// It looks once a minute, and when the settings are stored.
	look := func() {
		c.call("PUT", "/ideas/auto", map[string]any{"enabled": true}, nil)
		c.call("GET", path, nil, &o)
	}
	round := func(n int) string {
		t.Helper()
		c.await("a round", 2*turnTimeout, func() (bool, string) {
			look()
			return len(o.Rounds) == n, mustJSON(o)
		})
		id := o.Rounds[0].SessionID
		c.waitSettled(id, 0, turnTimeout)
		return id
	}
	first := round(1)
	var x core.Session
	c.call("GET", "/sessions/"+first, nil, &x)
	if x.Own != core.OwnRound {
		t.Errorf("the session does not say what it is: %s", mustJSON(x))
	}
	idea := strings.TrimSpace(c.agentSh(first, `galactus round --because "it is slow" --idea 'say:built' && galactus round --direction "A small tool" --found "Loading takes 9 s"`))
	c.call("GET", path, nil, &o)
	if len(o.Ideas) != 1 || !strings.Contains(idea, o.Ideas[0].ID) || o.Direction.Text != "A small tool" {
		t.Fatalf("what was handed in did not arrive: %q %s", idea, mustJSON(o))
	}
	c.await("its idea to be built", turnTimeout, func() (bool, string) {
		look()
		return o.Ideas[0].SessionID != "", mustJSON(o)
	})
	built, told := false, ""
	for _, e := range c.waitSettled(o.Ideas[0].SessionID, 0, turnTimeout) {
		built = built || e.Kind == core.EventAssistant && eventText(e) == "built"
		if e.Kind == core.EventUser && told == "" {
			told = eventText(e)
		}
	}
	if !built || !strings.Contains(told, "Why: it is slow") || !strings.Contains(told, "> A small tool") || strings.Contains(told, "the user wrote down") {
		t.Errorf("the idea's session: built %v, told:\n%s", built, told)
	}

	// The user refuses it; the next round may not propose it again, and is
	// the last.
	c.call("POST", path+"/ideas/"+o.Ideas[0].ID+"/refuse", map[string]string{"why": "fast enough"}, &o)
	second := round(2)
	history := ""
	for _, e := range c.events(second, 0) {
		if e.Kind == core.EventUser && history == "" {
			history = regexp.MustCompile(`/\S*own-history\S*\.md`).FindString(eventText(e))
		}
	}
	if out := c.agentSh(second, `galactus round --because again --idea 'say:built' 2>&1; echo "exit $?"; cat "`+history+`"`); !strings.Contains(out, "exit 12") || !strings.Contains(out, "fast enough") {
		t.Errorf("the refusal is not remembered: %s", out)
	}
	c.agentSh(second, `galactus round --found "all well" --finished "it does its job"`)
	c.await("it to be finished", 2*turnTimeout, func() (bool, string) {
		c.call("GET", path, nil, &o)
		return o.State == core.OnwardFinished && o.Reason == "it does its job", mustJSON(o)
	})
	// "Build it": the next round makes a list, which the user corrects.
	c.call("PUT", path, map[string]any{"preset": "build", "wish": "split costs with flatmates"}, &o)
	third := round(3)
	if x := c.events(third, 0); !slices.ContainsFunc(x, func(e core.Event) bool {
		return e.Kind == core.EventUser && strings.Contains(eventText(e), "the skill `galactus-build-round`")
	}) {
		t.Error("the round is not told how to work")
	}
	if out := c.agentSh(third, `galactus round --need "Add an expense" --assumed "Amounts are in francs" && galactus round --found x 2>&1; echo "exit $?"
		galactus round --because x --for n1 --idea "say:one" && galactus round --found "nothing there yet"`); !strings.Contains(out, "n2  Amounts are in francs") || !strings.Contains(out, "exit 12") || !strings.Contains(out, "nothing is planned for it") {
		t.Errorf("the list: %s", out)
	}
	c.call("PUT", path+"/needs/n2", map[string]any{"text": "Amounts are in euros"}, &o)
	if len(o.Needs) != 2 || !o.Needs[1].ByUser || o.Needs[1].Assumed || o.Preset != core.OwnBuild || len(o.Ideas) != 2 || len(o.Ideas[0].Needs) != 1 {
		t.Errorf("the list after a correction: %s", mustJSON(o))
	}
	// Nobody else may use the command.
	var other core.Session
	c.call("POST", "/sessions", core.StartSession{ProjectID: p.ID, Prompt: "say:hello"}, &other)
	c.waitSettled(other.ID, 0, turnTimeout)
	if out := c.agentSh(other.ID, `galactus round --found x 2>&1; echo "exit $?"`); !strings.Contains(out, "exit 126") {
		t.Errorf("a session of the user hands in a round: %s", out)
	}
}
