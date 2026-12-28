package session

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/inbox"
)

// ideaDB adds ideas to the store of the tests, for the real inbox.
type ideaDB struct {
	*memStore
	mu    sync.Mutex
	ideas []core.Idea
}

func (d *ideaDB) PutIdea(_ context.Context, i core.Idea) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if k := slices.IndexFunc(d.ideas, func(o core.Idea) bool { return o.ID == i.ID }); k >= 0 {
		d.ideas[k] = i
	} else {
		d.ideas = append(d.ideas, i)
	}
	return nil
}
func (d *ideaDB) GetIdea(_ context.Context, id string) (core.Idea, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, i := range d.ideas {
		if i.ID == id {
			return i, nil
		}
	}
	return core.Idea{}, core.ErrNotFound
}
func (d *ideaDB) DeleteIdea(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ideas = slices.DeleteFunc(d.ideas, func(i core.Idea) bool { return i.ID == id })
	return nil
}
func (d *ideaDB) ListIdeas(_ context.Context, project string, open bool) ([]core.Idea, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(d.ideas), func(i core.Idea) bool {
		return project != "" && i.ProjectID != project || open && i.SessionID != ""
	}), nil
}
func (d *ideaDB) ListQuestions(context.Context, string, bool) ([]core.Question, error) {
	return nil, nil
}
func (d *ideaDB) GetProject(_ context.Context, id string) (core.Project, error) {
	return core.Project{ID: id}, nil
}

func orderHarness(t *testing.T, ideas ...core.Idea) (*harness, *ideaDB) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	db := &ideaDB{memStore: h.store, ideas: ideas}
	h.m.deps.Inbox = inbox.New(db, h.bus)
	h.m.deps.IdeaFiles = attach.New(t.TempDir())
	return h, db
}

// orders reads an answer as the chat does and does what it says.
func (h *harness) orders(ctx context.Context, answer string) ([]core.ChatIdea, string) {
	h.t.Helper()
	f := newIdeaFilter("k1", func(AsideEvent) {})
	f.event(AsideEvent{Text: strings.ReplaceAll(answer, "<idea", `<idea key="k1"`)})
	c := &chatRun{m: h.m, project: core.Project{ID: "p1"}, ideas: f.ideas}
	list, left := c.planIdeas(ctx)
	did, problem := h.m.fileIdeas(ctx, "p1", "bob", list)
	return did, strings.TrimSpace(left + "\n" + problem)
}

func TestChatChangesIdeas(t *testing.T) {
	bob := core.WithActor(ctx, "bob")
	h, db := orderHarness(t,
		core.Idea{ID: "old", ProjectID: "p1", Text: "export the notes", UserID: "eve"},
		core.Idea{ID: "imp", ProjectID: "p1", Text: "import the notes"},
		core.Idea{ID: "far", ProjectID: "p2", Text: "not here"})
	if _, err := h.m.keepChatFiles("p1", "bob", []core.InFile{textFile("sketch.png", "x")}); err != nil {
		t.Fatal(err)
	}
	get := func(id string) core.Idea { i, _ := db.GetIdea(ctx, id); return i }

	did, problem := h.orders(bob, `<idea id="old" priority="high" after="imp" file="sketch.png" hold="yes">`+"\n</idea>")
	i := get("old")
	if problem != "" || len(did) != 1 || !did[0].Change || did[0].Text != "export the notes" ||
		did[0].Note != "with sketch.png, high priority, waits for “import the notes”, kept for later" {
		t.Fatalf("%+v %q", did, problem)
	}
	if i.Text != "export the notes" || i.Priority != core.PriorityHigh || !slices.Equal(i.After, []string{"imp"}) || !i.Hold || len(i.Files) != 1 || i.UserID != "bob" {
		t.Errorf("idea %+v", i)
	}

	// What fails is said, and the rest is done.
	did, problem = h.orders(bob, `<idea id="imp" after="old" priority="low">`+"\nimport them as Markdown\n</idea>")
	if i := get("imp"); len(did) != 1 || !strings.Contains(problem, "neither would ever start") || len(i.After) != 0 || i.Priority != core.PriorityLow || i.Text != "import them as Markdown" {
		t.Errorf("%+v %q %+v", did, problem, i)
	}
	did, problem = h.orders(bob, "<idea id=\"far\" priority=\"low\">\n</idea>\n<idea id=\"nope\" remove=\"yes\">\n</idea>\n<idea id=\"imp\" colour=\"red\">\n</idea>")
	if len(did) != 0 || strings.Count(problem, "no idea with the ID") != 2 || !strings.Contains(problem, `colour="red"`) || get("far").Priority != "" {
		t.Errorf("%+v %q", did, problem)
	}

	did, problem = h.orders(bob, `<idea id="old" after="" without="sketch.png" priority="normal" hold="no" project="two">`+"\n</idea>")
	if i := get("old"); problem != "" || len(did) != 1 || len(i.After) != 0 || len(i.Files) != 0 || i.Priority != "" || i.Hold || i.ProjectID != "p2" {
		t.Errorf("%+v %q %+v", did, problem, i)
	}
	did, problem = h.orders(bob, `<idea id="imp" remove="yes">`+"\n</idea>")
	if len(did) != 1 || did[0].Note != "removed" || did[0].Text == "" || problem != "" || get("imp").ID != "" {
		t.Errorf("%+v %q", did, problem)
	}
}

func TestChatIdeasThatDepend(t *testing.T) {
	h, db := orderHarness(t)
	// The later one is named first.
	did, problem := h.orders(ctx, "<idea after=\"login\">\nprofile page\n</idea>\n<idea ref=\"login\">\nlogin page\n</idea>")
	if problem != "" || len(did) != 2 || did[0].Text != "login page" || did[1].Note != "waits for “login page”" {
		t.Fatalf("%+v %q", did, problem)
	}
	if i, _ := db.GetIdea(ctx, did[1].ID); !slices.Equal(i.After, []string{did[0].ID}) {
		t.Errorf("%+v", i)
	}
	// Nothing told is lost to a circle or a wrong name.
	did, problem = h.orders(ctx, "<idea ref=\"a\" after=\"b\">\none\n</idea>\n<idea ref=\"b\" after=\"a\">\ntwo\n</idea>")
	if len(did) != 2 || !strings.Contains(problem, "wait for each other") {
		t.Errorf("%+v %q", did, problem)
	}
	did, problem = h.orders(ctx, "<idea after=\"gone\">\nthree\n</idea>")
	if len(did) != 1 || did[0].Note != "kept for later" || !strings.Contains(problem, "does not exist") {
		t.Errorf("%+v %q", did, problem)
	}
}

func TestChatStartsIdeas(t *testing.T) {
	h, db := orderHarness(t, core.Idea{ID: "a", ProjectID: "p1", Text: "say:one"}, core.Idea{ID: "b", ProjectID: "p1", Text: "say:two", After: []string{"a"}})
	did, problem := h.orders(ctx, "<idea id=\"b\" start=\"yes\">\n</idea>")
	if i, _ := db.GetIdea(ctx, "b"); len(did) != 0 || !strings.Contains(problem, "comes first") || i.SessionID != "" {
		t.Fatalf("%+v %q", did, problem)
	}
	did, problem = h.orders(ctx, "<idea id=\"b\" start=\"anyway\">\n</idea>\n<idea start=\"yes\">\nsay:new\n</idea>")
	if len(did) != 2 || problem != "" {
		t.Fatalf("%+v %q", did, problem)
	}
	for _, d := range did {
		i, _ := db.GetIdea(ctx, d.ID)
		if s, err := h.store.GetSession(ctx, i.SessionID); err != nil || s.ProjectID != "p1" || !strings.Contains(d.Note, "session started") {
			t.Errorf("%+v %+v %v", d, s, err)
		}
	}
	// What a session was given stays as it is; that it is done can be said.
	did, problem = h.orders(ctx, "<idea id=\"b\" done=\"yes\">\nother words\n</idea>")
	if i, _ := db.GetIdea(ctx, "b"); len(did) != 1 || did[0].Note != "marked as done" || !strings.Contains(problem, "Write to the session") || i.Done != core.IdeaDoneUser || i.Text != "say:two" {
		t.Errorf("%+v %q %+v", did, problem, i)
	}
}

// An answer says what order it wants, whichever idea it names first.
func TestChatReorders(t *testing.T) {
	h, db := orderHarness(t, core.Idea{ID: "a", ProjectID: "p1", Text: "A"}, core.Idea{ID: "b", ProjectID: "p1", Text: "B", After: []string{"a"}, Hold: true})
	check := func(did []core.ChatIdea, n int, problem, want string, a, b []string) {
		t.Helper()
		x, _ := db.GetIdea(ctx, "a")
		y, _ := db.GetIdea(ctx, "b")
		if len(did) != n || !strings.Contains(problem, want) || want == "" && problem != "" || !slices.Equal(x.After, a) || !slices.Equal(y.After, b) || !y.Hold {
			t.Errorf("%+v %q %v %v", did, problem, x.After, y)
		}
	}
	did, problem := h.orders(ctx, "<idea id=\"a\" after=\"b\">\n</idea>\n<idea id=\"b\" after=\"\">\n</idea>")
	check(did, 2, problem, "", []string{"b"}, nil)
	did, problem = h.orders(ctx, "<idea id=\"b\" after=\"a\">\n</idea>\n<idea id=\"a\" after=\"\">\n</idea>")
	check(did, 2, problem, "", nil, []string{"a"})
	// What cannot be put in order is not let go either.
	did, problem = h.orders(ctx, "<idea id=\"a\" after=\"nope\">\n</idea>\n<idea id=\"b\" after=\"\" hold=\"no\" start=\"yes\">\n</idea>")
	check(did, 0, problem, "not started or let go", nil, []string{"a"})
	// One between them goes in the same answer.
	_ = db.PutIdea(ctx, core.Idea{ID: "c", ProjectID: "p1", Text: "C", After: []string{"b"}})
	did, problem = h.orders(ctx, "<idea id=\"a\" after=\"c\">\n</idea>\n<idea id=\"b\" remove=\"yes\">\n</idea>")
	a, _ := db.GetIdea(ctx, "a")
	c, _ := db.GetIdea(ctx, "c")
	if _, err := db.GetIdea(ctx, "b"); err == nil || len(did) != 2 || problem != "" || !slices.Equal(a.After, []string{"c"}) || len(c.After) != 0 {
		t.Errorf("%+v %q %+v %+v", did, problem, a, c)
	}
	// Started with what the rest of the answer makes possible.
	_ = db.PutIdea(ctx, core.Idea{ID: "c", ProjectID: "p1", Text: "C", SessionID: "s"})
	did, problem = h.orders(ctx, "<idea id=\"a\" start=\"yes\">\n</idea>\n<idea id=\"c\" done=\"yes\">\n</idea>")
	if len(did) != 2 || problem != "" || did[1].Note != "session started" {
		t.Errorf("%+v %q", did, problem)
	}
}

// The agent is told every idea with its ID, and can read all of its text.
func TestChatKnowsIdeas(t *testing.T) {
	long := strings.Repeat("word ", 200) + "end"
	h, _ := orderHarness(t, core.Idea{ID: "a", ProjectID: "p1", Text: long}, core.Idea{ID: "b", ProjectID: "p1", Text: "two", After: []string{"a"}, Priority: core.PriorityHigh, Hold: true})
	path, err := h.m.writeIdeas(ctx, "p1", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, _ := h.projects.Get(ctx, "p1")
	state := h.m.projectState(ctx, p, "0123456789abcdef", map[string]sessionFiles{ideasFile: {transcript: path}})
	for _, want := range []string{"[a] (", "[b] (", "high priority; kept for later; waits for a) two", path} {
		if !strings.Contains(state, want) {
			t.Errorf("%q is missing in\n%s", want, state)
		}
	}
	if b := readFile(t, path); !strings.Contains(b, long) {
		t.Errorf("not in full: %s", b)
	}
}
