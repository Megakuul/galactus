package session

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// requestsOf is the file a resync session was given.
func (h *harness) requestsOf(s core.Session) string {
	h.t.Helper()
	e := h.waitEvent(s.ID, 0, core.EventUser, resyncOpening)
	path := regexp.MustCompile(`/[^\s"\\]*/uploads/` + resyncFile).FindString(string(e.Data))
	b, err := os.ReadFile(path)
	if err != nil {
		h.t.Fatalf("%v; the message was %s", err, e.Data)
	}
	return string(b)
}

func TestResync(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	closed := h.rested("say:hello build a search box")
	q := h.inbox.ask(closed.ID)
	h.inbox.answer(q, true)
	if err := h.m.Close(ctx, closed.ID); err != nil {
		t.Fatal(err)
	}
	open := h.rested("say:hello # export as CSV\n## not a heading")
	h.m.record(ctx, open.ID, core.EventUser, map[string]any{"text": "a check of Galactus's own", "auto": true})
	auto := h.rested("say:hello teach it to sing" + "\n\n---\nwords of Galactus")
	h.m.record(ctx, auto.ID, core.EventUser, map[string]any{"text": "and louder"})
	h.inbox.mu.Lock()
	h.inbox.ideas = []core.Idea{
		{ID: "i2", ProjectID: "p1", Text: "a light mode", Hold: true},
		{ID: "i3", ProjectID: "p2", Text: "of another project"},
		{ID: "i4", ProjectID: "p1", Text: "say:hello teach it to sing", SessionID: auto.ID, Auto: true},
	}
	h.inbox.mu.Unlock()

	s, started, err := h.m.Resync(ctx, "p1")
	if err != nil || !started {
		t.Fatalf("started %v, %v", started, err)
	}
	got := h.requestsOf(s)
	for _, want := range []string{
		"build a search box", "The user answered:\n> that one", "> say:hello # export as CSV\n> ## not a heading\n",
		"OPEN, idle", "branch " + open.Branch, "nobody has started it\n\n> a dark mode", "kept for later by the user\n\n> a light mode",
		"given to the session " + auto.ID, "(the idea i4 above)", "> and louder",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing", want)
		}
	}
	for _, no := range []string{"of another project", "Galactus's own", "> words of Galactus", "# Left out"} {
		if strings.Contains(got, no) {
			t.Errorf("%q is in it", no)
		}
	}
	if t.Failed() {
		t.Log(got)
	}

	// Its own message is nobody's request, and a new one can start once it
	// has come to its end.
	h.waitState(s.ID, core.SessionIdle)
	next, started, err := h.m.Resync(ctx, "p1")
	if err != nil || !started || next.ID == s.ID {
		t.Fatalf("again: %s, started %v, %v", next.ID, started, err)
	}
	if got := h.requestsOf(next); strings.Contains(got, resyncOpening) {
		t.Errorf("the message of the first resync counts as a request:\n%s", got)
	}
	h.waitState(next.ID, core.SessionIdle)
}

// One that has not ended is not joined by a second, also after a handoff.
func TestResyncOnce(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s, _, err := h.m.Resync(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(s.ID, core.SessionIdle)
	ns, err := h.m.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: "claude-b"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(ns.ID, core.SessionIdle)
	h.send(ns.ID, "say:hello limit:20")
	h.waitState(ns.ID, core.SessionLimited)
	again, started, err := h.m.Resync(ctx, "p1")
	if err != nil || started || again.ID != ns.ID {
		t.Fatalf("got %s, started %v, %v; want %s", again.ID, started, err, ns.ID)
	}
	if err := h.m.Close(ctx, ns.ID); err != nil {
		t.Fatal(err)
	}
	if again, started, err = h.m.Resync(ctx, "p1"); err != nil || !started {
		t.Fatalf("after closing it: %s, started %v, %v", again.ID, started, err)
	}
}

// What others asked for than the owner does not come back as the owner's own
// request, refused or never decided, in a resync or a round (D213).
func TestResyncLeavesOthersOut(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.m.deps.Foreign = func(_ context.Context, _, user string) (bool, error) { return user == "mate" || user == "", nil }
	as := func(user string) context.Context { return core.WithAuthor(core.WithActor(ctx, user), user) }
	begin := func(user, text string) core.Session {
		s, err := h.m.Start(as(user), core.StartSession{ProjectID: "p1", Prompt: text})
		if err != nil {
			t.Fatal(err)
		}
		h.waitEvent(s.ID, 0, core.EventAssistant, "")
		return h.waitState(s.ID, core.SessionIdle)
	}
	theirs := begin("mate", "say:frogs_everywhere")
	now := time.Now()
	// The owner answers in it, and it is the same request still.
	h.inbox.put(core.Question{ID: "q2", ProjectID: "p1", SessionID: theirs.ID, Text: "Frogs on every page?", AskedAt: now, Answered: true, Answer: "Only the header", AnsweredBy: "owner", AnsweredAt: now})
	h.inbox.put(core.Question{ID: "q3", ProjectID: "p1", SessionID: theirs.ID, Text: "Frogs in the docs too?", AskedAt: now})
	h.inbox.put(core.Question{ID: "q4", ProjectID: "p1", SessionID: "deleted", Text: "More frogs?", AskedAt: now})
	mine := begin("owner", "say:a_search_box")
	h.inbox.put(core.Question{ID: "q1", ProjectID: "p1", SessionID: mine.ID, Text: "Which name?", AskedAt: time.Now(), Answered: true, Answer: "Frogs", AnsweredBy: "mate", AnsweredAt: time.Now().Add(time.Second)})
	h.inbox.mu.Lock()
	h.inbox.ideas = []core.Idea{
		{ID: "i1", ProjectID: "p1", Text: "rename it to Frogs", UserID: "mate"},
		{ID: "i2", ProjectID: "p1", Text: "Frogs, but corrected", UserID: "owner", Earlier: []core.Asked{{UserID: "mate"}}},
		{ID: "i3", ProjectID: "p1", Text: "a light mode", UserID: "owner"},
	}
	h.inbox.mu.Unlock()
	s, _, err := h.m.Resync(as("owner"), "p1")
	if err != nil {
		t.Fatal(err)
	}
	got := h.requestsOf(s)
	if strings.Contains(strings.ToLower(got), "frogs") || strings.Contains(got, "Only the header") {
		t.Errorf("somebody else's request is in it:\n%s", got)
	}
	for _, want := range []string{"a_search_box", "a light mode", "Which name?", "# Of other people"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing:\n%s", want, got)
		}
	}
	h.waitState(s.ID, core.SessionIdle)
}

// Nobody is judged by what Galactus wrote or collected, and what the guard
// kept from agents does not reach one this way.
func TestResyncGuard(t *testing.T) {
	h, g, j := guarded(t, func(asked) string { return sayOK })
	bob, eve := core.WithAuthor(core.WithActor(ctx, "bob"), "bob"), core.WithAuthor(core.WithActor(ctx, "eve"), "eve")
	for _, x := range []struct {
		by   string
		text string
	}{{"bob", "say:hello a wish of bob"}, {"eve", "say:hello a wish of eve"}} {
		c := bob
		if x.by == "eve" {
			c = eve
		}
		s, err := h.m.Start(c, core.StartSession{ProjectID: "p1", Prompt: x.text})
		if err != nil {
			t.Fatal(err)
		}
		h.waitEvent(s.ID, 0, core.EventAssistant, "")
		h.waitState(s.ID, core.SessionIdle)
		if x.by == "bob" {
			// Closed before the guard had looked at it.
			if err := h.m.Close(ctx, s.ID); err != nil {
				t.Fatal(err)
			}
			h.store.KVPut(ctx, kvNamespace, "queue/"+s.ID, []byte(`[{"id":"m1","text":"never judged","author":"bob","time":"`+time.Now().Format(time.RFC3339)+`"},{"id":"m2","text":"judged, not delivered","author":"bob","checked":true}]`))
		}
	}
	g.mu.Lock()
	g.blocked["eve"] = true
	g.mu.Unlock()
	before := len(j.all())
	s, _, err := h.m.Resync(bob, "p1")
	if err != nil {
		t.Fatal(err)
	}
	got := h.requestsOf(s)
	h.waitState(s.ID, core.SessionIdle)
	if n := len(j.all()) - before; n != 0 {
		t.Errorf("the guard was asked %d times", n)
	}
	if !strings.Contains(got, "a wish of bob") || !strings.Contains(got, "it never reached the agent):\n> judged, not delivered") || !strings.Contains(got, "2 messages or ideas") {
		t.Errorf("something is missing:\n%s", got)
	}
	if strings.Contains(got, "> say:hello a wish of eve") || strings.Contains(got, "never judged") {
		t.Errorf("something is in it that was kept from agents:\n%s", got)
	}
}
