package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// A request whose answer got lost is sent again and is not done again, also by
// the next galactusd; another request is, and so is one that failed.
func TestOnce(t *testing.T) {
	e := newEnv(t).login()
	calls := func(what string) int { return strings.Count(strings.Join(e.rec.calls, "\n"), what) }
	do := func(key string) {
		t.Helper()
		wantStatus(t, e.do("POST", "/api/v1/sessions/s1/interrupt", "", header("Idempotency-Key", key)), 200)
	}
	do("one")
	do("one")
	e.srv.answering = keyLocks{} // only the store lasts
	do("one")
	if n := calls("Sessions.Interrupt s1"); n != 1 {
		t.Errorf("interrupted %d times", n)
	}
	do("two")
	if n := calls("Sessions.Interrupt s1"); n != 2 {
		t.Errorf("the second click: %d", n)
	}
	wantStatus(t, e.do("POST", "/api/v1/sessions/s1/close", "", header("Idempotency-Key", "one")), 200)
	if n := calls("Sessions.Close s1"); n != 1 {
		t.Errorf("the key is the request's own: closed %d times", n)
	}
	if n := len(e.srv.answering.m); n != 0 {
		t.Errorf("%d locks left", n)
	}
}

// closing has the state of a real session.
type closing struct {
	core.Sessions
	state  core.SessionState
	closed int
}

func (c *closing) Get(context.Context, string) (core.Session, error) {
	return core.Session{ID: "s1", State: c.state}, nil
}

func (c *closing) Close(context.Context, string) error {
	c.closed++
	c.state = core.SessionClosed
	return nil
}

// Closing twice discards the working tree. galactusd died after the session was
// closed and before the answer was remembered.
func TestCloseAgain(t *testing.T) {
	c := &closing{state: core.SessionIdle}
	s := &Server{deps: Deps{Store: newFakeStore(), Sessions: c}}
	click := func(key string) {
		t.Helper()
		if err := s.closeOnce(core.WithRequestKey(context.Background(), key), "s1"); err != nil {
			t.Fatal(err)
		}
	}
	click("close")
	click("close")
	if c.closed != 1 {
		t.Fatalf("closed %d times", c.closed)
	}
	click("discard")
	click("discard") // it may not have got that far
	if c.closed != 3 {
		t.Errorf("the tree is not discarded on request: %d", c.closed)
	}
}

// Whoever deletes a project has no right to it afterwards, and hears all the
// same that it worked; also when the first request ended with galactusd.
func TestDeleteProjectAgain(t *testing.T) {
	for _, crash := range []bool{false, true} {
		e := newEnv(t).login()
		gone := &goneProjects{Projects: e.srv.deps.Projects}
		e.srv.deps.Projects = gone
		do := func() string {
			return wantStatus(t, e.do("POST", "/api/v1/projects/p1/delete", `{"confirm":"slug-p1"}`, header("Idempotency-Key", "k")), 200)
		}
		do()
		gone.gone = true
		if crash {
			e.store.kv[nsAnswered] = nil
		}
		do()
		if n := strings.Count(strings.Join(e.rec.calls, "\n"), "DeleteProject p1"); n != 1 {
			t.Errorf("crash %v: deleted %d times", crash, n)
		}
		wantStatus(t, e.do("POST", "/api/v1/projects/p1/delete", `{"confirm":"slug-p1"}`, header("Idempotency-Key", "k2")), 404)
	}
}

type goneProjects struct {
	core.Projects
	gone bool
}

func (p *goneProjects) Get(ctx context.Context, id string) (core.Project, error) {
	if p.gone {
		return core.Project{}, core.ErrNotFound
	}
	return p.Projects.Get(ctx, id)
}

// What a stop cuts off is told to be sent again, if Galactus will know it.
func TestCutOffByStop(t *testing.T) {
	s := &Server{log: slog.New(slog.DiscardHandler)}
	cut := fmt.Errorf("looking: %w", context.Canceled)
	ask := func(key string) int {
		r := httptest.NewRequest("POST", "/", nil)
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
		w := httptest.NewRecorder()
		s.writeErr(w, r, cut)
		return w.Code
	}
	if ask("k") != 499 {
		t.Error("not stopping")
	}
	s.Stopping()
	if ask("k") != 503 || ask("") != 499 {
		t.Errorf("%d %d", ask("k"), ask(""))
	}
	// A connection to a server that the stop closed.
	cut = fmt.Errorf("%w: first contact failed: EOF", core.ErrInvalid)
	if ask("k") != 503 || ask("") != 400 {
		t.Errorf("%d %d", ask("k"), ask(""))
	}
}
