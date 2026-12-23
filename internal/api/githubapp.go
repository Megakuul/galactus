package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// maxAppKeyLen is several times what a private key takes.
const maxAppKeyLen = 16 << 10

// addGitHubApp stores a GitHub App once GitHub took its ID and key. Like a
// token the key is written nowhere but into the settings store.
func (s *Server) addGitHubApp(w http.ResponseWriter, r *http.Request, in *Integrations, body accountInput) {
	appID, key := strings.TrimSpace(body.AppID), strings.TrimSpace(body.PrivateKey)
	switch {
	case in.Apps == nil:
		missing(w, "GitHub Apps")
		return
	case body.Token != "" || len(body.Owners) > 0:
		httpError(w, http.StatusBadRequest, "an app has neither a token nor owners: it is used where it is installed on GitHub")
		return
	case appID == "" || key == "":
		httpError(w, http.StatusBadRequest, "app_id and private_key are both required")
		return
	case len(key) > maxAppKeyLen:
		httpError(w, http.StatusBadRequest, "that is too long for a private key")
		return
	}
	ctx, done := context.WithTimeout(r.Context(), githubCheckTimeout)
	defer done()
	a, err := in.Apps.AddGitHubApp(ctx, appID, key)
	if err != nil {
		s.appError(w, r, err)
		return
	}
	s.integ.put(a.ID, tokenCheck{login: a.Login, at: s.now()})
	s.log.Info("api: GitHub App added", "app", a.Login, "owners", a.Owners, "by", currentUser(r).ID)
	// Without a main token there is often no owner for new repositories yet.
	if cur, _, _ := in.Identity(); cur == "" {
		for _, o := range a.Owners {
			if personal(a.App, o) {
				continue
			}
			if err := in.SetOwner(o); err != nil {
				s.writeErr(w, r, err)
				return
			}
			break
		}
	}
	s.writeIntegrations(w, r, in)
}

// putGitHubApp replaces the key of an app, if there is a new one, and asks
// GitHub again where the app is installed.
func (s *Server) putGitHubApp(w http.ResponseWriter, r *http.Request, in *Integrations, id string, body accountInput) {
	key := strings.TrimSpace(body.PrivateKey)
	switch {
	case in.Apps == nil:
		missing(w, "GitHub Apps")
		return
	case body.Token != "" || len(body.Owners) > 0 || body.AppID != "":
		httpError(w, http.StatusBadRequest, "only the private key of an app can be changed here: where it is used is where it is installed on GitHub")
		return
	case len(key) > maxAppKeyLen:
		httpError(w, http.StatusBadRequest, "that is too long for a private key")
		return
	}
	if key != "" {
		ctx, done := context.WithTimeout(r.Context(), githubCheckTimeout)
		defer done()
		if err := in.Apps.SetGitHubAppKey(ctx, id, key); err != nil {
			s.appError(w, r, err)
			return
		}
		s.log.Info("api: GitHub App has a new key", "account", id, "by", currentUser(r).ID)
	}
	s.integ.forget(id)
	s.writeIntegrations(w, r, in)
}

// appError answers for what GitHub said, or that it could not be asked.
func (s *Server) appError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, core.ErrInvalid) || errors.Is(err, core.ErrConflict) || errors.Is(err, core.ErrNotFound) {
		s.writeErr(w, r, err)
		return
	}
	s.log.Warn("api: a GitHub App could not be checked", "err", err)
	httpError(w, http.StatusBadGateway, "nothing was stored because GitHub could not be asked about the app: "+err.Error())
}
