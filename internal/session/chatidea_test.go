package session

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// Told to, the chat adds ideas for its user, with every CLI, in the sandbox
// too, and the answer does not show how.
func TestProjectChatIdeas(t *testing.T) {
	for name, sb := range map[string]config.Sandbox{"open": {Disabled: true}, "sandboxed": {}} {
		for _, kind := range []core.AgentKind{core.AgentClaude, core.AgentCodex, core.AgentAntigravity} {
			t.Run(name+"/"+string(kind), func(t *testing.T) {
				h := newHarness(t, sb)
				h.projects.agent = kind
				bob := core.WithActor(ctx, "bob")
				// The second question continues the conversation.
				for i, want := range []string{"export the notes", "import them again"} {
					evs, err := h.ask(bob, "idea:"+strings.ReplaceAll(want, " ", "_"))
					if err != nil {
						t.Fatal(err)
					}
					m := last(h.chat(bob))
					if m.Agent != kind || m.Error != "" || m.Text != "On the list." || len(m.Ideas) != 1 || m.Ideas[0].Text != want {
						t.Fatalf("answer %+v", m)
					}
					if n := len(evs); n < 2 || evs[n-2].Idea == nil || *evs[n-2].Idea != m.Ideas[0] || !evs[n-1].Done {
						t.Errorf("events %+v", evs)
					}
					for _, e := range evs {
						if strings.Contains(e.Delta+e.Text, "idea") || strings.Contains(e.Delta+e.Text, want) {
							t.Errorf("the markup was shown: %+v", e)
						}
					}
					if len(h.inbox.added) != i+1 {
						t.Fatalf("added %+v", h.inbox.added)
					}
					if got := h.inbox.added[i]; got.Text != want || got.ProjectID != "p1" || got.UserID != "bob" || got.Source != "chat" || got.ID != m.Ideas[0].ID {
						t.Errorf("added %+v", got)
					}
				}
			})
		}
	}
}

func TestProjectChatIdeaFails(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.inbox.addErr = errors.New("disk full")
	if _, err := h.ask(ctx, "idea:x"); err != nil {
		t.Fatal(err)
	}
	if m := last(h.chat(ctx)); len(m.Ideas) != 0 || !strings.Contains(m.Error, "disk full") {
		t.Errorf("answer %+v", m)
	}
	h.inbox.addErr = nil
	// What broke off after a complete idea still has it.
	if _, err := h.ask(ctx, "idea:y fail"); err != nil {
		t.Fatal(err)
	}
	if m := last(h.chat(ctx)); len(m.Ideas) != 1 || m.Error == "" {
		t.Errorf("answer %+v", m)
	}
}

// An idea with a key the agent made up is not lost: it is asked once more, out
// of sight.
func TestProjectChatIdeaWithAWrongKey(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	if _, err := h.ask(ctx, "idea:wrongkey_x"); err != nil {
		t.Fatal(err)
	}
	m := last(h.chat(ctx))
	if m.Error != "" || len(m.Ideas) != 1 || m.Ideas[0].Text != "repaired" || strings.Contains(m.Text, "repaired") || len(h.inbox.added) != 1 {
		t.Errorf("answer %+v, added %+v", m, h.inbox.added)
	}
}

func TestIdeaFilter(t *testing.T) {
	open := `<idea key="k1"`
	for name, c := range map[string]struct {
		in, text string
		ideas    []core.Idea
	}{
		"none":        {in: "a < b\n<b>\nend", text: "a < b\n<b>\nend"},
		"between":     {in: "Yes.\n\n" + open + ">\none\n\n```\ntwo\n```\n</idea>\nFinished.", text: "Yes.\n\nFinished.", ideas: []core.Idea{{Text: "one\n\n```\ntwo\n```"}}},
		"alone":       {in: open + ">\none\n</idea>", ideas: []core.Idea{{Text: "one"}}},
		"on one line": {in: "Yes.\n" + open + ` priority="high">one</idea>`, text: "Yes.", ideas: []core.Idea{{Text: "one", Priority: core.PriorityHigh}}},
		"files":       {in: open + ` file="golem.glb" priority="high" file="b c.png">` + "\none\n</idea>", ideas: []core.Idea{{Text: "one", Priority: core.PriorityHigh, Files: []core.Attachment{{Name: "golem.glb"}, {Name: "b c.png"}}}}},
		"two":         {in: open + " priority=\"low\">\r\none\r\n</idea>\r\n" + open + " priority=\"normal\">\ntwo\n</idea>\n", ideas: []core.Idea{{Text: "one", Priority: core.PriorityLow}, {Text: "two"}}},
		"empty":       {in: "x\n" + open + ">\n\n</idea>", text: "x\n"},
		"other key":   {in: "<idea key=\"k2\">\none\n</idea>", text: "<idea key=\"k2\">\none\n</idea>"},
		"quoted":      {in: "write `" + open + ">` so", text: "write `" + open + ">` so"},
		"unfinished":  {in: "x\n" + open + ">\none", text: "x\n" + open + ">\none"},
	} {
		t.Run(name, func(t *testing.T) {
			// In pieces of every size, as a CLI streams it, then whole.
			for size := 1; size <= len(c.in); size++ {
				live, text := "", ""
				f := newIdeaFilter("k1", func(e AsideEvent) { live += e.Delta; text += e.Text })
				for i := 0; i < len(c.in); i += size {
					f.event(AsideEvent{Delta: c.in[i:min(i+size, len(c.in))]})
				}
				if (c.ideas != nil || name == "unfinished") && strings.Contains(live, "one") || !strings.HasPrefix(c.text, strings.TrimSpace(live)) {
					t.Fatalf("pieces of %d: shown while written %q", size, live)
				}
				f.event(AsideEvent{Text: c.in})
				if text != c.text {
					t.Fatalf("pieces of %d: text %q, want %q", size, text, c.text)
				}
				if len(f.ideas) != len(c.ideas) {
					t.Fatalf("ideas %+v", f.ideas)
				}
				for i := range c.ideas {
					if !reflect.DeepEqual(f.ideas[i].Idea, c.ideas[i]) {
						t.Errorf("idea %+v, want %+v", f.ideas[i], c.ideas[i])
					}
				}
			}
		})
	}
}

// A model attached in the chat goes with the idea that is to use it, and no
// file of anybody else does.
func TestChatIdeaTakesFiles(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	store := attach.New(t.TempDir())
	h.m.deps.IdeaFiles = store
	if _, err := h.m.keepChatFiles("p1", "bob", []core.InFile{textFile("golem.glb", "a model"), textFile("other.txt", "x")}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.m.keepChatFiles("p1", "eve", []core.InFile{textFile("secret.txt", "x")}); err != nil {
		t.Fatal(err)
	}
	ask := func(names ...string) (core.Idea, string) {
		t.Helper()
		i := core.Idea{ID: core.NewID(), ProjectID: "p1", Text: "build it in"}
		for _, n := range names {
			i.Files = append(i.Files, core.Attachment{Name: n})
		}
		added, problem := h.m.fileIdeas(ctx, "p1", "bob", []ideaOrder{{Idea: i}})
		if len(added) != 1 {
			t.Fatalf("not added: %s", problem)
		}
		return h.inbox.added[len(h.inbox.added)-1], problem
	}
	i, problem := ask("golem.glb", "golem.glb")
	if problem != "" || len(i.Files) != 1 || i.Files[0] != (core.Attachment{Name: "golem.glb", Size: 7}) {
		t.Fatalf("idea %+v, problem %q", i, problem)
	}
	if files, missing := store.ForIdea(i); len(files) != 1 || len(missing) != 0 {
		t.Errorf("a session would get %v without %v", files, missing)
	}
	for _, n := range []string{"secret.txt", "../p1-eve-files/secret.txt", "gone.glb"} {
		if i, problem := ask("golem.glb", n); len(i.Files) != 1 || !strings.Contains(problem, n) {
			t.Errorf("%s: idea %+v, problem %q", n, i, problem)
		}
	}
}
