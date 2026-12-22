package session

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
)

// coalescer joins the streaming pieces of a session into at most one batch
// per interval. A CLI emits a line per token; a phone on a slow link gets
// the same text in a few larger events.
type coalescer struct {
	interval time.Duration
	publish  func([]agent.Delta)

	mu      sync.Mutex
	pending []agent.Delta
	last    time.Time
	timer   *time.Timer
	stopped bool
}

func newCoalescer(interval time.Duration, publish func([]agent.Delta)) *coalescer {
	return &coalescer{interval: interval, publish: publish}
}

func sameStream(a, b agent.Delta) bool {
	if a.Thinking != b.Thinking || a.Parent != b.Parent || (a.Tool == nil) != (b.Tool == nil) {
		return false
	}
	return a.Tool == nil || a.Tool.ID == b.Tool.ID
}

func (c *coalescer) add(d agent.Delta) {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	if n := len(c.pending); n > 0 && sameStream(c.pending[n-1], d) {
		c.pending[n-1].Text += d.Text
	} else {
		c.pending = append(c.pending, d)
	}
	wait := c.interval - time.Since(c.last)
	if wait > 0 {
		if c.timer == nil {
			c.timer = time.AfterFunc(wait, c.flush)
		}
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	c.flush()
}

// flush publishes what is pending now.
func (c *coalescer) flush() {
	c.mu.Lock()
	batch := c.pending
	c.pending = nil
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	if len(batch) > 0 {
		c.last = time.Now()
	}
	// Published under the lock: batches must reach the bus in order.
	if len(batch) > 0 {
		c.publish(batch)
	}
	c.mu.Unlock()
}

func (c *coalescer) stop() {
	c.flush()
	c.mu.Lock()
	c.stopped = true
	c.mu.Unlock()
}

// publishDeltas puts streaming pieces on the bus. They are not stored and
// have no sequence number; the complete message follows as a stored event.
func (r *run) publishDeltas(batch []agent.Delta) {
	now := time.Now()
	for _, d := range batch {
		data := map[string]any{"text": d.Text, "thinking": d.Thinking}
		if d.Tool != nil {
			// A tool call the model is writing: shown as soon as its name
			// is known; text carries pieces of its input as JSON text.
			data["tool"] = d.Tool
		}
		if d.Parent != "" {
			data["parent_tool_use_id"] = d.Parent
		}
		b, err := json.Marshal(data)
		if err != nil {
			continue
		}
		r.m.deps.Bus.Publish(core.TopicSessionDelta, core.Event{SessionID: r.id, Time: now, Kind: core.EventDelta, Data: b})
	}
}
