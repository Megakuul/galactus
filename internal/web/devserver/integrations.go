package main

import (
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/megakuul/galactus/internal/core"
)

// integrations is the state behind /settings/integrations (docs/API.md,
// revision 5). There is no GitHub here: a token that starts with "bad" is
// refused the way GitHub refuses one, every other token belongs to the
// account demoLogin. The token itself is kept only to know that one is set.
type integrations struct {
	token     string
	login     string
	owner     string
	checkedAt time.Time
	name      string
	email     string
	assisted  bool
	// 3D models: a key that starts with "bad" is refused, one that starts
	// with "empty" has no credit.
	key3D   bool
	empty3D bool
	limit3D int
	// Further tokens, and the commit identity of whoever the demo is.
	accounts []core.GitHubAccount
	mine     core.UserGit
}

func (g integrations) owners() []string {
	out := []string{}
	if g.owner != "" {
		out = append(out, g.owner)
	}
	for _, a := range g.accounts {
		out = append(out, a.Owners...)
	}
	return out
}

const demoLogin = "nova-lindqvist"

func seedIntegrations() integrations {
	return integrations{
		token: "seeded", login: demoLogin, owner: demoLogin, checkedAt: time.Now().Add(-4 * time.Minute),
		name: "galactus", email: "galactus@localhost", limit3D: 1000,
		accounts: []core.GitHubAccount{{ID: "gh-acme", Login: "acme-bot", Owners: []string{"acme", "acme-labs"}},
			demoApp("gh-app", "galactus-widgets", "1234567", core.GitHubInstallation{ID: 1, Owner: "widgets-inc", Missing: []string{"Pull requests: read and write"}})},
	}
}

func (s *server) integrationsView() obj {
	g := s.integ
	source, checked := "none", any(nil)
	if g.token != "" {
		source, checked = "console", g.checkedAt.UTC().Format(time.RFC3339)
	}
	accounts := []obj{}
	for _, a := range g.accounts {
		o := obj{"id": a.ID, "login": a.Login, "owners": a.Owners, "checked_at": g.checkedAt.UTC().Format(time.RFC3339), "error": nil}
		if a.App != nil {
			o["app"] = a.App
		}
		accounts = append(accounts, o)
	}
	models := obj{"service": "Tripo", "key_set": g.key3D, "limit_cents": g.limit3D, "spent_cents": 0, "price_cents": 40, "balance_cents": nil, "error": nil}
	if g.key3D {
		models["spent_cents"], models["balance_cents"] = 120, 1380
		if g.empty3D {
			models["spent_cents"], models["balance_cents"] = 0, 0
		}
	}
	return obj{
		"models3d": models,
		"github":   obj{"accounts": accounts, "token_set": g.token != "", "token_source": source, "login": g.login, "owner": g.owner, "checked_at": checked, "error": nil},
		"git":      obj{"name": g.name, "email": g.email, "assisted_by": g.assisted},
	}
}

var (
	ownerRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	emailRe = regexp.MustCompile(`^[^\s<>@]+@[^\s<>@]+$`)
)

func badIdentityText(v string) bool {
	return strings.ContainsAny(v, "<>") || strings.IndexFunc(v, unicode.IsControl) >= 0
}

func (s *server) integrationRoutes(api apiFunc) {
	s.accountRoutes(api)
	s.myGitRoutes(api)
	api("GET /settings/integrations", func(r *http.Request) (any, error) { return s.integrationsView(), nil })
	api("PUT /settings/integrations/github", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		var in struct {
			Token *string `json:"token"`
			Owner *string `json:"owner"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.Token == nil && in.Owner == nil {
			return nil, invalid("send token, owner or both")
		}
		next := s.integ
		if in.Owner != nil {
			if next.owner = strings.TrimSpace(*in.Owner); next.owner != "" && !ownerRe.MatchString(next.owner) {
				return nil, invalid("owner must be a GitHub user or organisation name")
			}
		}
		if in.Token != nil {
			token := strings.TrimSpace(*in.Token)
			switch {
			case token == "":
				next.token, next.login = "", ""
			case len(token) > 512 || strings.IndexFunc(token, func(c rune) bool { return c <= ' ' || c > '~' }) >= 0:
				return nil, invalid("that does not look like a GitHub token: it is one line of letters, digits and underscores")
			case strings.HasPrefix(token, "bad"):
				return nil, invalid("GitHub did not accept the token: Bad credentials")
			default:
				next.token, next.login, next.checkedAt = token, demoLogin, time.Now()
				if next.owner == "" {
					next.owner = demoLogin
				}
			}
		}
		s.integ = next
		return s.integrationsView(), nil
	})
	api("PUT /settings/integrations/models3d", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		var in struct {
			Key        *string `json:"key"`
			LimitCents *int    `json:"limit_cents"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.Key == nil && in.LimitCents == nil {
			return nil, invalid("send key, limit_cents or both")
		}
		if in.LimitCents != nil {
			if *in.LimitCents < 1 || *in.LimitCents > 100_000 {
				return nil, invalid("the limit must be between 0.01 and 1000 USD a month; remove the key to spend nothing")
			}
			s.integ.limit3D = *in.LimitCents
		}
		if in.Key != nil {
			if strings.HasPrefix(*in.Key, "bad") {
				return nil, invalid("Tripo: it refused: the key is not valid: Authentication failed")
			}
			s.integ.empty3D = strings.HasPrefix(*in.Key, "empty")
			s.integ.key3D = strings.TrimSpace(*in.Key) != ""
		}
		return s.integrationsView(), nil
	})
	api("PUT /settings/integrations/git", func(r *http.Request) (any, error) {
		var in struct {
			Name       string `json:"name"`
			Email      string `json:"email"`
			AssistedBy *bool  `json:"assisted_by"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		name, email := strings.TrimSpace(in.Name), strings.TrimSpace(in.Email)
		switch {
		case badIdentityText(in.Name) || badIdentityText(in.Email):
			return nil, invalid("name and email must not contain line breaks, control characters, < or >")
		case name == "":
			return nil, invalid("name is required")
		case len(name) > 100:
			return nil, invalid("name is too long (100 characters at most)")
		case len(email) > 254 || !emailRe.MatchString(email):
			return nil, invalid("email must be an address like name@example.org")
		}
		s.integ.name, s.integ.email = name, email
		if in.AssistedBy != nil {
			s.integ.assisted = *in.AssistedBy
		}
		return s.integrationsView(), nil
	})
}
