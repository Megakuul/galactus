package inbox

import (
	"context"
	"slices"
	"sync"

	"github.com/megakuul/galactus/internal/core"
)

// fakeStore is an in-memory core.Store with the methods the inbox uses. The
// embedded nil interface makes any other method panic.
type fakeStore struct {
	core.Store
	mu        sync.Mutex
	questions map[string]core.Question
	ideas     map[string]core.Idea
	projects  []core.Project
	sessions  []core.Session
}

func newFakeStore() *fakeStore {
	return &fakeStore{questions: map[string]core.Question{}, ideas: map[string]core.Idea{}}
}

func (s *fakeStore) PutQuestion(_ context.Context, q core.Question) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	q.Options = slices.Clone(q.Options)
	s.questions[q.ID] = q
	return nil
}

func (s *fakeStore) GetQuestion(_ context.Context, id string) (core.Question, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.questions[id]
	if !ok {
		return q, core.ErrNotFound
	}
	q.Options = slices.Clone(q.Options)
	return q, nil
}

func (s *fakeStore) ListQuestions(_ context.Context, projectID string, openOnly bool) ([]core.Question, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.Question
	for _, q := range s.questions {
		if (projectID == "" || q.ProjectID == projectID) && !(openOnly && q.Answered) {
			out = append(out, q)
		}
	}
	return out, nil
}

func (s *fakeStore) PutIdea(_ context.Context, i core.Idea) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ideas[i.ID] = i
	return nil
}

func (s *fakeStore) DeleteIdea(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.ideas[id]; !ok {
		return core.ErrNotFound
	}
	delete(s.ideas, id)
	return nil
}

func (s *fakeStore) ListIdeas(_ context.Context, projectID string, unassignedOnly bool) ([]core.Idea, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.Idea
	for _, i := range s.ideas {
		if (projectID == "" || i.ProjectID == projectID) && !(unassignedOnly && i.SessionID != "") {
			out = append(out, i)
		}
	}
	return out, nil
}

func (s *fakeStore) GetIdea(_ context.Context, id string) (core.Idea, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, ok := s.ideas[id]
	if !ok {
		return i, core.ErrNotFound
	}
	return i, nil
}

func (s *fakeStore) GetProject(_ context.Context, id string) (core.Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.projects {
		if p.ID == id {
			return p, nil
		}
	}
	return core.Project{}, core.ErrNotFound
}

type fakeBus struct {
	mu   sync.Mutex
	msgs []core.Message
}

func (b *fakeBus) Publish(topic string, payload any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.msgs = append(b.msgs, core.Message{Topic: topic, Payload: payload})
}

func (b *fakeBus) Subscribe(...string) (<-chan core.Message, func()) { panic("not used") }

func (b *fakeBus) topics() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, m := range b.msgs {
		out = append(out, m.Topic)
	}
	return out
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

func (s *fakeStore) GetSession(_ context.Context, id string) (core.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range s.sessions {
		if x.ID == id {
			return x, nil
		}
	}
	return core.Session{}, core.ErrNotFound
}
