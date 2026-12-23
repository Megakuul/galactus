package api

import (
	"net/http"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// UserIdentities are who the commits made on a user's request are made as.
type UserIdentities interface {
	UserGit(userID string) core.UserGit
	SetUserGit(userID, name, email string, sign bool) error
	NewSigningKey(userID string) error
	RemoveSigningKey(userID string) error
	ForgetUser(userID string) error
}

func (in *Integrations) identityChanged() {
	if in.IdentityChanged != nil {
		in.IdentityChanged()
	}
}

// ----------------------------------------------- further GitHub accounts

func (s *Server) githubAccounts(w http.ResponseWriter) *Integrations {
	in := s.integrations(w)
	if in != nil && in.Accounts == nil {
		missing(w, "further GitHub accounts")
		return nil
	}
	return in
}

type accountInput struct {
	Token  string   `json:"token"`
	Owners []string `json:"owners"`
	// Of a GitHub App instead of a token.
	AppID      string `json:"app_id"`
	PrivateKey string `json:"private_key"`
}

func (s *Server) addGitHubAccount(w http.ResponseWriter, r *http.Request) {
	in := s.githubAccounts(w)
	if in == nil || !s.mayChangeToken(w, r) {
		return
	}
	var body accountInput
	if !readJSON(w, r, &body, false) {
		return
	}
	if body.AppID != "" || body.PrivateKey != "" {
		s.addGitHubApp(w, r, in, body)
		return
	}
	token := strings.TrimSpace(body.Token)
	if token == "" {
		httpError(w, http.StatusBadRequest, "token, or app_id and private_key, is required")
		return
	}
	login, ok := s.checkNewToken(w, r, in, token)
	if !ok {
		return
	}
	if len(body.Owners) == 0 {
		body.Owners = []string{login}
	}
	a, err := in.Accounts.AddGitHubAccount(token, login, body.Owners)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.integ.put(a.ID, tokenCheck{login: login, at: s.now()})
	s.log.Info("api: GitHub account added", "login", login, "owners", a.Owners, "by", currentUser(r).ID)
	s.writeIntegrations(w, r, in)
}

func (s *Server) putGitHubAccount(w http.ResponseWriter, r *http.Request) {
	in := s.githubAccounts(w)
	if in == nil || !s.mayChangeToken(w, r) {
		return
	}
	var body accountInput
	if !readJSON(w, r, &body, false) {
		return
	}
	id, token, login := r.PathValue("id"), strings.TrimSpace(body.Token), ""
	if slices.ContainsFunc(in.Accounts.GitHubAccounts(), func(a core.GitHubAccount) bool { return a.ID == id && a.App != nil }) {
		s.putGitHubApp(w, r, in, id, body)
		return
	}
	if token != "" {
		var ok bool
		if login, ok = s.checkNewToken(w, r, in, token); !ok {
			return
		}
	}
	if err := in.Accounts.UpdateGitHubAccount(id, token, login, body.Owners); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if token != "" {
		s.integ.put(id, tokenCheck{login: login, at: s.now()})
	}
	s.log.Info("api: GitHub account changed", "account", id, "owners", body.Owners, "new_token", token != "", "by", currentUser(r).ID)
	s.writeIntegrations(w, r, in)
}

func (s *Server) deleteGitHubAccount(w http.ResponseWriter, r *http.Request) {
	in := s.githubAccounts(w)
	if in == nil || !s.requireFresh(w, r) {
		return
	}
	id := r.PathValue("id")
	if err := in.Accounts.RemoveGitHubAccount(id); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.integ.forget(id)
	s.log.Info("api: GitHub account removed", "account", id, "by", currentUser(r).ID)
	s.writeIntegrations(w, r, in)
}

// ------------------------------------------------ the user's own identity

type myGit struct {
	core.UserGit
	// Default is who commits name while the user set nothing.
	Default struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	} `json:"default"`
}

func (s *Server) userIdentities(w http.ResponseWriter) *Integrations {
	in := s.integrations(w)
	if in != nil && in.Users == nil {
		missing(w, "commit identities of users")
		return nil
	}
	return in
}

func (s *Server) writeMyGit(w http.ResponseWriter, r *http.Request, in *Integrations) {
	out := myGit{UserGit: in.Users.UserGit(currentUser(r).ID)}
	_, out.Default.Name, out.Default.Email = in.Identity()
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getMyGit(w http.ResponseWriter, r *http.Request) {
	if in := s.userIdentities(w); in != nil {
		s.writeMyGit(w, r, in)
	}
}

func (s *Server) putMyGit(w http.ResponseWriter, r *http.Request) {
	in := s.userIdentities(w)
	if in == nil {
		return
	}
	var body struct {
		Name  string `json:"name"`
		Email string `json:"email"`
		Sign  bool   `json:"sign"`
	}
	if !readJSON(w, r, &body, false) {
		return
	}
	// Both empty: back to the installation's identity.
	if strings.TrimSpace(body.Name) != "" || strings.TrimSpace(body.Email) != "" {
		if msg := identityProblem(body.Name, body.Email); msg != "" {
			httpError(w, http.StatusBadRequest, msg)
			return
		}
	}
	s.changeMyGit(w, r, in, "changed", func(id string) error {
		return in.Users.SetUserGit(id, body.Name, body.Email, body.Sign)
	})
}

// A key speaks for the user, so making and removing one needs their passkey.
func (s *Server) newMyGitKey(w http.ResponseWriter, r *http.Request) {
	if in := s.userIdentities(w); in != nil && s.requireFresh(w, r) {
		s.changeMyGit(w, r, in, "has a new signing key", in.Users.NewSigningKey)
	}
}

func (s *Server) deleteMyGitKey(w http.ResponseWriter, r *http.Request) {
	if in := s.userIdentities(w); in != nil && s.requireFresh(w, r) {
		s.changeMyGit(w, r, in, "has no signing key any more", in.Users.RemoveSigningKey)
	}
}

func (s *Server) changeMyGit(w http.ResponseWriter, r *http.Request, in *Integrations, what string, change func(userID string) error) {
	id := currentUser(r).ID
	if err := change(id); err != nil {
		s.writeErr(w, r, err)
		return
	}
	in.identityChanged()
	s.log.Info("api: commit identity of a user "+what, "user", id)
	s.writeMyGit(w, r, in)
}
