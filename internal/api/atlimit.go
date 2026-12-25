package api

import (
	"context"
	"net/http"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

// mover is the part of *session.Manager that lets a session at a usage limit
// go on with another account.
type mover interface {
	AtLimit(ctx context.Context) (core.AtLimit, error)
	SetAtLimit(ctx context.Context, set core.AtLimit) error
	FreeAccount(ctx context.Context, sessionID string) (*core.FreeAccount, error)
	MoveOn(ctx context.Context, sessionID, accountID string) (core.Session, error)
}

func (s *Server) mover(w http.ResponseWriter) mover {
	m, ok := s.deps.Sessions.(mover)
	if !ok {
		missing(w, "moving a session to another account")
		return nil
	}
	return m
}

func (s *Server) getAtLimit(w http.ResponseWriter, r *http.Request) {
	m := s.mover(w)
	if m == nil {
		return
	}
	set, err := m.AtLimit(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, set)
}

// putAtLimit changes the providers that are named and keeps the others.
func (s *Server) putAtLimit(w http.ResponseWriter, r *http.Request) {
	m := s.mover(w)
	if m == nil {
		return
	}
	set, err := m.AtLimit(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if !readJSON(w, r, &set, false) {
		return
	}
	if err := m.SetAtLimit(r.Context(), set); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, set)
}

// freeAccount and moveSession keep to the accounts the caller may use; the
// session manager adds those of the session's user and its project.
func (s *Server) freeAccount(w http.ResponseWriter, r *http.Request) {
	m := s.mover(w)
	if m == nil {
		return
	}
	a, err := m.FreeAccount(core.NarrowAccounts(r.Context(), s.uses(r, access.Account)), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]*core.FreeAccount{"account": a})
}

func (s *Server) moveSession(w http.ResponseWriter, r *http.Request) {
	m := s.mover(w)
	if m == nil {
		return
	}
	var in struct {
		AccountID string `json:"account_id"`
	}
	if !readJSON(w, r, &in, true) {
		return
	}
	if in.AccountID != "" && !s.allow(w, r, access.Account, in.AccountID, access.Use) {
		return
	}
	sess, err := m.MoveOn(core.NarrowAccounts(r.Context(), s.uses(r, access.Account)), r.PathValue("id"), in.AccountID)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, sess)
}
