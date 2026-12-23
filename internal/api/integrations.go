package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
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
	// AssistedBy says whether commits made in sessions name Galactus as
	// their helper; SetAssistedBy changes it.
	AssistedBy    func() bool
	SetAssistedBy func(on bool) error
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

// integState remembers the last check of the token in force. It is not
// stored: after a restart the first GET asks GitHub again.
type integState struct {
	limit *limiter

	mu        sync.Mutex
	checked   bool
	login     string
	checkedAt time.Time
	err       string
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
}

type gitIdentity struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	// AssistedBy is optional in a request: absent leaves it alone.
	AssistedBy *bool `json:"assisted_by"`
}

type integrationsBody struct {
	GitHub githubIntegration `json:"github"`
	Git    gitIdentity       `json:"git"`
}

// githubConfigured is "github_configured" of /meta. Without the settings
// store only the configuration file can name a token.
func (s *Server) githubConfigured() bool {
	in := s.deps.Integrations
	if in == nil {
		return s.cfg.GitHubTokenFile != ""
	}
	src, err := in.TokenSource()
	return err == nil && src != "none"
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
	assisted := in.AssistedBy()
	out := integrationsBody{
		GitHub: githubIntegration{TokenSet: src != "none", TokenSource: src, Owner: owner},
		Git:    gitIdentity{Name: name, Email: email, AssistedBy: &assisted},
	}
	if src == "none" {
		return out, nil
	}

	st := &s.integ
	st.mu.Lock()
	defer st.mu.Unlock()
	ttl := githubCheckTTL
	if st.err != "" {
		ttl = githubCheckRetryTTL
	}
	if age := s.now().Sub(st.checkedAt); !st.checked || age < 0 || age >= ttl {
		cctx, done := context.WithTimeout(ctx, githubCheckTimeout)
		login, err := in.CheckToken(cctx, "")
		done()
		st.checked, st.login, st.checkedAt, st.err = true, login, s.now(), ""
		if err != nil {
			st.login, st.err = "", err.Error()
		}
	}
	at := st.checkedAt.UTC()
	out.GitHub.Login, out.GitHub.CheckedAt = st.login, &at
	if st.err != "" {
		msg := st.err
		out.GitHub.Error = &msg
	}
	return out, nil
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

// githubOwnerRe is what GitHub accepts as a user or organisation name.
var githubOwnerRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// putGitHubIntegration stores the token, the owner or both. The token is the
// most valuable thing the console can change, so the route needs a fresh
// passkey confirmation, and nothing here may write the token anywhere but
// into the settings store: not into a log line, an error or an event.
func (s *Server) putGitHubIntegration(w http.ResponseWriter, r *http.Request) {
	in := s.integrations(w)
	if in == nil || !s.requireFresh(w, r) {
		return
	}
	if ok, wait := s.integ.limit.allow(s.clientIP(r)); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		httpError(w, http.StatusTooManyRequests, "too many requests, try again later")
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
		if len(token) > maxTokenLen || strings.IndexFunc(token, func(c rune) bool { return c <= ' ' || c > '~' }) >= 0 {
			httpError(w, http.StatusBadRequest, "that does not look like a GitHub token: it is one line of letters, digits and underscores")
			return
		}
		ctx, done := context.WithTimeout(r.Context(), githubCheckTimeout)
		var err error
		login, err = in.CheckToken(ctx, token)
		done()
		if err != nil {
			// Whatever produced the message, the token is not repeated.
			msg := strings.ReplaceAll(err.Error(), token, "***")
			if errors.Is(err, core.ErrInvalid) {
				httpError(w, http.StatusBadRequest, msg)
				return
			}
			s.log.Warn("api: a GitHub token could not be checked", "err", msg)
			httpError(w, http.StatusBadGateway, "the token was not stored because GitHub could not be asked about it: "+msg)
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

func (s *Server) storeGitHub(in *Integrations, setToken bool, token, login string, setOwner bool, owner string) error {
	st := &s.integ
	st.mu.Lock()
	defer st.mu.Unlock()
	if setToken {
		if err := in.SetToken(token); err != nil {
			return err
		}
		// The next GET asks GitHub about whatever token is in force now,
		// unless this one was just checked.
		st.checked, st.login, st.err = false, "", ""
		if token != "" {
			st.checked, st.login, st.checkedAt = true, login, s.now()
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
	switch {
	case badIdentityText(body.Name) || badIdentityText(body.Email):
		httpError(w, http.StatusBadRequest, "name and email must not contain line breaks, control characters, < or >")
	case name == "":
		httpError(w, http.StatusBadRequest, "name is required")
	case len(name) > 100:
		httpError(w, http.StatusBadRequest, "name is too long (100 characters at most)")
	case len(email) > 254 || !gitEmailRe.MatchString(email):
		httpError(w, http.StatusBadRequest, "email must be an address like name@example.org")
	default:
		if err := in.SetGitIdentity(name, email); err != nil {
			s.writeErr(w, r, err)
			return
		}
		if body.AssistedBy != nil {
			if err := in.SetAssistedBy(*body.AssistedBy); err != nil {
				s.writeErr(w, r, err)
				return
			}
		}
		s.writeIntegrations(w, r, in)
	}
}
