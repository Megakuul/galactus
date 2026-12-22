package main

import (
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// TestPause: the demo pauses a working session, keeps what is sent to it and
// continues when resumed, like the real session manager.
func TestPause(t *testing.T) {
	h := demo(t)
	h.want(200, "POST", "/sessions/showcase-claude/pause", nil, nil)
	if st := h.session("showcase-claude").State; st != core.SessionPaused {
		t.Fatalf("state %s", st)
	}
	h.want(200, "POST", "/sessions/showcase-claude/messages", map[string]any{"text": "later", "now": true}, nil)
	if ss := h.session("showcase-claude"); ss.State != core.SessionPaused || ss.QueuedMessages != 1 {
		t.Fatalf("a paused session took a message: %+v", ss)
	}
	h.want(200, "POST", "/sessions/showcase-claude/resume", nil, nil)
	if st := h.session("showcase-claude").State; st != core.SessionRunning {
		t.Fatalf("state %s after the resume", st)
	}
	h.want(409, "POST", "/sessions/showcase-claude/resume", nil, nil)
}

// TestLimitedQueue: a message to a limited session waits until the limit
// lifts or the user has it tried now.
func TestLimitedQueue(t *testing.T) {
	h := demo(t)
	h.want(200, "POST", "/sessions/limited/messages", map[string]any{"text": "later"}, nil)
	if ss := h.session("limited"); ss.State != core.SessionLimited || ss.QueuedMessages != 1 {
		t.Fatalf("a limited session took a message: %+v", ss)
	}
	h.want(200, "POST", "/sessions/limited/resume", nil, nil)
	if ss := h.session("limited"); ss.State != core.SessionRunning || ss.QueuedMessages != 0 {
		t.Fatalf("after the resume: %+v", ss)
	}
}
