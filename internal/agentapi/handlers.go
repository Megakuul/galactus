package agentapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

func (ss *session) handleNodes(w http.ResponseWriter, r *http.Request) {
	nodes, err := ss.nodes().List(r.Context())
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	out := make([]wire.NodeView, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, nodeView(n))
	}
	writeJSON(w, out)
}

// handleModels answers what each agent CLI offers: only the merged catalogue is
// sent. Who is signed in and where a login lives is the user's business; plans
// and how much is used are in handleSituation.
func (ss *session) handleModels(w http.ResponseWriter, r *http.Request) {
	out := map[core.AgentKind]core.AgentCatalog{}
	if ss.srv.deps.Accounts != nil {
		accounts, err := ss.srv.deps.Accounts.List(r.Context())
		if err != nil {
			writeCoreErr(w, err)
			return
		}
		project := core.Project{}
		if ss.srv.deps.Projects != nil {
			if project, err = ss.srv.deps.Projects.Get(r.Context(), ss.s.ProjectID); err != nil {
				writeCoreErr(w, err)
				return
			}
		}
		mine := accounts[:0:0]
		for _, a := range accounts {
			if project.AllowsAccount(a.ID) && ss.mayUse(r.Context(), core.KindAccount, a.ID) {
				mine = append(mine, a)
			}
		}
		out = core.Catalog(mine)
	}
	writeJSON(w, out)
}

// ---------------------------------------------------------------- inbox

// askProblem says what to change about a question that is too long or does not
// fit together, "" when nothing.
func askProblem(req wire.AskRequest) string {
	if n := utf8.RuneCountInString(req.Text); n > wire.MaxQuestionText {
		return fmt.Sprintf("the question is too long: %d characters, at most %d. Ask in one or two short sentences; background the user may need goes into --details", n, wire.MaxQuestionText)
	}
	if n := utf8.RuneCountInString(req.Details); n > wire.MaxQuestionDetails {
		return fmt.Sprintf("the details are too long: %d characters, at most %d. Put more into a file you commit or an artifact and name it", n, wire.MaxQuestionDetails)
	}
	// With pictures there is one for each option, and those have their own limit.
	if len(req.Options) > max(wire.MaxQuestionOptions, len(req.Images)) {
		return fmt.Sprintf("%d options are too many, at most %d: offer the best ones, the user can always answer in their own words", len(req.Options), wire.MaxQuestionOptions)
	}
	for i, o := range req.Options {
		switch n := utf8.RuneCountInString(o); {
		case strings.TrimSpace(o) == "":
			return "an option is empty"
		case n > wire.MaxOptionLabel:
			return fmt.Sprintf("option %d is too long: %d characters, at most %d. Name it in one to five words and explain it after a bar: --option \"Stripe | cheaper, more work\"", i+1, n, wire.MaxOptionLabel)
		case slices.Contains(req.Options[:i], o):
			return fmt.Sprintf("the option %q is there twice", o)
		}
	}
	if len(req.OptionNotes) > 0 && len(req.OptionNotes) != len(req.Options) {
		return "give one note for each option"
	}
	for i, o := range req.OptionNotes {
		if n := utf8.RuneCountInString(o); n > wire.MaxOptionNote {
			return fmt.Sprintf("the note of option %d is too long: %d characters, at most %d", i+1, n, wire.MaxOptionNote)
		}
	}
	if req.Recommended != "" && !slices.Contains(req.Options, req.Recommended) {
		return fmt.Sprintf("the recommended answer %q is none of the options", req.Recommended)
	}
	return ""
}

func (ss *session) handleAsk(w http.ResponseWriter, r *http.Request) {
	var req wire.AskRequest
	if !decodeBody(w, r, &req) {
		return
	}
	req.Text = strings.TrimSpace(req.Text)
	if req.Text == "" {
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, "the question is empty")
		return
	}
	req.Details = strings.TrimSpace(req.Details)
	if problem := askProblem(req); problem != "" {
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, problem)
		return
	}
	open, err := ss.openQuestions(r.Context())
	// An agent that a restart cut off may not know that it asked already.
	if i := slices.IndexFunc(open, func(q core.Question) bool { return q.Text == req.Text && slices.Equal(q.Options, req.Options) }); i >= 0 {
		writeJSON(w, open[i])
		return
	}
	if err == nil && len(open) >= ss.srv.maxOpenQuestions {
		writeErr(w, http.StatusConflict, wire.CodeConflict, fmt.Sprintf("this session has %d unanswered questions, the most it may have; wait for answers (galactus questions) and fold new points into fewer questions", len(open)))
		return
	}
	// The inbox assigns the time, and the ID unless pictures need it first.
	ask := core.Question{
		ProjectID: ss.s.ProjectID,
		SessionID: ss.s.ID,
		Text:      req.Text,
		Options:   req.Options,

		OptionNotes: req.OptionNotes,
		Recommended: req.Recommended,
		Details:     req.Details,
	}
	if len(req.Images) > 0 {
		var err error
		if ask.ID, ask.Images, err = ss.keepQuestionImages(req); err != nil {
			writeCoreErr(w, err)
			return
		}
	}
	q, err := ss.srv.deps.Inbox.Ask(r.Context(), ask)
	if err != nil {
		if len(ask.Images) > 0 {
			_ = ss.srv.deps.Attachments.DropQuestion(ask.ID)
		}
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, q)
}

func (ss *session) handleQuestions(w http.ResponseWriter, r *http.Request) {
	qs, err := ss.openQuestions(r.Context())
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, qs)
}

func (ss *session) openQuestions(ctx context.Context) ([]core.Question, error) {
	all, err := ss.srv.deps.Inbox.Open(ctx, ss.s.ProjectID)
	if err != nil {
		return nil, err
	}
	out := []core.Question{}
	for _, q := range all {
		if ss.lineage[q.SessionID] && !q.Answered {
			out = append(out, q)
		}
	}
	return out, nil
}

// handleQuestion returns one of this session's questions, optionally waiting
// for the answer. A wait that times out returns the still-open question; the
// client turns that into "not answered yet".
func (ss *session) handleQuestion(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	q, err := ss.srv.deps.Inbox.Get(r.Context(), id)
	if err != nil || !ss.lineage[q.SessionID] {
		// Another session's question is reported as missing, not forbidden,
		// so its existence does not leak.
		writeErr(w, http.StatusNotFound, wire.CodeNotFound, "no question "+id+" from this session (see galactus questions)")
		return
	}
	if q.Answered || r.URL.Query().Get("wait") != "1" {
		ss.answerRead(r.Context(), q)
		writeJSON(w, q)
		return
	}
	ctx := r.Context()
	if t := r.URL.Query().Get("timeout"); t != "" {
		d, err := time.ParseDuration(t)
		if err != nil || d <= 0 {
			writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, "invalid timeout "+strconv.Quote(t))
			return
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
	}
	defer ss.enter()()
	ss.asking.Add(1)
	defer ss.asking.Add(-1)
	answered, err := ss.srv.deps.Inbox.Wait(ctx, id)
	switch {
	case err == nil:
		if r.Context().Err() == nil { // else nobody is there to read it
			ss.answerRead(r.Context(), answered)
		}
		writeJSON(w, answered)
	case errors.Is(err, context.DeadlineExceeded) && r.Context().Err() == nil:
		writeJSON(w, q)
	default:
		writeCoreErr(w, err)
	}
}

// answerRead records that the agent has the answer to a question.
func (ss *session) answerRead(ctx context.Context, q core.Question) {
	if !q.Answered {
		return
	}
	ss.srv.mu.Lock()
	ar, ok := ss.srv.delegates.(answerReader)
	ss.srv.mu.Unlock()
	if !ok {
		return
	}
	if err := ar.AnswerRead(context.WithoutCancel(ctx), ss.s.ID, q.ID); err != nil {
		slog.Warn("agentapi: recording that an answer was read", "session", ss.s.ID, "err", err)
	}
}

// ---------------------------------------------------------------- preview

const previewsOff = "previews are not available: the control plane has no preview domain configured. To show the user a running program, take a picture with \"galactus screenshot\", or deploy it to a cluster (galactus clusters) under a domain of its own if the task allows that"

func (ss *session) previewView(ctx context.Context, p core.Preview) wire.PreviewView {
	v := wire.PreviewView{Preview: p, NodeName: p.NodeID}
	if n, err := ss.nodes().Get(ctx, p.NodeID); err == nil && n.Name != "" {
		v.NodeName = n.Name
	}
	return v
}

func (ss *session) previews(ctx context.Context) ([]wire.PreviewView, error) {
	out := []wire.PreviewView{}
	if ss.srv.deps.Previews == nil {
		return out, nil
	}
	ps, err := ss.srv.deps.Previews.List(ctx, ss.s.ID)
	if err != nil {
		return nil, err
	}
	for _, p := range ps {
		if p.SessionID == ss.s.ID {
			out = append(out, ss.previewView(ctx, p))
		}
	}
	return out, nil
}

func (ss *session) handlePreviews(w http.ResponseWriter, r *http.Request) {
	out, err := ss.previews(r.Context())
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, out)
}

// maxPreviews bounds the previews one session keeps open.
const maxPreviews = 20

func (ss *session) handlePreviewCreate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req wire.PreviewRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if req.Screen {
		req.Port, req.Local = proto.ScreenPort, false
	} else if req.Port <= proto.ScreenPort || req.Port > 65535 {
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, "--port must be a TCP port number (2-65535)")
		return
	}
	if ss.srv.deps.Previews == nil {
		writeUnavailable(w, previewsOff)
		return
	}
	nodeArg, jobID := req.Node, req.Job
	if req.Local && (nodeArg == "" || jobID != "") {
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, "--local reaches a machine's own localhost outside any job: give --node NODE and no --job")
		return
	}

	jobs, err := ss.sessionJobs(ctx)
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	var node core.Node
	switch {
	case req.Screen && jobID == "" && nodeArg != "":
		// The machine's real screen, for its owner to look at: the session
		// itself sees nothing of it.
		if node, err = ss.nodes().Get(ctx, nodeArg); err != nil {
			writeErr(w, http.StatusNotFound, wire.CodeNotFound, "no machine "+nodeArg+" (see galactus nodes)")
			return
		}
		if why := liveScreenRefusal(node, usedNodes(jobs)); why != "" {
			writeErr(w, http.StatusForbidden, wire.CodeForbidden, why)
			return
		}
	case req.Local:
		if node, err = ss.nodes().Get(ctx, nodeArg); err != nil {
			writeErr(w, http.StatusNotFound, wire.CodeNotFound, "no machine "+nodeArg+" (see galactus nodes)")
			return
		}
		// The machine decides whether its own localhost may be reached
		// (its helper refuses unless started with --allow-local-tunnels).
		// Try it before anything is created, and pass its answer on.
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		c, err := ss.srv.deps.Nodes.Dial(dctx, node.ID, "", req.Port)
		cancel()
		if err != nil {
			code, status := wire.CodeBadRequest, http.StatusBadRequest
			if strings.Contains(err.Error(), "allow-local-tunnels") {
				code, status = wire.CodeForbidden, http.StatusForbidden
			}
			writeErr(w, status, code, fmt.Sprintf("cannot reach port %d on %s's own localhost: %v. A machine allows this only when its owner starts its helper with --allow-local-tunnels; otherwise preview a job of yours (galactus run --detach, then --job JOB)", req.Port, node.Name, err))
			return
		}
		c.Close()
	case jobID == "":
		// The common case is one dev server started with --detach, on
		// --node if given.
		var live []wire.JobInfo
		for _, j := range jobs {
			if !isFinal(j.State) && j.NodeID != "" && (j.Detached || req.Screen || nodeArg != "") &&
				(nodeArg == "" || nodeArg == j.NodeID || nodeArg == j.NodeName) {
				live = append(live, j)
			}
		}
		if req.Screen {
			live = slices.DeleteFunc(live, func(j wire.JobInfo) bool { return ss.dialScreen(ctx, j) != nil })
		}
		if len(live) != 1 && req.Screen {
			writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, fmt.Sprintf("%d jobs with a display of this session are running; start the program with galactus run --display --detach, or say which with --job JOB (galactus jobs). A machine's own screen needs --node NODE", len(live)))
			return
		}
		if len(live) != 1 {
			where := ""
			if nodeArg != "" {
				where = " on " + nodeArg
			}
			writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, fmt.Sprintf("%d jobs of this session are running%s; a preview reaches a job of yours, say which with --job JOB (galactus jobs). A machine's own localhost outside any job needs --local --node NODE", len(live), where))
			return
		}
		jobID = live[0].ID
		fallthrough
	default:
		i := slices.IndexFunc(jobs, func(j wire.JobInfo) bool { return j.ID == jobID })
		if i < 0 {
			writeErr(w, http.StatusNotFound, wire.CodeNotFound, "no job "+jobID+" in this session (see galactus jobs)")
			return
		}
		if isFinal(jobs[i].State) {
			writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, fmt.Sprintf("job %s has ended (%s), nothing listens there any more; start the server again with galactus run --detach", jobID, jobs[i].State))
			return
		}
		if req.Screen && jobs[i].State == core.JobRunning {
			if err := ss.dialScreen(ctx, jobs[i]); err != nil {
				writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, "job "+jobID+" shows no screen ("+err.Error()+"); start the program with galactus run --display --detach")
				return
			}
		}
		if node, err = ss.nodes().Get(ctx, jobs[i].NodeID); err != nil {
			writeCoreErr(w, err)
			return
		}
		if nodeArg != "" && nodeArg != node.ID && nodeArg != node.Name {
			writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, fmt.Sprintf("job %s runs on %s, not %s", jobID, node.Name, nodeArg))
			return
		}
	}

	if open, err := ss.previews(ctx); err == nil && len(open) >= maxPreviews &&
		!slices.ContainsFunc(open, func(p wire.PreviewView) bool { return p.NodeID == node.ID && p.JobID == jobID && p.Port == req.Port }) {
		writeErr(w, http.StatusConflict, wire.CodeConflict, fmt.Sprintf("this session has %d previews open, the most it may have; close those no longer needed with galactus preview --close ID (galactus previews)", len(open)))
		return
	}

	p, err := ss.srv.deps.Previews.Create(ctx, core.Preview{
		ProjectID: ss.s.ProjectID,
		SessionID: ss.s.ID,
		NodeID:    node.ID,
		JobID:     jobID,
		Port:      req.Port,
	})
	if err != nil {
		// The port and the node were validated above, so what is left to be
		// invalid is the configuration.
		if errors.Is(err, core.ErrInvalid) {
			ss.srv.previewsOK.Store(-1)
			writeUnavailable(w, previewsOff+" ("+err.Error()+")")
			return
		}
		writeCoreErr(w, err)
		return
	}
	ss.srv.previewsOK.Store(1)
	resp := wire.PreviewView{Preview: p, NodeName: node.Name}
	if !req.Local {
		// A URL to nothing wastes the user's testing window, so check first.
		wait := 5 * time.Second
		if req.Screen {
			wait = screenTimeout
		}
		dctx, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		if c, err := ss.srv.deps.Nodes.Dial(dctx, node.ID, jobID, req.Port); err != nil {
			what := fmt.Sprintf("nothing answers on port %d on %s yet (%v); the URL works once the server listens", req.Port, node.Name, err)
			if req.Screen {
				what = fmt.Sprintf("the screen does not answer yet (%v); the URL works once the job runs", err)
			}
			resp.Warning = what
		} else {
			c.Close()
		}
	}
	writeJSON(w, resp)
}

func (ss *session) handlePreviewDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if ss.srv.deps.Previews == nil {
		writeUnavailable(w, previewsOff)
		return
	}
	p, err := ss.srv.deps.Previews.Get(r.Context(), id)
	if err != nil || p.SessionID != ss.s.ID {
		writeErr(w, http.StatusNotFound, wire.CodeNotFound, "no preview "+id+" in this session (see galactus previews)")
		return
	}
	if err := ss.srv.deps.Previews.Delete(r.Context(), id); err != nil {
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, ss.previewView(r.Context(), p))
}

// ---------------------------------------------------------------- screenshot

func (ss *session) handleScreenshot(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	arg := r.URL.Query().Get("node")
	// A screenshot shows the owner's real screen (mail, passwords, ...).
	// It takes the owner's consent on the machine itself, and a session
	// only looks at machines it is working on: those that ran one of its
	// jobs.
	jobs, err := ss.sessionJobs(ctx)
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	if id := r.URL.Query().Get("job"); id != "" {
		ss.jobScreenshot(w, r, jobs, id)
		return
	}
	used := usedNodes(jobs)
	var node core.Node
	if arg != "" {
		n, err := ss.nodes().Get(ctx, arg)
		if err != nil {
			writeErr(w, http.StatusNotFound, wire.CodeNotFound, "no machine "+arg+" (see galactus nodes)")
			return
		}
		if why := screenshotRefusal(n, used); why != "" {
			writeErr(w, http.StatusForbidden, wire.CodeForbidden, why)
			return
		}
		node = n
	} else {
		nodes, err := ss.nodes().List(ctx)
		if err != nil {
			writeCoreErr(w, err)
			return
		}
		var cands []core.Node
		var refused []string
		for _, n := range nodes {
			if !n.Online || len(n.Capabilities.Displays) == 0 {
				continue
			}
			if why := screenshotRefusal(n, used); why != "" {
				refused = append(refused, why)
				continue
			}
			cands = append(cands, n)
		}
		if len(cands) != 1 {
			names := make([]string, len(cands))
			for i, n := range cands {
				names[i] = n.Name
			}
			msg := "no online machine with a display may be captured by this session"
			if len(refused) > 0 {
				msg += ": " + strings.Join(refused, "; ")
			}
			if len(cands) > 1 {
				msg = "several machines can be captured (" + strings.Join(names, ", ") + "); choose one with --node"
			}
			writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, msg)
			return
		}
		node = cands[0]
	}
	png, err := ss.nodes().Screenshot(ctx, node.ID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, wire.CodeInternal, "screenshot on "+node.Name+" failed: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set(wire.HeaderNode, node.Name)
	w.Write(png)
}

// usedNodes are the machines the jobs ran on.
func usedNodes(jobs []wire.JobInfo) map[string]bool {
	used := map[string]bool{}
	for _, j := range jobs {
		if j.NodeID != "" {
			used[j.NodeID] = true
		}
	}
	return used
}

// jobScreenshot is a picture of the display made for a job. It shows only
// what that job drew, so the machine's owner is not asked.
func (ss *session) jobScreenshot(w http.ResponseWriter, r *http.Request, jobs []wire.JobInfo, id string) {
	i := slices.IndexFunc(jobs, func(j wire.JobInfo) bool { return j.ID == id })
	switch {
	case i < 0:
		writeErr(w, http.StatusNotFound, wire.CodeNotFound, "no job "+id+" in this session (see galactus jobs)")
		return
	case isFinal(jobs[i].State):
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, fmt.Sprintf("job %s has ended (%s) and its display with it", id, jobs[i].State))
		return
	}
	j := jobs[i]
	fail := func(err error) {
		writeErr(w, http.StatusBadGateway, wire.CodeInternal, fmt.Sprintf("no picture of the display of job %s on %s: %v", id, j.NodeName, err))
	}
	// Longer than a picture takes: the first one finds the encoders.
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		rwc, err := ss.srv.deps.Nodes.Dial(ctx, j.NodeID, id, proto.ScreenPort)
		if err != nil {
			return nil, err
		}
		return tunnelConn{rwc}, nil
	}}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/still.png", nil)
	if err != nil {
		fail(err)
		return
	}
	resp, err := c.Do(req)
	if err != nil {
		fail(err)
		return
	}
	defer resp.Body.Close()
	png, err := io.ReadAll(io.LimitReader(resp.Body, maxScreenshot))
	switch {
	case err != nil:
		fail(err)
		return
	case resp.StatusCode != http.StatusOK:
		var e struct{ Error string }
		_ = json.Unmarshal(png, &e)
		fail(errors.New(cmp.Or(e.Error, resp.Status)))
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set(wire.HeaderNode, j.NodeName)
	w.Write(png)
}

// screenTimeout is how long the first connection to a screen may take, for
// which the machine tries its video encoders.
const screenTimeout = 20 * time.Second

// dialScreen tries whether a job has a display to show.
func (ss *session) dialScreen(ctx context.Context, j wire.JobInfo) error {
	ctx, cancel := context.WithTimeout(ctx, screenTimeout)
	defer cancel()
	c, err := ss.srv.deps.Nodes.Dial(ctx, j.NodeID, j.ID, proto.ScreenPort)
	if err == nil {
		c.Close()
	}
	return err
}

const maxScreenshot = 64 << 20

// tunnelConn is a tunnel for net/http, which needs no deadlines here: the
// request has one.
type tunnelConn struct{ io.ReadWriteCloser }

func (tunnelConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (tunnelConn) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (tunnelConn) SetDeadline(time.Time) error      { return nil }
func (tunnelConn) SetReadDeadline(time.Time) error  { return nil }
func (tunnelConn) SetWriteDeadline(time.Time) error { return nil }

// liveScreenRefusal says why this session may not offer its user n's real
// screen, or "".
func liveScreenRefusal(n core.Node, usedByJobs map[string]bool) string {
	switch {
	case n.Capabilities.LiveScreen == "":
		return n.Name + ": its helper is too old for live screens; it updates itself"
	case !n.Capabilities.LiveScreen.Shown():
		more := ""
		if proto.LiveScreenControl.On(n.Capabilities.OS) == proto.LiveScreenControl {
			more = ", or =control to operate it too"
		}
		return n.Name + ": its owner has not allowed its own screen to be watched live (on the machine: galactus-node config --live-screen=view" + more + "). A program of yours does not need that: galactus run --display gives it a display of its own"
	case !usedByJobs[n.ID]:
		return n.Name + ": this session has not run a job there; a session may only show machines it ran a job on"
	}
	return ""
}

// screenshotRefusal says why this session may not capture n's screen, or "".
func screenshotRefusal(n core.Node, usedByJobs map[string]bool) string {
	if n.Capabilities.Screenshots != "on" {
		return n.Name + ": the owner has not enabled screen capture on this machine (it is off unless they start its helper with --allow-screenshots). If you need to see its screen, ask with galactus ask --no-wait and say why"
	}
	if !usedByJobs[n.ID] {
		return n.Name + ": this session has not run a job there; a session may only capture machines it ran a job on (galactus run --on " + n.Name + " first)"
	}
	return ""
}

// ---------------------------------------------------------------- ship, sync

// handleShip delivers the session's committed work the way the project is
// set up: onto the default branch, or as a pull request (core.Project.Delivery).
// wire.PathPR is the same handler under its older name.
func (ss *session) handleShip(w http.ResponseWriter, r *http.Request) {
	var req wire.PRRequest
	if !decodeBody(w, r, &req) {
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	p, err := ss.srv.deps.Projects.Get(r.Context(), ss.s.ProjectID)
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	prMode := p.Delivery == core.DeliveryPullRequest
	if prMode && req.Title == "" {
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, "this project delivers by pull request, and a pull request needs a --title")
		return
	}
	// Projects knows a working tree by the session that created it, which
	// after a handoff is not this session: the checkout names the tree and
	// branch, this session is recorded as the one that delivered. Projects
	// also announces the result on the bus.
	//
	// A push the project's AI-traces check refuses comes back wrapping
	// core.ErrInvalid; its text names the commit and what was found and is
	// passed on as it is (exit code 2), so the agent amends and retries. A
	// default branch that has moved wraps core.ErrConflict (exit code 12)
	// and says to sync, rebase and ship again.
	delivered := ss.mayDeliver(w, r, req.Despite)
	if delivered == nil {
		return
	}
	var res wire.ShipResult
	switch po := ss.srv.deps.Projects.(type) {
	case deliverer:
		ctx := r.Context()
		if m, ok := ss.checked().(memoryWriter); ok && m.MemoryOnly(ctx, ss.s.ID) {
			ctx = core.WithMemoryOnly(ctx)
		}
		res.Delivery, err = po.Deliver(ctx, ss.s.ProjectID, ss.s.Checkout(), ss.s.ID, req.Title, req.Body)
	default:
		if !prMode {
			writeUnavailable(w, "this control plane cannot push to the default branch; the project would have to use pull requests")
			return
		}
		var pr core.PullRequest
		pr, err = ss.srv.deps.Projects.OpenPR(r.Context(), ss.s.ProjectID, ss.s.Checkout(), req.Title, req.Body)
		res.Delivery = core.Delivery{Mode: core.DeliveryPullRequest, Branch: pr.Branch, PR: &pr, URL: pr.URL}
	}
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	delivered()
	if res.PR != nil {
		res.Number, res.Title = res.PR.Number, res.PR.Title
	}
	writeJSON(w, res)
}

// memoryWriter (*session.Manager has it) tells the sessions that only write a
// project's missing memory files.
type memoryWriter interface {
	MemoryOnly(ctx context.Context, sessionID string) bool
}

// deliverer is the capability of Deps.Projects (*project.Service has it) to
// deliver a session's work in the project's mode, for a session that may
// work in another session's checkout.
type deliverer interface {
	Deliver(ctx context.Context, projectID, checkoutID, actingSessionID, title, body string) (core.Delivery, error)
}

// Syncer is the optional capability of Deps.Projects behind `galactus sync`
// when Deps.Sync is not set. sessionID is Session.Checkout().
type Syncer interface {
	SyncCheckout(ctx context.Context, projectID, sessionID string) (core.SyncResult, error)
}

// CheckoutStatuser is the optional capability of Deps.Projects that adds the
// git view of the checkout to `galactus status` when Deps.CheckoutStatus is
// not set.
type CheckoutStatuser interface {
	CheckoutStatus(ctx context.Context, projectID, sessionID string) (core.CheckoutStatus, error)
}

const syncOff = "sync is not available on this control plane yet. Your checkout has what the default branch held when the session started; the pull request will show conflicts, if any"

func (ss *session) handleSync(w http.ResponseWriter, r *http.Request) {
	sync := ss.srv.deps.Sync
	if sync == nil {
		writeUnavailable(w, syncOff)
		return
	}
	got, err := sync(r.Context(), ss.s.ProjectID, ss.s.Checkout())
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	res := wire.SyncResult{DefaultBranch: got.DefaultBranch, Fetched: got.Fetched, NewCommits: got.NewCommits, Message: got.Message}
	if res.DefaultBranch == "" {
		if p, err := ss.srv.deps.Projects.Get(r.Context(), ss.s.ProjectID); err == nil {
			res.DefaultBranch = p.DefaultBranch
		}
	}
	if res.DefaultBranch != "" {
		res.Ref = "origin/" + res.DefaultBranch
	}
	writeJSON(w, res)
}

// ---------------------------------------------------------------- status

func (ss *session) handleStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cur := ss.current()
	st := wire.Status{Session: cur, Branch: cur.Branch}
	p, err := ss.srv.deps.Projects.Get(ctx, ss.s.ProjectID)
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	st.Project = p
	if st.OpenQuestions, err = ss.openQuestions(ctx); err != nil {
		writeCoreErr(w, err)
		return
	}
	if st.Jobs, err = ss.sessionJobs(ctx); err != nil {
		writeCoreErr(w, err)
		return
	}
	if st.Previews, err = ss.previews(ctx); err != nil {
		// Status is what an agent reads when something is odd; a preview
		// service in trouble must not take it away.
		st.Previews = []wire.PreviewView{}
	}
	if cs := ss.srv.deps.CheckoutStatus; cs != nil {
		// Likewise optional: git trouble leaves the field out.
		if c, err := cs(ctx, ss.s.ProjectID, ss.s.Checkout()); err == nil {
			st.Checkout = &c
		}
	}
	writeJSON(w, st)
}

// ---------------------------------------------------------------- doctor

func (ss *session) handleDoctor(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	d := ss.srv.deps
	var checks []wire.Check
	add := func(name, status, detail, hint string) {
		checks = append(checks, wire.Check{Name: name, Status: status, Detail: detail, Hint: hint})
	}

	cur := ss.current()
	detail := fmt.Sprintf("%s, state %s, branch %s", cur.ID, cur.State, cur.Branch)
	if p, err := d.Projects.Get(ctx, ss.s.ProjectID); err != nil {
		add("session", wire.CheckFail, detail+"; the project cannot be read: "+err.Error(), "")
	} else {
		detail += ", project " + p.Name
		switch {
		case p.GitHubRepo == "" && p.Delivery == core.DeliveryPullRequest:
			add("session", wire.CheckWarn, detail+"; the project is not linked to GitHub", "galactus ship cannot open a pull request until the user links a repository")
		case p.GitHubRepo == "":
			add("session", wire.CheckWarn, detail+"; the project is not linked to GitHub", "galactus ship puts your commits on the default branch of the project's own repository; nothing reaches GitHub until the user links one")
		default:
			add("session", wire.CheckOK, detail+" (github.com/"+p.GitHubRepo+")", "")
		}
	}

	if nodes, err := d.Nodes.List(ctx); err != nil {
		add("run", wire.CheckFail, "the machine list cannot be read: "+err.Error(), "")
	} else {
		now := time.Now()
		var usable, down []string
		for _, n := range nodes {
			if why := unavailable(n, now); why != "" {
				down = append(down, n.Name+" ("+why+")")
			} else {
				usable = append(usable, n.Name)
			}
		}
		switch {
		case len(nodes) == 0:
			add("run", wire.CheckUnavailable, "no machines are enrolled, so galactus run, matrix, fetch and screenshot cannot work", "ask the user to enrol a machine; meanwhile work in the sandbox")
		case len(usable) == 0:
			add("run", wire.CheckUnavailable, "no machine can take jobs now: "+strings.Join(down, ", "), "ask the user to start or unpause one (galactus ask --no-wait ...)")
		case len(down) > 0:
			add("run", wire.CheckOK, "usable: "+strings.Join(usable, ", ")+"; not now: "+strings.Join(down, ", "), "")
		default:
			add("run", wire.CheckOK, "usable: "+strings.Join(usable, ", "), "")
		}
	}

	switch {
	case d.Previews == nil:
		add("preview", wire.CheckUnavailable, "previews are switched off on this control plane", "use galactus screenshot or a deployment to show results")
	case d.PreviewDomain != "" || ss.srv.previewsOK.Load() > 0:
		s := "preview URLs can be created"
		if d.PreviewDomain != "" {
			s += " (under " + d.PreviewDomain + ")"
		}
		add("preview", wire.CheckOK, s, "")
	case ss.srv.previewsOK.Load() < 0:
		add("preview", wire.CheckUnavailable, "no preview domain is configured", "use galactus screenshot or a deployment to show results")
	default:
		add("preview", wire.CheckWarn, "not tried yet; galactus preview says so if no preview domain is configured", "")
	}

	if d.Deployments == nil {
		add("deploy", wire.CheckUnavailable, "deployments are switched off on this control plane", "")
	} else if !ss.mayUse(ctx, core.KindCluster, "") {
		add("deploy", wire.CheckUnavailable, deployRefused, "")
	} else if clusters, err := d.Deployments.Clusters(ctx); err != nil {
		add("deploy", wire.CheckFail, "the clusters cannot be read: "+err.Error(), "")
	} else {
		var ready, empty []string
		for _, c := range clusters {
			if len(c.Machines) == 0 {
				empty = append(empty, c.Name)
			} else {
				ready = append(ready, c.Name)
			}
		}
		without := ""
		if len(empty) > 0 {
			without = "; without machines: " + strings.Join(empty, ", ")
		}
		if len(ready) == 0 {
			add("deploy", wire.CheckUnavailable, "there is no cluster to deploy to"+without, "the user adds servers in the control panel; ask if the task needs one")
		} else {
			add("deploy", wire.CheckOK, "clusters: "+strings.Join(ready, ", ")+without, "galactus clusters shows what runs where")
		}
	}

	if d.ArtifactsDir == "" {
		add("artifact", wire.CheckUnavailable, "artifacts are switched off on this control plane", "")
	} else if as, err := ss.srv.Artifacts(ss.s.ID); err != nil {
		add("artifact", wire.CheckFail, "the artifact store cannot be read: "+err.Error(), "")
	} else {
		var used int64
		for _, a := range as {
			used += a.Size
		}
		add("artifact", wire.CheckOK, fmt.Sprintf("%d of at most %d stored, %s of %s used, at most %s per file; when the control plane's store is full, the oldest artifacts of all sessions are removed", len(as), ss.srv.maxArtifacts, wire.FormatBytes(uint64(used)), wire.FormatBytes(uint64(d.ArtifactMaxSession)), wire.FormatBytes(uint64(d.ArtifactMaxFile))), "")
	}

	if d.Sync == nil {
		add("sync", wire.CheckUnavailable, "galactus sync is not available on this control plane yet", "")
	} else {
		add("sync", wire.CheckOK, "galactus sync fetches the default branch", "")
	}
	writeJSON(w, wire.Doctor{Checks: checks})
}
