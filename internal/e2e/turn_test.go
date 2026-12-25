package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Scenario 4: one full agent turn through the HTTP API, watched over the
// SSE stream with a connection that is cut in the middle.
func TestAgentTurnOverSSE(t *testing.T) {
	for _, sandbox := range []bool{false, true} {
		t.Run(map[bool]string{false: "nosandbox", true: "bubblewrap"}[sandbox], func(t *testing.T) {
			s := newStack(t, Opts{Sandbox: sandbox})
			c := s.login()
			c.addAccount(core.AgentClaude, "one")
			p := c.createProject(core.CreateProject{Name: "Turn", CreateRemote: true})

			// The UI's stream: the persisted events and the session states.
			first := c.openFeed("session.event,session.state")

			script := `set -e
git add -A
git commit -q -m "add notes"
echo commits=$(git rev-list --count HEAD)
echo clean=$(git status --porcelain | wc -l)
galactus status
echo status_rc=$?`
			prompt := "say:one quiet:300 write:notes.txt quiet:300 " + shPrompt(script) + " quiet:400 say:two quiet:300 say:three"
			se := c.startSession(core.StartSession{ProjectID: p.ID, Title: "turn", Prompt: prompt})

			// Cut the stream in the middle of the turn, as a phone that
			// changes networks does, and reconnect the way the UI must:
			// subscribe again first, then ask for what was missed.
			first.waitMsg("the first assistant message", turnTimeout, 0, func(m sseMsg) bool {
				var e core.Event
				return m.Topic == core.TopicSessionEvent && json.Unmarshal(m.Data, &e) == nil &&
					e.SessionID == se.ID && e.Kind == core.EventAssistant && eventText(e) == "one"
			})
			first.Close()
			before := first.sessionEvents(se.ID)
			if c.session(se.ID).State != core.SessionRunning {
				t.Fatalf("the session is %s in the middle of its turn, want running", c.session(se.ID).State)
			}
			second := c.openFeed("session.event,session.state")
			gap := c.events(se.ID, lastSeq(before))

			all := c.waitSettled(se.ID, 0, turnTimeout)
			// The stream must have delivered the final state as well.
			second.waitMsg("the idle state on the stream", turnTimeout, 0, func(m sseMsg) bool {
				var x core.Session
				return m.Topic == core.TopicSessionState && json.Unmarshal(m.Data, &x) == nil && x.ID == se.ID && x.State == core.SessionIdle
			})
			after := second.sessionEvents(se.ID)
			// GET is the reference: whatever happened after waitSettled read
			// it would show as a difference below.
			all = c.events(se.ID, 0)

			// Within one connection: strictly consecutive, nothing twice.
			for name, part := range map[string][]core.Event{"first connection": before, "second connection": after, "GET after=": gap, "GET all": all} {
				for i := 1; i < len(part); i++ {
					if part[i].Seq != part[i-1].Seq+1 {
						t.Errorf("%s: event seq %d follows %d (gap or duplicate):%s", name, part[i].Seq, part[i-1].Seq, describeEvents(part))
						break
					}
				}
			}
			if len(before) == 0 || before[0].Seq != 1 {
				t.Errorf("the first connection did not start with event 1:%s", describeEvents(before))
			}
			// Across the reconnect: stream + catch-up + stream cover every
			// event exactly, and each is byte for byte what GET returns.
			merged := map[int64]core.Event{}
			for _, part := range [][]core.Event{before, gap, after} {
				for _, e := range part {
					if old, ok := merged[e.Seq]; ok && !sameEvent(old, e) {
						t.Errorf("event %d differs between two deliveries:\n  %s\n  %s", e.Seq, mustJSON(old), mustJSON(e))
					}
					merged[e.Seq] = e
				}
			}
			if len(merged) != len(all) {
				t.Errorf("stream and catch-up delivered %d distinct events, GET returns %d", len(merged), len(all))
			}
			for _, e := range all {
				got, ok := merged[e.Seq]
				if !ok {
					t.Errorf("event %d (%s) never arrived over the stream or the catch-up: %s", e.Seq, e.Kind, clip(string(e.Data), 200))
					continue
				}
				if !sameEvent(got, e) {
					t.Errorf("event %d differs between the stream and GET:\n  stream %s\n  GET    %s", e.Seq, mustJSON(got), mustJSON(e))
				}
			}
			if len(after) > 0 && len(gap) > 0 && after[0].Seq > lastSeq(gap)+1 {
				t.Errorf("events %d..%d were lost between the catch-up and the second connection", lastSeq(gap)+1, after[0].Seq-1)
			}

			// What the turn did.
			out, ok := shOutput(all)
			if !ok {
				t.Fatalf("no shell output in the turn:%s", describeEvents(all))
			}
			if field(out, "commits") != "2" || field(out, "clean") != "0" || field(out, "status_rc") != "0" {
				t.Errorf("the agent's script: %s", out)
			}
			if !strings.Contains(out, se.ID) || !strings.Contains(out, "Turn") {
				t.Errorf("`galactus status` inside the session does not name the session and project: %s", out)
			}
			var texts []string
			for _, e := range all {
				if e.Kind == core.EventAssistant {
					texts = append(texts, eventText(e))
				}
			}
			if len(texts) < 4 || texts[0] != "one" || texts[len(texts)-1] == "" {
				t.Errorf("assistant messages: %q", texts)
			}

			// running -> idle, and nothing else, on the state topic.
			var states []core.SessionState
			for _, f := range []*Feed{first, second} {
				msgs, _ := f.snapshot()
				for _, m := range msgs {
					var x core.Session
					if m.Topic == core.TopicSessionState && json.Unmarshal(m.Data, &x) == nil && x.ID == se.ID {
						if len(states) == 0 || states[len(states)-1] != x.State {
							states = append(states, x.State)
						}
					}
				}
			}
			if fmt.Sprint(states) != "[running idle]" && fmt.Sprint(states) != "[idle running idle]" {
				t.Errorf("session states on the stream: %v, want running then idle", states)
			}
			if got := c.session(se.ID); got.State != core.SessionIdle || got.AgentRef == "" {
				t.Errorf("session after the turn: state %s agent_ref %q", got.State, got.AgentRef)
			}

			// A second message continues the same conversation.
			evs := c.send(se.ID, "say:again")
			if n := countKind(evs, core.EventAssistant); n != 1 {
				t.Errorf("second turn: %d assistant messages:%s", n, describeEvents(evs))
			}
		})
	}
}

func sameEvent(a, b core.Event) bool {
	return a.SessionID == b.SessionID && a.Seq == b.Seq && a.Kind == b.Kind && a.Time.Equal(b.Time) && jsonEqual(a.Data, b.Data)
}

func jsonEqual(a, b json.RawMessage) bool {
	var x, y bytes.Buffer
	if json.Compact(&x, a) != nil || json.Compact(&y, b) != nil {
		return bytes.Equal(a, b)
	}
	return bytes.Equal(x.Bytes(), y.Bytes())
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func countKind(evs []core.Event, k core.EventKind) int {
	n := 0
	for _, e := range evs {
		if e.Kind == k {
			n++
		}
	}
	return n
}

// autoTurns returns the user events Galactus sent by itself.
func autoTurns(evs []core.Event) []core.Event {
	var out []core.Event
	for _, e := range evs {
		var d struct {
			Auto bool `json:"auto"`
		}
		if e.Kind == core.EventUser && json.Unmarshal(e.Data, &d) == nil && d.Auto {
			out = append(out, e)
		}
	}
	return out
}

// Scenario 9: the end-of-turn memory check (R3.3).
func TestMemoryEnforcement(t *testing.T) {
	for _, kind := range []core.AgentKind{core.AgentClaude, core.AgentCodex} {
		t.Run(string(kind), func(t *testing.T) {
			s := newStack(t, Opts{Sandbox: haveBwrap})
			c := s.login()
			acct := c.addAccount(kind, "one")
			p := c.createProject(core.CreateProject{Name: "Memory", DefaultAgent: kind})

			// A turn that changes nothing: no reminder.
			se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:nothing_to_do"})
			evs := c.waitSettled(se.ID, 0, turnTimeout)
			if a := autoTurns(evs); len(a) != 0 {
				t.Errorf("a turn that changed no file got %d automatic follow-up(s):%s", len(a), describeEvents(evs))
			}

			// A turn that changes a file and not the memory: exactly one
			// reminder, which the agent obeys.
			evs = c.send(se.ID, "write:src/a.txt")
			auto := autoTurns(evs)
			if len(auto) != 1 || !strings.Contains(eventText(auto[0]), "docs/STATUS.md") {
				t.Fatalf("a turn that changed files without touching the memory got %d automatic follow-up(s), want exactly 1:%s", len(auto), describeEvents(evs))
			}
			status := c.agentSh(se.ID, "cat docs/STATUS.md")
			if !strings.Contains(status, "updated by the fake "+string(kind)) {
				t.Errorf("docs/STATUS.md after the reminder: %s", status)
			}

			// A turn that updates the memory along with its change and says how it
			// understood the message: none.
			evs = c.send(se.ID, shPrompt("galactus brief --small 'a file'")+" write:src/b.txt write:docs/STATUS.md")
			if a := autoTurns(evs); len(a) != 0 {
				t.Errorf("a turn that updated docs/STATUS.md itself got %d follow-up(s):%s", len(a), describeEvents(evs))
			}

			// An agent that ignores the reminder is reminded once, not in a
			// loop.
			// The fake looks for its switches in its configuration home, which
			// is the session's private copy of the account's.
			for _, dir := range []string{acct.ConfigDir, s.sessionConfigDir(se.ID)} {
				if err := os.WriteFile(filepath.Join(dir, "fake-ignore-memory"), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			before := c.agentSh(se.ID, "cat docs/STATUS.md")
			evs = c.send(se.ID, "write:src/c.txt")
			if a := autoTurns(evs); len(a) != 1 {
				t.Errorf("an agent that ignores the reminder got %d follow-up(s), want exactly 1:%s", len(a), describeEvents(evs))
			}
			if after := c.agentSh(se.ID, "cat docs/STATUS.md"); after != before {
				t.Errorf("the fake agent was meant to ignore the reminder but changed docs/STATUS.md; the loop check proved nothing")
			}
			if st := c.session(se.ID).State; st != core.SessionIdle {
				t.Errorf("session is %s after the ignored reminder, want idle", st)
			}
		})
	}
}

// Scenario 11: an account runs into its usage limit.
func TestUsageLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the limit watcher, which polls every 20 s")
	}
	s := newStack(t, Opts{})
	c := s.login()
	acct := c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Limit"})

	const lift = 4 * time.Second
	began := time.Now()
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: fmt.Sprintf("say:starting limit:%d", int(lift.Seconds()))})
	limited := c.waitState(se.ID, turnTimeout, core.SessionLimited)
	if limited.LimitedUntil.IsZero() {
		t.Fatalf("a limited session has no limited_until: %s", mustJSON(limited))
	}
	if d := limited.LimitedUntil.Sub(began); d < lift-2*time.Second || d > lift+5*time.Second {
		t.Errorf("limited_until is %v after the turn began, the CLI said %v", d.Round(time.Millisecond), lift)
	}
	evs := c.events(se.ID, 0)
	var until string
	for _, e := range evs {
		if d, ok := eventState(e); ok && d.State == core.SessionLimited {
			until = d.Until
		}
	}
	if _, err := time.Parse(time.RFC3339, until); err != nil {
		t.Errorf("the limited state event carries until=%q, want RFC 3339:%s", until, describeEvents(lastN(evs, 6)))
	}

	// The account shows the limit.
	var accounts []core.Account
	c.call("GET", "/accounts", nil, &accounts)
	if len(accounts) != 1 || accounts[0].ID != acct.ID || !accounts[0].Usage.LimitedUntil.Equal(limited.LimitedUntil) {
		t.Errorf("account usage does not show the limit of the session (%s): %s", limited.LimitedUntil.Format(time.RFC3339), mustJSON(accounts))
	}
	// And no new session is placed on it meanwhile.
	if code, body := c.try("POST", "/sessions", core.StartSession{ProjectID: p.ID, Prompt: "say:hi"}, nil); code != 503 {
		t.Errorf("starting a session while the only account is limited: status %d: %s", code, body)
	} else {
		var e struct {
			Until *time.Time `json:"until"`
		}
		if json.Unmarshal([]byte(body), &e) != nil || e.Until == nil || !e.Until.Equal(limited.LimitedUntil) {
			t.Errorf("the 503 for a limited account does not say until when (%s): %s", limited.LimitedUntil.Format(time.RFC3339), body)
		}
	}

	// After the time has passed the session continues by itself.
	after := lastSeq(evs)
	var resumed []core.Event
	c.await("the session to resume by itself after the limit", lift+45*time.Second, func() (bool, string) {
		resumed = c.events(se.ID, after)
		last := core.SessionState("")
		for _, e := range resumed {
			if d, ok := eventState(e); ok {
				last = d.State
			}
		}
		return countKind(resumed, core.EventAssistant) > 0 && last == core.SessionIdle, "events since the limit:" + describeEvents(resumed)
	})
	if a := autoTurns(resumed); len(a) != 1 {
		t.Errorf("the resume sent %d automatic messages, want 1:%s", len(a), describeEvents(resumed))
	}
	if waited := time.Since(limited.LimitedUntil); waited > 30*time.Second {
		t.Errorf("the session resumed %v after the limit lifted", waited.Round(time.Second))
	}
	if got := c.session(se.ID); got.State != core.SessionIdle || !got.LimitedUntil.IsZero() {
		t.Errorf("session after resuming: state %s limited_until %s", got.State, got.LimitedUntil)
	}
	t.Logf("resumed %.1fs after the limit lifted", time.Since(limited.LimitedUntil).Seconds())
}
