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
