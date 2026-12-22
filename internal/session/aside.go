package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
)

// A side question is asked of a branch of the session's conversation: a copy
// that knows everything said so far, cannot change the working tree, and is
// thrown away when its window closes. The session itself never hears of it:
// nothing is queued, stored as an event, or interrupted.

// maxAsides bounds the branches of one session that are open at a time.
const maxAsides = 4

// AsideEvent is one piece of the answer to a side question.
type AsideEvent = core.AsideEvent

type aside struct {
	ref  string
	busy bool
	// created: the branch exists at the CLI (its first question got an answer).
	created bool
	kill    func()
}

type asides struct {
	mu   sync.Mutex
	open map[string]*aside
}

// Aside asks question on the side of the session and reports the answer
// through emit, which is called from this goroutine only. asideID is empty
// for a new branch and the ID an earlier call reported for a follow-up. It
// returns when the answer is complete, the question failed (also reported
// through emit) or ctx ended, which stops the answer.
func (m *Manager) Aside(ctx context.Context, sessionID, asideID, question string, emit func(AsideEvent)) error {
	if strings.TrimSpace(question) == "" {
		return fmt.Errorf("%w: empty question", core.ErrInvalid)
	}
	r, err := m.active(ctx, sessionID)
	if err != nil {
		return err
	}
	asider, ok := r.adapter.(agent.Asider)
	if !ok {
		return fmt.Errorf("%w: side questions are not available for %s sessions yet: its CLI cannot branch a conversation", core.ErrInvalid, r.adapter.Kind())
	}
	if st := r.session().State; st == core.SessionClosed {
		return fmt.Errorf("%w: the session is closed", core.ErrConflict)
	}

	r.asides.mu.Lock()
	if r.asides.open == nil {
		r.asides.open = map[string]*aside{}
	}
	a := r.asides.open[asideID]
	switch {
	case asideID != "" && a == nil:
		r.asides.mu.Unlock()
		return fmt.Errorf("side question %q: %w (its window was closed, or galactusd was restarted)", asideID, core.ErrNotFound)
	case a != nil && a.busy:
		r.asides.mu.Unlock()
		return fmt.Errorf("%w: the previous question in this window is still being answered", core.ErrConflict)
	case a == nil && len(r.asides.open) >= maxAsides:
		r.asides.mu.Unlock()
		return fmt.Errorf("%w: %d side windows are open for this session; close one first", core.ErrConflict, maxAsides)
	case a == nil:
		a = &aside{ref: asider.NewAsideRef()}
		r.asides.open[a.ref] = a
	}
	a.busy = true
	first := !a.created
	r.asides.mu.Unlock()
	defer func() {
		r.asides.mu.Lock()
		a.busy, a.kill = false, nil
		r.asides.mu.Unlock()
	}()

	cmd, err := asider.Aside(r.agentSession(), a.ref, first, question)
	if err != nil {
		r.dropAside(asider, a)
		return fmt.Errorf("%w: %v", core.ErrConflict, err)
	}
	r.syncCredentials()
	p, err := m.sb.Start(r.spec(cmd.Argv, cmd.Env, nil))
	if err != nil {
		r.dropAside(asider, a)
		return err
	}
	r.asides.mu.Lock()
	a.kill = p.Kill
	r.asides.mu.Unlock()
	emit(AsideEvent{Aside: a.ref})

	go func() {
		if len(cmd.Stdin) > 0 {
			_, _ = p.Stdin().Write(cmd.Stdin)
		}
		p.Stdin().Close()
	}()
	gone := make(chan struct{})
	defer close(gone)
	go func() {
		select {
		case <-ctx.Done():
		case <-r.stopped:
		case <-gone:
			return
		}
		p.Kill()
	}()

	var stderr strings.Builder
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_ = agent.ReadLines(p.Stderr(), 64<<10, func(line []byte, _ bool) {
			if stderr.Len() < 4<<10 {
				stderr.Write(line)
				stderr.WriteByte('\n')
			}
		})
	}()

	parser := r.adapter.NewParser()
	var end *agent.TurnEnd
	answered := false
	handle := func(out agent.Output) {
		for _, d := range out.Deltas {
			if d.Tool == nil && !d.Thinking && d.Parent == "" && d.Text != "" {
				emit(AsideEvent{Delta: d.Text})
			}
		}
		for _, e := range out.Events {
			var d struct {
				Text   string          `json:"text"`
				Name   string          `json:"name"`
				Input  json.RawMessage `json:"input"`
				Parent string          `json:"parent_tool_use_id"`
			}
			_ = json.Unmarshal(e.Data, &d)
			switch {
			case d.Parent != "":
			case e.Kind == core.EventAssistant && strings.TrimSpace(d.Text) != "":
				answered = true
				emit(AsideEvent{Text: d.Text})
			case e.Kind == core.EventToolUse:
				emit(AsideEvent{Step: asideStep(d.Name, d.Input)})
			}
		}
		if out.Usage != nil {
			r.reportUsage(*out.Usage)
		}
		if out.Turn != nil && end == nil {
			end = out.Turn
		}
	}
	_ = agent.ReadLines(p.Stdout(), agent.MaxLine, func(line []byte, truncated bool) {
		if len(line) == 0 || truncated {
			return
		}
		handle(parser.Line(line))
	})
	<-stderrDone
	exit, _ := p.Wait()
	stopped := ctx.Err() != nil
	handle(parser.Exit(exit.Code, stderr.String(), stopped))

	switch {
	case stopped:
		// The window was closed or the question withdrawn; nobody listens.
		if first {
			r.dropAside(asider, a)
		}
		return ctx.Err()
	case end != nil && end.Limit != nil:
		emit(AsideEvent{Error: "the account's usage limit is reached: " + firstNonEmpty(end.Message, "no answer until it lifts")})
	case end != nil && end.Failed, !answered:
		msg := "the agent gave no answer"
		if end != nil && end.Message != "" {
			msg = end.Message
		} else if s := strings.TrimSpace(stderr.String()); s != "" {
			msg = lastLine(s)
		}
		emit(AsideEvent{Error: msg})
	default:
		r.asides.mu.Lock()
		a.created = true
		r.asides.mu.Unlock()
		emit(AsideEvent{Done: true})
		return nil
	}
	if first {
		// A branch whose first question failed may not exist; the next
		// question starts a new one.
		r.dropAside(asider, a)
	}
	return nil
}

// CloseAside ends a side conversation: an answer being written stops and
// what the CLI stored for the branch is deleted. Closing one that is not
// open is not an error.
func (m *Manager) CloseAside(ctx context.Context, sessionID, asideID string) error {
	r := m.lookup(sessionID)
	if r == nil {
		_, err := m.deps.Store.GetSession(ctx, sessionID)
		return err
	}
	<-r.ready
	if r.err != nil {
		return nil
	}
	r.asides.mu.Lock()
	a := r.asides.open[asideID]
	r.asides.mu.Unlock()
	if a == nil {
		return nil
	}
	if asider, ok := r.adapter.(agent.Asider); ok {
		r.dropAside(asider, a)
	}
	return nil
}

// dropAside forgets a branch, stops its process and removes its files.
func (r *run) dropAside(asider agent.Asider, a *aside) {
	r.asides.mu.Lock()
	delete(r.asides.open, a.ref)
	kill := a.kill
	r.asides.mu.Unlock()
	if kill != nil {
		kill()
	}
	for _, f := range asider.AsideFiles(r.agentSession(), a.ref) {
		if err := os.RemoveAll(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			r.m.log.Warn("session: removing a side conversation", "session", r.id, "path", f, "err", err)
		}
	}
}

// closeAsides drops every branch; the session is ending.
func (r *run) closeAsides() {
	asider, ok := r.adapter.(agent.Asider)
	if !ok {
		return
	}
	r.asides.mu.Lock()
	all := make([]*aside, 0, len(r.asides.open))
	for _, a := range r.asides.open {
		all = append(all, a)
	}
	r.asides.mu.Unlock()
	for _, a := range all {
		r.dropAside(asider, a)
	}
}

// asideStep says in a few words what the agent looks at for its answer.
func asideStep(name string, input json.RawMessage) string {
	var in map[string]any
	_ = json.Unmarshal(input, &in)
	for _, k := range []string{"file_path", "path", "pattern", "query", "url", "command", "description"} {
		if s, ok := in[k].(string); ok && s != "" {
			if len(s) > 120 {
				s = s[:120] + "…"
			}
			return name + " " + s
		}
	}
	return name
}

func lastLine(s string) string {
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}
