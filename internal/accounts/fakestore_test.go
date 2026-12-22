package accounts

import (
	"context"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// fakeStore is an in-memory core.Store with the methods the pool uses. The
// embedded nil interface makes any other method panic, which flags an
// unexpected dependency in a test.
type fakeStore struct {
	core.Store
	mu       sync.Mutex
	accounts map[string]core.Account
	sessions map[string]core.Session
}

func newFakeStore() *fakeStore {
	return &fakeStore{accounts: map[string]core.Account{}, sessions: map[string]core.Session{}}
}

func (s *fakeStore) PutAccount(_ context.Context, a core.Account) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accounts[a.ID] = a
	return nil
}

func (s *fakeStore) GetAccount(_ context.Context, id string) (core.Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.accounts[id]
	if !ok {
		return a, core.ErrNotFound
	}
	return a, nil
}

func (s *fakeStore) ListAccounts(context.Context) ([]core.Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]core.Account, 0, len(s.accounts))
	for _, a := range s.accounts {
		out = append(out, a)
	}
	return out, nil
}

func (s *fakeStore) DeleteAccount(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.accounts[id]; !ok {
		return core.ErrNotFound
	}
	delete(s.accounts, id)
	return nil
}

func (s *fakeStore) PutSession(_ context.Context, x core.Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[x.ID] = x
	return nil
}

func (s *fakeStore) ListSessions(_ context.Context, projectID string) ([]core.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.Session
	for _, x := range s.sessions {
		if projectID == "" || x.ProjectID == projectID {
			out = append(out, x)
		}
	}
	return out, nil
}

// fakeBus records publications.
type fakeBus struct {
	mu   sync.Mutex
	msgs []core.Message
}

func (b *fakeBus) Publish(topic string, payload any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.msgs = append(b.msgs, core.Message{Topic: topic, Payload: payload})
}

func (b *fakeBus) Subscribe(...string) (<-chan core.Message, func()) {
	panic("not used")
}

func (b *fakeBus) last() (core.Message, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.msgs) == 0 {
		return core.Message{}, 0
	}
	return b.msgs[len(b.msgs)-1], len(b.msgs)
}

// fakeClock is the pool's clock and timer. Timers do not fire by themselves;
// fire runs those that are due at the current time.
type fakeClock struct {
	mu     sync.Mutex
	t      time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	at      time.Time
	f       func()
	stopped bool
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

func (c *fakeClock) afterFunc(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	ft := &fakeTimer{at: c.t.Add(d), f: f}
	c.timers = append(c.timers, ft)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		was := !ft.stopped
		ft.stopped = true
		return was
	}
}

// armed returns the times of the timers that are neither stopped nor fired.
func (c *fakeClock) armed() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []time.Time
	for _, ft := range c.timers {
		if !ft.stopped {
			out = append(out, ft.at)
		}
	}
	return out
}

// fire runs the due timers, as the runtime would.
func (c *fakeClock) fire() int {
	c.mu.Lock()
	var due []*fakeTimer
	for _, ft := range c.timers {
		if !ft.stopped && !ft.at.After(c.t) {
			ft.stopped = true
			due = append(due, ft)
		}
	}
	c.mu.Unlock()
	for _, ft := range due {
		ft.f()
	}
	return len(due)
}

func (b *fakeBus) all() []core.Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]core.Message(nil), b.msgs...)
}
