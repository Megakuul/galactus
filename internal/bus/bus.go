// Package bus is the in-process implementation of core.Bus.
package bus

import (
	"sync"

	"github.com/megakuul/galactus/internal/core"
)

type sub struct {
	ch     chan core.Message
	topics map[string]bool
}

type Bus struct {
	mu   sync.RWMutex
	subs map[*sub]struct{}
}

func New() *Bus { return &Bus{subs: map[*sub]struct{}{}} }

var _ core.Bus = (*Bus)(nil)

func (b *Bus) Publish(topic string, payload any) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for s := range b.subs {
		if len(s.topics) > 0 && !s.topics[topic] {
			continue
		}
		select {
		case s.ch <- core.Message{Topic: topic, Payload: payload}:
		default: // slow subscriber: drop
		}
	}
}

func (b *Bus) Subscribe(topics ...string) (<-chan core.Message, func()) {
	s := &sub{ch: make(chan core.Message, 256), topics: map[string]bool{}}
	for _, t := range topics {
		s.topics[t] = true
	}
	b.mu.Lock()
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	var once sync.Once
	return s.ch, func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs, s)
			b.mu.Unlock()
			close(s.ch)
		})
	}
}
