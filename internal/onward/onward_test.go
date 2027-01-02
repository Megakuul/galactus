package onward

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// world is every collaborator at once, with one project "p".
type world struct {
	kv         map[string][]byte
	now        time.Time
	ideas      []core.Idea
	stages     map[string]core.IdeaStage
	sessions   []core.Session
	questions  []core.Question
	asked      []core.Asked
	tip        string
	closed     []string
	prClosed   bool
	history    string
	undone     string
	deliveries []core.Delivered
	proposed   map[string]bool
	merged     bool
}

func (w *world) KVGet(_ context.Context, _, k string) ([]byte, error) {
	if b, ok := w.kv[k]; ok {
		return b, nil
	}
	return nil, core.ErrNotFound
}
func (w *world) KVPut(_ context.Context, _, k string, v []byte) error { w.kv[k] = v; return nil }
func (w *world) KVList(context.Context, string) (map[string][]byte, error) {
	return w.kv, nil
}
func (w *world) AddIdea(_ context.Context, i core.Idea) (core.Idea, error) {
	i.ID, i.CreatedAt = core.NewID(), w.now
	w.ideas = append(w.ideas, i)
	w.stages[i.ID] = core.IdeaNotStarted
	return i, nil
}
func (w *world) Ideas(context.Context, string, bool) ([]core.Idea, error) { return w.ideas, nil }
func (w *world) RemoveIdea(_ context.Context, id string) error {
	w.ideas = slices.DeleteFunc(w.ideas, func(i core.Idea) bool { return i.ID == id })
	return nil
}
func (w *world) FinishIdea(_ context.Context, id string, _ bool) error {
	w.stages[id] = core.IdeaFinished
	return nil
}
func (w *world) Stages(context.Context, string) (map[string]core.IdeaStage, error) {
	return w.stages, nil
}
func (w *world) Open(context.Context, string) ([]core.Question, error)         { return w.questions, nil }
func (w *world) List(context.Context, string) ([]core.Session, error)          { return w.sessions, nil }
func (w *world) AskedBy(context.Context, string, string) ([]core.Asked, error) { return w.asked, nil }
func (w *world) Close(_ context.Context, id string) error {
	w.closed = append(w.closed, id)
	w.set(id, core.SessionClosed)
	return nil
}
func (w *world) Continuing(string) bool { return false }
func (w *world) StartRound(_ context.Context, in core.StartSession, history string) (core.Session, error) {
	w.history = history
	return w.start(in.ProjectID, core.OwnRound), nil
}
func (w *world) StartUndo(_ context.Context, p, _, _, _, deliveries string) (core.Session, error) {
	w.undone = deliveries
	return w.start(p, core.OwnUndo), nil
}
func (w *world) Get(_ context.Context, id string) (core.Project, error) {
	if id != "p" {
		return core.Project{}, core.ErrNotFound
	}
	return core.Project{ID: "p", Name: "Claw"}, nil
}
func (w *world) CodeStates(context.Context, string, string, int) ([]core.CodeState, error) {
	return []core.CodeState{{Commit: w.tip}}, nil
}
func (w *world) Deliveries(context.Context, string, int) ([]core.Delivered, error) {
	return w.deliveries, nil
}
func (w *world) Merged(context.Context, string, []string) (bool, error)     { return w.merged, nil }
func (w *world) PullClosed(context.Context, string, []string) (bool, error) { return w.prClosed, nil }

func (w *world) Reached(context.Context, string) (shipped, proposed map[string]bool, err error) {
	shipped = map[string]bool{}
	for _, d := range w.deliveries {
		shipped[d.SessionID] = true
	}
	return shipped, w.proposed, nil
}
func (w *world) LastSaid(context.Context, string) string { return "It got no better." }

func (w *world) start(project string, own core.OwnWork) core.Session {
	x := core.Session{ID: core.NewID(), ProjectID: project, Own: own, State: core.SessionRunning, CreatedAt: w.now, UpdatedAt: w.now}
	w.sessions = append(w.sessions, x)
	return x
}
func (w *world) set(id string, st core.SessionState) {
	for k := range w.sessions {
		if w.sessions[k].ID == id {
			w.sessions[k].State, w.sessions[k].UpdatedAt = st, w.now
		}
	}
}

// build has a session start on an idea and leaves it in a stage.
func (w *world) build(id string, stage core.IdeaStage, st core.SessionState) string {
	x := w.start("p", core.OwnIdea)
	w.set(x.ID, st)
	for k := range w.ideas {
		if w.ideas[k].ID == id {
			w.ideas[k].SessionID = x.ID
		}
	}
	w.stages[id] = stage
	return x.ID
}

type harness struct {
	*testing.T
	*world
	s   *Service
	ctx context.Context
}

func setup(t *testing.T) *harness {
	w := &world{kv: map[string][]byte{}, now: time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC), stages: map[string]core.IdeaStage{}, tip: "c1"}
	s := New(Deps{Store: w, Ideas: w, Sessions: w, Projects: w})
	s.now = func() time.Time { return w.now }
	h := &harness{T: t, world: w, s: s, ctx: core.WithActor(context.Background(), "u")}
	h.ok(s.Set(h.ctx, "p", on(true)))
	return h
}

func on(v bool) core.OnwardSet { return core.OnwardSet{Enabled: &v} }

func preset(p core.OwnPreset, wish string) core.OnwardSet {
	return core.OnwardSet{Preset: &p, Wish: &wish}
}

func (h *harness) hand(session string, res core.RoundResult) error {
	_, err := h.s.EndRound(h.ctx, session, res)
	return err
}

func (h *harness) ok(err error) {
	h.Helper()
	if err != nil {
		h.Fatal(err)
	}
}

func (h *harness) refused(err, want error) {
	h.Helper()
	if !errors.Is(err, want) {
		h.Fatalf("got %v, want %v", err, want)
	}
}

func (h *harness) state(want core.OnwardState) core.Onward {
	h.Helper()
	_, due, err := h.s.Look(h.ctx)
	h.ok(err)
	o, err := h.s.Status(h.ctx, "p")
	h.ok(err)
	if o.State != want || (len(due) == 1) != (want == core.OnwardDue) {
		h.Fatalf("state %s (%s), %d rounds due; want %s", o.State, o.Reason, len(due), want)
	}
	return o
}

func (h *harness) round() string {
	h.Helper()
	h.state(core.OnwardDue)
	x, err := h.s.Begin(h.ctx, "p", core.Picked{})
	h.ok(err)
	h.state(core.OnwardLooking)
	return x.ID
}

func (h *harness) idea(session, text string) core.Idea {
	h.Helper()
	i, err := h.s.AddOwnIdea(h.ctx, session, core.OwnIdeaInput{Text: text, Reason: "it is slow"})
	h.ok(err)
	return i
}

func (h *harness) end(session string, res core.RoundResult) {
	h.Helper()
	_, err := h.s.EndRound(h.ctx, session, res)
	h.ok(err)
	h.world.now = h.world.now.Add(10 * time.Minute)
	h.set(session, core.SessionIdle)
}

// A whole loop: a round, its ideas, what the user makes of them, the next
// round, and the end.
func TestRounds(t *testing.T) {
	h := setup(t)
	r1 := h.round()
	a, b, c := h.idea(r1, "Smoke grenades\n\nTwo each"), h.idea(r1, "Load faster"), h.idea(r1, "Night mode")
	if !a.Own() || a.UserID != "u" || a.Reason == "" {
		t.Fatalf("idea %+v", a)
	}
	_, err := h.s.AddOwnIdea(h.ctx, r1, core.OwnIdeaInput{Text: "A fourth", Reason: "x"})
	h.refused(err, core.ErrConflict)
	h.refused(h.hand(r1, core.RoundResult{Finished: "done"}), core.ErrConflict)
	h.end(r1, core.RoundResult{Direction: "A tank game", Found: "Loading takes 9 s"})
	h.state(core.OnwardBuilding)

	// One is refused, one is removed like any idea, one is built.
	h.ok(h.s.Refuse(h.ctx, "p", a.ID, "no smoke"))
	h.RemoveIdea(h.ctx, c.ID)
	h.state(core.OnwardBuilding)
	x := h.build(b.ID, core.IdeaFinished, core.SessionClosed)
	h.ok(h.s.SetDirection(h.ctx, "p", "A tank game, never pay to win"))
	h.deliveries = []core.Delivered{{SessionID: x, Commit: "c2", Title: "feat: load faster"}, {SessionID: "other", Commit: "c1"}}

	r2 := h.round()
	for _, want := range []string{"Smoke grenades (refused", "The user: no smoke", "Night mode (refused", "Load faster: built and delivered", "never pay to win", "The user corrected this", "Loading takes 9 s"} {
		if !strings.Contains(h.history, want) {
			t.Errorf("the history lacks %q:\n%s", want, h.history)
		}
	}
	_, err = h.s.AddOwnIdea(h.ctx, r2, core.OwnIdeaInput{Text: "Smoke grenades", Reason: "x"})
	h.refused(err, core.ErrConflict)
	h.end(r2, core.RoundResult{Direction: "A tank game with bots", Found: "All good", Finished: "More would only slow it down"})
	o := h.state(core.OnwardFinished)
	if o.Reason != "More would only slow it down" || o.Direction.ByUser {
		t.Errorf("%+v", o)
	}
	if r, _ := h.s.load(h.ctx, "p"); r.Corrected != "A tank game, never pay to win" {
		t.Errorf("the user's correction is lost: %q", r.Corrected)
	}

	// It stays that way until the project changes, or the user asks.
	h.world.now = h.world.now.Add(48 * time.Hour)
	h.state(core.OnwardFinished)
	h.world.tip, h.world.now = "c9", h.world.now.Add(time.Hour)
	h.end(h.round(), core.RoundResult{Finished: "Still"})
	h.state(core.OnwardFinished)
	h.ok(h.s.LookAgain(h.ctx, "p"))

	// What was delivered can be undone, once.
	h.refused(h.s.Refuse(h.ctx, "p", b.ID, ""), core.ErrConflict)
	u, err := h.s.Undo(h.ctx, "p", b.ID, "it flickers")
	h.ok(err)
	if !strings.Contains(h.undone, "commit c2, after c1") {
		t.Errorf("what to undo: %q", h.undone)
	}
	_, err = h.s.Undo(h.ctx, "p", b.ID, "")
	h.refused(err, core.ErrConflict)
	h.is(b.ID, core.OwnUndoing)
	h.deliveries = append(h.deliveries, core.Delivered{SessionID: u.ID, Commit: "c10"})
	h.set(u.ID, core.SessionIdle)
	h.is(b.ID, core.OwnUndone)
	h.round()
	if !strings.Contains(h.history, "Load faster (undone") {
		t.Errorf("the undone idea is not named:\n%s", h.history)
	}
}

func TestSwitchedOff(t *testing.T) {
	h := setup(t)
	r := h.round()
	h.idea(r, "Load faster")
	h.ok(h.s.Set(h.ctx, "p", on(false)))
	if !slices.Contains(h.closed, r) {
		t.Error("the round goes on")
	}
	if on, due, _ := h.s.Look(h.ctx); len(on)+len(due) > 0 {
		t.Errorf("on %v, due %v", on, due)
	}
	_, err := h.s.AddOwnIdea(h.ctx, r, core.OwnIdeaInput{Text: "More", Reason: "x"})
	h.refused(err, core.ErrConflict)
	h.state(core.OnwardOff)
}

// What waits for the user does not hold up the next round, until all places
// are taken by it.
func TestWaitingForTheUser(t *testing.T) {
	h := setup(t)
	r := h.round()
	a, b, c := h.idea(r, "A"), h.idea(r, "B"), h.idea(r, "C")
	h.end(r, core.RoundResult{Found: "f"})
	h.build(a.ID, core.IdeaPullRequest, core.SessionClosed)
	h.questions = []core.Question{{SessionID: h.build(b.ID, core.IdeaWorking, core.SessionIdle)}}
	h.build(c.ID, core.IdeaFinished, core.SessionClosed)
	h.state(core.OnwardDue)
	h.stages[c.ID] = core.IdeaPullRequest
	h.state(core.OnwardAnswers)
	h.prClosed, h.world.now = true, h.world.now.Add(time.Hour)
	for _, i := range h.state(core.OnwardDue).Ideas {
		if (i.ID == a.ID || i.ID == c.ID) && i.State != core.OwnRefused {
			t.Errorf("%s: a closed pull request is a refusal, got %s", i.Title, i.State)
		}
	}
	// A session that stands still does not hold it up for ever either.
	h.questions = nil
	h.set(h.ideas[1].SessionID, core.SessionIdle)
	h.state(core.OnwardBuilding)
	h.world.now = h.world.now.Add(7 * time.Hour)
	h.state(core.OnwardDue)
}

func (h *harness) is(id string, want core.OwnIdeaState) core.OwnIdeaView {
	h.Helper()
	o, err := h.s.Status(h.ctx, "p")
	h.ok(err)
	for _, i := range o.Ideas {
		if i.ID == id {
			if i.State != want {
				h.Fatalf("%s is %s, want %s", i.Title, i.State, want)
			}
			return i
		}
	}
	h.Fatalf("no idea %s", id)
	return core.OwnIdeaView{}
}

// Sessions that found their idea no better stop without a delivery, as they
// are told. They take no place, and nobody is told that they wait for the user.
func TestCameToNothing(t *testing.T) {
	h := setup(t)
	r := h.round()
	a, b := h.idea(r, "A"), h.idea(r, "B")
	c, err := h.s.AddOwnIdea(h.ctx, r, core.OwnIdeaInput{Text: "C", Reason: "x", After: []string{b.ID}})
	h.ok(err)
	h.end(r, core.RoundResult{Found: "f"})
	h.build(a.ID, core.IdeaWorking, core.SessionIdle)
	h.build(b.ID, core.IdeaWorking, core.SessionIdle)
	h.state(core.OnwardBuilding)
	h.world.now = h.world.now.Add(30 * 24 * time.Hour)
	if i := h.is(a.ID, core.OwnStopped); i.Said != "It got no better." {
		t.Errorf("what it saw: %q", i.Said)
	}
	h.is(c.ID, core.OwnStopped) // it builds on b
	r = h.round()
	if !strings.Contains(h.history, "What came of it: It got no better.") {
		t.Errorf("the next round is not told:\n%s", h.history)
	}
	for _, text := range []string{"D", "E", "F"} {
		h.idea(r, text)
	}
}

// Undone is only what is gone. Until then it is not proposed again either,
// and when undoing it came to nothing, it can be tried again or kept.
func TestUndoComesToNothing(t *testing.T) {
	h := setup(t)
	r := h.round()
	a := h.idea(r, "Smoke grenades")
	h.end(r, core.RoundResult{Found: "f"})
	h.build(a.ID, core.IdeaFinished, core.SessionClosed)
	undo := func() string {
		x, err := h.s.Undo(h.ctx, "p", a.ID, "no smoke")
		h.ok(err)
		h.is(a.ID, core.OwnUndoing)
		h.state(core.OnwardBuilding) // the next round waits for it
		return x.ID
	}
	h.set(undo(), core.SessionClosed)
	h.is(a.ID, core.OwnUndoFailed)
	r = h.round()
	if !strings.Contains(h.history, "Smoke grenades (still in the product") {
		t.Errorf("the next round is told otherwise:\n%s", h.history)
	}
	_, err := h.s.AddOwnIdea(h.ctx, r, core.OwnIdeaInput{Text: "Smoke grenades", Reason: "x"})
	h.refused(err, core.ErrConflict)
	h.end(r, core.RoundResult{Found: "f"})

	// By a pull request, which is closed, and then one that is merged.
	x := undo()
	h.proposed = map[string]bool{x: true}
	h.set(x, core.SessionClosed)
	h.is(a.ID, core.OwnUndoing)
	h.prClosed, h.world.now = true, h.world.now.Add(time.Hour)
	h.is(a.ID, core.OwnUndoFailed)
	h.prClosed, h.merged = false, true
	x = undo()
	h.proposed[x] = true
	h.set(x, core.SessionClosed)
	h.is(a.ID, core.OwnUndone)

	// Kept after all.
	b := h.idea(r, "Night mode")
	h.build(b.ID, core.IdeaFinished, core.SessionClosed)
	y, err := h.s.Undo(h.ctx, "p", b.ID, "")
	h.ok(err)
	h.set(y.ID, core.SessionClosed)
	h.is(b.ID, core.OwnUndoFailed)
	h.ok(h.s.Allow(h.ctx, "p", b.ID))
	h.is(b.ID, core.OwnDone)
}

// A page that is open does not use up the look at a finished project.
func TestStatusKeepsWhatItSaw(t *testing.T) {
	h := setup(t)
	h.end(h.round(), core.RoundResult{Finished: "done"})
	h.state(core.OnwardFinished)
	h.world.tip, h.world.now = "c2", h.world.now.Add(24*time.Hour)
	if o, err := h.s.Status(h.ctx, "p"); err != nil || o.State != core.OnwardDue {
		t.Fatalf("%+v %v", o, err)
	}
	h.state(core.OnwardDue)
}

func TestNoResult(t *testing.T) {
	h := setup(t)
	for range maxFails {
		h.set(h.round(), core.SessionClosed)
		h.world.now = h.world.now.Add(time.Minute)
		if _, _, err := h.s.Look(h.ctx); err != nil {
			t.Fatal(err)
		}
		h.world.now = h.world.now.Add(80 * time.Hour)
	}
	h.state(core.OnwardStuck)
	h.ok(h.s.LookAgain(h.ctx, "p"))

	// Without an idea and not finished it does not ask again at once; the
	// answer to its question can still bring one.
	r := h.round()
	h.end(r, core.RoundResult{Found: "f"})
	h.state(core.OnwardLater)
	h.idea(r, "What the user chose")
	h.state(core.OnwardBuilding)
}

func TestOnlyRounds(t *testing.T) {
	h := setup(t)
	h.round()
	x := h.start("p", "")
	_, err := h.s.AddOwnIdea(h.ctx, x.ID, core.OwnIdeaInput{Text: "A", Reason: "b"})
	h.refused(err, core.ErrForbidden)
	h.refused(h.hand(x.ID, core.RoundResult{Found: "f"}), core.ErrForbidden)
}

func (h *harness) built(id string) {
	x := h.build(id, core.IdeaFinished, core.SessionClosed)
	h.deliveries = append(h.deliveries, core.Delivered{SessionID: x})
}

// "Build it": a list is made, every round looks at all of it, and the project is
// finished only when all of it was seen working.
func TestBuildsWhatWasWished(t *testing.T) {
	h := setup(t)
	h.refused(h.s.Set(h.ctx, "p", preset(core.OwnBuild, " ")), core.ErrInvalid)
	h.ok(h.s.Set(h.ctx, "p", preset(core.OwnBuild, "Split costs with flatmates")))
	r := h.round()
	if !strings.Contains(h.history, "> Split costs with flatmates") || !strings.Contains(h.history, "Nothing is on the list yet") {
		t.Errorf("the round does not know the wish:\n%s", h.history)
	}
	h.refused(h.hand(r, core.RoundResult{Found: "f"}), core.ErrConflict) // no list
	added, err := h.s.EndRound(h.ctx, r, core.RoundResult{Need: []string{"Add an expense"}, Assumed: []string{"Amounts are in francs", "Export as PDF"}})
	h.ok(err)
	if len(added) != 3 || added[0].ID != "n1" || added[0].Assumed || !added[2].Assumed {
		t.Fatalf("%+v", added)
	}
	h.refused(h.hand(r, core.RoundResult{Found: "f"}), core.ErrConflict) // nobody is at what is missing
	h.refused(h.hand(r, core.RoundResult{Finished: "f"}), core.ErrConflict)
	file := func(r, text string, needs ...string) (core.Idea, error) {
		return h.s.AddOwnIdea(h.ctx, r, core.OwnIdeaInput{Text: text, Reason: "x", For: needs})
	}
	_, err = file(r, "Dark mode")
	h.refused(err, core.ErrInvalid) // for nothing on the list
	_, err = file(r, "Dark mode", "n9")
	h.refused(err, core.ErrInvalid)
	a, err := file(r, "Add and list", "n1", "n2")
	h.ok(err)
	b, err := file(r, "PDF", "n3")
	h.ok(err)
	h.end(r, core.RoundResult{Found: "f"})

	p, text := h.s.ForIdea(h.ctx, "p", a.ID)
	if p != core.OwnBuild || !strings.Contains(text, "> Split costs") || !strings.Contains(text, "n1: Add an expense [missing in round 1: new] <- this idea is for it") || strings.Count(text, "<-") != 2 {
		t.Errorf("%s\n%s", p, text)
	}

	// Off the list: what is planned only for it is not built, and nobody puts
	// it back.
	gone, words := true, "Amounts are in euros"
	h.ok(h.s.SetNeed(h.ctx, "p", "n3", core.NeedEdit{Dropped: &gone}))
	h.is(b.ID, core.OwnRefused)
	h.is(a.ID, core.OwnPlanned)
	h.ok(h.s.SetNeed(core.WithActor(h.ctx, "mate"), "p", "n2", core.NeedEdit{Text: &words}))
	// What is built for it waits for the owner if one of them is not trusted.
	rec, err := h.s.load(h.ctx, "p")
	h.ok(err)
	if who := rec.asked(core.OwnBuild); len(who) != 2 || who[0].UserID != "u" || who[1].UserID != "mate" || len(rec.asked(core.OwnPolish)) != 0 {
		t.Errorf("who asked: %+v", who)
	}
	h.built(a.ID)
	r = h.round()
	for _, want := range []string{"n2: Amounts are in euros (the user's words) [not looked at yet]", "- n3: Export as PDF (by the user)"} {
		if !strings.Contains(h.history, want) {
			t.Errorf("no %q in\n%s", want, h.history)
		}
	}
	h.refused(h.hand(r, core.RoundResult{Assumed: []string{"export as pdf"}}), core.ErrConflict)
	h.refused(h.hand(r, core.RoundResult{Drop: map[string]string{"n2": "no"}}), core.ErrConflict)
	h.refused(h.hand(r, core.RoundResult{Has: map[string]string{"n1": "added three"}, Found: "f"}), core.ErrConflict) // n2
	h.refused(h.hand(r, core.RoundResult{Has: map[string]string{"n1": "ok"}, Lacks: map[string]string{"n2": "francs"}, Finished: "f"}), core.ErrConflict)
	// What was refused left nothing behind.
	if o := h.state(core.OnwardLooking); o.Needs[0].Has {
		t.Error("half a call was kept")
	}
	h.end(r, core.RoundResult{Has: map[string]string{"n1": "ok", "n2": "ok"}, Found: "f", Finished: "All there"})
	h.state(core.OnwardFinished)
	// What was wanted is there: a later commit is no reason to build on.
	h.now, h.tip = h.now.Add(100*time.Hour), "c9"
	h.state(core.OnwardFinished)
	more := "See who owes whom"
	h.ok(h.s.SetNeed(h.ctx, "p", "", core.NeedEdit{Text: &more}))
	h.state(core.OnwardDue)
}

// "Polish it": small things with how they are now, more of them at once, and an
// end by itself.
func TestPolishesAndStops(t *testing.T) {
	h := setup(t)
	h.ok(h.s.Set(h.ctx, "p", preset(core.OwnPolish, "")))
	r := h.round()
	add := func(text, now string) (core.Idea, error) {
		return h.s.AddOwnIdea(h.ctx, r, core.OwnIdeaInput{Text: text, Reason: "x", Now: now})
	}
	_, err := add("Faster start", "")
	h.refused(err, core.ErrInvalid)
	_, err = add(strings.Repeat("x", 901), "2 s")
	h.refused(err, core.ErrInvalid)
	h.refused(h.hand(r, core.RoundResult{Need: []string{"x"}}), core.ErrInvalid)
	for k := range 6 {
		i, err := add("Small "+string(rune('A'+k)), "2 s")
		h.ok(err)
		if !strings.Contains(i.Text, "How it is now: 2 s") {
			t.Errorf("its session does not know how it was: %s", i.Text)
		}
		h.built(i.ID)
	}
	h.end(r, core.RoundResult{Found: "f"})
	for n := 2; n <= 5; n++ {
		r = h.round()
		i, err := add("Later "+string(rune('A'+n)), "x")
		h.ok(err)
		h.built(i.ID)
		h.end(r, core.RoundResult{Found: "f"})
	}
	if o := h.state(core.OnwardFinished); !strings.Contains(o.Reason, "5 rounds") {
		t.Errorf("%+v", o)
	}
	h.ok(h.s.LookAgain(h.ctx, "p"))
	h.state(core.OnwardDue)
}

// Another preset holds from the next round; what the running one plans keeps the
// old one.
func TestPresetFromTheNextRound(t *testing.T) {
	h := setup(t)
	if o := h.state(core.OnwardDue); o.Preset != core.OwnFree || o.MaxIdeas != 3 {
		t.Fatalf("it is not as before: %+v", o)
	}
	r := h.round()
	h.ok(h.s.Set(h.ctx, "p", preset(core.OwnPolish, "")))
	i := h.idea(r, "A new mode")
	h.end(r, core.RoundResult{Found: "f"})
	if p, _ := h.s.ForIdea(h.ctx, "p", i.ID); p == core.OwnPolish {
		t.Error("the preset changed under way")
	}
	h.state(core.OnwardBuilding)
	h.built(i.ID)
	r = h.round()
	if !strings.Contains(h.history, "Polish it") {
		t.Error("the next round does not polish")
	}
	// Finished by the old preset is not finished by the new one.
	h.end(r, core.RoundResult{Finished: "good"})
	h.ok(h.s.Set(h.ctx, "p", preset(core.OwnBuild, "More")))
	h.state(core.OnwardDue)
}
