package main

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

const previewDomain = "preview.galactus.test"

type (
	apiFunc = func(pattern string, f func(r *http.Request) (any, error))
	rawFunc = func(pattern string, h http.HandlerFunc)
)

// session returns the session named in the path: locked.
func (s *server) session(r *http.Request) (*core.Session, error) {
	if ss := s.sess[r.PathValue("id")]; ss != nil {
		return ss, nil
	}
	return nil, notFound("session")
}

func (s *server) sessionRoutes(api apiFunc, raw rawFunc) {
	api("GET /sessions", func(r *http.Request) (any, error) {
		pid := r.URL.Query().Get("project")
		out := []*core.Session{}
		for _, ss := range sorted(s.sess, func(a, b *core.Session) bool { return a.UpdatedAt.After(b.UpdatedAt) }) {
			if pid == "" || ss.ProjectID == pid {
				out = append(out, ss)
			}
		}
		return out, nil
	})
	api("POST /sessions", func(r *http.Request) (any, error) {
		var in struct {
			core.StartSession
			Files []string `json:"files"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.ProjectID == "" {
			return nil, invalid("project_id is required")
		}
		var err error
		if in.Prompt, err = s.mentionL(in.Prompt, in.Files); err != nil {
			return nil, err
		}
		return s.startSession(s.userL(r), in.StartSession)
	})
	api("GET /sessions/{id}", func(r *http.Request) (any, error) { return s.session(r) })
	api("DELETE /sessions/{id}", func(r *http.Request) (any, error) {
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		if ss.State != core.SessionClosed {
			return nil, conflict("close the session before deleting it")
		}
		delete(s.sess, ss.ID)
		delete(s.events, ss.ID)
		delete(s.seq, ss.ID)
		delete(s.queue, ss.ID)
		return empty{}, nil
	})
	api("GET /sessions/{id}/events", func(r *http.Request) (any, error) {
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		q := r.URL.Query()
		evs := s.events[ss.ID]
		num := func(name string, lo, hi int64) (int64, error) {
			n, err := strconv.ParseInt(q.Get(name), 10, 64)
			if err != nil || n < lo || n > hi {
				return 0, invalid("%s must be an integer from %d to %d", name, lo, hi)
			}
			return n, nil
		}
		const maxSeq = 1 << 62
		if q.Has("tail") {
			if q.Has("after") || q.Has("limit") {
				return nil, invalid("tail cannot be combined with after or limit")
			}
			n, err := num("tail", 1, maxEventLimit)
			if err != nil {
				return nil, err
			}
			end := len(evs)
			if q.Has("before") {
				before, err := num("before", 1, maxSeq)
				if err != nil {
					return nil, err
				}
				end = sort.Search(len(evs), func(i int) bool { return evs[i].Seq >= before })
			}
			return append([]core.Event{}, evs[max(0, end-int(n)):end]...), nil
		}
		if q.Has("before") {
			return nil, invalid("before needs tail")
		}
		var after int64
		limit := int64(defaultEventLimit)
		if q.Has("after") {
			if after, err = num("after", 0, maxSeq); err != nil {
				return nil, err
			}
		}
		if q.Has("limit") {
			if limit, err = num("limit", 1, maxSeq); err != nil {
				return nil, err
			}
			limit = min(limit, maxEventLimit)
		}
		start := sort.Search(len(evs), func(i int) bool { return evs[i].Seq > after })
		end := min(len(evs), start+int(limit))
		return append([]core.Event{}, evs[start:end]...), nil
	})
	api("POST /sessions/{id}/messages", func(r *http.Request) (any, error) {
		var in struct {
			Text string `json:"text"`
			Now  bool   `json:"now"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Text) == "" {
			return nil, invalid("the message is empty")
		}
		return empty{}, s.userMessage(ss.ID, in.Text, in.Now)
	})
	// There is no route that lists the queue: the UI rebuilds it from the
	// "queued" and "cancelled" state events and the IDs of user events.
	api("DELETE /sessions/{id}/queue/{qid}", func(r *http.Request) (any, error) {
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		q := s.queue[ss.ID]
		for i, m := range q {
			if m.ID == r.PathValue("qid") {
				s.queue[ss.ID] = append(q[:i:i], q[i+1:]...)
				ss.QueuedMessages = len(s.queue[ss.ID])
				s.note(ss.ID, "queued message cancelled", obj{"cancelled": m.ID})
				s.publish(core.TopicSessionState, ss)
				return empty{}, nil
			}
		}
		// Delivered or cancelled already.
		return nil, notFound("queued message")
	})
	api("PUT /sessions/{id}/queue/{qid}", func(r *http.Request) (any, error) {
		p, err := priority(r)
		if err != nil {
			return nil, err
		}
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		q := s.queue[ss.ID]
		for i, m := range q {
			if m.ID == r.PathValue("qid") {
				m.Priority = p
				s.queue[ss.ID] = place(append(q[:i:i], q[i+1:]...), m)
				s.note(ss.ID, "priority of a queued message changed", obj{"prioritized": obj{"id": m.ID, "priority": p}})
				return empty{}, nil
			}
		}
		return nil, notFound("queued message")
	})
	api("POST /sessions/{id}/interrupt", func(r *http.Request) (any, error) {
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		if ss.State != core.SessionRunning && ss.State != core.SessionWaiting {
			return nil, conflict("the session is not running")
		}
		s.interrupt(ss.ID)
		return empty{}, nil
	})
	api("GET /sessions/{id}/auto-resume", func(r *http.Request) (any, error) {
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		return obj{"on": !s.noResume[ss.ID]}, nil
	})
	api("PUT /sessions/{id}/auto-resume", func(r *http.Request) (any, error) {
		var in struct {
			On bool `json:"on"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		s.noResume[ss.ID] = !in.On
		s.note(ss.ID, map[bool]string{true: "automatic continuation after a usage limit is on", false: "automatic continuation after a usage limit is off"}[in.On], obj{"auto_resume": in.On})
		return empty{}, nil
	})
	api("POST /sessions/{id}/pause", func(r *http.Request) (any, error) {
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		return empty{}, s.pauseSession(ss)
	})
	api("POST /sessions/{id}/resume", func(r *http.Request) (any, error) {
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		return empty{}, s.resumeSession(ss)
	})
	api("POST /sessions/{id}/close", func(r *http.Request) (any, error) {
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		if ss.State == core.SessionClosed {
			return empty{}, nil
		}
		s.closeSession(ss, "closed by the user")
		return empty{}, nil
	})
	api("POST /sessions/{id}/handoff", func(r *http.Request) (any, error) {
		var in core.HandoffTarget
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		if in.AccountID == "" {
			in.AccountID = ss.AccountID
		}
		a := s.accounts[in.AccountID]
		if a != nil {
			if err := s.allow(s.userL(r), kindAccount, a.ID, levelUse); err != nil {
				return nil, err
			}
		}
		switch {
		case a == nil:
			return nil, notFound("account")
		case ss.State == core.SessionClosed:
			return nil, conflict("the session is closed")
		case a.Disabled:
			return nil, conflict("account %q is disabled", a.Label)
		case a.NeedsLogin:
			return nil, invalid("%s", core.LoginNeeded([]string{a.Label}))
		}
		if a.Provider == ss.Agent && (in.Model == "" || in.Model == ss.Model) {
			in.Model = ss.Model
			if in.Effort == "" {
				in.Effort = ss.Effort
			}
		}
		if a.ID == ss.AccountID && in.Model == ss.Model && in.Effort == ss.Effort {
			return nil, invalid("the session already runs on %q with this model and effort", a.Label)
		}
		if a.Usage.LimitedUntil.After(time.Now()) {
			return nil, &core.NoAccountError{Provider: a.Provider, Until: a.Usage.LimitedUntil}
		}
		s.stopRunner(ss.ID)
		s.appendEvent(ss.ID, core.EventUser, obj{"synthetic": true, "text": "This session is being handed over to another agent session. Write a handover, update docs/STATUS.md and docs/DECISIONS.md so that a new session can continue from them alone, then stop."})
		s.appendEvent(ss.ID, core.EventAssistant, obj{"text": "The memory files are up to date for the handoff:\n\n- `docs/STATUS.md`: what is done, what is in progress, the next step\n- `docs/DECISIONS.md`: the decisions of this session and their reasons\n\nThe work continues in a new session on **" + a.Label + "**, on the same branch."})
		queue := s.queue[ss.ID]
		s.closeSession(ss, "handed off to "+a.Label)

		now := time.Now().UTC()
		next := &core.Session{ID: core.NewID(), ProjectID: ss.ProjectID, AccountID: a.ID, AccountWhy: "chosen when the session was handed over", Agent: a.Provider, Title: ss.Title,
			State: core.SessionIdle, Branch: ss.Branch, AgentRef: fakeRef(s.rng), HandoffFrom: ss.ID, CheckoutID: ss.Checkout(),
			Model: in.Model, Effort: in.Effort, QueuedMessages: len(queue), CreatedAt: now, UpdatedAt: now}
		s.sess[next.ID] = next
		a.Usage.ActiveSessions++
		s.publish(core.TopicAccount, a)
		s.publish(core.TopicSessionState, next)
		s.note(next.ID, fmt.Sprintf("continues session %s (%s) after a handoff, on the same branch and working tree. ", ss.ID, ss.Agent), obj{"handoff_from": ss.ID})
		for _, q := range queue {
			s.note(next.ID, "message taken over from the previous session's queue", obj{"queued": q})
		}
		s.queue[next.ID] = queue
		prompt := "You continue the work of an earlier session on this branch. Read docs/IDEA.md, docs/REQUIREMENTS.md, docs/STATUS.md and docs/DECISIONS.md, then say what you understand and what you will do next."
		s.appendEvent(next.ID, core.EventUser, obj{"text": prompt})
		s.setState(next.ID, core.SessionRunning, "")
		s.startTurn(next.ID, s.replyScript(next.Agent, prompt))
		return next, nil
	})
	// /ship delivers as the project is set up; /pr is its older name and
	// keeps asking for a title.
	ship := func(needTitle bool) func(r *http.Request) (any, error) {
		return func(r *http.Request) (any, error) {
			var in struct {
				Title string `json:"title"`
				Body  string `json:"body"`
			}
			if err := decode(r, &in); err != nil {
				return nil, err
			}
			ss, err := s.session(r)
			if err != nil {
				return nil, err
			}
			p := s.projects[ss.ProjectID]
			prMode := p != nil && p.Delivery == core.DeliveryPullRequest
			if (needTitle || prMode) && strings.TrimSpace(in.Title) == "" {
				return nil, invalid("the pull request needs a title")
			}
			if !prMode {
				return s.deliver(ss, in.Title, time.Now())
			}
			pr, err := s.openPR(ss, in.Title, time.Now())
			if err != nil {
				return nil, err
			}
			return shipView{Delivery: core.Delivery{Mode: core.DeliveryPullRequest, Branch: pr.PR.Branch, PR: &pr.PR, URL: pr.PR.URL},
				Number: pr.PR.Number, Title: pr.PR.Title}, nil
		}
	}
	api("POST /sessions/{id}/ship", ship(false))
	api("POST /sessions/{id}/pr", ship(true))
	api("GET /sessions/{id}/jobs", func(r *http.Request) (any, error) {
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		return s.listJobs(ss.ID), nil
	})
	api("GET /sessions/{id}/checkout", func(r *http.Request) (any, error) {
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		return s.checkoutStatus(ss), nil
	})
	api("POST /sessions/{id}/sync", func(r *http.Request) (any, error) {
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		if ss.State == core.SessionRunning {
			return nil, conflict("the agent is working in this checkout; synchronise when the turn has ended")
		}
		p := s.projects[ss.ProjectID]
		st := s.checkoutStatus(ss)
		res := obj{"default_branch": st["default_branch"], "fetched": p != nil && p.GitHubRepo != "", "new_commits": st["behind"]}
		switch {
		case p == nil || p.GitHubRepo == "":
			res["message"] = "The project has no GitHub repository; the last known state of " + fmt.Sprint(st["default_branch"]) + " was used. The session branch is up to date with it."
		case st["behind"] == 0:
			res["message"] = fmt.Sprintf("Fetched from GitHub. %s has no commits that the session branch lacks.", st["default_branch"])
		default:
			res["message"] = fmt.Sprintf("Fetched from GitHub. %s has %d new commits that the session branch does not contain yet. Ask the agent to merge them: git merge %s", st["default_branch"], st["behind"], st["default_branch"])
		}
		return res, nil
	})
	raw("POST /sessions/{id}/files", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(s.opt.latency)
		s.mu.Lock()
		_, err := s.session(r)
		s.mu.Unlock()
		if err != nil {
			writeErr(w, err)
			return
		}
		tooLarge := func() {
			fail(w, http.StatusRequestEntityTooLarge, "the file is larger than the %d MiB allowed for an attached file", uploadMax>>20)
		}
		if r.ContentLength > uploadMax {
			tooLarge()
			return
		}
		name := r.URL.Query().Get("name")
		// The body is counted, not kept: nothing reads an uploaded file here.
		var body io.Reader = http.MaxBytesReader(w, r.Body, uploadMax)
		if mt, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "multipart/form-data" {
			mr := multipart.NewReader(body, params["boundary"])
			body = nil
			for {
				part, err := mr.NextPart()
				if err != nil {
					break
				}
				if part.FileName() != "" {
					if name == "" {
						name = part.FileName()
					}
					body = part
					break
				}
			}
			if body == nil {
				fail(w, http.StatusBadRequest, "the form has no part with a file name")
				return
			}
		}
		size, err := io.Copy(io.Discard, body)
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			tooLarge()
			return
		}
		if err != nil {
			fail(w, http.StatusBadRequest, "reading the file: %v", err)
			return
		}
		if err := validFileName(name); err != nil {
			writeErr(w, err)
			return
		}
		s.respond(w, r, func(r *http.Request) (any, error) {
			ss, err := s.session(r)
			if err != nil {
				return nil, err
			}
			if ss.State == core.SessionClosed {
				return nil, conflict("the session is closed")
			}
			// A name that is taken is kept; the new file gets a numbered one.
			ext := path.Ext(name)
			final := name
			for i := 2; s.uploads[ss.ID+"/"+final]; i++ {
				final = fmt.Sprintf("%s-%d%s", strings.TrimSuffix(name, ext), i, ext)
			}
			s.uploads[ss.ID+"/"+final] = true
			file := obj{"path": uploadPath(ss.ID, final), "name": final, "size": size}
			s.note(ss.ID, "file attached: "+uploadPath(ss.ID, final), obj{"file": file})
			return file, nil
		})
	})
	api("GET /sessions/{id}/artifacts", func(r *http.Request) (any, error) {
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		out := []*artifact{}
		for _, a := range sorted(s.artifacts, func(a, b *artifact) bool { return a.CreatedAt.After(b.CreatedAt) }) {
			if a.SessionID == ss.ID {
				out = append(out, a)
			}
		}
		return out, nil
	})
	raw("GET /sessions/{id}/artifacts/{name}", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		a := s.artifacts[r.PathValue("id")+"/"+r.PathValue("name")]
		s.mu.Unlock()
		if a == nil {
			writeErr(w, notFound("artifact"))
			return
		}
		// Never rendered, whatever it is: an agent built it.
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": a.Name}))
		w.Header().Set("Content-Security-Policy", "sandbox")
		http.ServeContent(w, r, "", a.CreatedAt, bytes.NewReader(a.body))
	})
	raw("GET /sessions/{id}/terminal", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		ss, err := s.session(r)
		var what string
		if err == nil {
			what = fmt.Sprintf("%s attached to \"%s\"", ss.Agent, ss.Title)
		}
		s.mu.Unlock()
		if err != nil {
			writeErr(w, err)
			return
		}
		// The real session manager records the attachment in the event log.
		note := func(detail string, attached bool) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if ss := s.sess[r.PathValue("id")]; ss != nil && ss.State != core.SessionClosed {
				s.note(ss.ID, detail, obj{"attached": attached})
			}
		}
		note("terminal attached; the headless run is paused until it is detached", true)
		fakeTerminal(w, r, what)
		note("terminal detached; the headless run continues", false)
	})
}

// closeSession: locked.
func (s *server) closeSession(ss *core.Session, detail string) {
	s.stopRunner(ss.ID)
	delete(s.queue, ss.ID)
	ss.QueuedMessages = 0
	if a := s.accounts[ss.AccountID]; a != nil && a.Usage.ActiveSessions > 0 {
		a.Usage.ActiveSessions--
		s.publish(core.TopicAccount, a)
	}
	s.setState(ss.ID, core.SessionClosed, detail)
}

// openPR records a pull request for the session's branch, or returns the one
// it already has with the new title: locked.
func (s *server) openPR(ss *core.Session, title string, at time.Time) (core.PullRequestOpened, error) {
	p := s.projects[ss.ProjectID]
	if p == nil || p.GitHubRepo == "" {
		return core.PullRequestOpened{}, conflict("the project is not linked to a GitHub repository yet")
	}
	next := 41
	for i := range s.prs {
		if s.prs[i].ProjectID == ss.ProjectID && s.prs[i].PR.Branch == ss.Branch {
			s.prs[i].PR.Title = title
			s.publish(core.TopicPullRequest, s.prs[i])
			return s.prs[i], nil
		}
		if s.prs[i].ProjectID == ss.ProjectID && s.prs[i].PR.Number >= next {
			next = s.prs[i].PR.Number + 1
		}
	}
	pr := core.PullRequestOpened{ProjectID: ss.ProjectID, SessionID: ss.ID, OpenedAt: at.UTC(),
		PR: core.PullRequest{Number: next, URL: fmt.Sprintf("https://github.com/%s/pull/%d", p.GitHubRepo, next), Branch: ss.Branch, Title: title}}
	s.prs = append(s.prs, pr)
	s.publish(core.TopicPullRequest, pr)
	return pr, nil
}

// open reports whether q waits for an answer that a session can still read:
// its own, or one that continues it. Locked.
func (s *server) open(q *core.Question) bool {
	if q.Answered {
		return false
	}
	for id := q.SessionID; ; {
		ss := s.sess[id]
		if ss == nil {
			return false
		}
		if ss.State != core.SessionClosed {
			return true
		}
		id = ""
		for _, next := range s.sess {
			if next.HandoffFrom == ss.ID {
				id = next.ID
			}
		}
	}
}

// questionAnswered unblocks the session that waits for the answer: locked.
func (s *server) questionAnswered(q *core.Question) {
	ss := s.sess[q.SessionID]
	tool := s.askTool[q.ID]
	if ss == nil || tool == "" {
		return
	}
	delete(s.askTool, q.ID)
	s.appendEvent(ss.ID, core.EventToolResult, obj{"id": tool, "output": q.Answer + "\n", "is_error": false})
	if ss.State != core.SessionWaiting {
		return
	}
	s.setState(ss.ID, core.SessionRunning, "the question was answered")
	s.startTurn(ss.ID, s.replyScript(ss.Agent, "The answer to your question is: "+q.Answer))
}

// listJobs: newest first; an empty session matches all: locked.
func (s *server) listJobs(session string) []*core.Job {
	out := []*core.Job{}
	for _, j := range sorted(s.jobs, func(a, b *core.Job) bool { return a.CreatedAt.After(b.CreatedAt) }) {
		if session == "" || j.SessionID == session {
			out = append(out, j)
		}
	}
	return out
}

// streamLog writes a log buffer as text/plain; with ?follow=1 it keeps
// writing until the buffer is done or the client leaves.
func (s *server) streamLog(w http.ResponseWriter, r *http.Request, key string) {
	follow := r.URL.Query().Get("follow") == "1"
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	fl, _ := w.(http.Flusher)
	off := 0
	for {
		s.mu.Lock()
		l := s.logs[key]
		var chunk []byte
		done := true
		if l != nil {
			chunk = append(chunk, l.data[min(off, len(l.data)):]...)
			done = l.done
		}
		s.mu.Unlock()
		if len(chunk) > 0 {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			off += len(chunk)
		}
		if fl != nil {
			fl.Flush()
		}
		if !follow || done {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(120 * time.Millisecond):
		}
	}
}

func (s *server) workRoutes(api apiFunc, raw rawFunc) {
	// --- jobs
	api("GET /jobs/{id}", func(r *http.Request) (any, error) {
		if j := s.jobs[r.PathValue("id")]; j != nil {
			return j, nil
		}
		return nil, notFound("job")
	})
	api("POST /jobs/{id}/cancel", func(r *http.Request) (any, error) {
		j := s.jobs[r.PathValue("id")]
		switch {
		case j == nil:
			return nil, notFound("job")
		case jobEnded(j.State):
			return nil, conflict("the job already ended")
		}
		s.endJob(j.ID, core.JobCanceled, &proto.JobExit{ExitCode: -1, Reason: "cancelled"}, time.Now())
		return empty{}, nil
	})
	raw("GET /jobs/{id}/logs", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		j := s.jobs[r.PathValue("id")]
		s.mu.Unlock()
		if j == nil {
			writeErr(w, notFound("job"))
			return
		}
		s.streamLog(w, r, r.PathValue("id"))
	})

	// --- previews
	api("GET /previews", func(r *http.Request) (any, error) {
		sid := r.URL.Query().Get("session")
		out := []*core.Preview{}
		for _, p := range sorted(s.previews, func(a, b *core.Preview) bool { return a.CreatedAt.After(b.CreatedAt) }) {
			if sid == "" || p.SessionID == sid {
				out = append(out, p)
			}
		}
		return out, nil
	})
	api("POST /previews", func(r *http.Request) (any, error) {
		var in core.Preview
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.JobID != "" {
			j := s.jobs[in.JobID]
			if j == nil {
				return nil, notFound("job")
			}
			if in.NodeID == "" {
				in.NodeID = j.NodeID
			}
		}
		switch {
		case s.nodes[in.NodeID] == nil:
			return nil, notFound("node")
		case in.Port < 1 || in.Port > 65535:
			return nil, invalid("port must be between 1 and 65535")
		}
		if err := atLeast(s.previewLevel(s.userL(r), &in), levelUse); err != nil {
			return nil, err
		}
		for _, p := range s.previews {
			if p.NodeID == in.NodeID && p.JobID == in.JobID && p.Port == in.Port {
				return p, nil
			}
		}
		id := randID(16)
		p := &core.Preview{ID: id, ProjectID: in.ProjectID, SessionID: in.SessionID, NodeID: in.NodeID, JobID: in.JobID,
			Port: in.Port, URL: "https://" + id + "." + previewDomain, CreatedAt: time.Now().UTC()}
		s.previews[id] = p
		s.publish(core.TopicPreview, p)
		return p, nil
	})
	api("DELETE /previews/{id}", func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		if s.previews[id] == nil {
			return nil, notFound("preview")
		}
		delete(s.previews, id)
		s.publish(topicPreviewRemoved, id)
		return empty{}, nil
	})
	raw("GET /previews/{id}/open", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		p := s.previews[r.PathValue("id")]
		var text string
		if p != nil {
			node := p.NodeID
			if n := s.nodes[p.NodeID]; n != nil {
				node = n.Name
			}
			text = fmt.Sprintf("This is where the preview of port %d on %s would open.", p.Port, node)
			if p.JobID != "" {
				text += " It is scoped to job " + p.JobID + "."
			}
			text += " The real server redirects to " + p.URL + " instead; the devserver has nothing listening there."
		}
		s.mu.Unlock()
		if p == nil {
			writeErr(w, notFound("preview"))
			return
		}
		// No inline style or script: the page is served under the UI's CSP.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\"><title>Preview (devserver)</title></head>\n<body><h1>Preview</h1><p>%s</p></body></html>\n", html.EscapeString(text))
	})
}

// uploadMax is the largest file /sessions/{id}/files takes.
const uploadMax = 64 << 20

// uploadPath is where the agent finds an attached file. It is the same
// inside the sandbox, so a message can name it.
func uploadPath(sid, name string) string {
	return "/var/lib/galactus/sessions/" + sid + "/uploads/" + name
}

// validFileName applies the rules of docs/API.md for an attached file.
func validFileName(name string) error {
	switch {
	case name == "":
		return invalid("name is required")
	case name == "." || name == "..", strings.ContainsAny(name, `/\`), len(name) > 255:
		return invalid("%q is not a plain file name", name)
	}
	for _, c := range name {
		if c < 0x20 || c == 0x7f {
			return invalid("the file name contains control characters")
		}
	}
	return nil
}

// checkoutStatus has the shape of internal/project.CheckoutStatus. The
// numbers follow from the session, so they are the same on every call and
// agree with each other: locked.
func (s *server) checkoutStatus(ss *core.Session) obj {
	base := "main"
	if p := s.projects[ss.ProjectID]; p != nil {
		base = p.DefaultBranch
	}
	files := s.changedFiles(ss)
	h := 7
	for _, c := range ss.Checkout() {
		h = (h*31 + int(c)) % 1000003
	}
	st := obj{"branch": ss.Branch, "default_branch": base, "ahead": 0, "behind": h % 3, "uncommitted": 0, "unpushed": 0,
		"last_commit_subject": "", "last_commit_time": time.Time{}}
	if files == 0 {
		return st
	}
	subjects := []string{"wip: keep the tests green", "address review notes", "add the missing test", "docs: update STATUS and DECISIONS", "fix the build on arm64"}
	st["ahead"], st["uncommitted"], st["unpushed"] = 1+files/2, files%3, h%2*(1+files/4)
	st["last_commit_subject"] = subjects[h%len(subjects)]
	last := ss.UpdatedAt.Add(-3 * time.Minute)
	if ss.State == core.SessionRunning {
		last = ss.CreatedAt.Add(ss.UpdatedAt.Sub(ss.CreatedAt) / 2)
	}
	st["last_commit_time"] = last.UTC()
	return st
}

// shipView is the answer of /ship and /pr, as the real API sends it.
type shipView struct {
	core.Delivery
	Number int    `json:"number,omitempty"`
	Title  string `json:"title,omitempty"`
}

// deliver pretends to fast-forward the project's default branch to the
// session's branch and records it: locked.
func (s *server) deliver(ss *core.Session, title string, at time.Time) (shipView, error) {
	p := s.projects[ss.ProjectID]
	if p == nil {
		return shipView{}, notFound("project " + ss.ProjectID)
	}
	sum := sha1.Sum([]byte(ss.ID + at.String()))
	commit := hex.EncodeToString(sum[:])
	if title = strings.TrimSpace(title); title == "" {
		title = ss.Title
	}
	d := core.Delivered{ProjectID: p.ID, SessionID: ss.ID, Mode: core.DeliveryPush, Commit: commit, Branch: p.DefaultBranch, Title: title, DeliveredAt: at.UTC()}
	if p.GitHubRepo != "" {
		d.URL = fmt.Sprintf("https://github.com/%s/commit/%s", p.GitHubRepo, commit)
	}
	s.deliveries = append(s.deliveries, d)
	s.publish(core.TopicDelivery, d)
	return shipView{Delivery: core.Delivery{Mode: d.Mode, Commit: commit, Branch: d.Branch, URL: d.URL}}, nil
}
