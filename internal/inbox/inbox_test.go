package inbox

import (
	"context"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func newInbox() (*Inbox, *fakeStore, *fakeBus) {
	st, b := newFakeStore(), &fakeBus{}
	st.sessions = []core.Session{{ID: "s", ProjectID: "p", State: core.SessionIdle}}
	return New(st, b), st, b
}

func ask(t *testing.T, ib *Inbox) core.Question {
	t.Helper()
	q, err := ib.Ask(context.Background(), core.Question{ProjectID: "p", SessionID: "s", Text: "Which auth provider?", Options: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func (b *Inbox) waiterCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.waiters)
}

func TestAskPersistsAndPublishes(t *testing.T) {
	ib, st, bus := newInbox()
	q := ask(t, ib)
	if q.ID == "" || q.AskedAt.IsZero() || q.Answered {
		t.Fatalf("bad question %+v", q)
	}
	if _, err := st.GetQuestion(context.Background(), q.ID); err != nil {
		t.Fatal(err)
	}
	if got := bus.topics(); len(got) != 1 || got[0] != core.TopicQuestion {
		t.Fatalf("published %v", got)
	}
	open, _ := ib.Open(context.Background(), "p")
	if len(open) != 1 {
		t.Fatalf("open = %d", len(open))
	}
	if _, err := ib.Ask(context.Background(), core.Question{Text: "  "}); err == nil {
		t.Fatal("empty question accepted")
	}
}

func TestWaitAfterAnswer(t *testing.T) {
	ib, _, bus := newInbox()
	ctx := context.Background()
	q := ask(t, ib)
	if err := ib.Answer(ctx, q.ID, "a"); err != nil {
		t.Fatal(err)
	}
	got, err := ib.Wait(ctx, q.ID)
	if err != nil || !got.Answered || got.Answer != "a" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if len(bus.topics()) != 2 {
		t.Fatalf("published %v", bus.topics())
	}
	if open, _ := ib.Open(ctx, ""); len(open) != 0 {
		t.Fatalf("answered question still open")
	}
	if ib.waiterCount() != 0 {
		t.Fatal("waiter registered for answered question")
	}
}

// A question that came with an imported project has no session that waits.
func TestAnswerWithoutASession(t *testing.T) {
	ib, st, _ := newInbox()
	ctx := context.Background()
	q := core.Question{ID: "q-moved", ProjectID: "p", Text: "Red or blue?"}
	if err := st.PutQuestion(ctx, q); err != nil {
		t.Fatal(err)
	}
	if err := ib.Answer(ctx, q.ID, "Blue"); err != nil {
		t.Fatal(err)
	}
	i, err := ib.GetIdea(ctx, q.ID)
	if err != nil || i.ProjectID != "p" || i.SessionID != "" || !strings.Contains(i.Text, "Question: Red or blue?") || !strings.Contains(i.Text, "Answer: Blue") {
		t.Fatalf("idea %+v, %v", i, err)
	}
	if ordinary := ask(t, ib); ib.Answer(ctx, ordinary.ID, "a") != nil {
		t.Fatal("answer failed")
	} else if _, err := ib.GetIdea(ctx, ordinary.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("an ordinary answer became an idea: %v", err)
	}
}

func TestAnswerTwiceConflicts(t *testing.T) {
	ib, _, _ := newInbox()
	ctx := context.Background()
	q := ask(t, ib)
	if err := ib.Answer(ctx, q.ID, "a"); err != nil {
		t.Fatal(err)
	}
	if err := ib.Answer(ctx, q.ID, "b"); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("second answer: %v", err)
	}
	if got, _ := ib.Get(ctx, q.ID); got.Answer != "a" {
		t.Fatalf("answer overwritten: %q", got.Answer)
	}
}

func TestUnknownQuestion(t *testing.T) {
	ib, _, _ := newInbox()
	ctx := context.Background()
	if _, err := ib.Wait(ctx, "nope"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("wait: %v", err)
	}
	if err := ib.Answer(ctx, "nope", "x"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("answer: %v", err)
	}
	if ib.waiterCount() != 0 {
		t.Fatal("waiter registered for unknown question")
	}
}

func TestManyWaiters(t *testing.T) {
	ib, _, _ := newInbox()
	ctx := context.Background()
	q := ask(t, ib)
	const n = 200
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := ib.Wait(ctx, q.ID)
			if err == nil && got.Answer != "yes" {
				err = errors.New("wrong answer " + got.Answer)
			}
			errs <- err
		}()
	}
	// Let most of them register before answering; the rest race the answer.
	for ib.waiterCount() == 0 {
		runtime.Gosched()
	}
	if err := ib.Answer(ctx, q.ID, "yes"); err != nil {
		t.Fatal(err)
	}
	waitOrFail(t, &wg)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if ib.waiterCount() != 0 {
		t.Fatal("waiter entry left behind")
	}
}

// TestAnswerRacesWait starts the waiter and the answer at the same moment,
// many times, so the answer lands before, during and after registration.
func TestAnswerRacesWait(t *testing.T) {
	ib, _, _ := newInbox()
	ctx := context.Background()
	for range 500 {
		q := ask(t, ib)
		var wg sync.WaitGroup
		start := make(chan struct{})
		var got core.Question
		var werr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			got, werr = ib.Wait(ctx, q.ID)
		}()
		go func() {
			defer wg.Done()
			<-start
			if err := ib.Answer(ctx, q.ID, "ok"); err != nil {
				t.Error(err)
			}
		}()
		close(start)
		waitOrFail(t, &wg)
		if werr != nil || got.Answer != "ok" {
			t.Fatalf("got %+v, %v", got, werr)
		}
	}
	if ib.waiterCount() != 0 {
		t.Fatal("waiter entries left behind")
	}
}

func TestConcurrentAnswersOneWins(t *testing.T) {
	ib, _, bus := newInbox()
	ctx := context.Background()
	q := ask(t, ib)
	var wins, conflicts atomic.Int32
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := ib.Answer(ctx, q.ID, string(rune('a'+i%26)))
			switch {
			case err == nil:
				wins.Add(1)
			case errors.Is(err, core.ErrConflict):
				conflicts.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	waitOrFail(t, &wg)
	if wins.Load() != 1 || conflicts.Load() != 49 {
		t.Fatalf("wins=%d conflicts=%d", wins.Load(), conflicts.Load())
	}
	if n := len(bus.topics()); n != 2 {
		t.Fatalf("published %d messages, want ask + one answer", n)
	}
}

func TestWaitCancelDoesNotLeak(t *testing.T) {
	ib, _, _ := newInbox()
	q := ask(t, ib)
	before := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := ib.Wait(ctx, q.ID); !errors.Is(err, context.Canceled) {
				t.Errorf("wait: %v", err)
			}
		}()
	}
	for ib.waiterCount() == 0 {
		runtime.Gosched()
	}
	cancel()
	waitOrFail(t, &wg)
	if ib.waiterCount() != 0 {
		t.Fatal("cancelled waiters left their entry behind")
	}

	// A timed-out wait behaves the same.
	tctx, tcancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer tcancel()
	if _, err := ib.Wait(tctx, q.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait: %v", err)
	}

	// After cancellation the question can still be answered and waited on.
	if err := ib.Answer(context.Background(), q.ID, "late"); err != nil {
		t.Fatal(err)
	}
	if got, err := ib.Wait(context.Background(), q.ID); err != nil || got.Answer != "late" {
		t.Fatalf("got %+v, %v", got, err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines: %d before, %d after", before, after)
	}
}

func waitOrFail(t *testing.T, wg *sync.WaitGroup) {
	t.Helper()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out: a waiter was never woken")
	}
}

func TestIdeas(t *testing.T) {
	ib, st, bus := newInbox()
	st.projects = []core.Project{{ID: "p1"}, {ID: "p2"}}
	st.sessions = []core.Session{{ID: "s1", State: core.SessionRunning}}
	ctx := context.Background()

	loose, err := ib.AddIdea(ctx, core.Idea{Text: "dark mode"})
	if err != nil {
		t.Fatal(err)
	}
	if loose.ID == "" || loose.Source != "web" || loose.CreatedAt.IsZero() {
		t.Fatalf("bad idea %+v", loose)
	}
	inProj, err := ib.AddIdea(ctx, core.Idea{ProjectID: "p2", Text: "rate limit", Source: "discord", SessionID: "bogus"})
	if err != nil {
		t.Fatal(err)
	}
	if inProj.SessionID != "" {
		t.Fatal("new idea came pre-assigned")
	}
	if all, _ := ib.Ideas(ctx, "", false); len(all) != 2 {
		t.Fatalf(`Ideas("") = %d ideas, want all 2`, len(all))
	}
	if got, err := ib.GetIdea(ctx, inProj.ID); err != nil || !reflect.DeepEqual(got, inProj) {
		t.Fatalf("GetIdea = %+v, %v", got, err)
	}
	if _, err := ib.GetIdea(ctx, "nope"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("GetIdea unknown: %v", err)
	}

	for _, id := range []string{loose.ID, inProj.ID} {
		if err := ib.AssignIdea(ctx, id, "s1"); err != nil {
			t.Fatalf("assign %s: %v", id, err)
		}
		if err := ib.AssignIdea(ctx, id, "s1"); err != nil {
			t.Fatalf("reassign same session: %v", err)
		}
		if err := ib.AssignIdea(ctx, id, "s2"); !errors.Is(err, core.ErrConflict) {
			t.Fatalf("assign to other session: %v", err)
		}
	}
	if err := ib.AssignIdea(ctx, "nope", "s1"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown idea: %v", err)
	}
	if err := ib.AssignIdea(ctx, loose.ID, ""); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("empty session: %v", err)
	}
	if left, _ := ib.Ideas(ctx, "p2", true); len(left) != 0 {
		t.Fatalf("assigned idea still listed as unassigned: %+v", left)
	}
	// 2 adds + 2 assignments.
	if got := bus.topics(); len(got) != 4 || got[3] != core.TopicIdea {
		t.Fatalf("published %v", got)
	}
}

func TestPrioritizeIdea(t *testing.T) {
	ib, _, bus := newInbox()
	ctx := context.Background()
	idea, err := ib.AddIdea(ctx, core.Idea{Text: "offline mode"})
	if err != nil {
		t.Fatal(err)
	}
	n := len(bus.topics())
	for range 2 { // the second changes nothing and publishes nothing
		if err := ib.PrioritizeIdea(ctx, idea.ID, core.PriorityHigh); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := ib.GetIdea(ctx, idea.ID); got.Priority != core.PriorityHigh || len(bus.topics()) != n+1 {
		t.Errorf("idea %+v, published %v", got, bus.topics())
	}
	if err := ib.PrioritizeIdea(ctx, idea.ID, "urgent"); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("unknown priority: %v", err)
	}
}

func TestMoveIdea(t *testing.T) {
	ib, st, bus := newInbox()
	st.projects = []core.Project{{ID: "p1"}, {ID: "p2"}, {ID: "old", Archived: true}}
	ctx := context.Background()
	idea, err := ib.AddIdea(ctx, core.Idea{Text: "offline mode"})
	if err != nil {
		t.Fatal(err)
	}
	n := len(bus.topics())

	if err := ib.MoveIdea(ctx, idea.ID, "p1"); err != nil {
		t.Fatal(err)
	}
	got, _ := ib.GetIdea(ctx, idea.ID)
	if got.ProjectID != "p1" {
		t.Fatalf("project = %q", got.ProjectID)
	}
	bus.mu.Lock()
	last := bus.msgs[len(bus.msgs)-1]
	bus.mu.Unlock()
	if pub, ok := last.Payload.(core.Idea); last.Topic != core.TopicIdea || !ok || pub.ProjectID != "p1" {
		t.Fatalf("published %+v", last)
	}
	if p1, _ := ib.Ideas(ctx, "p1", false); len(p1) != 1 {
		t.Fatalf("p1 ideas = %d", len(p1))
	}
	// Moving to where it already is changes nothing and publishes nothing.
	if err := ib.MoveIdea(ctx, idea.ID, "p1"); err != nil {
		t.Fatal(err)
	}
	if len(bus.topics()) != n+1 {
		t.Fatalf("published %v", bus.topics())
	}
	// Back to unsorted.
	if err := ib.MoveIdea(ctx, idea.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := ib.GetIdea(ctx, idea.ID); got.ProjectID != "" {
		t.Fatalf("project = %q", got.ProjectID)
	}
	for _, p := range []string{"nope", "old"} {
		if err := ib.MoveIdea(ctx, idea.ID, p); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("move to %q: %v", p, err)
		}
	}
	if err := ib.MoveIdea(ctx, "nope", "p1"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown idea: %v", err)
	}
	if err := ib.AssignIdea(ctx, idea.ID, "s1"); err != nil {
		t.Fatal(err)
	}
	if err := ib.MoveIdea(ctx, idea.ID, "p2"); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("move assigned idea: %v", err)
	}
	if got, _ := ib.GetIdea(ctx, idea.ID); got.ProjectID != "" || got.SessionID != "s1" {
		t.Fatalf("idea changed by refused move: %+v", got)
	}
}

func TestValidationIsErrInvalid(t *testing.T) {
	ib, _, bus := newInbox()
	ctx := context.Background()
	if _, err := ib.Ask(ctx, core.Question{Text: "  "}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("empty question: %v", err)
	}
	if _, err := ib.AddIdea(ctx, core.Idea{Text: "\n"}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("empty idea: %v", err)
	}
	q := ask(t, ib)
	if err := ib.Answer(ctx, q.ID, " "); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("empty answer: %v", err)
	}
	if got, _ := ib.Get(ctx, q.ID); got.Answered {
		t.Fatal("empty answer was stored")
	}
	if len(bus.topics()) != 1 {
		t.Fatalf("published %v", bus.topics())
	}
}

func TestAskKeepsPreassignedIDAndTime(t *testing.T) {
	ib, _, _ := newInbox()
	ctx := context.Background()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	q, err := ib.Ask(ctx, core.Question{ID: "q1", AskedAt: at, Text: "ok?", Answered: true, Answer: "smuggled"})
	if err != nil {
		t.Fatal(err)
	}
	if q.ID != "q1" || !q.AskedAt.Equal(at) || q.Answered || q.Answer != "" {
		t.Fatalf("got %+v", q)
	}
	if got, err := ib.Get(ctx, "q1"); err != nil || got.Text != "ok?" {
		t.Fatalf("stored %+v, %v", got, err)
	}
	// Only the empty fields are filled.
	q2, err := ib.Ask(ctx, core.Question{ID: "q2", Text: "and?"})
	if err != nil || q2.ID != "q2" || q2.AskedAt.IsZero() {
		t.Fatalf("got %+v, %v", q2, err)
	}
	q3, err := ib.Ask(ctx, core.Question{AskedAt: at, Text: "then?"})
	if err != nil || q3.ID == "" || !q3.AskedAt.Equal(at) {
		t.Fatalf("got %+v, %v", q3, err)
	}
	// A taken ID must not reopen or rewrite an answered question.
	if err := ib.Answer(ctx, "q1", "yes"); err != nil {
		t.Fatal(err)
	}
	if _, err := ib.Ask(ctx, core.Question{ID: "q1", Text: "other"}); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("reused id: %v", err)
	}
	if got, _ := ib.Get(ctx, "q1"); !got.Answered || got.Text != "ok?" {
		t.Fatalf("question overwritten: %+v", got)
	}
}

func TestConcurrentAssignOneWins(t *testing.T) {
	ib, st, _ := newInbox()
	for i := range 20 {
		st.sessions = append(st.sessions, core.Session{ID: string(rune('a' + i)), State: core.SessionRunning})
	}
	ctx := context.Background()
	idea, _ := ib.AddIdea(ctx, core.Idea{Text: "x"})
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := ib.AssignIdea(ctx, idea.ID, string(rune('a'+i))); err == nil {
				wins.Add(1)
			} else if !errors.Is(err, core.ErrConflict) {
				t.Error(err)
			}
		}()
	}
	waitOrFail(t, &wg)
	if wins.Load() != 1 {
		t.Fatalf("wins = %d", wins.Load())
	}
}

// An idea whose sessions have ended without anything to show can be started
// again, or be marked as done.
func TestStartIdeaAgain(t *testing.T) {
	ctx := context.Background()
	ib, st, _ := newInbox()
	st.sessions = []core.Session{
		{ID: "s1", ProjectID: "p1", State: core.SessionClosed},
		{ID: "s2", ProjectID: "p1", State: core.SessionRunning, HandoffFrom: "s1"},
		{ID: "s3", ProjectID: "p1", State: core.SessionIdle},
	}
	idea, _ := ib.AddIdea(ctx, core.Idea{Text: "x", Done: core.IdeaDoneUser})
	if idea.Done != "" {
		t.Error("a new idea is done")
	}
	if err := ib.FinishIdea(ctx, idea.ID, true); !errors.Is(err, core.ErrConflict) {
		t.Errorf("done before it was started: %v", err)
	}
	if err := ib.AssignIdea(ctx, idea.ID, "s1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := ib.GetIdea(ctx, idea.ID); got.ProjectID != "p1" {
		t.Errorf("started in p1, but in project %q", got.ProjectID)
	}
	// Another session continues it.
	if _, _, err := ib.ClaimIdea(ctx, idea.ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("claimed while its handoff works: %v", err)
	}
	if err := ib.AssignIdea(ctx, idea.ID, "s3"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("assigned while its handoff works: %v", err)
	}
	st.sessions[1].State = core.SessionClosed
	if err := ib.FinishIdea(ctx, idea.ID, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := ib.GetIdea(ctx, idea.ID); got.Done != core.IdeaDoneUser {
		t.Errorf("done = %q", got.Done)
	}
	_, release, err := ib.ClaimIdea(ctx, idea.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := ib.AssignIdea(ctx, idea.ID, "s3"); err != nil {
		t.Fatal(err)
	}
	if got, _ := ib.GetIdea(ctx, idea.ID); got.SessionID != "s3" || got.Done != "" {
		t.Errorf("started again: %+v", got)
	}
}

func TestHoldAndClaimIdea(t *testing.T) {
	ctx := context.Background()
	ib, st, _ := newInbox()
	st.sessions = []core.Session{{ID: "s1", State: core.SessionRunning}}
	idea, err := ib.AddIdea(ctx, core.Idea{ProjectID: "p1", Text: "x", UserID: "u1", Auto: true})
	if err != nil || idea.Auto || idea.UserID != "u1" {
		t.Fatalf("%+v %v", idea, err)
	}
	if err := ib.HoldIdea(ctx, idea.ID, true); err != nil {
		t.Fatal(err)
	}
	got, release, err := ib.ClaimIdea(ctx, idea.ID)
	if err != nil || !got.Hold {
		t.Fatalf("%+v %v", got, err)
	}
	// While a session is being started nobody else starts, moves or holds it.
	if _, _, err := ib.ClaimIdea(ctx, idea.ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("second claim: %v", err)
	}
	if err := ib.MoveIdea(ctx, idea.ID, ""); !errors.Is(err, core.ErrConflict) {
		t.Errorf("move of a claimed idea: %v", err)
	}
	if err := ib.HoldIdea(ctx, idea.ID, false); !errors.Is(err, core.ErrConflict) {
		t.Errorf("hold of a claimed idea: %v", err)
	}
	release()
	release()
	if _, release, err = ib.ClaimIdea(ctx, idea.ID); err != nil {
		t.Fatalf("claim after release: %v", err)
	}
	if err := ib.AssignIdeaAuto(ctx, idea.ID, "s1"); err != nil {
		t.Fatal(err)
	}
	release()
	if got, _ := ib.GetIdea(ctx, idea.ID); !got.Auto || got.SessionID != "s1" {
		t.Errorf("%+v", got)
	}
	if _, _, err := ib.ClaimIdea(ctx, idea.ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("claim of a started idea: %v", err)
	}
	if _, _, err := ib.ClaimIdea(ctx, "nope"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("claim of nothing: %v", err)
	}
}

// Nobody reads the answer to a question of a closed session, or of one whose
// user is blocked.
func TestOpenLeavesOutQuestionsNobodyReads(t *testing.T) {
	ib, st, _ := newInbox()
	ctx := context.Background()
	q := ask(t, ib)
	check := func(what, project string, want int) {
		t.Helper()
		open, err := ib.Open(ctx, project)
		if err != nil || len(open) != want {
			t.Errorf("%s: %d open questions (%v), want %d", what, len(open), err, want)
		}
	}
	barred := ""
	ib.Barred = func(_ context.Context, id string) bool { return id == barred }
	check("idle", "p", 1)
	barred = "s"
	check("its user blocked", "p", 0)
	check("its user blocked, all projects", "", 0)
	barred = ""
	check("its user unblocked", "", 1)

	st.sessions[0].State = core.SessionClosed
	check("closed", "p", 0)
	if got, err := ib.Get(ctx, q.ID); err != nil || got.Answered {
		t.Errorf("the question of a closed session: %+v, %v", got, err)
	}

	// Handed over twice: the last session answers for the first.
	st.sessions = append(st.sessions,
		core.Session{ID: "s2", ProjectID: "p", HandoffFrom: "s", State: core.SessionClosed},
		core.Session{ID: "s3", ProjectID: "p", HandoffFrom: "s2", State: core.SessionRunning})
	check("continued", "p", 1)
	barred = "s3"
	check("continued for a blocked user", "p", 0)
	barred = ""
	st.sessions[2].State = core.SessionClosed
	check("the last one closed", "", 0)

	st.sessions = nil
	check("deleted", "", 0)
}

// A page that did not hear whether its answer arrived sends it again.
func TestAnswerSentAgain(t *testing.T) {
	ib, _, _ := newInbox()
	ctx := core.WithRequestKey(context.Background(), "k")
	q := ask(t, ib)
	for range 2 {
		if err := ib.Answer(ctx, q.ID, "yes"); err != nil {
			t.Fatal(err)
		}
	}
	if err := ib.Answer(ctx, q.ID, "no"); !errors.Is(err, core.ErrConflict) {
		t.Errorf("another answer: %v", err)
	}
}

func TestEditAndRemoveIdea(t *testing.T) {
	ctx := context.Background()
	ib, st, bus := newInbox()
	now := time.Now()
	ib.now = func() time.Time { return now }
	st.sessions = []core.Session{{ID: "s1", State: core.SessionClosed}}
	idea, err := ib.AddIdea(ctx, core.Idea{ProjectID: "p1", Text: "x", UserID: "u1", Hold: true, Priority: core.PriorityHigh})
	if err != nil {
		t.Fatal(err)
	}
	// While it is open in an editor it does not start by itself.
	if err := ib.EditingIdea(ctx, idea.ID, true); err != nil || !ib.IdeaInEdit(idea.ID) {
		t.Fatalf("editing: %v", err)
	}
	now = now.Add(editLease + time.Second)
	if ib.IdeaInEdit(idea.ID) {
		t.Error("an editor nobody heard of again keeps the idea for ever")
	}
	files := []core.Attachment{{Name: "a.png", Size: 1}}
	got, err := ib.EditIdea(ctx, idea.ID, "u2", " y ", files)
	if err != nil || got.Text != "y" || got.UserID != "u2" || len(got.Files) != 1 || !got.Hold || got.Priority != core.PriorityHigh || !got.CreatedAt.Equal(idea.CreatedAt) {
		t.Fatalf("%+v %v", got, err)
	}
	if stored, _ := ib.GetIdea(ctx, idea.ID); stored.Text != "y" {
		t.Errorf("stored %+v", stored)
	}
	if len(got.Earlier) != 1 || got.Earlier[0].UserID != idea.UserID || got.Earlier[0].Text != idea.Text {
		t.Errorf("who wrote it first is lost: %+v", got.Earlier)
	}
	if _, err := ib.EditIdea(ctx, idea.ID, "u2", " ", nil); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("empty text: %v", err)
	}
	refused := func(when string) {
		t.Helper()
		if _, err := ib.EditIdea(ctx, idea.ID, "u2", "z", nil); !errors.Is(err, core.ErrConflict) {
			t.Errorf("%s: edit: %v", when, err)
		}
		if err := ib.RemoveIdea(ctx, idea.ID); !errors.Is(err, core.ErrConflict) {
			t.Errorf("%s: remove: %v", when, err)
		}
		if err := ib.EditingIdea(ctx, idea.ID, true); !errors.Is(err, core.ErrConflict) {
			t.Errorf("%s: editing: %v", when, err)
		}
	}
	_, release, err := ib.ClaimIdea(ctx, idea.ID)
	if err != nil {
		t.Fatal(err)
	}
	refused("while a session is being started")
	release()
	if err := ib.RemoveIdea(ctx, idea.ID); err != nil {
		t.Fatal(err)
	}
	if topics := bus.topics(); topics[len(topics)-1] != core.TopicIdeaRemoved {
		t.Errorf("published %v", topics)
	}
	if _, _, err := ib.ClaimIdea(ctx, idea.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("a removed idea can be started: %v", err)
	}
	if err := ib.RemoveIdea(ctx, idea.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("removed twice: %v", err)
	}
	if idea, err = ib.AddIdea(ctx, core.Idea{ProjectID: "p1", Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := ib.AssignIdea(ctx, idea.ID, "s1"); err != nil {
		t.Fatal(err)
	}
	refused("after its session ended")
}
