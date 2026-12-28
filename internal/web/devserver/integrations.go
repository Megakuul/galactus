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
	galactus  string
	// 3D models: the page of the service is skipped, and a login works. Log
	// out and in again to see one that has ended, and in once more for one that
	// lacks a permission.
	login3D string // "", "on" or "ended"
	count3D int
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
		name: "galactus", email: "galactus@localhost", limit3D: 500,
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
	models := obj{"service": "Tripo", "logged_in": g.login3D == "on", "ended": g.login3D == "ended", "partial": g.login3D == "on" && g.count3D%2 == 1, "limit": g.limit3D, "spent": 0, "price": 45, "error": nil}
	if g.login3D != "" {
		models["spent"] = 135
	}
	return obj{
		"models3d": models,
		"github":   obj{"accounts": accounts, "token_set": g.token != "", "token_source": source, "login": g.login, "owner": g.owner, "checked_at": checked, "error": nil},
		"git":      obj{"name": g.name, "email": g.email, "galactus_email": g.galactus},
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
	s.seenRoutes(api)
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
			Limit int `json:"limit"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.Limit < 1 || in.Limit > 100_000 {
			return nil, invalid("the limit must be between 1 and 100000 credits a month; log out to spend nothing")
		}
		s.integ.limit3D = in.Limit
		return s.integrationsView(), nil
	})
	api("POST /settings/integrations/models3d/login", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		return obj{"url": "/settings/3d-login?state=demo&code=demo"}, nil
	})
	api("PUT /settings/integrations/models3d/login", func(r *http.Request) (any, error) {
		var in struct{ State, Code, Error string }
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.State != "demo" || in.Code == "" {
			return nil, invalid("Tripo did not log you in: %s", in.Error)
		}
		s.integ.login3D = "on"
		return s.integrationsView(), nil
	})
	api("DELETE /settings/integrations/models3d/login", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		s.integ.login3D = ""
		if s.integ.count3D++; s.integ.count3D%2 == 1 {
			s.integ.login3D = "ended"
		}
		return s.integrationsView(), nil
	})
	api("PUT /settings/integrations/git", func(r *http.Request) (any, error) {
		var in struct {
			Name     string  `json:"name"`
			Email    string  `json:"email"`
			Galactus *string `json:"galactus_email"`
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
		if g := in.Galactus; g != nil {
			if *g = strings.TrimSpace(*g); *g != "" && (badIdentityText(*g) || len(*g) > 254 || !emailRe.MatchString(*g)) {
				return nil, invalid("the address of Galactus's GitHub account must be one like name@example.org, or empty")
			}
			s.integ.galactus = *g
		}
		s.integ.name, s.integ.email = name, email
		return s.integrationsView(), nil
	})
}
