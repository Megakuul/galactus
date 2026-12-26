package model3d

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func TestEdit(t *testing.T) {
	ctx := t.Context()
	s, f, set := newService(t)
	edit := func(file string, e Edit, again bool) (Model, error) {
		m, err := s.StartEdit(ctx, "p", "s", strings.NewReader(file), e, again)
		if err != nil {
			return m, err
		}
		reused := m.Reused
		m, err = s.Wait(ctx, "p", m.ID, 2*time.Second)
		m.Reused = reused
		return m, err
	}
	spentNow := func() int {
		st, err := s.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return st.Spent
	}

	// A knight with a walk: imported, a skeleton, the walk, in this order.
	walk := Edit{Rig: "biped", Moves: []Move{{Name: "walk"}}}
	m, err := edit("knight", walk, false)
	if err != nil || m.State != Done || m.Credits != 30 || f.exported != "m of rig-2 [retarget-3]" {
		t.Fatalf("%+v %v, exported %s", m, err, f.exported)
	}
	want := `import {"resource_key":"glb-obj-6"}
rig {"source_model_id":"m of import-1","topology":"biped"}
retarget {"motion_id":"preset:biped:walk","motion_source":"preset","source_model_id":"m of rig-2"}`
	if got := strings.Join(f.edits, "\n"); got != want {
		t.Errorf("ordered:\n%s", got)
	}
	// The same again costs nothing, an idle beside it only the idle.
	if m, err := edit("knight", walk, false); err != nil || !m.Reused || spentNow() != 30 {
		t.Errorf("again: %+v %v, %d spent", m, err, spentNow())
	}
	if m, err := edit("knight", Edit{Rig: "biped", Moves: []Move{{Name: "Walk"}, {Name: "preset:biped:idle"}}}, false); err != nil || m.Credits != 10 || spentNow() != 40 || len(f.edits) != 4 || f.exported != "m of rig-2 [retarget-3 retarget-4]" {
		t.Errorf("one more: %+v %v, %d spent, %s", m, err, spentNow(), f.exported)
	}
	// Words become a movement once, for whoever it is for.
	wave := Edit{Rig: "biped", Moves: []Move{{Name: "wave", Text: "raises a hand", Seconds: 3}}}
	if m, err := edit("knight", wave, false); err != nil || m.Credits != 30 || !strings.Contains(f.edits[len(f.edits)-1], `"motion of text_to_motion-5","motion_source":"user_generated"`) {
		t.Errorf("wave: %+v %v %v", m, err, f.edits)
	}
	if m, err := edit("archer", wave, false); err != nil || m.Credits != 30 { // skeleton and retarget
		t.Errorf("wave of another: %+v %v", m, err)
	}
	// What is wrong costs nothing and is not even noted.
	made, before := len(f.edits), spentNow()
	for _, e := range []Edit{{}, {Rig: "biped", Moves: []Move{{Name: "moonwalk"}}}, {Parts: "simple", Rig: "biped"}, {Moves: []Move{{Name: "walk"}}}, {Fill: true}, {LowPoly: 3}, {Rig: "chair"},
		{Rig: "biped", Moves: []Move{{Name: "walk"}, {Name: "Walk"}}}, {Rig: "quadruped", Moves: []Move{{Name: "x", Text: "barks", Seconds: 2}}}, {Rig: "biped", Moves: []Move{{Name: "x", Text: "waits", Seconds: 60}}}} {
		if _, err := edit("knight", e, false); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v: %v", e, err)
		}
	}
	if _, err := edit("knight", Edit{Rig: "biped", Moves: []Move{{Name: "moonwalk"}}}, false); err == nil || !strings.Contains(err.Error(), "walk, idle") {
		t.Errorf("does not say what there is: %v", err)
	}
	if len(f.edits) != made || spentNow() != before {
		t.Error("something was ordered")
	}

	// A step that fails is not paid for, the one before it is, and is kept.
	f.breaks = "complete"
	tank := Edit{Parts: "simple", Fill: true}
	if m, err := edit("tank", tank, false); err != nil || m.State != Failed || !strings.Contains(m.Message, "fill") || spentNow() != before+40 {
		t.Errorf("%+v %v, %d spent", m, err, spentNow()-before)
	}
	f.breaks = ""
	if m, err := edit("tank", tank, false); err != nil || m.State != Done || m.Reused || m.Credits != 30 || spentNow() != before+70 {
		t.Errorf("after a failure: %+v %v, %d spent", m, err, spentNow()-before)
	}
	// A connection that breaks while a step is ordered does not order it twice.
	made, f.cut = len(f.edits), 2
	if m, err := edit("tank", Edit{Parts: "simple", LowPoly: 9000}, false); err != nil || m.State != Done || m.Credits != 35 || len(f.edits) != made+1 {
		t.Errorf("cut off: %+v %v %v", m, err, f.edits[made:])
	}
	if m, err := edit("tank", Edit{Parts: "simple"}, true); err != nil || m.Reused || m.Credits != 40 {
		t.Errorf("all anew: %+v %v", m, err)
	}

	// The limit holds before anything leaves the house.
	set.limit = spentNow() + 39
	made = len(f.edits)
	if _, err := edit("house", Edit{Parts: "simple"}, false); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "40 credits") || len(f.edits) != made {
		t.Errorf("over the limit: %v", err)
	}
	set.limit = 5000
	// Galactus goes down during the upload: nothing was paid, so it is done anew.
	e := Edit{Parts: "balanced"}
	at := s.now()
	steps := s.steps("p", "x", e)
	known(steps, nil, at, "down", false)
	down := Model{ID: "down", ProjectID: "p", Order: "o", State: Starting, Credits: 40, CreatedAt: at, Steps: steps}
	before = spentNow()
	if err := s.put(ctx, down); err != nil {
		t.Fatal(err)
	}
	if m, err := s.get(ctx, "p", "down"); err != nil || m.State != Failed || spentNow() != before {
		t.Errorf("went down: %+v %v", m, err)
	}
	// An account without the tool pays nothing.
	delete(f.schemas, "tripo_retarget_model")
	if _, err := s.Tools(ctx); err != nil {
		t.Fatal(err)
	}
	made = len(f.edits)
	if _, err := edit("golem", walk, false); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "no tool") || len(f.edits) != made || spentNow() != before {
		t.Errorf("no such tool: %v", err)
	}
}

// What was made is used again for six days and no longer, and later edits build
// on the newest of it.
func TestEditLater(t *testing.T) {
	ctx := t.Context()
	s, f, set := newService(t)
	set.limit = 5000
	now := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	edit := func(again bool, moves ...string) Model {
		t.Helper()
		e := Edit{Rig: "biped"}
		for _, m := range moves {
			e.Moves = append(e.Moves, Move{Name: m})
		}
		m, err := s.StartEdit(ctx, "p", "s", strings.NewReader("knight"), e, again)
		if err == nil {
			reused := m.Reused
			m, err = s.Wait(ctx, "p", m.ID, 2*time.Second)
			m.Reused = reused
		}
		if err != nil || m.State != Done {
			t.Fatalf("%+v %v", m, err)
		}
		return m
	}
	edit(false, "walk")
	if f.exported != "m of rig-2 [retarget-3]" {
		t.Fatal(f.exported)
	}
	now = now.AddDate(0, 0, 5)
	if m := edit(false, "walk", "idle"); m.Credits != 10 || f.exported != "m of rig-2 [retarget-3 retarget-4]" {
		t.Errorf("day 5: %d credits, %s", m.Credits, f.exported)
	}
	// Day 7: the skeleton is too old, though it was used two days ago, and also
	// for the very order of day 5.
	now = now.AddDate(0, 0, 2)
	if m := edit(false, "walk", "idle"); m.Reused || m.Credits != 40 || f.exported != "m of rig-6 [retarget-7 retarget-8]" {
		t.Errorf("day 7: %d credits, %s", m.Credits, f.exported)
	}
	// All anew, because the skeleton is bad: what follows is put on the new one.
	now = now.Add(time.Hour)
	if m := edit(true); m.Credits != 20 || f.exported != "m of rig-10 <nil>" {
		t.Errorf("anew: %d credits, %s", m.Credits, f.exported)
	}
	now = now.Add(time.Hour)
	if m := edit(false, "walk"); m.Credits != 10 || f.exported != "m of rig-10 [retarget-11]" {
		t.Errorf("after the new one: %d credits, %s", m.Credits, f.exported)
	}

	// Two at once share the skeleton that is under way.
	made := len(f.edits)
	one, err := s.StartEdit(ctx, "p", "s", strings.NewReader("archer"), Edit{Rig: "biped", Moves: []Move{{Name: "walk"}}}, false)
	two, err2 := s.StartEdit(ctx, "p", "s", strings.NewReader("archer"), Edit{Rig: "biped", Moves: []Move{{Name: "idle"}}}, false)
	if err != nil || err2 != nil {
		t.Fatal(err, err2)
	}
	for _, m := range []Model{one, two} {
		if m, err := s.Wait(ctx, "p", m.ID, 2*time.Second); err != nil || m.State != Done {
			t.Errorf("%+v %v", m, err)
		}
	}
	if len(f.edits) != made+4 { // the model, a skeleton, two movements
		t.Errorf("two at once: %v", f.edits[made:])
	}
	// A step that failed is ordered anew, not looked at again.
	f.breaks = "rig"
	broken := func() Model {
		m, err := s.StartEdit(ctx, "p", "s", strings.NewReader("golem"), Edit{Rig: "biped"}, false)
		if err == nil {
			m, err = s.Wait(ctx, "p", m.ID, 2*time.Second)
		}
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if m := broken(); m.State != Failed {
		t.Errorf("%+v", m)
	}
	f.breaks = ""
	made = len(f.edits)
	if m := broken(); m.State != Done || len(f.edits) != made+2 { // with a new upload
		t.Errorf("%+v, %v", m, f.edits[made:])
	}
}

// Ordering something anew makes nothing useless that has nothing to do with it,
// and what it paid for before it failed is gone on from.
func TestEditAgain(t *testing.T) {
	ctx := t.Context()
	s, f, set := newService(t)
	set.limit = 5000
	now := time.Now()
	s.Now = func() time.Time { now = now.Add(time.Second); return now }
	edit := func(file string, e Edit, again bool, state string, credits int) {
		t.Helper()
		before, err := s.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		m, err := s.StartEdit(ctx, "p", "s", strings.NewReader(file), e, again)
		if err == nil {
			m, err = s.Wait(ctx, "p", m.ID, 2*time.Second)
		}
		after, _ := s.Status(ctx)
		if err != nil || m.State != state || after.Spent-before.Spent != credits {
			t.Errorf("%s %+v: %s for %d credits, not %s for %d: %s %v", file, e, m.State, after.Spent-before.Spent, state, credits, m.Message, err)
		}
	}
	walk, both := Edit{Rig: "biped", Moves: []Move{{Name: "walk"}}}, Edit{Rig: "biped", Moves: []Move{{Name: "walk"}, {Name: "idle"}}}
	parts := Edit{Parts: "simple"}
	edit("knight", walk, false, Done, 30)
	edit("knight", parts, false, Done, 40)
	edit("knight", parts, true, Done, 40)
	edit("knight", both, false, Done, 10)

	edit("archer", walk, false, Done, 30)
	f.breaks = "rig"
	edit("archer", walk, true, Failed, 0)
	f.breaks = ""
	edit("archer", both, false, Done, 10)

	filled := Edit{Parts: "simple", Fill: true}
	edit("tank", filled, false, Done, 70)
	first := f.exported
	f.breaks = "complete"
	edit("tank", filled, true, Failed, 40)
	f.breaks = ""
	edit("tank", filled, false, Done, 30)
	if f.exported == first {
		t.Error("the result that was not wanted came back")
	}
	edit("tank", filled, false, Done, 0)
	// The age of the upload does not matter, only that of what was paid for.
	edit("elf", parts, false, Done, 40)
	now = now.AddDate(0, 0, 5)
	edit("elf", walk, false, Done, 30)
	edit("archer", both, true, Done, 40)
	now = now.AddDate(0, 0, 2)
	edit("elf", walk, false, Done, 0)
	edit("elf", both, false, Done, 10)
	edit("archer", both, false, Done, 0)
	// An upload that is gone at the service is made anew.
	uploads := func() int { return strings.Count(strings.Join(f.edits, "\n"), "import ") }
	f.breaks = "segment"
	edit("elf", parts, false, Failed, 0)
	f.breaks = ""
	n := uploads()
	edit("elf", parts, false, Done, 40)
	if uploads() != n+1 {
		t.Errorf("%d new uploads", uploads()-n)
	}
	// The movement fails after a new skeleton.
	edit("golem", walk, false, Done, 30)
	f.breaks = "retarget"
	edit("golem", walk, true, Failed, 20)
	f.breaks = ""
	edit("golem", walk, false, Done, 10)
}

// What was paid for is not paid for again because something it was made from,
// and that nobody needs any more, has become old.
func TestEditOldBeginnings(t *testing.T) {
	ctx := t.Context()
	s, f, set := newService(t)
	set.limit = 50_000
	day := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	now := day
	s.Now = func() time.Time { now = now.Add(time.Second); return now }
	on := func(n int, file string, e Edit, again bool, credits int) {
		t.Helper()
		if to := day.AddDate(0, 0, n); to.After(now) {
			now = to
		}
		m, err := s.StartEdit(ctx, "p", "s", strings.NewReader(file), e, again)
		cost := m.Credits
		if m.Reused {
			cost = 0
		}
		if err == nil {
			m, err = s.Wait(ctx, "p", m.ID, 2*time.Second)
		}
		if err != nil || m.State != Done || cost != credits {
			t.Errorf("day %d, %s %+v: %d credits, not %d: %s %v", n, file, e, cost, credits, m.Message, err)
		}
	}
	split, filled := Edit{Parts: "simple"}, Edit{Parts: "simple", Fill: true}
	light := Edit{LowPoly: 9000}
	walk := Edit{LowPoly: 9000, Rig: "biped", Moves: []Move{{Name: "walk"}}}
	both := Edit{LowPoly: 9000, Rig: "biped", Moves: []Move{{Name: "walk"}, {Name: "idle"}}}
	wave := Edit{Rig: "biped", Moves: []Move{{Name: "wave", Text: "waves", Seconds: 2}}}
	on(0, "tank", split, false, 40)
	on(0, "elf", light, false, 35)
	on(0, "orc", wave, false, 50) // skeleton, words, movement
	on(5, "tank", filled, false, 30)
	on(5, "elf", walk, false, 30)
	on(5, "elf", wave, false, 30) // the words are there
	on(5, "tank", filled, false, 0)
	on(7, "tank", filled, false, 0)
	on(7, "elf", walk, false, 0)
	on(7, "elf", both, false, 10)
	on(7, "elf", wave, false, 0)
	on(7, "tank", split, false, 40) // this one is old and wanted itself
	// That nobody wanted another one leaves what was made from the first of use.
	on(7, "tank", filled, false, 0)
	on(7, "elf", light, false, 35)
	on(7, "elf", both, false, 0)
	on(7, "orc", wave, false, 50)
	on(7, "elf", wave, false, 0)
	// A new one on purpose does not: filling starts from it.
	on(8, "tank", split, true, 40)
	on(8, "tank", filled, false, 30)
	on(8, "tank", filled, true, 70)
	on(8, "tank", filled, false, 0)
	last := f.exported
	on(9, "tank", filled, false, 0)
	if f.exported != last {
		t.Errorf("%s, not %s", f.exported, last)
	}
	// Everything has an end.
	on(12, "elf", walk, false, 30) // on the light one of day 7
	on(20, "elf", walk, false, 65)
}
