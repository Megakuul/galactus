package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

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

// pictureWaiter (Delegates): remembers pictures that are to be made later.
type pictureWaiter interface {
	PicturesLater(ctx context.Context, sessionID, dir string, missing []string, until time.Time) (time.Time, core.PicturesBy, error)
}

func (ss *session) handlePictures(w http.ResponseWriter, r *http.Request) {
	var req wire.PicturesLater
	if !decodeBody(w, r, &req) {
		return
	}
	ss.srv.mu.Lock()
	pw, ok := ss.srv.delegates.(pictureWaiter)
	ss.srv.mu.Unlock()
	if !ok {
		writeUnavailable(w, "this control plane does not remember missing pictures")
		return
	}
	if !filepath.IsLocal(req.Dir) || len(req.Dir) > 300 || strings.ContainsFunc(req.Dir, unicode.IsControl) || len(req.Missing) > 20 {
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, "name a directory in the working tree and at most 20 missing pictures")
		return
	}
	for i, name := range req.Missing {
		req.Missing[i] = firstWords(name, 60)
	}
	at, by, err := pw.PicturesLater(r.Context(), ss.s.ID, req.Dir, req.Missing, req.Until)
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, wire.PicturesLaterResult{At: at, By: string(by)})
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
	var mine []core.Account // the accounts pictures may be made on
	if req.Pictures {
		start.Pictures, start.PicturesRetry = true, req.Retry
		var err error
		if mine, err = ss.pictureAccounts(ctx); err != nil {
			writeCoreErr(w, err)
			return
		}
		if start.Agent == "" {
			start.Agent = pictureAgent(mine)
		}
		if start.Agent == core.AgentCodex && !slices.ContainsFunc(mine, func(a core.Account) bool { return a.Provider == core.AgentCodex }) {
			writeErr(w, http.StatusServiceUnavailable, wire.CodeUnavailable, "no Codex account this project may use makes pictures; ChatGPT's free plan has none")
			return
		}
		q, about, err := ss.askedPictures(ctx, mine, mine)
		if err != nil {
			writeCoreErr(w, err)
			return
		}
		// An answer that names no account is handled as without --question.
		if req.Question != "" && (req.Question != q.ID || !q.Answered) {
			if start.AccountID, err = ss.chosenAccount(ctx, req.Question, mine); err != nil {
				writeCoreErr(w, err)
				return
			}
		} else if !req.Retry || req.Question != "" {
			if start.AccountID, _ = readPictureAnswer(q, mine); q.ID != "" && start.AccountID == "" {
				writeJSON(w, wire.DelegateResult{Agent: string(about.Provider), Account: accountLabel(mine, about.ID), Refused: ss.pictureRefusal(ctx, about, "")})
				return
			}
		}
		if start.AccountID != "" {
			start.AccountWhy = "picked by the user for the pictures"
			start.Agent = mine[slices.IndexFunc(mine, func(a core.Account) bool { return a.ID == start.AccountID })].Provider
		}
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
		if a, ok := refusedAccount(err); ok {
			writeJSON(w, wire.DelegateResult{Agent: string(a.Provider), Account: accountLabel(mine, a.ID), Refused: ss.pictureRefusal(ctx, a, "")})
			return
		}
		if errors.Is(err, core.ErrNoAccount) {
			// Its accounts are at their limit and another provider's is not:
			// the user is asked, as after a refusal.
			if req.Pictures {
				if res, ok := ss.picturesLimited(ctx, start.Agent); ok {
					writeJSON(w, res)
					return
				}
			}
			// The pool's text says when an account frees up.
			if until := ss.picturesFrom(ctx, start.Agent); req.Pictures && !until.IsZero() {
				writeJSON(w, wire.DelegateResult{Agent: string(start.Agent), Failed: "no account for the pictures: " + err.Error(), Until: until})
				return
			}
			writeErr(w, http.StatusServiceUnavailable, wire.CodeUnavailable, "no account for the delegate: "+err.Error())
			return
		}
		writeCoreErr(w, err)
		return
	}
	var watch pictureWatch
	var see func(core.Event)
	if req.Pictures {
		see = watch.see
	}
	text, err := waitDelegate(ctx, d, child.ID, see)
	res := wire.DelegateResult{SessionID: child.ID, Agent: string(child.Agent), Text: text, Made: watch.count}
	if i := slices.IndexFunc(mine, func(a core.Account) bool { return a.ID == child.AccountID }); i >= 0 {
		res.Account = accountLabel(mine, child.AccountID)
		if a := ss.recordPictures(ctx, mine[i], watch.limit, watch.made); watch.limit != nil {
			res.Refused = ss.pictureRefusal(ctx, a, watch.limit.Message)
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
		// Some may be made: the account that made them is named with them.
		if limited, ok := ss.picturesLimited(ctx, child.Agent); ok && res.Refused == nil {
			res.Refused = limited.Refused
			writeJSON(w, res)
			return
		}
		res.Failed, res.Until = failed, ss.picturesFrom(ctx, start.Agent)
		writeJSON(w, res)
		return
	}
	writeErr(w, status, wire.CodeUnavailable, failed)
}

// waitDelegate follows the delegate's events until its turn has ended and
// returns its last assistant message. see, unless nil, gets every event.
func waitDelegate(ctx context.Context, d Delegates, id string, see func(core.Event)) (string, error) {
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
			if see != nil {
				see(e)
			}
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
