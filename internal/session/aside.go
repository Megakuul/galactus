package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/sandbox"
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
	// at is when the branch was asked last. kept: a galactusd before this one
	// made it, and nobody has asked it since.
	at   time.Time
	kept bool
}

const (
	asideKey = "asides/" // the open branches of a session, in kvNamespace
	// asideMaxAge bounds how long a branch waits over restarts for a window
	// that may be gone.
	asideMaxAge = 24 * time.Hour
)

// keptAside is a branch as it is stored, for the next galactusd.
type keptAside struct {
	Ref string    `json:"ref"`
	At  time.Time `json:"at"`
}

// saveAsidesLocked stores the branches a later galactusd can continue. The
// caller holds asides.mu.
func (r *run) saveAsidesLocked() {
	var keep []keptAside
	for _, a := range r.asides.open {
		if a.created {
			keep = append(keep, keptAside{a.ref, a.at})
		}
	}
	var err error
	if len(keep) == 0 {
		err = r.m.deps.Store.KVDelete(context.Background(), kvNamespace, asideKey+r.id)
	} else {
		b, _ := json.Marshal(keep)
		err = r.m.deps.Store.KVPut(context.Background(), kvNamespace, asideKey+r.id, b)
	}
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		r.m.log.Warn("session: cannot store the side questions", "session", r.id, "err", err)
	}
}

// loadAsides takes over the branches of the galactusd before this one, whose
// windows may still be open.
func (r *run) loadAsides(ctx context.Context) {
	asider, ok := r.adapter.(agent.Asider)
	if !ok {
		return
	}
	var kept []keptAside
	b, err := r.m.deps.Store.KVGet(ctx, kvNamespace, asideKey+r.id)
	if err != nil || json.Unmarshal(b, &kept) != nil {
		return
	}
	r.asides.open = map[string]*aside{}
	var old []*aside
	for _, k := range kept {
		a := &aside{ref: k.Ref, created: true, at: k.At, kept: true}
		r.asides.open[k.Ref] = a
		if time.Since(k.At) > asideMaxAge {
			old = append(old, a)
		}
	}
	for _, a := range old {
		r.dropAside(asider, a)
	}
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
	if err := m.Screen(ctx, core.GuardAside, r.session().ProjectID, sessionID, question); err != nil {
		return err
	}

	r.asides.mu.Lock()
	if r.asides.open == nil {
		r.asides.open = map[string]*aside{}
	}
	if asideID == "" && len(r.asides.open) >= maxAsides {
		// One whose window closed with the galactusd before makes room.
		var oldest *aside
		for _, o := range r.asides.open {
			if o.kept && !o.busy && (oldest == nil || o.at.Before(oldest.at)) {
				oldest = o
			}
		}
		if oldest != nil {
			r.asides.mu.Unlock()
			r.dropAside(asider, oldest)
			r.asides.mu.Lock()
		}
	}
	a := r.asides.open[asideID]
	switch {
	case asideID != "" && a == nil:
		r.asides.mu.Unlock()
		return fmt.Errorf("side question %q: %w (its window was closed)", asideID, core.ErrNotFound)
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
	a.busy, a.kept, a.at = true, false, time.Now()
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
	got, err := r.answer(ctx, r.spec(cmd.Argv, cmd.Env, nil), cmd, func(kill func()) {
		r.asides.mu.Lock()
		a.kill = kill
		r.asides.mu.Unlock()
		emit(AsideEvent{Aside: a.ref})
	}, emit)
	if m.isClosed() && (err != nil || ctx.Err() == nil && got.problem() != "") {
		// The window asks again when galactusd is back, a branch that exists
		// keeps what was said in it.
		if first {
			r.dropAside(asider, a)
		}
		return errClosing
	}
	if err != nil {
		r.dropAside(asider, a)
		return err
	}
	if got.end != nil {
		m.suspect(judged{source: core.GuardAside, projectID: r.session().ProjectID, sessionID: sessionID, author: core.Author(ctx), text: question}, got.end.Refusal)
	}

	switch {
	case got.stopped:
		// The window was closed or the question withdrawn; nobody listens.
		if first {
			r.dropAside(asider, a)
		}
		return ctx.Err()
	case got.end != nil && got.end.NotLoggedIn:
		if got.login != loginRefused {
			emit(AsideEvent{Error: "The login of the " + accountName(r.acct()) + " had expired. Ask again."})
			break
		}
		emit(AsideEvent{Error: "The " + accountName(r.acct()) + " has lost its login. The session moves to another account with its next turn, if there is one; ask again then, or log in under Accounts."})
	case got.problem() != "":
		emit(AsideEvent{Error: got.problem()})
	default:
		r.asides.mu.Lock()
		a.created = true
		r.saveAsidesLocked()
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

// answered is how a process that answers one question ended.
type answered struct {
	login loginState // set if end says the account has no login
	// text is what the agent said, its messages separated by blank lines.
	text    string
	end     *agent.TurnEnd
	stopped bool
	stderr  string
	// ref is the conversation ID the CLI reported, if it did.
	ref string
}

// problem says why there is no proper answer, "" when there is one.
func (a answered) problem() string {
	switch {
	case a.end != nil && a.end.Limit != nil:
		return "the account's usage limit is reached: " + firstNonEmpty(a.end.Message, "no answer until it lifts")
	case a.end != nil && a.end.NotLoggedIn:
		return "the account has lost its login; log it in again under Accounts"
	case a.end != nil && a.end.Failed && a.text != "" && strings.HasSuffix(a.text, a.end.Message):
		// Claude Code marks an answer as an error when it could not decide
		// whether a command was safe and did not run it. The answer is
		// complete all the same.
		return ""
	case a.end != nil && a.end.Failed, a.text == "":
		if a.end != nil && a.end.Message != "" {
			return a.end.Message
		}
		if s := strings.TrimSpace(a.stderr); s != "" {
			return lastLine(s)
		}
		return "the agent gave no answer"
	}
	return ""
}

// answer runs a process that answers one question and exits, and reports
// what it says through emit. started is called once the process runs. The
// end of ctx or of the session kills it.
func (r *run) answer(ctx context.Context, spec sandbox.Spec, cmd agent.Command, started func(kill func()), emit func(AsideEvent)) (answered, error) {
	var got answered
	r.freshLogin()
	p, err := r.startProcess(spec)
	if err != nil {
		return got, err
	}
	started(p.Kill)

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
	var said []string
	handle := func(out agent.Output) {
		if out.Ref != "" {
			got.ref = out.Ref
		}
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
				said = append(said, d.Text)
				emit(AsideEvent{Text: d.Text})
			case e.Kind == core.EventToolUse:
				emit(AsideEvent{Step: asideStep(d.Name, d.Input)})
			}
		}
		if out.Usage != nil {
			r.reportUsage(*out.Usage)
		}
		if out.Turn != nil && got.end == nil {
			got.end = out.Turn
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
	got.stopped = ctx.Err() != nil
	got.stderr = stderr.String()
	handle(parser.Exit(exit.Code, got.stderr, got.stopped))
	got.text = strings.Join(said, "\n\n")
	if got.end != nil && got.end.NotLoggedIn {
		got.login = r.m.loginFailed(r.acct(), r.accessToken())
	}
	return got, nil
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
	if a.created {
		r.saveAsidesLocked()
	}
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
