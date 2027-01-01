package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

const (
	apiPrefix = "/api/v1"

	defaultEventLimit = 1000
	maxEventLimit     = 5000
)

// apiError is an error with its own status code, for the cases the core
// sentinel errors do not cover.
type apiError struct {
	code int
	msg  string
}

func (e *apiError) Error() string { return e.msg }

func notFound(what string) error { return fmt.Errorf("%s %w", what, core.ErrNotFound) }
func invalid(format string, a ...any) error {
	return &apiError{http.StatusBadRequest, fmt.Sprintf(format, a...)}
}

// nodeNameRE is the rule of internal/nodes.
var nodeNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

func conflict(format string, a ...any) error {
	return &apiError{http.StatusConflict, fmt.Sprintf(format, a...)}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, format string, args ...any) {
	writeJSON(w, code, obj{"error": fmt.Sprintf(format, args...)})
}

// writeErr maps errors to status codes the way internal/api does.
func writeErr(w http.ResponseWriter, err error) {
	var ae *apiError
	var na *core.NoAccountError
	var missing *core.MissingSecretsError
	switch {
	case errors.Is(err, errReauth):
		writeJSON(w, http.StatusForbidden, obj{"error": err.Error(), "reauth_required": true})
	case errors.As(err, &ae):
		fail(w, ae.code, "%s", ae.msg)
	case errors.As(err, &missing):
		writeJSON(w, http.StatusBadRequest, obj{"error": err.Error(), "missing_secrets": missing.Names})
	case errors.As(err, &na):
		var until any
		if !na.Until.IsZero() {
			until = na.Until.UTC().Format(time.RFC3339)
		}
		writeJSON(w, http.StatusServiceUnavailable, obj{"error": na.Error(), "until": until})
	case errors.Is(err, core.ErrInvalid):
		fail(w, http.StatusBadRequest, "%v", err)
	case errors.Is(err, core.ErrForbidden):
		fail(w, http.StatusForbidden, "%v", err)
	case errors.Is(err, core.ErrNotFound):
		fail(w, http.StatusNotFound, "%v", err)
	case errors.Is(err, core.ErrConflict):
		fail(w, http.StatusConflict, "%v", err)
	default:
		fail(w, http.StatusInternalServerError, "%v", err)
	}
}

func decode(r *http.Request, v any) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(v); err != nil {
		return invalid("invalid JSON body: %v", err)
	}
	return nil
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func intParam(r *http.Request, name string) (int, bool, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, false, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, false, invalid("%s must be a non-negative integer", name)
	}
	return n, true, nil
}

// limited cuts a list to ?limit=.
func limited[T any](r *http.Request, in []T) ([]T, error) {
	n, ok, err := intParam(r, "limit")
	if err != nil {
		return nil, err
	}
	if ok && n > 0 && n < len(in) {
		in = in[:n]
	}
	return in, nil
}

type empty struct{}

// authed wraps a handler that needs the login cookie.
func (s *server) authed(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.loggedIn(r) {
			fail(w, http.StatusUnauthorized, "login required")
			return
		}
		h(w, r)
	}
}

// respond runs f with the lock held and writes its result as JSON.
func (s *server) respond(w http.ResponseWriter, r *http.Request, f func(r *http.Request) (any, error)) {
	s.mu.Lock()
	v, err := f(r)
	var body []byte
	if err == nil {
		body, err = json.Marshal(v)
	}
	s.mu.Unlock()
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(append(body, '\n'))
}

func (s *server) routes(mux *http.ServeMux) {
	// api registers a JSON route. The handler runs with the lock held and its
	// result is encoded before the lock is released, because results point
	// into the live state.
	api := func(pattern string, f func(r *http.Request) (any, error)) {
		method, path, _ := strings.Cut(pattern, " ")
		mux.HandleFunc(method+" "+apiPrefix+path, s.authed(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(s.opt.latency)
			s.respond(w, r, func(r *http.Request) (any, error) {
				if err := s.guard(pattern, r); err != nil {
					return nil, err
				}
				v, err := f(r)
				if err != nil {
					return nil, err
				}
				return s.cut(r, v), nil
			})
		}))
	}
	// raw registers a route that writes its own response (streams, files,
	// WebSockets). It takes the lock itself.
	raw := func(pattern string, h http.HandlerFunc) {
		method, path, _ := strings.Cut(pattern, " ")
		mux.HandleFunc(method+" "+apiPrefix+path, s.authed(func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			err := s.guard(pattern, r)
			s.mu.Unlock()
			if err != nil {
				writeErr(w, err)
				return
			}
			h(w, r)
		}))
	}

	s.authRoutes(mux)
	s.sessionRoutes(api, raw)
	s.workRoutes(api, raw)
	s.deployRoutes(api, raw)
	s.audienceRoutes(api)
	s.integrationRoutes(api)
	s.backupRoutes(api)
	s.iconRoutes(raw)
	s.asideRoutes(raw)
	s.chatRoutes(api, raw)
	s.resyncRoutes(api)
	s.onwardRoutes(api)
	s.attachmentRoutes(api, raw)
	s.moveProjectRoutes(api, raw)
	s.accessRoutes(api)

	api("GET /meta", func(r *http.Request) (any, error) {
		meta := obj{
			"version":           "0.9.0-dev (fake API)",
			"providers":         []string{"claude", "codex", "antigravity"},
			"agent_features":    core.CompareAgents(),
			"preview_domain":    previewDomain,
			"node_url":          "http://" + r.Host,
			"backup_configured": s.backupConf[core.BackupOfState].Enabled && s.backupConf[core.BackupOfProjects].Enabled,
			"backups":           s.backupSummary(),
			"github_configured": s.integ.token != "" || len(s.integ.accounts) > 0,
			"github_owners":     s.integ.owners(),
			"discord_enabled":   true,
			"upload_max_bytes":  attachMax,
			"reauth_seconds":    int(reauthWindow.Seconds()),
			"audiences":         audienceProfiles,
			"ai_traces":         traceModes,
			"delivery":          []string{core.DeliveryPush, core.DeliveryPullRequest},
		}
		return meta, nil
	})
	api("GET /overview", func(r *http.Request) (any, error) { return s.overview(s.userL(r)), nil })

	// --- projects
	api("GET /projects", func(r *http.Request) (any, error) {
		out := []projectView{}
		for _, p := range sorted(s.projects, func(a, b *core.Project) bool { return a.CreatedAt.Before(b.CreatedAt) }) {
			out = append(out, withIcon(p))
		}
		return out, nil
	})
	api("POST /projects", func(r *http.Request) (any, error) {
		var in core.CreateProject
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		in.Name = strings.TrimSpace(in.Name)
		id := slug(in.Name)
		switch {
		case id == "":
			return nil, invalid("the project needs a name with at least one letter or digit")
		case s.projects[id] != nil:
			return nil, conflict("a project named %q already exists", s.projects[id].Name)
		case in.GitHubRepo != "" && strings.Count(in.GitHubRepo, "/") != 1:
			return nil, invalid("github_repo must be owner/name")
		}
		traces, err := normTraces(in.AITraces)
		if err != nil {
			return nil, err
		}
		audience, err := normAudience(in.Audience)
		if err != nil {
			return nil, err
		}
		delivery, err := normDelivery(in.Delivery)
		if err != nil {
			return nil, err
		}
		p := &core.Project{ID: id, Slug: id, Name: in.Name, GitHubRepo: in.GitHubRepo, DefaultBranch: "main",
			DefaultAgent: in.DefaultAgent, AITraces: traces, Audience: audience, Delivery: delivery, AutoPush: core.AutoPushOn, StandIn: core.StandInAuto, CreatedAt: time.Now().UTC(), Isolated: in.Isolated, Accounts: in.Accounts}
		if p.DefaultAgent == "" {
			p.DefaultAgent = core.AgentClaude
		}
		if err := s.checkIsolation(p); err != nil {
			return nil, err
		}
		if in.CreateRemote && p.GitHubRepo == "" {
			p.GitHubRepo = "megakuul/" + id
		}
		s.projects[id] = p
		s.own(r, kindProject, id)
		if in.GitHubRepo == "" { // an imported repository has what it has
			text := "# " + in.Name + "\n\nNothing written yet. The first session fills this in.\n"
			s.memory[id] = core.Memory{Idea: text, Requirements: text, Status: text, Decisions: text}
		}
		s.publish(core.TopicProject, p)
		return p, nil
	})
	api("GET /projects/{id}", func(r *http.Request) (any, error) {
		if p := s.projects[r.PathValue("id")]; p != nil {
			return withIcon(p), nil
		}
		return nil, notFound("project")
	})
	api("DELETE /projects/{id}", func(r *http.Request) (any, error) {
		p := s.projects[r.PathValue("id")]
		if p == nil {
			return nil, notFound("project")
		}
		p.Archived = true
		s.publish(core.TopicProject, p)
		return empty{}, nil
	})
	api("POST /projects/{id}/delete", func(r *http.Request) (any, error) {
		var in struct {
			Confirm string `json:"confirm"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		p := s.projects[r.PathValue("id")]
		switch {
		case p == nil:
			return nil, notFound("project")
		case in.Confirm != p.Slug:
			return nil, invalid("confirm must be the project's short name, %q", p.Slug)
		}
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		s.deleteProject(p)
		return core.ProjectDeletion{OfflineNodes: []string{}}, nil
	})
	api("GET /projects/{id}/memory", func(r *http.Request) (any, error) {
		if s.projects[r.PathValue("id")] == nil {
			return nil, notFound("project")
		}
		return s.memory[r.PathValue("id")], nil
	})

	// --- inbox
	api("GET /questions", func(r *http.Request) (any, error) {
		pid := r.URL.Query().Get("project")
		sid := r.URL.Query().Get("session")
		out := []*core.Question{}
		for _, q := range sorted(s.questions, func(a, b *core.Question) bool { return a.AskedAt.After(b.AskedAt) }) {
			if (sid != "" && q.SessionID == sid || sid == "" && s.open(q)) && (pid == "" || q.ProjectID == pid) {
				out = append(out, q)
			}
		}
		return out, nil
	})
	api("POST /questions/{id}/pass", func(r *http.Request) (any, error) {
		var in struct {
			To   string `json:"to"`
			Note string `json:"note"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		q := s.questions[r.PathValue("id")]
		switch {
		case q == nil:
			return nil, notFound("question")
		case q.Answered:
			return nil, conflict("the question was already answered")
		case in.To != everyone && !s.mayAnswer(s.users[in.To], q):
			return nil, invalid("that person cannot answer questions of this project")
		}
		now := *q
		now.For, now.PassedBy, now.PassNote = in.To, s.userL(r).ID, strings.TrimSpace(in.Note)
		s.questions[q.ID] = &now
		s.publish(core.TopicQuestion, &now)
		return &now, nil
	})
	api("GET /questions/{id}/people", func(r *http.Request) (any, error) {
		q := s.questions[r.PathValue("id")]
		if q == nil {
			return nil, notFound("question")
		}
		out := []obj{}
		for _, u := range sorted(s.users, func(a, b *user) bool { return a.CreatedAt.Before(b.CreatedAt) }) {
			if s.mayAnswer(u, q) {
				out = append(out, obj{"id": u.ID, "name": u.Name, "role": u.Role})
			}
		}
		return out, nil
	})
	api("POST /questions/{id}/answer", func(r *http.Request) (any, error) {
		var in struct {
			Answer string `json:"answer"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		q := s.questions[r.PathValue("id")]
		switch {
		case q == nil:
			return nil, notFound("question")
		case q.Answered:
			return nil, conflict("the question was already answered")
		case strings.TrimSpace(in.Answer) == "":
			return nil, invalid("the answer is empty")
		}
		q.Answered, q.Answer, q.AnsweredAt = true, in.Answer, time.Now().UTC()
		s.publish(core.TopicQuestion, q)
		if q.SessionID == "" { // imported
			s.ideas[q.ID] = &core.Idea{ID: q.ID, ProjectID: q.ProjectID, Source: "web", CreatedAt: time.Now().UTC(), Text: "Do what follows from this answer.\n\nQuestion: " + q.Text + "\n\nAnswer: " + q.Answer}
			s.publish(core.TopicIdea, s.ideas[q.ID])
			return empty{}, nil
		}
		s.questionAnswered(q)
		return empty{}, nil
	})
	s.autoIdeaRoutes(api)
	s.cleanupRoutes(api)
	s.atLimitRoutes(api)
	s.followUpRoutes(api)
	s.checkRoutes(api)
	api("GET /server", func(r *http.Request) (any, error) { return s.serverStatus(), nil })
	s.diskRoutes(api)
	api("GET /ideas", func(r *http.Request) (any, error) {
		pid := r.URL.Query().Get("project")
		unassigned := r.URL.Query().Get("unassigned") == "1"
		out := []*core.Idea{}
		for _, i := range sorted(s.ideas, func(a, b *core.Idea) bool {
			if a.Priority != b.Priority {
				return a.Priority.Rank() > b.Priority.Rank()
			}
			return a.CreatedAt.After(b.CreatedAt)
		}) {
			if (pid == "" || i.ProjectID == pid) && (!unassigned || i.SessionID == "") {
				out = append(out, i)
			}
		}
		return out, nil
	})
	api("POST /ideas", func(r *http.Request) (any, error) {
		var in struct {
			ProjectID string   `json:"project_id"`
			Text      string   `json:"text"`
			Files     []string `json:"files"`
			After     []string `json:"after"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Text) == "" {
			return nil, invalid("the idea is empty")
		}
		if in.ProjectID != "" && s.projects[in.ProjectID] == nil {
			return nil, notFound("project")
		}
		if err := s.allow(s.userL(r), kindProject, in.ProjectID, levelUse); err != nil {
			return nil, err
		}
		i := &core.Idea{ID: core.NewID(), ProjectID: in.ProjectID, Text: in.Text, Source: "web", CreatedAt: time.Now().UTC(), After: in.After}
		if err := s.checkAfterL(i, in.After); err != nil {
			return nil, err
		}
		var err error
		if i.Files, err = s.takeFilesL("idea:"+i.ID+"/", in.Files); err != nil {
			return nil, err
		}
		s.ideas[i.ID] = i
		s.publish(core.TopicIdea, i)
		return i, nil
	})
	s.ideaEditRoutes(api)
	api("PUT /ideas/{id}/priority", func(r *http.Request) (any, error) {
		p, err := priority(r)
		if err != nil {
			return nil, err
		}
		i := s.ideas[r.PathValue("id")]
		if i == nil {
			return nil, notFound("idea")
		}
		i.Priority = p
		s.publish(core.TopicIdea, i)
		return i, nil
	})
	api("POST /ideas/{id}/move", func(r *http.Request) (any, error) {
		var in struct {
			ProjectID *string `json:"project_id"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		i := s.ideas[r.PathValue("id")]
		if i == nil {
			return nil, notFound("idea")
		}
		if in.ProjectID == nil {
			return nil, invalid("project_id is required; the empty string moves the idea back to unsorted")
		}
		if *in.ProjectID != "" && s.projects[*in.ProjectID] == nil {
			return nil, notFound("project")
		}
		if err := s.allow(s.userL(r), kindProject, *in.ProjectID, levelUse); err != nil {
			return nil, err
		}
		i.ProjectID = *in.ProjectID
		s.publish(core.TopicIdea, i)
		return i, nil
	})
	api("POST /ideas/{id}/done", func(r *http.Request) (any, error) {
		var in struct {
			Done *bool `json:"done"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		i := s.ideas[r.PathValue("id")]
		switch {
		case i == nil:
			return nil, notFound("idea")
		case in.Done == nil:
			return nil, invalid("done is required")
		case i.SessionID == "":
			return nil, conflict("the idea has not been started")
		}
		i.Done = ""
		if *in.Done {
			i.Done = core.IdeaDoneUser
		}
		s.publish(core.TopicIdea, i)
		return i, nil
	})
	api("POST /ideas/{id}/start", func(r *http.Request) (any, error) {
		// Besides project_id the optional agent, account_id, model, effort
		// and title of StartSession (Revision 4), and what to tell the
		// session instead of the idea's own text and files.
		var in struct {
			core.StartSession
			Files *[]string `json:"files"`
			Early bool      `json:"early"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		i := s.ideas[r.PathValue("id")]
		if i == nil {
			return nil, notFound("idea")
		}
		if ahead := s.aheadL(i); len(ahead) > 0 && !in.Early {
			return nil, conflict("%s", core.AheadReason(i.ProjectID, ahead))
		}
		if ss := s.sess[i.SessionID]; ss != nil && ss.State != core.SessionClosed {
			return nil, conflict("the idea was already started")
		}
		if in.ProjectID == "" {
			in.ProjectID = i.ProjectID
		}
		if in.ProjectID == "" {
			return nil, invalid("choose a project for the idea first")
		}
		if in.Title == "" {
			in.Title = firstLine(i.Text)
		}
		if in.Prompt == "" {
			in.Prompt = i.Text
		}
		var refs []string
		if in.Files != nil {
			refs = *in.Files
		} else {
			for _, f := range i.Files {
				refs = append(refs, "idea:"+i.ID+"/"+f.Name)
			}
		}
		var err error
		if in.Prompt, err = s.mentionL(in.Prompt, refs); err != nil {
			return nil, err
		}
		ss, err := s.startSession(s.userL(r), in.StartSession)
		if err != nil {
			return nil, err
		}
		i.ProjectID, i.SessionID, i.Done = in.ProjectID, ss.ID, ""
		s.publish(core.TopicIdea, i)
		return ss, nil
	})
	api("GET /deliveries", func(r *http.Request) (any, error) {
		pid := r.URL.Query().Get("project")
		out := []core.Delivered{}
		for _, d := range s.deliveries {
			if pid == "" || d.ProjectID == pid {
				out = append(out, d)
			}
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].DeliveredAt.After(out[j].DeliveredAt) })
		return limited(r, out)
	})
	api("GET /pull-requests", func(r *http.Request) (any, error) {
		pid := r.URL.Query().Get("project")
		out := []core.PullRequestOpened{}
		for _, p := range s.prs {
			if pid == "" || p.ProjectID == pid {
				out = append(out, p)
			}
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].OpenedAt.After(out[j].OpenedAt) })
		return limited(r, out)
	})

	// --- accounts
	api("GET /accounts", func(r *http.Request) (any, error) {
		return sorted(s.accounts, func(a, b *core.Account) bool {
			if a.Provider != b.Provider {
				return a.Provider < b.Provider
			}
			return a.Label < b.Label
		}), nil
	})
	api("POST /accounts", func(r *http.Request) (any, error) {
		var in struct {
			Provider core.AgentKind `json:"provider"`
			Label    string         `json:"label"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		switch in.Provider {
		case core.AgentClaude, core.AgentCodex, core.AgentGemini, core.AgentAntigravity:
		default:
			return nil, invalid("unknown provider %q", in.Provider)
		}
		if strings.TrimSpace(in.Label) == "" {
			return nil, invalid("the account needs a label")
		}
		id := core.NewID()
		a := &core.Account{ID: id, Provider: in.Provider, Label: strings.TrimSpace(in.Label),
			KeepWindow: in.Provider == core.AgentClaude || in.Provider == core.AgentCodex,
			ConfigDir:  "/var/lib/galactus/accounts/" + id, Usage: core.Usage{WindowPercent: -1, WeeklyPercent: -1}}
		s.accounts[id] = a
		s.own(r, kindAccount, id)
		s.publish(core.TopicAccount, a)
		return a, nil
	})
	api("DELETE /accounts/{id}", func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		if s.accounts[id] == nil {
			return nil, notFound("account")
		}
		delete(s.accounts, id)
		delete(s.shares, kindAccount+"/"+id)
		s.publish(core.TopicAccountRemoved, id)
		return empty{}, nil
	})
	// The demo's CLIs always answer: a check signs the account in and reads
	// the list a real CLI of that provider printed.
	api("POST /accounts/{id}/check", func(r *http.Request) (any, error) {
		a := s.accounts[r.PathValue("id")]
		if a == nil {
			return nil, notFound("account")
		}
		if a.NeedsLogin {
			a.Info.CheckedAt = time.Now()
			s.publish(core.TopicAccount, a)
			return a, nil
		}
		plan := a.Info.Plan
		if plan == "" {
			plan = map[core.AgentKind]string{core.AgentClaude: "Claude Max", core.AgentCodex: "pro", core.AgentAntigravity: "Google AI Ultra"}[a.Provider]
		}
		a.Info = seedInfo(a.Provider, plan, time.Now())
		if a.Usage.WindowPercent < 0 {
			a.Usage.WindowPercent, a.Usage.WeeklyPercent = 4, 11
			a.Usage.WindowResets, a.Usage.WeeklyResets = time.Now().Add(4*time.Hour), time.Now().Add(6*24*time.Hour)
		}
		a.Usage.UpdatedAt = time.Now()
		s.publish(core.TopicAccount, a)
		return a, nil
	})
	api("GET /agents", func(r *http.Request) (any, error) {
		var all []core.Account
		for _, a := range s.accounts {
			if s.levelOf(s.userL(r), kindAccount, a.ID) >= levelUse {
				all = append(all, *a)
			}
		}
		catalog := core.Catalog(all)
		out := []core.AgentCatalog{}
		for _, k := range []core.AgentKind{core.AgentClaude, core.AgentCodex, core.AgentAntigravity} {
			c, ok := catalog[k]
			if !ok {
				c = core.AgentCatalog{Agent: k, Models: []core.Model{}}
			}
			out = append(out, c)
		}
		return out, nil
	})
	api("POST /accounts/{id}/disabled", func(r *http.Request) (any, error) {
		var in struct {
			Disabled bool `json:"disabled"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		a := s.accounts[r.PathValue("id")]
		if a == nil {
			return nil, notFound("account")
		}
		a.Disabled = in.Disabled
		s.publish(core.TopicAccount, a)
		return empty{}, nil
	})
	api("POST /accounts/{id}/headroom", func(r *http.Request) (any, error) {
		var in struct {
			Percent int `json:"percent"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		a := s.accounts[r.PathValue("id")]
		if a == nil {
			return nil, notFound("account")
		}
		a.Headroom = in.Percent
		s.publish(core.TopicAccount, a)
		return empty{}, nil
	})
	api("POST /accounts/{id}/size", func(r *http.Request) (any, error) {
		var in struct {
			Size float64 `json:"size"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		a := s.accounts[r.PathValue("id")]
		if a == nil {
			return nil, notFound("account")
		}
		a.SizeSet = in.Size
		s.publish(core.TopicAccount, a)
		return empty{}, nil
	})
	api("POST /accounts/{id}/keep-window", func(r *http.Request) (any, error) {
		var in struct {
			On bool `json:"on"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		a := s.accounts[r.PathValue("id")]
		if a == nil {
			return nil, notFound("account")
		}
		a.KeepWindow = in.On
		s.publish(core.TopicAccount, a)
		return empty{}, nil
	})
	raw("GET /accounts/{id}/login", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		a := s.accounts[r.PathValue("id")]
		var provider core.AgentKind
		if a != nil {
			provider = a.Provider
		}
		s.mu.Unlock()
		if a == nil {
			writeErr(w, notFound("account"))
			return
		}
		loginTerminal(w, r, provider, func() {
			// A fresh login makes the usage known, like the first report of a
			// real CLI would.
			s.mu.Lock()
			defer s.mu.Unlock()
			if a := s.accounts[r.PathValue("id")]; a != nil && a.NeedsLogin {
				a.NeedsLogin, a.Info.LoggedIn = false, true
				s.publish(core.TopicAccount, a)
			} else if a != nil && a.Usage.WindowPercent < 0 {
				now := time.Now().UTC()
				a.Usage.WindowPercent, a.Usage.WeeklyPercent = 0, 3
				a.Usage.WindowResets, a.Usage.WeeklyResets, a.Usage.UpdatedAt = now.Add(5*time.Hour), now.Add(7*24*time.Hour), now
				s.publish(core.TopicAccount, a)
			}
		})
	})

	// --- nodes
	api("GET /nodes", func(r *http.Request) (any, error) {
		return sorted(s.nodes, func(a, b *core.Node) bool { return a.Name < b.Name }), nil
	})
	api("GET /nodes/{id}", func(r *http.Request) (any, error) {
		if n := s.nodes[r.PathValue("id")]; n != nil {
			return n, nil
		}
		return nil, notFound("node")
	})
	api("DELETE /nodes/{id}", func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		if s.nodes[id] == nil {
			return nil, notFound("node")
		}
		delete(s.nodes, id)
		delete(s.shares, kindNode+"/"+id)
		s.publish(core.TopicNodeRemoved, id)
		return empty{}, nil
	})
	api("PUT /nodes/{id}/name", func(r *http.Request) (any, error) {
		var in struct {
			Name string `json:"name"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		n := s.nodes[r.PathValue("id")]
		switch {
		case n == nil:
			return nil, notFound("node")
		case !nodeNameRE.MatchString(in.Name):
			return nil, invalid("a node name has 1 to 63 letters, digits, '.', '_' or '-' and starts with a letter or digit")
		}
		for _, o := range s.nodes {
			if o != n && (o.ID == in.Name || strings.EqualFold(o.Name, in.Name)) {
				return nil, conflict("another node is already called %q", in.Name)
			}
		}
		n.Name = in.Name
		s.publish(core.TopicNode, n)
		return empty{}, nil
	})
	api("PUT /nodes/{id}/limits", func(r *http.Request) (any, error) {
		var in struct {
			proto.Limits
			Isolation *proto.Isolation `json:"isolation"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		n := s.nodes[r.PathValue("id")]
		switch {
		case n == nil:
			return nil, notFound("node")
		case in.Cores < 0 || in.Cores > float64(n.Capabilities.CPU.Threads):
			return nil, invalid("cores must be between 0 and %d, the threads of %s", n.Capabilities.CPU.Threads, n.Name)
		case in.MemoryBytes > n.Capabilities.MemoryBytes:
			return nil, invalid("memory exceeds what %s has (%d GiB)", n.Name, n.Capabilities.MemoryBytes>>30)
		}
		if in.Isolation == nil {
			in.Isolation = &n.Limits.Isolation
		}
		if _, err := proto.ParseIsolation(string(*in.Isolation)); err != nil {
			return nil, invalid("%v", err)
		}
		in.Limits.Isolation = *in.Isolation
		n.Limits = in.Limits
		s.applyIsolation(n)
		if in.Paused {
			n.Load.JobCores, n.Load.JobMemoryBytes, n.Load.RunningJobs = 0, 0, 0
		}
		s.publish(core.TopicNode, n)
		return empty{}, nil
	})
	api("POST /nodes/enrol-token", func(r *http.Request) (any, error) {
		var in struct {
			TTLMinutes int `json:"ttl_minutes"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.TTLMinutes < 0 || in.TTLMinutes > 24*60 {
			return nil, invalid("ttl_minutes must be between 1 and 1440")
		}
		// "<secret>.<CA fingerprint>", the form internal/proto documents.
		tok := b64(randBytes(18)) + "." + b64(randBytes(32))
		// Nobody runs the command against a fake, so the node enrols itself:
		// the UI's "waiting for the node" state then completes.
		owner := s.userL(r).ID
		s.after(12*time.Second, func() { s.enrolGanymede(owner) })
		return core.NewEnrolCommand("", "http://"+r.Host, tok), nil
	})
	api("POST /nodes/{id}/screen", func(r *http.Request) (any, error) {
		nid := r.PathValue("id")
		if s.nodes[nid] == nil {
			return nil, notFound("node")
		}
		for _, p := range s.previews {
			if p.NodeID == nid && p.JobID == "" && p.Port == proto.ScreenPort {
				return p, nil
			}
		}
		id := randID(16)
		p := &core.Preview{ID: id, NodeID: nid, Port: proto.ScreenPort, URL: "https://" + id + "." + previewDomain, CreatedAt: time.Now().UTC()}
		s.previews[id] = p
		s.publish(core.TopicPreview, p)
		return p, nil
	})
	raw("GET /nodes/{id}/screenshot", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(s.opt.latency * 5) // a real capture takes a moment
		s.mu.Lock()
		n := s.nodes[r.PathValue("id")]
		var name, osName string
		var online, display bool
		if n != nil {
			name, osName, online, display = n.Name, n.Capabilities.OS, n.Online, len(n.Capabilities.Displays) > 0
		}
		s.mu.Unlock()
		// An <img src> to this URL must not work: the real server refuses
		// navigations and image loads so a foreign page cannot embed it.
		if d := r.Header.Get("Sec-Fetch-Dest"); d != "" && d != "empty" {
			fail(w, http.StatusForbidden, "load the screenshot with fetch()")
			return
		}
		switch {
		case n == nil:
			writeErr(w, notFound("node"))
		case !online:
			fail(w, http.StatusServiceUnavailable, "node %s is offline", name)
		case !display:
			fail(w, http.StatusBadGateway, "screenshot failed on %s: no display server is running", name)
		case osName == "darwin":
			fail(w, http.StatusBadGateway, "screenshot failed on %s: screen recording permission was not granted to galactus-node", name)
		default:
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Cache-Control", "no-store")
			w.Write(fakeScreenshot(time.Now().Unix()))
		}
	})

	// --- push
	api("GET /push/key", func(r *http.Request) (any, error) {
		return obj{"public_key": s.vapid}, nil
	})
	api("POST /push/subscribe", func(r *http.Request) (any, error) {
		var body json.RawMessage
		if err := decode(r, &body); err != nil {
			return nil, err
		}
		var sub struct {
			Endpoint string `json:"endpoint"`
		}
		json.Unmarshal(body, &sub)
		if sub.Endpoint == "" {
			return nil, invalid("the subscription has no endpoint")
		}
		s.push[sub.Endpoint] = body
		log.Printf("push subscription stored: %.60s", sub.Endpoint)
		return empty{}, nil
	})
	api("POST /push/unsubscribe", func(r *http.Request) (any, error) {
		var in struct {
			Endpoint string `json:"endpoint"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		delete(s.push, in.Endpoint)
		return empty{}, nil
	})

	// --- live updates
	raw("GET /events", s.serveEvents)

	// Unknown API paths answer in the API's error format, never with the UI.
	mux.HandleFunc(apiPrefix+"/", func(w http.ResponseWriter, r *http.Request) {
		fail(w, http.StatusNotFound, "no such route in the devserver: %s %s", r.Method, r.URL.Path)
	})
}

func (s *server) serveEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		fail(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	topics := map[string]bool{}
	for _, t := range strings.Split(r.URL.Query().Get("topics"), ",") {
		if t = strings.TrimSpace(t); t == "" {
			continue
		}
		if !allTopics[t] {
			fail(w, http.StatusBadRequest, "unknown topic %q", t)
			return
		}
		topics[t] = true
	}
	// Deltas come in bursts of dozens per second; the buffer absorbs them.
	ch := make(chan sseMsg, 1024)
	s.mu.Lock()
	sub := subscriber{topics: topics}
	if u := s.userL(r); u != nil {
		sub.user = u.ID
	}
	s.subs[ch] = sub
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 3000\n\n")
	fl.Flush()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		case m := <-ch:
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", m.topic, m.data)
			// Drain what is already queued before flushing once.
			for more := true; more; {
				select {
				case m = <-ch:
					fmt.Fprintf(w, "event: %s\ndata: %s\n\n", m.topic, m.data)
				default:
					more = false
				}
			}
			fl.Flush()
		}
	}
}

// overview is the home screen in one call, cut down to what u may see:
// locked. Arrays are never null.
func (s *server) overview(u *user) obj {
	sees := func(project string) bool { return s.projectLevel(u, project) >= levelRead }
	questions := []*core.Question{}
	for _, q := range sorted(s.questions, func(a, b *core.Question) bool { return a.AskedAt.After(b.AskedAt) }) {
		if s.open(q) && sees(q.ProjectID) {
			questions = append(questions, q)
		}
	}
	sessions := []*core.Session{}
	running := 0
	for _, ss := range sorted(s.sess, func(a, b *core.Session) bool { return a.UpdatedAt.After(b.UpdatedAt) }) {
		if !sees(ss.ProjectID) {
			continue
		}
		switch ss.State {
		case core.SessionRunning:
			running++
		case core.SessionIdle, core.SessionWaiting, core.SessionLimited, core.SessionFailed:
			if len(sessions) < 50 {
				sessions = append(sessions, ss)
			}
		}
	}
	prs := keep(s.prs, func(p core.PullRequestOpened) bool { return sees(p.ProjectID) })
	sort.SliceStable(prs, func(i, j int) bool { return prs[i].OpenedAt.After(prs[j].OpenedAt) })
	prs = prs[:min(10, len(prs))]
	depRunning, depRecent := []*core.Deployment{}, []*core.Deployment{}
	for _, d := range sorted(s.deployments, func(a, b *core.Deployment) bool { return a.StartedAt.After(b.StartedAt) }) {
		if !u.everything() {
			break // deployments are the administrators' and maintainers'
		}
		if !deployEnded(d.State) {
			depRunning = append(depRunning, d)
		} else if len(depRecent) < 10 {
			depRecent = append(depRecent, d)
		}
	}
	nodes := []obj{}
	offline := 0
	for _, n := range sorted(s.nodes, func(a, b *core.Node) bool { return a.Name < b.Name }) {
		if s.levelOf(u, kindNode, n.ID) < levelUse {
			continue
		}
		if !n.Online {
			offline++
			continue
		}
		nodes = append(nodes, obj{"id": n.ID, "name": n.Name, "online": true, "last_seen": n.LastSeen, "limits": n.Limits, "load": n.Load})
	}
	return obj{
		"questions": questions, "sessions": sessions, "sessions_running": running, "pull_requests": prs,
		"deployments": obj{"running": depRunning, "recent": depRecent},
		"nodes":       nodes, "nodes_offline": offline,
		"accounts": keep(sorted(s.accounts, func(a, b *core.Account) bool {
			if a.Provider != b.Provider {
				return a.Provider < b.Provider
			}
			return a.Label < b.Label
		}), func(a *core.Account) bool { return s.levelOf(u, kindAccount, a.ID) >= levelUse }),
	}
}

// priority reads {"priority": "high" | "normal" | "low"}.
func priority(r *http.Request) (core.Priority, error) {
	var in struct {
		Priority *core.Priority `json:"priority"`
	}
	if err := decode(r, &in); err != nil {
		return "", err
	}
	if in.Priority != nil && *in.Priority == "normal" {
		*in.Priority = core.PriorityNormal
	}
	if in.Priority == nil || !in.Priority.Valid() {
		return "", invalid("priority must be high, normal or low")
	}
	return *in.Priority, nil
}
