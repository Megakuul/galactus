package session

import (
	"context"
	"slices"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// watchQuestions keeps sessions in state "waiting" while their agent is
// blocked in `galactus ask`, not while it works on after `--no-wait`. The inbox announces questions on the bus; the
// bus may drop messages, so working sessions are also re-checked now and
// then.
func (m *Manager) watchQuestions(poll time.Duration) {
	defer m.wg.Done()
	ch, cancel := m.deps.Bus.Subscribe(core.TopicQuestion)
	defer cancel()
	tick := time.NewTicker(poll)
	defer tick.Stop()
	for {
		select {
		case <-m.stop:
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			var sessionID string
			answered := false
			switch q := msg.Payload.(type) {
			case core.Question:
				sessionID, answered = q.SessionID, q.Answered
			case *core.Question:
				if q != nil {
					sessionID, answered = q.SessionID, q.Answered
				}
			}
			if answered {
				m.wakeFollowUps()
			}
			if r := m.lookup(sessionID); r != nil {
				r.checkQuestions()
			}
		case <-tick.C:
			m.mu.Lock()
			runs := make([]*run, 0, len(m.runs))
			for _, r := range m.runs {
				runs = append(runs, r)
			}
			m.mu.Unlock()
			for _, r := range runs {
				r.checkQuestions()
			}
		}
	}
}

func (r *run) checkQuestions() {
	select {
	case <-r.ready:
	default:
		return
	}
	if r.err != nil {
		return
	}
	r.mu.Lock()
	working := r.turn != nil && r.meta.Pause == nil
	projectID := r.s.ProjectID
	r.mu.Unlock()
	if !working {
		return
	}
	ac, ok := r.m.deps.AgentSocket.(askingCalls)
	open := false
	if !ok || ac.Asking(r.id) { // else it did not ask, or asked and works on
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		questions, err := r.m.deps.Store.ListQuestions(ctx, projectID, true)
		if err != nil {
			return
		}
		open = slices.ContainsFunc(questions, func(q core.Question) bool { return q.SessionID == r.id && !q.Answered })
	}
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.mu.Lock()
	working = r.turn != nil && r.meta.Pause == nil
	changed := r.waiting != open
	if working {
		r.waiting = open
	}
	r.mu.Unlock()
	if !working || !changed {
		return
	}
	if open {
		r.setState(core.SessionWaiting, "the agent asked a question and waits for the answer")
	} else {
		r.setState(core.SessionRunning, "the question was answered")
	}
}
