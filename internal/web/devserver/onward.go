package main

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// The demo's stand-in for internal/onward: one project that goes on by itself,
// one that is finished, and the switch and buttons with their results at once.

func (s *server) seedOnward() {
	ago := func(d time.Duration) time.Time { return time.Now().Add(-d) }
	const h = time.Hour
	planned := &core.Idea{ID: "idea-own-search", ProjectID: "orbit-notes", Source: core.IdeaSourceOwn, CreatedAt: ago(20 * time.Minute),
		Text:   "Search while typing\n\nResults appear after the second letter, from an index in SQLite. Works when a word is found in 10,000 notes in under 50 ms.",
		Reason: "Search takes 1.8 s with 10,000 notes, and it is what I did most when I used the app."}
	s.ideas[planned.ID] = planned
	s.onward["orbit-notes"] = &core.Onward{
		Enabled: true, State: core.OnwardBuilding, Preset: core.OwnBuild,
		Wish: "a place for my notes where I find things again, also on the phone",
		Needs: []core.OwnNeed{
			{ID: "n1", Text: "You write a note and it is there tomorrow", Has: true, Seen: "Wrote 40 notes, restarted the app, all there.", Round: 2},
			{ID: "n2", Text: "You find any note by a word in it within a second", Seen: "1.8 s with 10,000 notes.", Round: 2},
			{ID: "n3", Text: "Writing works on a phone with one hand", Assumed: true, Has: true, Seen: "At 390 px every button is reachable, text is 16 px.", Round: 2},
			{ID: "n4", Text: "A deleted note can be brought back for 30 days", Assumed: true, Seen: "Deleting is final.", Round: 2},
			{ID: "n5", Text: "Notes can be shared by a link", Assumed: true, Dropped: "user"},
		},
		Direction: core.OnwardDirection{At: ago(3 * h), Text: "**What you want**\n\nA notes app you control yourself, quick to open and quick to write in.\n\n**What it should become**\n\nThe place where you find any note within seconds, on the phone too.\n\n**Out of scope**\n\nTeams, billing, anything that needs an account with somebody else."},
		Ideas: []core.OwnIdeaView{
			{ID: planned.ID, Round: 2, Title: planned.Title(), Text: planned.Text, Reason: planned.Reason, At: planned.CreatedAt, State: core.OwnPlanned, Needs: []string{"n2"}},
			{ID: "own-tests", Round: 1, Title: "Tests in 20 seconds instead of 6 minutes", Text: "Tests in 20 seconds instead of 6 minutes\n\nOne database per package instead of one per test.", Reason: "Every session waited 6 minutes for the tests, 41 times last week.", At: ago(26 * h), State: core.OwnDone, SessionID: "closed"},
			{ID: "own-themes", Round: 1, Title: "Twelve colour themes", Text: "Twelve colour themes", Reason: "Dark is the only choice at the moment.", At: ago(26 * h), State: core.OwnRefused, Why: "dark is enough", RefusedAt: ago(20 * h)},
		},
		Rounds: []core.RoundView{
			{N: 2, Began: ago(h), Ended: ago(20 * time.Minute), Found: "I wrote and searched 40 notes in the running app. Writing is instant now that the tests no longer hold work up; search is the main bottleneck: 1.8 s with 10,000 notes."},
			{N: 1, Began: ago(27 * h), Ended: ago(26 * h), Found: "The app does what you asked for. What slows its development down is the test suite: 6 minutes, 41 times in a week."},
		},
	}
	s.onward["homelab-infra"] = &core.Onward{
		Enabled: true, State: core.OnwardFinished, At: ago(9 * h), Ideas: []core.OwnIdeaView{}, Needs: []core.OwnNeed{}, Preset: core.OwnPolish,
		Reason:    "It sets up your servers and does nothing else. More modules would only have to be maintained; nothing you asked for is missing.",
		Direction: core.OnwardDirection{At: ago(9 * h), ByUser: true, Text: "Only what my own servers need. No general framework."},
		Rounds:    []core.RoundView{{N: 1, Began: ago(10 * h), Ended: ago(9 * h), Found: "I built the configuration of every server and compared it with what runs.", Finished: "It sets up your servers and does nothing else."}},
	}
}

func (s *server) onwardRoutes(api func(string, func(*http.Request) (any, error))) {
	view := func(id string) any {
		o := s.onward[id]
		if o == nil {
			o = &core.Onward{State: core.OnwardOff, Needs: []core.OwnNeed{}, Ideas: []core.OwnIdeaView{}, Rounds: []core.RoundView{}}
			s.onward[id] = o
		}
		return struct {
			*core.Onward
			AutoStart bool `json:"auto_start"`
		}{o, s.autoIdeas.Enabled}
	}
	const base = "/projects/{id}/onward"
	api("GET "+base, func(r *http.Request) (any, error) { return view(r.PathValue("id")), nil })
	change := func(route string, in func() any, do func(r *http.Request, o *core.Onward, in any) error) {
		api(route, func(r *http.Request) (any, error) {
			id := r.PathValue("id")
			view(id)
			var body any
			if in != nil {
				body = in()
				if err := decode(r, body); err != nil {
					return nil, err
				}
			}
			if err := do(r, s.onward[id], body); err != nil {
				return nil, err
			}
			return view(id), nil
		})
	}
	type text struct {
		Text string `json:"text"`
	}
	type why struct {
		Why string `json:"why"`
	}
	change("PUT "+base, func() any { return &core.OnwardSet{} }, func(r *http.Request, o *core.Onward, in any) error {
		c := in.(*core.OnwardSet)
		if c.Wish != nil {
			o.Wish = *c.Wish
		}
		if c.Preset != nil {
			o.Preset = *c.Preset
		}
		if c.Enabled != nil {
			o.Enabled, o.State = *c.Enabled, core.OnwardOff
		}
		if o.Enabled && o.State != core.OnwardBuilding {
			o.State = core.OnwardDue
		}
		return nil
	})
	need := func(r *http.Request, o *core.Onward, in any) error {
		c := in.(*core.NeedEdit)
		k := slices.IndexFunc(o.Needs, func(n core.OwnNeed) bool { return n.ID == r.PathValue("need") })
		if k < 0 {
			k = len(o.Needs)
			o.Needs = append(o.Needs, core.OwnNeed{ID: fmt.Sprintf("n%d", k+1), ByUser: true})
		}
		n := &o.Needs[k]
		if c.Text != nil {
			n.Text, n.ByUser, n.Assumed, n.Has, n.Seen = *c.Text, true, false, false, ""
		}
		if c.Dropped != nil {
			if n.Dropped = ""; *c.Dropped {
				n.Dropped = "user"
			}
		}
		return nil
	}
	change("POST "+base+"/needs", func() any { return &core.NeedEdit{} }, need)
	change("PUT "+base+"/needs/{need}", func() any { return &core.NeedEdit{} }, need)
	change("PUT "+base+"/direction", func() any { return &text{} }, func(r *http.Request, o *core.Onward, in any) error {
		o.Direction = core.OnwardDirection{Text: in.(*text).Text, At: time.Now(), ByUser: true}
		return nil
	})
	change("POST "+base+"/look", nil, func(r *http.Request, o *core.Onward, _ any) error { o.State = core.OnwardDue; return nil })
	idea := func(what string, to core.OwnIdeaState) {
		change("POST "+base+"/ideas/{idea}/"+what, func() any { return &why{} }, func(r *http.Request, o *core.Onward, in any) error {
			k := slices.IndexFunc(o.Ideas, func(i core.OwnIdeaView) bool { return i.ID == r.PathValue("idea") })
			if k < 0 {
				return fmt.Errorf("%w: idea", core.ErrNotFound)
			}
			if to == "" && o.Ideas[k].State == core.OwnUndoFailed {
				i := &o.Ideas[k]
				i.State, i.UndoSession, i.Why, i.Said = core.OwnDone, "", "", ""
				return nil
			}
			if to == "" {
				o.Ideas = slices.Delete(o.Ideas, k, k+1)
				return nil
			}
			i := &o.Ideas[k]
			i.State, i.Why, i.RefusedAt = to, in.(*why).Why, time.Now()
			if to == core.OwnRefused {
				delete(s.ideas, i.ID)
				return nil
			}
			x, err := s.startSession(s.userL(r), core.StartSession{ProjectID: r.PathValue("id"), Title: "Undo: " + i.Title, Prompt: "The user wants one change of Raincall's own undone.\n\n" + i.Text})
			if err != nil {
				return err
			}
			x.Own, i.UndoSession = core.OwnUndo, x.ID
			return nil
		})
	}
	idea("refuse", core.OwnRefused)
	idea("undo", core.OwnUndoing)
	idea("allow", "")
}
