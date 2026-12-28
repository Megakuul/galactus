package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/megakuul/galactus/internal/core"
)

// Integrations are the owner-editable settings behind /settings/integrations
// (docs/API.md, revision 5). internal/app fills them from internal/settings
// and *project.Service, which this package cannot import. All fields are
// required.
type Integrations struct {
	// TokenSource says where the GitHub token in force comes from:
	// "console", "config" or "none".
	TokenSource func() (string, error)
	// SetToken stores the console's token; "" removes it.
	SetToken func(token string) error
	// CheckToken asks GitHub who token is ("" checks the token in force) and
	// returns the login. A token GitHub refuses is an error that wraps
	// core.ErrInvalid and carries GitHub's message. Its errors are shown to
	// the owner and must not contain the token; the handlers remove one
	// they passed in, but cannot know the one in force.
	CheckToken func(ctx context.Context, token string) (login string, err error)
	// Identity returns the values in force.
	Identity func() (owner, name, email string)
	// SetOwner and SetGitIdentity store the console's values; "" unsets one,
	// so that the configuration file's value applies again.
	SetOwner       func(owner string) error
	SetGitIdentity func(name, email string) error
	// GalactusEmail is the address commits name Galactus with as co-author,
	// "" for none; SetGalactusEmail changes it.
	GalactusEmail    func() string
	SetGalactusEmail func(email string) error

	// Accounts are further GitHub tokens and apps, Apps what is done with the
	// apps among them (*project.Service has it), Users the commit identity of each
	// user (*settings.Store has both). IdentityChanged is called when the
	// latter changed. Nil: not offered.
	Accounts        GitHubAccounts
	Apps            GitHubApps
	Users           UserIdentities
	IdentityChanged func()
	// Models3D is the paid service that turns pictures into 3D models. Nil:
	// not offered.
	Models3D Models3D
}

// Models3D is implemented by *model3d.Service. No error contains a token.
type Models3D interface {
	Status(ctx context.Context) (core.Models3DStatus, error)
	SetLimit(credits int) error
	// BeginLogin returns the page where the user logs in to the service.
	BeginLogin(ctx context.Context, user, redirect string) (string, error)
	FinishLogin(ctx context.Context, user, state, code, refused string) error
	Logout(ctx context.Context) error
}

// GitHubAccounts are GitHub tokens beside the main one, each for the
// repositories of some users and organisations.
type GitHubAccounts interface {
	GitHubAccounts() []core.GitHubAccount
	GitHubAccountToken(id string) (string, error)
	AddGitHubAccount(token, login string, owners []string) (core.GitHubAccount, error)
	UpdateGitHubAccount(id, token, login string, owners []string) error
	RemoveGitHubAccount(id string) error
}

// GitHubApps asks GitHub about apps and stores what it says. An app or a key
// GitHub refuses is an error that wraps core.ErrInvalid; no error contains
// the key.
type GitHubApps interface {
	AddGitHubApp(ctx context.Context, appID, key string) (core.GitHubAccount, error)
	SetGitHubAppKey(ctx context.Context, id, key string) error
	// RefreshGitHubApp asks where the app is installed now.
	RefreshGitHubApp(ctx context.Context, id string) (core.GitHubAccount, error)
}

const (
	// githubCheckTimeout bounds one request to GitHub made for these routes.
	githubCheckTimeout = 10 * time.Second
	// How long the answer to "who is this token" is reused. A failure is
	// asked about again sooner: it may have been the network.
	githubCheckTTL      = 10 * time.Minute
	githubCheckRetryTTL = time.Minute
	maxTokenLen         = 512
)

// integState remembers the last check of each token: "" is the main one, the
// others have their account's ID. It is not stored: after a restart the first
// GET asks GitHub again.
type integState struct {
	limit *limiter

	mu     sync.Mutex
	checks map[string]tokenCheck
}

type tokenCheck struct {
	login string
	at    time.Time
	err   string
}

func (st *integState) get(id string) (tokenCheck, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	c, ok := st.checks[id]
	return c, ok
}

func (st *integState) put(id string, c tokenCheck) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.checks == nil {
		st.checks = map[string]tokenCheck{}
	}
	st.checks[id] = c
}

func (st *integState) forget(id string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.checks, id)
}

func newIntegLimiter(now func() time.Time) *limiter {
	return newLimiter(now, 6, 30*time.Second, 12, 15*time.Second)
}

type githubIntegration struct {
	TokenSet    bool       `json:"token_set"`
	TokenSource string     `json:"token_source"`
	Login       string     `json:"login"`
	Owner       string     `json:"owner"`
	CheckedAt   *time.Time `json:"checked_at"`
	Error       *string    `json:"error"`
	// Accounts are the further tokens.
	Accounts []githubAccount `json:"accounts"`
}

type githubAccount struct {
	core.GitHubAccount
	CheckedAt *time.Time `json:"checked_at"`
	Error     *string    `json:"error"`
}

type gitIdentity struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	// GalactusEmail is optional in a request: absent leaves it alone.
	GalactusEmail *string `json:"galactus_email"`
}

type integrationsBody struct {
	GitHub githubIntegration `json:"github"`
	Git    gitIdentity       `json:"git"`
	// Models3D is absent when the server does not offer it.
	Models3D *core.Models3DStatus `json:"models3d,omitempty"`
}

// githubConfigured is "github_configured" of /meta. Without the settings
// store only the configuration file can name a token.
func (s *Server) githubConfigured() bool {
	in := s.deps.Integrations
	if in == nil {
		return s.cfg.GitHubTokenFile != ""
	}
	// An app that is installed nowhere reaches nothing.
	if in.Accounts != nil && slices.ContainsFunc(in.Accounts.GitHubAccounts(), func(a core.GitHubAccount) bool { return len(a.Owners) > 0 }) {
		return true
	}
	src, err := in.TokenSource()
	return err == nil && src != "none"
}

// githubOwners are the users and organisations new repositories can be
// created under, the default one first.
func (s *Server) githubOwners() []string {
	out := []string{}
	in := s.deps.Integrations
	if in == nil {
		if s.cfg.GitHubOwner != "" {
			out = append(out, s.cfg.GitHubOwner)
		}
		return out
	}
	add := func(o string) {
		if o != "" && !slices.ContainsFunc(out, func(x string) bool { return strings.EqualFold(x, o) }) {
			out = append(out, o)
		}
	}
	owner, _, _ := in.Identity()
	add(owner)
	if in.Accounts != nil {
		for _, a := range in.Accounts.GitHubAccounts() {
			for _, o := range a.Owners {
				if a.App != nil && personal(a.App, o) {
					continue // GitHub lets no app create repositories there
				}
				add(o)
			}
		}
	}
	return out
}

func personal(app *core.GitHubApp, owner string) bool {
	return slices.ContainsFunc(app.Installations, func(in core.GitHubInstallation) bool { return in.Personal && in.Owner == owner })
}

func (s *Server) integrations(w http.ResponseWriter) *Integrations {
	if s.deps.Integrations == nil {
		missing(w, "integration settings")
	}
	return s.deps.Integrations
}

// integrationsView builds the body of GET /settings/integrations. When the
// last check of the token is missing or old it asks GitHub, so the status
// is also right after a restart and for a token from the configuration file.
func (s *Server) integrationsView(ctx context.Context, in *Integrations) (integrationsBody, error) {
	src, err := in.TokenSource()
	if err != nil {
		return integrationsBody{}, err
	}
	owner, name, email := in.Identity()
	galactus := in.GalactusEmail()
	out := integrationsBody{
		GitHub: githubIntegration{TokenSet: src != "none", TokenSource: src, Owner: owner},
		Git:    gitIdentity{Name: name, Email: email, GalactusEmail: &galactus},
	}
	out.GitHub.Accounts = []githubAccount{}
	if in.Accounts != nil {
		for _, a := range in.Accounts.GitHubAccounts() {
			out.GitHub.Accounts = append(out.GitHub.Accounts, githubAccount{GitHubAccount: a})
		}
	}

	// Side by side: each may take as long as GitHub takes to fail.
	var wg sync.WaitGroup
	if in.Models3D != nil {
		wg.Go(func() {
			st, err := in.Models3D.Status(ctx)
			if err != nil {
				msg := err.Error()
				st.Error = &msg
			}
			out.Models3D = &st
		})
	}
	if src != "none" {
		wg.Go(func() {
			c := s.checkToken(ctx, "", func(ctx context.Context) (string, error) { return in.CheckToken(ctx, "") })
			out.GitHub.Login = c.login
			out.GitHub.CheckedAt, out.GitHub.Error = c.view()
		})
	}
	for i := range out.GitHub.Accounts {
		a := &out.GitHub.Accounts[i]
		wg.Go(func() {
			c := s.checkToken(ctx, a.ID, func(ctx context.Context) (string, error) {
				if a.App != nil {
					if in.Apps == nil {
						return "", errors.New("GitHub Apps are not available")
					}
					now, err := in.Apps.RefreshGitHubApp(ctx, a.ID)
					if err == nil {
						a.GitHubAccount = now
					}
					return now.Login, err
				}
				token, err := in.Accounts.GitHubAccountToken(a.ID)
				if err != nil {
					return "", err
				}
				login, err := in.CheckToken(ctx, token)
				if err != nil {
					err = errors.New(strings.ReplaceAll(err.Error(), token, "***"))
				}
				return login, err
			})
			a.CheckedAt, a.Error = c.view()
		})
	}
	wg.Wait()
	return out, nil
}

func (c tokenCheck) view() (*time.Time, *string) {
	at := c.at.UTC()
	if c.err == "" {
		return &at, nil
	}
	return &at, &c.err
}

// checkToken returns the last check of a token or an app, or makes a new one
// when that is missing or old.
func (s *Server) checkToken(ctx context.Context, id string, check func(context.Context) (login string, err error)) tokenCheck {
	c, ok := s.integ.get(id)
	ttl := githubCheckTTL
	if c.err != "" {
		ttl = githubCheckRetryTTL
	}
	if age := s.now().Sub(c.at); ok && age >= 0 && age < ttl {
		return c
	}
	c = tokenCheck{at: s.now()}
	cctx, done := context.WithTimeout(ctx, githubCheckTimeout)
	defer done()
	var err error
	if c.login, err = check(cctx); err != nil {
		c.login, c.err = "", err.Error()
	}
	s.integ.put(id, c)
	return c
}

func (s *Server) writeIntegrations(w http.ResponseWriter, r *http.Request, in *Integrations) {
	v, err := s.integrationsView(r.Context(), in)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) getIntegrations(w http.ResponseWriter, r *http.Request) {
	if in := s.integrations(w); in != nil {
		s.writeIntegrations(w, r, in)
	}
}

// models3DLoginPath is the screen the service sends the user back to. It is a
// page of the UI, which hands on what it got: the session cookie is
// SameSite=Strict, so a request that comes from elsewhere has no user.
const models3DLoginPath = "/settings/3d-login"

func (s *Server) models3D(w http.ResponseWriter) (*Integrations, Models3D) {
	in := s.integrations(w)
	if in == nil {
		return nil, nil
	}
	if in.Models3D == nil {
		httpError(w, http.StatusNotImplemented, "this server does not offer 3D models")
		return nil, nil
	}
	return in, in.Models3D
}

// putModels3D stores the limit of a month. It decides about money, so it needs
// a fresh passkey confirmation, like the login.
func (s *Server) putModels3D(w http.ResponseWriter, r *http.Request) {
	in, m := s.models3D(w)
	if in == nil || !s.mayChangeToken(w, r) {
		return
	}
	var body struct {
		Limit int `json:"limit"`
	}
	if !readJSON(w, r, &body, false) {
		return
	}
	if err := m.SetLimit(body.Limit); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.writeIntegrations(w, r, in)
}

func (s *Server) beginModels3DLogin(w http.ResponseWriter, r *http.Request) {
	in, m := s.models3D(w)
	if in == nil || !s.mayChangeToken(w, r) {
		return
	}
	to, err := m.BeginLogin(r.Context(), currentUser(r).ID, s.origin+models3DLoginPath)
	if err != nil {
		s.log.Warn("api: a login for 3D models could not begin", "err", err)
		httpError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": to})
}

// finishModels3DLogin needs no passkey: only the user who began the login with
// one can finish it.
func (s *Server) finishModels3DLogin(w http.ResponseWriter, r *http.Request) {
	in, m := s.models3D(w)
	if in == nil {
		return
	}
	var body struct {
		State string `json:"state"`
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if !readJSON(w, r, &body, false) {
		return
	}
	if err := m.FinishLogin(r.Context(), currentUser(r).ID, body.State, body.Code, body.Error); errors.Is(err, core.ErrInvalid) {
		s.writeErr(w, r, err)
		return
	} else if err != nil {
		s.log.Warn("api: a login for 3D models was not completed", "err", err)
		httpError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.writeIntegrations(w, r, in)
}

func (s *Server) deleteModels3DLogin(w http.ResponseWriter, r *http.Request) {
	in, m := s.models3D(w)
	if in == nil || !s.mayChangeToken(w, r) {
		return
	}
	if err := m.Logout(r.Context()); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.writeIntegrations(w, r, in)
}

// githubOwnerRe is what GitHub accepts as a user or organisation name.
var githubOwnerRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// putGitHubIntegration stores the token, the owner or both. The token is the
// most valuable thing the console can change, so the route needs a fresh
// passkey confirmation, and nothing here may write the token anywhere but
// into the settings store: not into a log line, an error or an event.
func (s *Server) putGitHubIntegration(w http.ResponseWriter, r *http.Request) {
	in := s.integrations(w)
	if in == nil || !s.mayChangeToken(w, r) {
		return
	}
	var body struct {
		Token *string `json:"token"`
		Owner *string `json:"owner"`
	}
	if !readJSON(w, r, &body, false) {
		return
	}
	if body.Token == nil && body.Owner == nil {
		httpError(w, http.StatusBadRequest, "send token, owner or both")
		return
	}
	owner := ""
	if body.Owner != nil {
		owner = strings.TrimSpace(*body.Owner)
		if owner != "" && !githubOwnerRe.MatchString(owner) {
			httpError(w, http.StatusBadRequest, "owner must be a GitHub user or organisation name")
			return
		}
	}
	token, login := "", ""
	if body.Token != nil {
		token = strings.TrimSpace(*body.Token)
	}
	if token != "" {
		var ok bool
		if login, ok = s.checkNewToken(w, r, in, token); !ok {
			return
		}
	}

	// Everything was accepted; only now is anything changed.
	if err := s.storeGitHub(in, body.Token != nil, token, login, body.Owner != nil, owner); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.writeIntegrations(w, r, in)
}

// mayChangeToken asks for the passkey and bounds how often GitHub is asked.
func (s *Server) mayChangeToken(w http.ResponseWriter, r *http.Request) bool {
	if !s.requireFresh(w, r) {
		return false
	}
	if ok, wait := s.integ.limit.allow(s.clientIP(r)); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		httpError(w, http.StatusTooManyRequests, "too many requests, try again later")
		return false
	}
	return true
}

// checkNewToken asks GitHub whose token was entered. When it is none it
// answers the request and returns false.
func (s *Server) checkNewToken(w http.ResponseWriter, r *http.Request, in *Integrations, token string) (login string, ok bool) {
	if len(token) > maxTokenLen || strings.IndexFunc(token, func(c rune) bool { return c <= ' ' || c > '~' }) >= 0 {
		httpError(w, http.StatusBadRequest, "that does not look like a GitHub token: it is one line of letters, digits and underscores")
		return "", false
	}
	ctx, done := context.WithTimeout(r.Context(), githubCheckTimeout)
	defer done()
	login, err := in.CheckToken(ctx, token)
	if err == nil {
		return login, true
	}
	// Whatever produced the message, the token is not repeated.
	msg := strings.ReplaceAll(err.Error(), token, "***")
	if errors.Is(err, core.ErrInvalid) {
		httpError(w, http.StatusBadRequest, msg)
		return "", false
	}
	s.log.Warn("api: a GitHub token could not be checked", "err", msg)
	httpError(w, http.StatusBadGateway, "the token was not stored because GitHub could not be asked about it: "+msg)
	return "", false
}

func (s *Server) storeGitHub(in *Integrations, setToken bool, token, login string, setOwner bool, owner string) error {
	if setToken {
		if err := in.SetToken(token); err != nil {
			return err
		}
		// The next GET asks GitHub about whatever token is in force now,
		// unless this one was just checked.
		s.integ.forget("")
		if token != "" {
			s.integ.put("", tokenCheck{login: login, at: s.now()})
			s.log.Info("api: GitHub token set from the console", "login", login)
		} else {
			s.log.Info("api: GitHub token removed from the console")
		}
	}
	if setOwner {
		if err := in.SetOwner(owner); err != nil {
			return err
		}
	}
	// A first token usually belongs to the account the repositories go to.
	if cur, _, _ := in.Identity(); login != "" && cur == "" {
		if err := in.SetOwner(login); err != nil {
			return err
		}
	}
	return nil
}

var gitEmailRe = regexp.MustCompile(`^[^\s<>@]+@[^\s<>@]+$`)

// badIdentityText reports what git would misread in a name or an address:
// it writes them as "Name <email>" on one header line.
func badIdentityText(v string) bool {
	return strings.ContainsAny(v, "<>") || strings.IndexFunc(v, unicode.IsControl) >= 0
}

// identityProblem says what is wrong with a name and an address for commits,
// "" for nothing.
func identityProblem(name, email string) string {
	bad := badIdentityText(name) || badIdentityText(email)
	name, email = strings.TrimSpace(name), strings.TrimSpace(email)
	switch {
	case bad:
		return "name and email must not contain line breaks, control characters, < or >"
	case name == "":
		return "name is required"
	case len(name) > 100:
		return "name is too long (100 characters at most)"
	case len(email) > 254 || !gitEmailRe.MatchString(email):
		return "email must be an address like name@example.org"
	}
	return ""
}

func (s *Server) putGitIdentity(w http.ResponseWriter, r *http.Request) {
	in := s.integrations(w)
	if in == nil {
		return
	}
	var body gitIdentity
	if !readJSON(w, r, &body, false) {
		return
	}
	name, email := strings.TrimSpace(body.Name), strings.TrimSpace(body.Email)
	if msg := identityProblem(body.Name, body.Email); msg != "" {
		httpError(w, http.StatusBadRequest, msg)
		return
	}
	if g := body.GalactusEmail; g != nil {
		if *g = strings.TrimSpace(*g); *g != "" && identityProblem("Galactus", *g) != "" {
			httpError(w, http.StatusBadRequest, "the address of Galactus's GitHub account must be one like name@example.org, or empty")
			return
		}
	}
	if err := in.SetGitIdentity(name, email); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if body.GalactusEmail != nil {
		if err := in.SetGalactusEmail(*body.GalactusEmail); err != nil {
			s.writeErr(w, r, err)
			return
		}
	}
	s.writeIntegrations(w, r, in)
}
