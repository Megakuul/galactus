package main

import (
	"net/http"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// Further GitHub accounts and the user's own commit identity, as
// internal/api has them. A token belongs to "<first owner>-bot".

func demoApp(id, name, appID string, installed ...core.GitHubInstallation) core.GitHubAccount {
	a := core.GitHubAccount{ID: id, Login: name, Owners: []string{},
		App: &core.GitHubApp{AppID: appID, URL: "https://github.com/apps/" + name, Installations: append([]core.GitHubInstallation{}, installed...)}}
	for _, in := range installed {
		a.Owners = append(a.Owners, in.Owner)
	}
	return a
}

func (s *server) accountRoutes(api apiFunc) {
	type input struct {
		Token  string   `json:"token"`
		Owners []string `json:"owners"`
		AppID  string   `json:"app_id"`
		Key    string   `json:"private_key"`
	}
	find := func(r *http.Request) (int, error) {
		i := slices.IndexFunc(s.integ.accounts, func(a core.GitHubAccount) bool { return a.ID == r.PathValue("id") })
		if i < 0 {
			return 0, core.ErrNotFound
		}
		return i, nil
	}
	check := func(id string, in input) error {
		if strings.HasPrefix(in.Token, "bad") {
			return invalid("GitHub did not accept the token: Bad credentials")
		}
		for _, o := range in.Owners {
			if !ownerRe.MatchString(o) {
				return invalid("%q is not a GitHub user or organisation name", o)
			}
			for _, a := range s.integ.accounts {
				if a.ID != id && slices.Contains(a.Owners, o) {
					return conflict("the repositories of %s already use the token of %s", o, a.Login)
				}
			}
		}
		return nil
	}
	api("POST /settings/integrations/github/accounts", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		var in input
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.AppID != "" || in.Key != "" {
			if !strings.Contains(in.Key, "PRIVATE KEY") {
				return nil, invalid("that is not the private key of a GitHub App: it is the whole content of the .pem file GitHub gives you, from -----BEGIN to the last line")
			}
			s.integ.accounts = append(slices.Clone(s.integ.accounts), demoApp(core.NewID(), "my-galactus", in.AppID))
			return s.integrationsView(), nil
		}
		if strings.TrimSpace(in.Token) == "" {
			return nil, invalid("token is required")
		}
		if err := check("", in); err != nil {
			return nil, err
		}
		login := "octo-bot"
		if len(in.Owners) == 0 {
			in.Owners = []string{login}
		} else {
			login = in.Owners[0] + "-bot"
		}
		s.integ.accounts = append(slices.Clone(s.integ.accounts), core.GitHubAccount{ID: core.NewID(), Login: login, Owners: in.Owners})
		return s.integrationsView(), nil
	})
	api("PUT /settings/integrations/github/accounts/{id}", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		i, err := find(r)
		if err != nil {
			return nil, err
		}
		var in input
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if a := s.integ.accounts[i]; a.App != nil {
			// Asked again, the demo's GitHub says it was installed.
			if len(a.Owners) == 0 {
				s.integ.accounts = slices.Clone(s.integ.accounts)
				s.integ.accounts[i] = demoApp(a.ID, a.Login, a.App.AppID, core.GitHubInstallation{ID: 2, Owner: "nova-labs", Missing: []string{}})
			}
			return s.integrationsView(), nil
		}
		if len(in.Owners) == 0 {
			return nil, invalid("name at least one user or organisation the token is for")
		}
		if err := check(r.PathValue("id"), in); err != nil {
			return nil, err
		}
		s.integ.accounts = slices.Clone(s.integ.accounts)
		s.integ.accounts[i].Owners = in.Owners
		return s.integrationsView(), nil
	})
	api("DELETE /settings/integrations/github/accounts/{id}", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		i, err := find(r)
		if err != nil {
			return nil, err
		}
		s.integ.accounts = slices.Delete(slices.Clone(s.integ.accounts), i, i+1)
		return s.integrationsView(), nil
	})
}

func (s *server) myGitRoutes(api apiFunc) {
	view := func() (any, error) {
		m := s.integ.mine
		return obj{"name": m.Name, "email": m.Email, "sign": m.Sign, "public_key": m.PublicKey,
			"default": obj{"name": s.integ.name, "email": s.integ.email}}, nil
	}
	api("GET /me/git", func(r *http.Request) (any, error) { return view() })
	api("PUT /me/git", func(r *http.Request) (any, error) {
		var in struct {
			Name  string `json:"name"`
			Email string `json:"email"`
			Sign  bool   `json:"sign"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		m := &s.integ.mine
		name, email := strings.TrimSpace(in.Name), strings.TrimSpace(in.Email)
		switch {
		case name == "" && email == "" && !in.Sign:
		case badIdentityText(name) || badIdentityText(email) || name == "" || !emailRe.MatchString(email):
			return nil, invalid("a commit needs a name and an e-mail address")
		case in.Sign && m.PublicKey == "":
			return nil, invalid("create a signing key first")
		}
		m.Name, m.Email, m.Sign = name, email, in.Sign
		return view()
	})
	api("POST /me/git/key", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		s.integ.mine.PublicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDemoDemoDemoDemoDemoDemoDemoDemoDemoDemoDemo"
		return view()
	})
	api("DELETE /me/git/key", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		s.integ.mine.PublicKey, s.integ.mine.Sign = "", false
		return view()
	})
}
