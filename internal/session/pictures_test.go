package session

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// due moves the reminders of a session into the past.
func (h *harness) due(id string) {
	h.t.Helper()
	if err := h.m.changeMeta(ctx, id, func(meta *sessionMeta) {
		meta.PicturesLater = slices.Clone(meta.PicturesLater)
		for i := range meta.PicturesLater {
			meta.PicturesLater[i].At = time.Now().Add(-time.Second)
		}
	}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) reminders(id string) int { return h.count(id, core.EventUser, "imagine --resume") }

// A session that built without some pictures is told to make them once that
// is possible, also when it is done otherwise and after a restart.
func TestPicturesLater(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.rested("say:hello")
	h.finds("Requirements: done")
	h.follow(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpDone, "")

	until := time.Now().Add(5 * 24 * time.Hour)
	at, _, err := h.m.PicturesLater(ctx, s.ID, ".visuals/my tank", []string{"material mud"}, until)
	if err != nil || at.Before(until) {
		t.Fatalf("told at %v, %v", at, err)
	}
	h.wantFollow(s.ID, core.FollowUpScheduled, "material mud")
	h.follow(s.ID, core.SessionIdle)
	if n := h.reminders(s.ID); n != 0 {
		t.Fatalf("told %d times before the reset", n)
	}

	h.shutdown(h.m)
	h.open()
	h.due(s.ID)
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventUser, "imagine --resume '.visuals/my tank'")
	h.waitState(s.ID, core.SessionIdle)
	h.follow(s.ID, core.SessionIdle)
	if n := h.reminders(s.ID); n != 1 {
		t.Errorf("told %d times\n%s", n, h.dump(s.ID))
	}

	// All there: nothing more comes.
	if at, _, err := h.m.PicturesLater(ctx, s.ID, ".visuals/my tank", nil, time.Time{}); err != nil || !at.IsZero() {
		t.Fatalf("all there: %v, %v", at, err)
	}
	h.due(s.ID)
	h.follow(s.ID, core.SessionIdle)
	if n := h.reminders(s.ID); n != 1 {
		t.Errorf("told %d times after all were made", n)
	}
}

// Without a time from Google the waits grow, and there is an end.
func TestPicturesLaterEnds(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.rested("say:hello")
	var last time.Duration
	for i := range maxPictureTries {
		at, _, err := h.m.PicturesLater(ctx, s.ID, "d", []string{"view top"}, time.Time{})
		wait := time.Until(at)
		if err != nil || wait < last-time.Minute || wait < 29*time.Minute || wait > 8*time.Hour+time.Minute {
			t.Fatalf("try %d after %v, %v", i, wait, err)
		}
		last = wait
		h.due(s.ID)
		if err := h.m.sendPictures(ctx, h.waitState(s.ID, core.SessionIdle), standing{}, time.Now()); err != nil {
			t.Fatal(err)
		}
		for h.reminders(s.ID) <= i {
			time.Sleep(10 * time.Millisecond)
		}
		h.waitState(s.ID, core.SessionIdle)
	}
	if n := h.count(s.ID, core.EventUser, "last reminder"); n != 1 {
		t.Errorf("%d last reminders\n%s", n, h.dump(s.ID))
	}
	// The agent tries after the last reminder too, and that fails again: the
	// count does not start over.
	for range 2 {
		if at, _, err := h.m.PicturesLater(ctx, s.ID, "d", []string{"view top"}, time.Now().Add(time.Hour)); err != nil || !at.IsZero() {
			t.Errorf("told again at %v, %v", at, err)
		}
	}
	h.finds("Requirements: done")
	h.follow(s.ID, core.SessionIdle)
	h.due(s.ID)
	h.follow(s.ID, core.SessionIdle)
	h.wantFollow(s.ID, core.FollowUpDone, "")
	if n := h.reminders(s.ID); n != maxPictureTries {
		t.Errorf("told %d times", n)
	}
	// Another directory has a count of its own.
	if at, _, err := h.m.PicturesLater(ctx, s.ID, "e", []string{"view top"}, time.Time{}); err != nil || at.IsZero() {
		t.Errorf("another directory: %v, %v", at, err)
	}
}

// Switched off, and for a successor.
func TestPicturesLaterMovesAlong(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.rested("say:hello")
	if _, _, err := h.m.PicturesLater(ctx, s.ID, "d", []string{"view top"}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	h.due(s.ID)
	h.follow(s.ID, core.SessionIdle)
	if h.reminders(s.ID) != 0 {
		t.Error("told although checks are off")
	}
	ns, err := h.m.Handoff(ctx, s.ID, core.HandoffTarget{AccountID: "claude-b"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(ns.ID, core.SessionIdle)
	meta, err := h.m.loadMeta(ctx, ns.ID)
	if err != nil || len(meta.PicturesLater) != 1 || !strings.Contains(meta.PicturesLater[0].Missing[0], "top") {
		t.Errorf("the successor waits for %+v, %v", meta.PicturesLater, err)
	}
}

// Where the session's own agent may not be told, another one takes it over
// for the pictures, or the user is asked.
func TestPicturesLaterStandIn(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	s := h.antigravity("say:Built_without.")
	if _, by, err := h.m.PicturesLater(ctx, s.ID, "d", []string{"view top"}, time.Now().Add(time.Hour)); err != nil || by != core.PicturesByAgent {
		t.Fatalf("by %q, %v", by, err)
	}
	h.finds("Requirements: done")
	h.lookedAt(s.ID)
	h.wantFollow(s.ID, core.FollowUpScheduled, "takes it over and has the pictures made that were missing (view top)")
	h.due(s.ID)
	h.lookedAt(s.ID)
	h.waitState(s.ID, core.SessionClosed)
	h.wantUntouched(s.ID)
	all, _ := h.m.List(ctx, "p1")
	i := slices.IndexFunc(all, func(x core.Session) bool { return x.HandoffFrom == s.ID })
	if i < 0 {
		t.Fatalf("nobody took over\n%s", h.dump(s.ID))
	}
	h.waitEvent(all[i].ID, 0, core.EventUser, "imagine --resume d")
	meta, err := h.m.loadMeta(ctx, all[i].ID)
	if err != nil || len(meta.PicturesLater) != 1 || meta.PicturesLater[0].Tries != 1 || meta.PicturesLater[0].At.Before(time.Now()) {
		t.Errorf("the successor waits for %+v, %v", meta.PicturesLater, err)
	}
}

func TestPicturesLaterAsks(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.followUps()
	h.projects.standIn = core.StandInOff
	s := h.antigravity("say:Built_without.")
	if _, by, err := h.m.PicturesLater(ctx, s.ID, "d", []string{"view top"}, time.Now().Add(time.Hour)); err != nil || by != core.PicturesByUser {
		t.Fatalf("by %q, %v", by, err)
	}
	h.wantFollow(s.ID, core.FollowUpScheduled, "you are asked whether it makes the pictures")
	h.due(s.ID)
	for range 2 {
		h.follow(s.ID, core.SessionIdle)
	}
	h.wantUntouched(s.ID)
	open, _ := h.inbox.Open(ctx, "p1")
	if len(open) != 1 || !strings.Contains(open[0].Text, "view top") {
		t.Fatalf("questions: %+v", open)
	}
	h.inbox.answer(open[0].ID, true)
	h.follow(s.ID, core.SessionIdle)
	h.waitEvent(s.ID, 0, core.EventUser, "view top")
}
