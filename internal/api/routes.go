package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

const (
	defaultEventLimit = 500
	maxEventLimit     = 5000
	maxListLimit      = 1000
)

func (s *Server) routes() {
	am := http.NewServeMux()
	am.HandleFunc("GET "+apiPrefix+"/auth/state", s.auth.handleState)
	am.HandleFunc("POST "+apiPrefix+"/auth/register/begin", s.auth.handleRegisterBegin)
	am.HandleFunc("POST "+apiPrefix+"/auth/register/finish", s.auth.handleRegisterFinish)
	am.HandleFunc("POST "+apiPrefix+"/auth/login/begin", s.auth.handleLoginBegin)
	am.HandleFunc("POST "+apiPrefix+"/auth/login/finish", s.auth.handleLoginFinish)
	am.HandleFunc("POST "+apiPrefix+"/auth/logout", s.auth.handleLogout)
	// The routes below need a login, which their handlers check themselves:
	// this mux is the one that is reachable without.
	am.HandleFunc("POST "+apiPrefix+"/auth/reauth/begin", s.auth.handleReauthBegin)
	am.HandleFunc("POST "+apiPrefix+"/auth/reauth/finish", s.auth.handleReauthFinish)
	am.HandleFunc("GET "+apiPrefix+"/auth/passkeys", s.auth.handlePasskeys)
	am.HandleFunc("DELETE "+apiPrefix+"/auth/passkeys/{id}", s.auth.handlePasskeyDelete)
	s.authMux = am

	m := http.NewServeMux()
	h := func(pattern string, fn http.HandlerFunc) {
		method, path, _ := strings.Cut(pattern, " ")
		m.HandleFunc(method+" "+apiPrefix+path, fn)
	}

	h("GET /meta", s.meta)
	h("GET /overview", s.overview)

	h("GET /projects", s.listProjects)
	h("POST /projects", s.createProject)
	h("GET /projects/{id}", s.getProject)
	h("DELETE /projects/{id}", s.archiveProject)
	h("PATCH /projects/{id}", s.updateProject)
	h("GET /projects/{id}/memory", s.projectMemory)
	h("GET /projects/{id}/audience", s.projectAudience)
	h("GET /audiences/{id}", s.audience)
	h("GET /settings/integrations", s.getIntegrations)
	h("PUT /settings/integrations/github", s.putGitHubIntegration)
	h("PUT /settings/integrations/git", s.putGitIdentity)
	h("GET /pull-requests", s.listPullRequests)

	h("GET /sessions", s.listSessions)
	h("POST /sessions", s.startSession)
	h("GET /sessions/{id}", s.getSession)
	h("DELETE /sessions/{id}", s.deleteSession)
	h("GET /sessions/{id}/events", s.sessionEvents)
	h("POST /sessions/{id}/messages", s.sendMessage)
	h("DELETE /sessions/{id}/queue/{messageID}", s.cancelQueued)
	h("POST /sessions/{id}/files", s.addSessionFile)
	h("POST /sessions/{id}/interrupt", s.interruptSession)
	h("POST /sessions/{id}/close", s.closeSession)
	h("POST /sessions/{id}/handoff", s.handoffSession)
	h("POST /sessions/{id}/pr", s.openPR)
	h("GET /sessions/{id}/jobs", s.sessionJobs)
	h("GET /sessions/{id}/checkout", s.sessionCheckout)
	h("POST /sessions/{id}/sync", s.syncSession)
	h("GET /sessions/{id}/artifacts", s.sessionArtifacts)
	h("GET /sessions/{id}/artifacts/{name}", s.downloadArtifact)
	h("GET /sessions/{id}/terminal", s.sessionTerminal)

	h("GET /questions", s.listQuestions)
	h("POST /questions/{id}/answer", s.answerQuestion)
	h("GET /ideas", s.listIdeas)
	h("POST /ideas", s.addIdea)
	h("POST /ideas/{id}/start", s.startIdea)
	h("POST /ideas/{id}/move", s.moveIdea)

	h("GET /accounts", s.listAccounts)
	h("POST /accounts", s.addAccount)
	h("DELETE /accounts/{id}", s.removeAccount)
	h("POST /accounts/{id}/disabled", s.setAccountDisabled)
	h("GET /accounts/{id}/login", s.accountLogin)

	h("GET /nodes", s.listNodes)
	h("POST /nodes/enrol-token", s.enrolToken)
	h("GET /nodes/{id}", s.getNode)
	h("DELETE /nodes/{id}", s.removeNode)
	h("PUT /nodes/{id}/limits", s.setNodeLimits)
	h("GET /nodes/{id}/screenshot", s.nodeScreenshot)
	h("GET /jobs/{id}", s.getJob)
	h("GET /jobs/{id}/logs", s.jobLogs)
	h("POST /jobs/{id}/cancel", s.cancelJob)

	// GET /previews/{id}/open is not here: it is a page navigation with its
	// own request checks, routed in serveAPI.
	h("GET /previews", s.listPreviews)
	h("POST /previews", s.createPreview)
	h("DELETE /previews/{id}", s.deletePreview)

	h("GET /deploy/keys", s.listDeployKeys)
	h("POST /deploy/keys", s.generateDeployKey)
	h("POST /deploy/keys/import", s.importDeployKey)
	h("DELETE /deploy/keys/{id}", s.deleteDeployKey)
	h("GET /deploy/targets", s.listTargets)
	h("POST /deploy/targets", s.createTarget)
	h("PUT /deploy/targets/{id}", s.updateTarget)
	h("DELETE /deploy/targets/{id}", s.deleteTarget)
	h("POST /deploy/targets/{id}/check", s.checkTarget)
	h("GET /deploy/targets/{id}/audit", s.targetAudit)
	h("GET /deployments", s.listDeployments)
	h("POST /deployments", s.startDeployment)
	h("POST /deployments/rollback", s.rollbackDeployment)
	h("GET /deployments/{id}", s.getDeployment)
	h("GET /deployments/{id}/logs", s.deploymentLogs)
	h("GET /backups", s.listBackups)
	h("POST /backups", s.startBackup)
	h("POST /backups/restore", s.restoreBackup)

	h("GET /events", s.handleEvents)

	h("GET /push/key", s.push.handleKey)
	h("POST /push/subscribe", s.push.handleSubscribe)
	h("POST /push/unsubscribe", s.push.handleUnsubscribe)
	s.apiMux = m
}

// queryLimit reads ?limit=. Absent is 0, which the core interfaces read as
// "their default".
func queryLimit(w http.ResponseWriter, r *http.Request) (int, bool) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return 0, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		httpError(w, http.StatusBadRequest, "limit must be a positive integer")
		return 0, false
	}
	return min(n, maxListLimit), true
}

// --------------------------------------------------------------------- meta

// offeredProviders is what the UI lists when an account or session is
// created. gemini is still accepted by the API (existing accounts), but its
// CLI was replaced by antigravity for personal subscriptions.
var offeredProviders = []core.AgentKind{core.AgentClaude, core.AgentCodex, core.AgentAntigravity}

func (s *Server) meta(w http.ResponseWriter, r *http.Request) {
	// Read per request: the owner adds profiles without a restart. A failure
	// must not take the whole of /meta, which the UI needs to start, down.
	audiences := []core.AudienceProfile{}
	if s.deps.Audiences != nil {
		if v, err := s.deps.Audiences(r.Context()); err != nil {
			s.log.Warn("api: audience profiles could not be listed", "err", err)
		} else if v != nil {
			audiences = v
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"audiences":         audiences,
		"ai_traces":         []string{core.AITracesHidden, core.AITracesVisible},
		"version":           s.version,
		"providers":         offeredProviders,
		"preview_domain":    s.cfg.PreviewDomain,
		"node_url":          s.cfg.NodeURL,
		"backup_configured": s.cfg.Backup.Repository != "",
		"github_configured": s.githubConfigured(),
		"discord_enabled":   s.cfg.Discord.TokenFile != "",
		"upload_max_bytes":  maxUploadBody,
		"reauth_seconds":    int(reauthWindow.Seconds()),
	})
}

// ----------------------------------------------------------------- projects

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Projects.List(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(v))
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	var in core.CreateProject
	if !readJSON(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		httpError(w, http.StatusBadRequest, "name is required")
		return
	}
	if in.DefaultAgent != "" && !knownAgent(in.DefaultAgent) {
		httpError(w, http.StatusBadRequest, "unknown agent "+strconv.Quote(string(in.DefaultAgent)))
		return
	}
	p, err := s.deps.Projects.Create(r.Context(), in)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) getProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.deps.Projects.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) archiveProject(w http.ResponseWriter, r *http.Request) {
	if err := s.deps.Projects.Archive(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) updateProject(w http.ResponseWriter, r *http.Request) {
	if s.deps.UpdateProject == nil {
		missing(w, "changing project settings")
		return
	}
	var in core.UpdateProject
	if !readJSON(w, r, &in, false) {
		return
	}
	// The projects service validates every field (core.ErrInvalid is 400)
	// and changes nothing when one is refused.
	p, err := s.deps.UpdateProject(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) audienceCall(w http.ResponseWriter, r *http.Request, fn func(ctx context.Context, id string) (core.AudienceProfile, string, error)) {
	if fn == nil {
		missing(w, "audience profiles")
		return
	}
	profile, text, err := fn(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profile": profile, "instructions": text})
}

func (s *Server) projectAudience(w http.ResponseWriter, r *http.Request) {
	s.audienceCall(w, r, s.deps.AudienceInstructions)
}

func (s *Server) audience(w http.ResponseWriter, r *http.Request) {
	s.audienceCall(w, r, s.deps.Audience)
}

func (s *Server) projectMemory(w http.ResponseWriter, r *http.Request) {
	m, err := s.deps.Projects.Memory(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) listPullRequests(w http.ResponseWriter, r *http.Request) {
	limit, ok := queryLimit(w, r)
	if !ok {
		return
	}
	v, err := s.deps.Projects.PullRequests(r.Context(), r.URL.Query().Get("project"), limit)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(v))
}

// ----------------------------------------------------------------- sessions

func knownAgent(a core.AgentKind) bool {
	switch a {
	case core.AgentClaude, core.AgentCodex, core.AgentGemini, core.AgentAntigravity:
		return true
	}
	return false
}

// The methods *session.Manager has beyond core.Sessions.
type (
	queueCanceller interface {
		CancelQueued(ctx context.Context, sessionID, messageID string) error
	}
	nowSender interface {
		SendNow(ctx context.Context, sessionID, text string) error
	}
	fileAdder interface {
		AddFile(ctx context.Context, sessionID, name string, r io.Reader) (path string, err error)
	}
	sessionDeleter interface {
		Delete(ctx context.Context, sessionID string) error
	}
)

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Sessions.List(r.Context(), r.URL.Query().Get("project"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(v))
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request) {
	var in core.StartSession
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.ProjectID == "" {
		httpError(w, http.StatusBadRequest, "project_id is required")
		return
	}
	if in.Agent != "" && !knownAgent(in.Agent) {
		httpError(w, http.StatusBadRequest, "unknown agent "+strconv.Quote(string(in.Agent)))
		return
	}
	// model and effort end up on the agent CLI's command line. They are
	// passed as single arguments, never through a shell; the length bound
	// and the ban on control characters keep nonsense out of process lists.
	if !validOption(in.Model) || !validOption(in.Effort) {
		httpError(w, http.StatusBadRequest, "model and effort must be short single-line texts")
		return
	}
	sess, err := s.deps.Sessions.Start(r.Context(), in)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

func validOption(v string) bool {
	if len(v) > 100 || !utf8.ValidString(v) || strings.HasPrefix(v, "-") {
		return false
	}
	for _, c := range v {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	sess, err := s.deps.Sessions.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sess, err := s.deps.Sessions.Get(r.Context(), id)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if sess.State != core.SessionClosed {
		httpError(w, http.StatusConflict, "only a closed session can be deleted; close it first")
		return
	}
	if d, ok := s.deps.Sessions.(sessionDeleter); ok {
		err = d.Delete(r.Context(), sess.ID)
	} else {
		err = s.deps.Store.DeleteSession(r.Context(), sess.ID)
	}
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) sessionEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id := r.PathValue("id")
	num := func(name string, min int64) (int64, bool) {
		n, err := strconv.ParseInt(q.Get(name), 10, 64)
		if err != nil || n < min {
			httpError(w, http.StatusBadRequest, name+" must be an integer of at least "+strconv.FormatInt(min, 10))
			return 0, false
		}
		return n, true
	}

	if q.Has("tail") {
		if q.Has("after") || q.Has("limit") {
			httpError(w, http.StatusBadRequest, "tail cannot be combined with after or limit")
			return
		}
		n, ok := num("tail", 1)
		if !ok {
			return
		}
		var before int64
		if q.Has("before") {
			if before, ok = num("before", 1); !ok {
				return
			}
		}
		// The store answers an unknown session with an empty list; the
		// route promises 404.
		if _, err := s.deps.Sessions.Get(r.Context(), id); err != nil {
			s.writeErr(w, r, err)
			return
		}
		v, err := s.deps.Store.TailEvents(r.Context(), id, before, int(min(n, maxEventLimit)))
		if err != nil {
			s.writeErr(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, list(v))
		return
	}
	if q.Has("before") {
		httpError(w, http.StatusBadRequest, "before needs tail")
		return
	}

	var after int64
	limit := int64(defaultEventLimit)
	var ok bool
	if q.Get("after") != "" {
		if after, ok = num("after", 0); !ok {
			return
		}
	}
	if q.Get("limit") != "" {
		if limit, ok = num("limit", 1); !ok {
			return
		}
	}
	v, err := s.deps.Sessions.Events(r.Context(), id, after, int(min(limit, maxEventLimit)))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(v))
}

func (s *Server) sendMessage(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
		Now  bool   `json:"now"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.Text) == "" {
		httpError(w, http.StatusBadRequest, "text is required")
		return
	}
	var err error
	if in.Now {
		sn, ok := s.deps.Sessions.(nowSender)
		if !ok {
			missing(w, "sending a message into the running turn")
			return
		}
		err = sn.SendNow(r.Context(), r.PathValue("id"), in.Text)
	} else {
		err = s.deps.Sessions.Send(r.Context(), r.PathValue("id"), in.Text)
	}
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) cancelQueued(w http.ResponseWriter, r *http.Request) {
	qc, ok := s.deps.Sessions.(queueCanceller)
	if !ok {
		missing(w, "cancelling a queued message")
		return
	}
	if err := qc.CancelQueued(r.Context(), r.PathValue("id"), r.PathValue("messageID")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// validFileName accepts a plain file name: no directories, nothing a
// terminal or a file system would treat specially.
func validFileName(name string) bool {
	if name == "" || len(name) > 255 || name == "." || name == ".." || !utf8.ValidString(name) {
		return false
	}
	for _, c := range name {
		if c < 0x20 || c == 0x7f || c == '/' || c == '\\' {
			return false
		}
	}
	return true
}

// countingReader records how much was read and why reading stopped, so the
// handler can tell "upload too large" from a failure of the receiver.
type countingReader struct {
	r   io.Reader
	n   int64
	err error
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if err != nil && err != io.EOF {
		c.err = err
	}
	return n, err
}

// addSessionFile takes one file for the agent, either as the raw request
// body with ?name=, or as the first file part of a multipart form.
func (s *Server) addSessionFile(w http.ResponseWriter, r *http.Request) {
	fa, ok := s.deps.Sessions.(fileAdder)
	if !ok {
		missing(w, "adding files to a session")
		return
	}
	name := r.URL.Query().Get("name")
	var body io.Reader = r.Body
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "multipart/form-data" {
		mr, err := r.MultipartReader()
		if err != nil {
			httpError(w, http.StatusBadRequest, "invalid multipart body: "+err.Error())
			return
		}
		for {
			part, err := mr.NextPart()
			if err != nil {
				var tooBig *http.MaxBytesError
				if errors.As(err, &tooBig) {
					httpError(w, http.StatusRequestEntityTooLarge, "file too large")
					return
				}
				httpError(w, http.StatusBadRequest, "the multipart body has no file part")
				return
			}
			if part.FileName() == "" {
				continue
			}
			if name == "" {
				name = part.FileName()
			}
			body = part
			break
		}
	}
	if !validFileName(name) {
		httpError(w, http.StatusBadRequest, "name must be a plain file name (query parameter name, or the file name of the multipart part)")
		return
	}
	cr := &countingReader{r: body}
	path, err := fa.AddFile(r.Context(), r.PathValue("id"), name, cr)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(cr.err, &tooBig) {
			httpError(w, http.StatusRequestEntityTooLarge, "file too large")
			return
		}
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": path, "name": name, "size": cr.n})
}

func (s *Server) interruptSession(w http.ResponseWriter, r *http.Request) {
	if err := s.deps.Sessions.Interrupt(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) closeSession(w http.ResponseWriter, r *http.Request) {
	if err := s.deps.Sessions.Close(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) handoffSession(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AccountID string `json:"account_id"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.AccountID == "" {
		httpError(w, http.StatusBadRequest, "account_id is required")
		return
	}
	sess, err := s.deps.Sessions.Handoff(r.Context(), r.PathValue("id"), in.AccountID)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) openPR(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.Title) == "" {
		httpError(w, http.StatusBadRequest, "title is required")
		return
	}
	sess, err := s.deps.Sessions.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	// Projects knows a working tree by the session that created it, which
	// after a handoff is not this one. It announces the pull request on the
	// bus itself.
	var pr core.PullRequest
	if s.deps.OpenPR != nil {
		pr, err = s.deps.OpenPR(r.Context(), sess.ProjectID, sess.Checkout(), sess.ID, in.Title, in.Body)
	} else {
		pr, err = s.deps.Projects.OpenPR(r.Context(), sess.ProjectID, sess.Checkout(), in.Title, in.Body)
	}
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, pr)
}

func (s *Server) sessionJobs(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Nodes.Jobs(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(v))
}

// checkoutCall runs one of the working-tree adapters of Deps for a session.
func (s *Server) checkoutCall(w http.ResponseWriter, r *http.Request, what string, fn func(ctx context.Context, projectID, checkoutID string) (any, error)) {
	if fn == nil {
		missing(w, what)
		return
	}
	sess, err := s.deps.Sessions.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	v, err := fn(r.Context(), sess.ProjectID, sess.Checkout())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeAny(w, v)
}

func (s *Server) sessionCheckout(w http.ResponseWriter, r *http.Request) {
	s.checkoutCall(w, r, "the working tree status", s.deps.CheckoutStatus)
}

func (s *Server) syncSession(w http.ResponseWriter, r *http.Request) {
	s.checkoutCall(w, r, "synchronising the working tree", s.deps.SyncCheckout)
}

func (s *Server) sessionArtifacts(w http.ResponseWriter, r *http.Request) {
	if s.deps.Artifacts == nil {
		missing(w, "the artifact list")
		return
	}
	v, err := s.deps.Artifacts(r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if v == nil {
		v = []struct{}{}
	}
	writeAny(w, v)
}

// downloadArtifact sends a file an agent built. Whatever it contains, the
// browser must store it and never interpret it on our origin: it is always
// an attachment of an opaque type, with sniffing off and, should a browser
// display it regardless, a policy that runs nothing.
func (s *Server) downloadArtifact(w http.ResponseWriter, r *http.Request) {
	if s.deps.OpenArtifact == nil {
		missing(w, "downloading artifacts")
		return
	}
	name := r.PathValue("name")
	if !validFileName(name) {
		httpError(w, http.StatusBadRequest, "invalid artifact name")
		return
	}
	f, err := s.deps.OpenArtifact(r.PathValue("id"), name)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": name})
	if disposition == "" {
		disposition = "attachment"
	}
	h.Set("Content-Disposition", disposition)
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("X-Content-Type-Options", "nosniff")
	// Artifacts can be large; the per-write deadline replaces a total one.
	http.ServeContent(w, r, "", time.Time{}, f)
}

// -------------------------------------------------------------------- inbox

func (s *Server) listQuestions(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Inbox.Open(r.Context(), r.URL.Query().Get("project"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(v))
}

func (s *Server) answerQuestion(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Answer string `json:"answer"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.Answer) == "" {
		httpError(w, http.StatusBadRequest, "answer is required")
		return
	}
	if err := s.deps.Inbox.Answer(r.Context(), r.PathValue("id"), in.Answer); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func truthy(v string) bool { return v == "1" || v == "true" }

func (s *Server) listIdeas(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	v, err := s.deps.Inbox.Ideas(r.Context(), q.Get("project"), truthy(q.Get("unassigned")))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(v))
}

func (s *Server) addIdea(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ProjectID string `json:"project_id"`
		Text      string `json:"text"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.Text) == "" {
		httpError(w, http.StatusBadRequest, "text is required")
		return
	}
	idea, err := s.deps.Inbox.AddIdea(r.Context(), core.Idea{ProjectID: in.ProjectID, Text: in.Text, Source: "web"})
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, idea)
}

func (s *Server) startIdea(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ProjectID string `json:"project_id"`
		// The optional choices of core.StartSession.
		Agent     core.AgentKind `json:"agent"`
		AccountID string         `json:"account_id"`
		Model     string         `json:"model"`
		Effort    string         `json:"effort"`
		Title     string         `json:"title"`
	}
	if !readJSON(w, r, &in, true) {
		return
	}
	if in.Agent != "" && !knownAgent(in.Agent) {
		httpError(w, http.StatusBadRequest, "unknown agent "+strconv.Quote(string(in.Agent)))
		return
	}
	if !validOption(in.Model) || !validOption(in.Effort) {
		httpError(w, http.StatusBadRequest, "model and effort must be short single-line texts")
		return
	}
	idea, err := s.deps.Inbox.GetIdea(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if idea.SessionID != "" {
		httpError(w, http.StatusConflict, "idea was already handed to session "+idea.SessionID)
		return
	}
	projectID := in.ProjectID
	if projectID == "" {
		projectID = idea.ProjectID
	}
	if projectID == "" {
		httpError(w, http.StatusBadRequest, "project_id is required: the idea is not sorted into a project")
		return
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = titleFrom(idea.Text)
	}
	sess, err := s.deps.Sessions.Start(r.Context(), core.StartSession{
		ProjectID: projectID,
		Agent:     in.Agent,
		AccountID: in.AccountID,
		Title:     title,
		Prompt:    idea.Text,
		Model:     in.Model,
		Effort:    in.Effort,
	})
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if err := s.deps.Inbox.AssignIdea(r.Context(), idea.ID, sess.ID); err != nil {
		// The session runs. Failing the request would invite a retry and a
		// second session for the same idea, so the session is returned and
		// the idea stays listed as unassigned.
		s.log.Error("api: session started but idea could not be assigned", "idea", idea.ID, "session", sess.ID, "err", err)
	}
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) moveIdea(w http.ResponseWriter, r *http.Request) {
	var in struct {
		// Empty moves the idea back to "unsorted".
		ProjectID *string `json:"project_id"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.ProjectID == nil {
		httpError(w, http.StatusBadRequest, "project_id is required (empty for unsorted)")
		return
	}
	id := r.PathValue("id")
	if err := s.deps.Inbox.MoveIdea(r.Context(), id, *in.ProjectID); err != nil {
		s.writeErr(w, r, err)
		return
	}
	idea, err := s.deps.Inbox.GetIdea(r.Context(), id)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, idea)
}

// titleFrom makes a session title from the first line of a text.
func titleFrom(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return truncate(strings.TrimSpace(line), 80)
}

func truncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:max-1])) + "…"
}

// ----------------------------------------------------------------- accounts

func (s *Server) listAccounts(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Accounts.List(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(v))
}

func (s *Server) addAccount(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Provider core.AgentKind `json:"provider"`
		Label    string         `json:"label"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if !knownAgent(in.Provider) {
		httpError(w, http.StatusBadRequest, "provider must be claude, codex or antigravity")
		return
	}
	a, err := s.deps.Accounts.Add(r.Context(), in.Provider, strings.TrimSpace(in.Label))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) removeAccount(w http.ResponseWriter, r *http.Request) {
	if err := s.deps.Accounts.Remove(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) setAccountDisabled(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Disabled *bool `json:"disabled"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.Disabled == nil {
		httpError(w, http.StatusBadRequest, "disabled is required")
		return
	}
	if err := s.deps.Accounts.SetDisabled(r.Context(), r.PathValue("id"), *in.Disabled); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// -------------------------------------------------------------------- nodes

func (s *Server) listNodes(w http.ResponseWriter, r *http.Request) {
	v, err := s.deps.Nodes.List(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(v))
}

func (s *Server) getNode(w http.ResponseWriter, r *http.Request) {
	n, err := s.deps.Nodes.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, n)
}

func (s *Server) removeNode(w http.ResponseWriter, r *http.Request) {
	if err := s.deps.Nodes.Remove(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) setNodeLimits(w http.ResponseWriter, r *http.Request) {
	var in proto.Limits
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.Cores < 0 {
		httpError(w, http.StatusBadRequest, "cores must not be negative")
		return
	}
	if err := s.deps.Nodes.SetLimits(r.Context(), r.PathValue("id"), in); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) enrolToken(w http.ResponseWriter, r *http.Request) {
	in := struct {
		TTLMinutes int `json:"ttl_minutes"`
	}{TTLMinutes: 30}
	if !readJSON(w, r, &in, true) {
		return
	}
	// A token lets a machine join and receive the user's code; a day is the
	// longest it may stay valid unused.
	if in.TTLMinutes < 1 || in.TTLMinutes > 24*60 {
		httpError(w, http.StatusBadRequest, "ttl_minutes must be between 1 and 1440")
		return
	}
	token, err := s.deps.Nodes.NewEnrolToken(r.Context(), time.Duration(in.TTLMinutes)*time.Minute)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	helper := "galactus-node"
	if s.cfg.NodeHelperFlake != "" {
		helper = "nix run " + s.cfg.NodeHelperFlake + "#galactus-node --"
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"token": token,
		// Enrol once, then keep the helper running in the foreground. The
		// node installers and the NixOS module run it as a service instead.
		"command": helper + " enrol --url " + s.cfg.NodeURL + " --token " + token + " && " + helper + " run",
	})
}

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

// nodeScreenshot passes on an image made by a node. The node is not trusted
// with what the browser makes of it: the type is fixed, and bytes that are
// not a PNG are not sent at all. That the UI must fetch() it (an <img> is
// refused by checkAPIRequest) keeps other pages from embedding the screen.
func (s *Server) nodeScreenshot(w http.ResponseWriter, r *http.Request) {
	png, err := s.deps.Nodes.Screenshot(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if !bytes.HasPrefix(png, pngMagic) {
		httpError(w, http.StatusBadGateway, "the node did not return a PNG image")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Length", strconv.Itoa(len(png)))
	_, _ = w.Write(png)
}

func (s *Server) getJob(w http.ResponseWriter, r *http.Request) {
	j, err := s.deps.Nodes.GetJob(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request) {
	if err := s.deps.Nodes.CancelJob(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}
