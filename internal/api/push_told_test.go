package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func init() {
	loadPresent = func(s *Server, _ context.Context) (present, error) {
		st, ok := s.deps.Store.(*fakeStore)
		if !ok {
			return present{}, nil
		}
		st.mu.Lock()
		defer st.mu.Unlock()
		if st.device != nil { // see pushEnv
			s.push.client, s.push.allowInsecureEndpoint = st.device, true
		}
		return st.present, nil
	}
}

// restarted is the environment of the next galactusd on the same store, with
// the same device.
func restarted(t *testing.T, e *env, b *browser, now present) *env {
	t.Helper()
	_ = e.srv.Close()
	e.store.mu.Lock()
	e.store.present, e.store.device = now, b.ts.Client()
	e.store.mu.Unlock()
	next := newEnv(t, func(s *envSetup) { s.deps.Store = e.store })
	next.store = e.store
	return next
}

// What happened while Galactus was down, or before anything listened, is told
// at the start, and nothing a second time.
func TestPushOverRestart(t *testing.T) {
	defer func(old []time.Duration) { pushRetries = old }(pushRetries)
	pushRetries = []time.Duration{20 * time.Millisecond}
	e, b := pushEnv(t)
	q := core.Question{ID: "q1", ProjectID: "p1", Text: "Which one?"}
	limited := core.Session{ID: "s1", ProjectID: "p1", Title: "Add login", State: core.SessionLimited}
	failed := core.Deployment{ID: "d1", ProjectID: "p1", ClusterID: "c1", State: core.DeployFailed, EndedAt: time.Now()}
	lost := core.Account{ID: "a1", Label: "main", NeedsLogin: true}
	e.bus.Publish(core.TopicQuestion, q)
	b.next("question")
	e.bus.Publish(core.TopicSessionState, limited)
	b.next("limited")
	eventuallyTold(t, e, 2)

	now := present{questions: []core.Question{q}, sessions: []core.Session{limited, {ID: "s2", State: core.SessionIdle}}}
	e = restarted(t, e, b, now)
	b.none("a restart alone")
	e.bus.Publish(core.TopicSessionState, limited)
	b.none("the same state again")

	// All of this happened with nobody listening.
	limited.State = core.SessionRunning
	now = present{
		questions:   []core.Question{{ID: "q2", ProjectID: "p1", Text: "And now?"}},
		sessions:    []core.Session{limited, {ID: "s2", State: core.SessionFailed}},
		deployments: []core.Deployment{failed, {ID: "d0", ProjectID: "p1", ClusterID: "c1", State: core.DeployLive, EndedAt: time.Now()}},
		accounts:    []core.Account{lost},
	}
	b.status.Store(http.StatusServiceUnavailable) // and the push service has a bad moment
	e = restarted(t, e, b, now)
	for range 4 {
		b.next("anything")
	}
	b.status.Store(http.StatusCreated)
	got := map[string]bool{}
	for range 4 {
		p, _ := b.next("what was missed")
		got[p.Tag] = true
	}
	for _, tag := range []string{"question-q2", "session-s2", "deployment-d1", "login-a1"} {
		if !got[tag] {
			t.Errorf("not told: %s (got %v)", tag, got)
		}
	}
	eventuallyTold(t, e, 4)

	// A later deployment made the failure good: neither is news.
	now.deployments = append([]core.Deployment{{ID: "d2", ProjectID: "p1", ClusterID: "c1", State: core.DeployLive, EndedAt: time.Now()}}, now.deployments...)
	e = restarted(t, e, b, now)
	eventuallyTold(t, e, 3)
	e = restarted(t, e, b, now)
	b.none("restarts without news")
}

// Galactus that has just learnt to remember tells nobody about old matters.
func TestPushFirstStartIsQuiet(t *testing.T) {
	e, b := pushEnv(t)
	e.store.mu.Lock()
	delete(e.store.kv[nsPush], keyTold)
	e.store.mu.Unlock()
	restarted(t, e, b, present{sessions: []core.Session{{ID: "s9", State: core.SessionFailed}}, accounts: []core.Account{{ID: "a1", NeedsLogin: true}}})
	b.none("what was there before")
}

func eventuallyTold(t *testing.T, e *env, n int) {
	t.Helper()
	have := 0
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		all, _ := e.store.KVList(context.Background(), nsPushTold)
		if have = len(all); have == n {
			return
		}
	}
	t.Fatalf("%d notifications on record, want %d", have, n)
}

// The present is put together from what the services have.
func TestPresent(t *testing.T) {
	e := newEnv(t)
	now, err := e.srv.present(context.Background())
	if err != nil || len(now.questions) == 0 || len(now.sessions) == 0 || len(now.accounts) == 0 || len(now.deployments) == 0 {
		t.Errorf("%+v, %v", now, err)
	}
}
