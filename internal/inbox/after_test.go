package inbox

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestIdeasThatWait(t *testing.T) {
	ctx := context.Background()
	ib, st, _ := newInbox()
	shipped, proposed := map[string]bool{}, map[string]bool{}
	ib.Reached = func(context.Context, string) (map[string]bool, map[string]bool, error) { return shipped, proposed, nil }
	add := func(text, project string, after ...string) core.Idea {
		t.Helper()
		i, err := ib.AddIdea(ctx, core.Idea{Text: text, ProjectID: project, After: after})
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	a := add("a", "p1")
	b := add("b", "p1", a.ID, a.ID)
	c := add("c", "p1", b.ID)
	far := add("far", "p2")
	if !slices.Equal(b.After, []string{a.ID}) {
		t.Errorf("waits for %v", b.After)
	}

	refused := func(why, id string, after ...string) {
		t.Helper()
		if _, err := ib.OrderIdea(ctx, id, after); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v", why, err)
		}
	}
	refused("itself", a.ID, a.ID)
	refused("a circle of two", a.ID, b.ID)
	refused("a circle of three", a.ID, c.ID)
	refused("unknown", a.ID, "nope")
	refused("another project", a.ID, far.ID)
	if _, err := ib.AddIdea(ctx, core.Idea{Text: "x", ProjectID: "p1", After: []string{far.ID}}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("a new idea waits for another project: %v", err)
	}
	if i, _ := ib.GetIdea(ctx, a.ID); len(i.After) != 0 {
		t.Errorf("refused, but stored: %v", i.After)
	}

	waits := func(when string, id string, want ...core.IdeaStage) {
		t.Helper()
		all, err := ib.Ahead(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got []core.IdeaStage
		for _, x := range all[id] {
			got = append(got, x.Stage)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: waits for %v, want %v", when, got, want)
		}
	}
	waits("at first", b.ID, core.IdeaNotStarted)
	if err := ib.AssignIdea(ctx, a.ID, "s1"); err != nil {
		t.Fatal(err)
	}
	st.sessions = []core.Session{{ID: "s1", State: core.SessionRunning}}
	waits("at work", b.ID, core.IdeaWorking)
	shipped["s1"] = true
	waits("shipped a part and goes on", b.ID, core.IdeaWorking)
	st.sessions[0].State = core.SessionIdle
	waits("shipped and at rest", b.ID)
	waits("the next one", c.ID, core.IdeaNotStarted)
	st.sessions[0].QueuedMessages = 1
	waits("with a message to come", b.ID, core.IdeaWorking)
	// A handoff goes on with the work.
	st.sessions = []core.Session{{ID: "s1", State: core.SessionClosed}, {ID: "s2", HandoffFrom: "s1", State: core.SessionRunning}}
	waits("handed on", b.ID, core.IdeaWorking)
	st.sessions[1].State = core.SessionClosed
	waits("shipped and closed", b.ID)
	clear(shipped)
	waits("stopped", b.ID, core.IdeaStopped)

	// A pull request counts once GitHub says that it was merged.
	proposed["s2"] = true
	waits("proposed", b.ID, core.IdeaPullRequest)
	merged := false
	ib.Merged = func(_ context.Context, project string, ids []string) (bool, error) {
		if project != "p1" || !slices.Equal(ids, []string{"s1", "s2"}) {
			t.Errorf("asked about %s %v", project, ids)
		}
		return merged, nil
	}
	if err := ib.NoteMerged(ctx); err != nil {
		t.Fatal(err)
	}
	waits("not merged", b.ID, core.IdeaPullRequest)
	merged = true
	if err := ib.NoteMerged(ctx); err != nil {
		t.Fatal(err)
	}
	waits("merged", b.ID)
	if i, _ := ib.GetIdea(ctx, a.ID); i.Done != core.IdeaDoneMerged {
		t.Errorf("done %q", i.Done)
	}

	// Nobody waits for ever for an idea that was removed.
	if err := ib.RemoveIdea(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if i, _ := ib.GetIdea(ctx, c.ID); len(i.After) != 0 {
		t.Errorf("waits for a removed idea: %v", i.After)
	}
}

// Only the result of a new order counts, and half of one is none.
func TestArrangeIdeas(t *testing.T) {
	ctx := context.Background()
	// Before: c waits for b, b for a; y for x.
	before := map[string][]string{"a": nil, "b": {"a"}, "c": {"b"}, "x": nil, "y": {"x"}, "run": nil}
	for name, tc := range map[string]struct {
		order   map[string][]string
		want    map[string][]string // what differs from before
		refused []string
		remove  []string
	}{
		"swapped":                     {map[string][]string{"a": {"b"}, "b": nil}, map[string][]string{"a": {"b"}, "b": nil}, nil, nil},
		"reversed":                    {map[string][]string{"a": {"b"}, "b": {"c"}, "c": nil}, map[string][]string{"a": {"b"}, "b": {"c"}, "c": nil}, nil, nil},
		"a circle, and one let go":    {map[string][]string{"a": {"c"}, "b": {"a"}, "c": {"b"}, "y": nil}, map[string][]string{"y": nil}, []string{"a"}, nil},
		"a circle over one not named": {map[string][]string{"a": {"c"}, "c": {"b", "x"}}, nil, []string{"a", "c"}, nil},
		"half is wrong":               {map[string][]string{"a": {"b", "nope"}, "b": nil}, nil, []string{"a", "b"}, nil},
		"half was started":            {map[string][]string{"run": {"b"}, "b": nil, "y": {"a"}}, map[string][]string{"y": {"a"}}, []string{"b", "run"}, nil},
		"as it is":                    {map[string][]string{"b": {"a"}, "run": nil}, nil, nil, nil},
		"one between is removed":      {map[string][]string{"a": {"c"}}, map[string][]string{"a": {"c"}, "c": nil}, nil, []string{"b"}},
		"removed with a wrong order":  {map[string][]string{"a": {"nope"}}, nil, []string{"a", "b"}, []string{"b"}},
		"one that was started stays":  {map[string][]string{"x": {"a"}}, map[string][]string{"x": {"a"}}, []string{"run"}, []string{"run"}},
	} {
		t.Run(name, func(t *testing.T) {
			ib, st, _ := newInbox()
			for id, after := range before {
				i := core.Idea{ID: id, ProjectID: "p1", Text: id, After: after}
				if id == "run" {
					i.SessionID = "s"
				}
				if err := st.PutIdea(ctx, i); err != nil {
					t.Fatal(err)
				}
			}
			refused := ib.ArrangeIdeas(ctx, tc.order, tc.remove)
			if got := slices.Sorted(maps.Keys(refused)); !slices.Equal(got, tc.refused) {
				t.Errorf("refused %v", refused)
			}
			for id, want := range before {
				if w, ok := tc.want[id]; ok {
					want = w
				}
				i, err := ib.GetIdea(ctx, id)
				if removed := slices.Contains(tc.remove, id) && !slices.Contains(tc.refused, id); removed != errors.Is(err, core.ErrNotFound) {
					t.Errorf("%s: removed %v, %v", id, removed, err)
				} else if !removed && !slices.Equal(i.After, want) {
					t.Errorf("%s waits for %v, want %v", id, i.After, want)
				}
			}
		})
	}
}

func TestAheadReason(t *testing.T) {
	got := core.AheadReason("p1", []core.IdeaAhead{
		{Idea: core.Idea{ProjectID: "p1", Text: "one\nmore"}, Stage: core.IdeaStopped},
		{Idea: core.Idea{ProjectID: "p2", Text: "secret"}, Stage: core.IdeaNotStarted},
	})
	if !strings.HasPrefix(got, "“one” comes first and stopped") || strings.Contains(got, "secret") || !strings.Contains(got, "another project") {
		t.Error(got)
	}
}
