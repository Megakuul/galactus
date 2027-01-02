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
	h.ok(s.Set(h.ctx, "p", true))
	return h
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
	h.ok(h.s.EndRound(h.ctx, session, res))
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
	h.refused(h.s.EndRound(h.ctx, r1, core.RoundResult{Finished: "done"}), core.ErrConflict)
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
	h.ok(h.s.Set(h.ctx, "p", false))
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
	h.refused(h.s.EndRound(h.ctx, x.ID, core.RoundResult{Found: "f"}), core.ErrForbidden)
}
