package session

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

type pushingProjects struct {
	*fakeProjects
	mu    sync.Mutex
	calls int
	res   core.PushResult
	err   error
}

func (p *pushingProjects) AutoPush(_ context.Context, projectID, checkout string) (core.PushResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	return p.res, p.err
}

func (p *pushingProjects) answer(res core.PushResult, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.res, p.err = res, err
}

// TestAutoPush: every turn ends with a push, and what came of it is told,
// an obstacle that stays only once.
func TestAutoPush(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	pp := &pushingProjects{fakeProjects: h.projects}
	h.m.deps.Projects = pp // no session is running yet
	pp.answer(core.PushResult{Branch: "work/x", Commits: 2}, nil)
	s := h.start(core.StartSession{Prompt: "say:hello"})
	h.waitEvent(s.ID, 0, core.EventState, "pushed 2 commit(s) to work/x")

	turn := func() {
		t.Helper()
		mark := h.lastSeq(s.ID)
		pp.mu.Lock()
		before := pp.calls
		pp.mu.Unlock()
		h.send(s.ID, "say:more")
		h.waitEvent(s.ID, mark, core.EventAssistant, "more")
		h.waitState(s.ID, core.SessionIdle)
		r := h.m.lookup(s.ID)
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			pp.mu.Lock()
			pushed := pp.calls > before
			pp.mu.Unlock()
			r.mu.Lock()
			busy := r.pushing
			r.mu.Unlock()
			if pushed && !busy {
				return
			}
			if time.Now().After(end) {
				t.Fatal("the turn ended without a push")
			}
		}
	}
	pp.answer(core.PushResult{Branch: "work/x", Commits: 1, HeldBy: 3}, nil)
	turn()
	turn()
	h.waitEvent(s.ID, 0, core.EventState, "pull request #3 is open")
	if n := h.count(s.ID, core.EventState, "pull request #3 is open"); n != 1 {
		t.Errorf("told %d times", n)
	}
	pp.answer(core.PushResult{}, errors.New("token expired"))
	turn()
	h.waitEvent(s.ID, 0, core.EventState, "could not be pushed to GitHub: token expired")
	if got, _ := h.m.Get(ctx, s.ID); got.State != core.SessionIdle {
		t.Errorf("a failed push must not touch the session: %s", got.State)
	}
}

// TestPushThatEndsGalactusd: a push that galactusd does not survive is
// repeated a few times and then left to the session's next turn.
func TestPushThatEndsGalactusd(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	s := h.start(core.StartSession{Prompt: "say:one"})
	h.waitState(s.ID, core.SessionIdle)
	pp := &pushingProjects{fakeProjects: h.projects}
	h.projectsDep = pp
	pp.answer(core.PushResult{Branch: "work/x", Commits: 1}, nil)

	// What a galactusd leaves behind that ended during its nth push.
	crashed := func(n int) {
		h.shutdown(h.m)
		if err := h.m.changeMeta(ctx, s.ID, func(m *sessionMeta) { m.Unpushed, m.PushStarts = true, n }); err != nil {
			t.Fatal(err)
		}
		pp.mu.Lock()
		pp.calls = 0
		pp.mu.Unlock()
		h.open()
	}
	pushed := func() int { pp.mu.Lock(); defer pp.mu.Unlock(); return pp.calls }
	settled := func() {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if meta, _ := h.m.loadMeta(ctx, s.ID); !meta.Unpushed && meta.PushStarts == 0 {
				return
			}
			if time.Now().After(end) {
				t.Fatal("the count of pushes stays")
			}
		}
	}
	crashed(maxPushStarts - 1)
	settled()
	if n := pushed(); n != 1 {
		t.Fatalf("a push cut off was repeated %d times", n)
	}
	crashed(maxPushStarts)
	h.waitEvent(s.ID, 0, core.EventState, "are not pushed to GitHub for now")
	settled()
	time.Sleep(200 * time.Millisecond)
	if n := pushed(); n != 0 {
		t.Errorf("a push that ends galactusd was made again")
	}
	h.send(s.ID, "say:more")
	h.waitEvent(s.ID, 0, core.EventAssistant, `"more"`)
	for end := time.Now().Add(10 * time.Second); pushed() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the next turn did not push")
		}
	}
}

// The count is on disk before the push begins, or a crash would lose it.
func TestPushIsCountedBefore(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	bp := &blockedPush{fakeProjects: h.projects, begun: make(chan struct{}, 1), end: make(chan struct{})}
	h.m.deps.Projects = bp
	s := h.start(core.StartSession{Prompt: "say:one"})
	select {
	case <-bp.begun:
	case <-time.After(20 * time.Second):
		t.Fatal("no push")
	}
	meta, err := h.m.loadMeta(ctx, s.ID)
	close(bp.end)
	if err != nil || !meta.Unpushed || meta.PushStarts != 1 {
		t.Errorf("during the push: %v %d %v", meta.Unpushed, meta.PushStarts, err)
	}
}

type blockedPush struct {
	*fakeProjects
	begun, end chan struct{}
}

func (p *blockedPush) AutoPush(context.Context, string, string) (core.PushResult, error) {
	select {
	case p.begun <- struct{}{}:
	default:
	}
	<-p.end
	return core.PushResult{}, nil
}
