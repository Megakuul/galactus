package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
)

// Delegates is what `galactus delegate` needs of the session manager
// (*session.Manager has it). It is set after New with SetDelegates, because
// the session manager is built with this server as its AgentSocket.
type Delegates interface {
	// StartDelegate starts a session of in.Agent that works in the parent's
	// working tree, with in.Prompt as its first message.
	StartDelegate(ctx context.Context, parentID string, in core.StartSession) (core.Session, error)
	Events(ctx context.Context, sessionID string, after int64, limit int) ([]core.Event, error)
	Close(ctx context.Context, sessionID string) error
}

// answerReader (Delegates): is told that an agent got an answer, so that it
// is not sent to it again.
type answerReader interface {
	AnswerRead(ctx context.Context, sessionID, questionID string) error
}

// asksLess (Delegates): refuses a question of a session that is to decide for
// itself.
type asksLess interface {
	MayAsk(ctx context.Context, sessionID string, recommends bool) error
}

// SetDelegates enables `galactus delegate`. Call it before sessions start.
func (s *Server) SetDelegates(d Delegates) {
	s.mu.Lock()
	s.delegates = d
	s.mu.Unlock()
}

// SetRounds enables `galactus round`; what takes it needs the sessions, which
// need this server.
func (s *Server) SetRounds(o core.OwnRounds) {
	s.mu.Lock()
	s.rounds = o
	s.mu.Unlock()
}

const (
	// maxDelegates bounds the delegates one session has running at a time.
	maxDelegates           = 2
	defaultDelegateTimeout = 30 * time.Minute
	maxDelegateTimeout     = 4 * time.Hour
	delegateTitlePrefix    = "delegate:"

	delegatePreamble = "You are doing one isolated task for another coding agent, which waits for your answer. " +
		"You work in its working tree: you see its uncommitted work and what you change there is its to keep. " +
		"Do only the task below. Do not open pull requests, do not deploy, do not ask the user questions, and do not delegate further. " +
		"End with one concise message that states your result; only that last message is passed back.\n\nThe task:\n\n"
)

// delegatePoll is how often the delegate's events are read while waiting.
var delegatePoll = 300 * time.Millisecond

func (ss *session) handleDelegate(w http.ResponseWriter, r *http.Request) {
	var req wire.DelegateRequest
	if !decodeBody(w, r, &req) {
		return
	}
	ss.srv.mu.Lock()
	d := ss.srv.delegates
	ss.srv.mu.Unlock()
	if d == nil {
		writeUnavailable(w, "delegating to another agent is not available on this control plane")
		return
	}
	if strings.TrimSpace(req.Prompt) == "" {
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, "a delegate needs a prompt: the task, with everything it must know")
		return
	}
	switch core.AgentKind(req.Agent) {
	case "", core.AgentClaude, core.AgentCodex, core.AgentAntigravity:
	default:
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, fmt.Sprintf("unknown agent %q: use claude, codex or antigravity", req.Agent))
		return
	}
	timeout := defaultDelegateTimeout
	if req.Timeout != "" {
		t, err := time.ParseDuration(req.Timeout)
		if err != nil || t <= 0 || t > maxDelegateTimeout {
			writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, fmt.Sprintf("invalid timeout %q: a duration up to %s, e.g. 30m", req.Timeout, maxDelegateTimeout))
			return
		}
		timeout = t
	}
	// The session manager refuses this too; here it costs no account pick.
	if strings.HasPrefix(ss.current().Title, delegateTitlePrefix) {
		writeErr(w, http.StatusForbidden, wire.CodeForbidden, "a delegate cannot delegate: do the task yourself")
		return
	}
	if n := ss.delegating.Add(1); n > maxDelegates {
		ss.delegating.Add(-1)
		writeErr(w, http.StatusTooManyRequests, wire.CodeConflict, fmt.Sprintf("this session already waits for %d delegates, the most it may have at a time", maxDelegates))
		return
	}
	defer ss.delegating.Add(-1)
	// The agent waits on galactus: its silent turn is not a stalled one.
	defer ss.enter()()

	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	start := core.StartSession{
		ProjectID: ss.s.ProjectID,
		Agent:     core.AgentKind(req.Agent),
		Title:     delegateTitlePrefix + " " + firstWords(req.Prompt, 50),
		Prompt:    delegatePreamble + req.Prompt,
		Model:     req.Model,
		Effort:    req.Effort,
	}
	if req.Pictures {
		// Only Codex makes them, and nobody is asked about accounts for it
		// (D198). Without one the caller goes on without pictures.
		start.Agent, start.Pictures = core.AgentCodex, true
	}
	child, err := d.StartDelegate(ctx, ss.s.ID, start)
	if child.ID != "" {
		// Whatever happens, the delegate does not outlive the call. The
		// working tree stays: this session uses it.
		defer func() {
			cctx, done := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
			defer done()
			_ = d.Close(cctx, child.ID)
		}()
	}
	if err != nil {
		if errors.Is(err, core.ErrNoAccount) {
			if req.Pictures {
				writeErr(w, http.StatusServiceUnavailable, wire.CodeUnavailable, "no Codex account this project may use can make pictures now (ChatGPT's free plan has none): "+err.Error())
				return
			}
			// The pool's text says when an account frees up.
			writeErr(w, http.StatusServiceUnavailable, wire.CodeUnavailable, "no account for the delegate: "+err.Error())
			return
		}
		writeCoreErr(w, err)
		return
	}
	text, err := waitDelegate(ctx, d, child.ID)
	res := wire.DelegateResult{SessionID: child.ID, Agent: string(child.Agent), Text: text}
	if accs := ss.srv.deps.Accounts; accs != nil {
		all, _ := accs.List(context.WithoutCancel(ctx))
		for _, a := range all {
			if a.ID == child.AccountID {
				res.Account = a.Label
			}
		}
	}
	on := ""
	if res.Account != "" {
		on = fmt.Sprintf(" on account %q", res.Account)
	}
	if err == nil {
		writeJSON(w, res)
		return
	}
	status, failed := http.StatusBadGateway, fmt.Sprintf("the delegate (session %s%s) did not finish its task: %v", child.ID, on, err)
	if errors.Is(err, context.DeadlineExceeded) && r.Context().Err() == nil {
		status, failed = http.StatusGatewayTimeout, fmt.Sprintf("the delegate (session %s%s) did not finish within %s and was stopped; what it changed in the working tree is still there", child.ID, on, timeout)
	}
	if req.Pictures {
		// Some may be made.
		res.Failed = failed
		writeJSON(w, res)
		return
	}
	writeErr(w, status, wire.CodeUnavailable, failed)
}

// waitDelegate follows the delegate's events until its turn has ended and
// returns its last assistant message.
func waitDelegate(ctx context.Context, d Delegates, id string) (string, error) {
	var (
		after   int64
		last    string
		running bool
	)
	t := time.NewTicker(delegatePoll)
	defer t.Stop()
	for {
		evs, err := d.Events(ctx, id, after, 500)
		if err != nil {
			return "", err
		}
		for _, e := range evs {
			after = max(after, e.Seq)
			switch e.Kind {
			case core.EventAssistant:
				var a struct {
					Text string `json:"text"`
				}
				if json.Unmarshal(e.Data, &a) == nil && strings.TrimSpace(a.Text) != "" {
					last = a.Text
				}
			case core.EventState:
				var st struct {
					State  core.SessionState `json:"state"`
					Detail string            `json:"detail"`
					// core.StateRestart
					Restart bool `json:"restart"`
				}
				if json.Unmarshal(e.Data, &st) != nil {
					continue
				}
				if st.Restart {
					return "", core.ErrRestarting // what it said is no result
				}
				switch st.State {
				case core.SessionRunning:
					running = true
				case core.SessionIdle:
					if !running {
						continue // the state before its first turn
					}
					if strings.TrimSpace(last) == "" {
						return "", errors.New("its turn ended without an answer" + detailSuffix(st.Detail))
					}
					return last, nil
				case core.SessionFailed, core.SessionClosed:
					return "", fmt.Errorf("it %s%s", st.State, detailSuffix(st.Detail))
				case core.SessionLimited:
					return "", errors.New("its account reached a usage limit" + detailSuffix(st.Detail))
				}
			}
		}
		if len(evs) > 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-t.C:
		}
	}
}

func detailSuffix(detail string) string {
	if detail == "" {
		return ""
	}
	return ": " + detail
}

func firstWords(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
