package main

import (
	"net/http"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// freeFor stands in for the session manager's choice of an account a session
// at its limit could go on with, nil if there is none: locked.
func (s *server) freeFor(r *http.Request, ss *core.Session) *core.Account {
	p := s.projects[ss.ProjectID]
	if ss.State != core.SessionLimited || p == nil || p.AccountID != "" {
		return nil
	}
	now, u := time.Now(), s.userL(r)
	var can []core.Account
	for _, acct := range s.accounts {
		a := acct.For(ss.Model)
		blocked, _ := a.Spendable(now).Blocked(now)
		if a.ID != ss.AccountID && a.Provider == ss.Agent && !a.Disabled && !a.NeedsLogin && !blocked && p.AllowsAccount(a.ID) &&
			atLeast(s.levelOf(u, kindAccount, a.ID), levelUse) == nil {
			can = append(can, a)
		}
	}
	if len(can) == 0 {
		return nil
	}
	i, _ := core.ChooseAccount(can, now)
	return &can[i]
}

func (s *server) atLimitRoutes(api func(string, func(*http.Request) (any, error))) {
	api("GET /accounts/at-limit", func(*http.Request) (any, error) { return s.atLimit, nil })
	api("PUT /accounts/at-limit", func(r *http.Request) (any, error) {
		in := s.atLimit
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		s.atLimit = in
		return in, nil
	})
	api("GET /sessions/{id}/free-account", func(r *http.Request) (any, error) {
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		a := s.freeFor(r, ss)
		if a == nil {
			return obj{"account": nil}, nil
		}
		return obj{"account": core.FreeAccount{ID: a.ID, Label: a.Label, Provider: a.Provider, Left: a.Spendable(time.Now()).Free(time.Now())}}, nil
	})
	api("POST /sessions/{id}/move", func(r *http.Request) (any, error) {
		var in struct {
			AccountID string `json:"account_id"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		ss, err := s.session(r)
		if err != nil {
			return nil, err
		}
		a := s.freeFor(r, ss)
		if a == nil || in.AccountID != "" && in.AccountID != a.ID {
			return nil, conflict("no other account has room for the session now")
		}
		ss.AccountID, ss.AccountWhy, ss.LimitedUntil = a.ID, "you moved the session here", time.Time{}
		s.note(ss.ID, "The session goes on with the account \""+a.Label+"\" at the user's request.", obj{"resumed": true, "account": a.ID})
		const prompt = "Your last turn was cut off because the account had used up its allowance. Check where you stopped and continue."
		s.setState(ss.ID, core.SessionRunning, "")
		s.appendEvent(ss.ID, core.EventUser, obj{"text": prompt, "auto": true})
		s.startTurn(ss.ID, s.replyScript(ss.Agent, prompt))
		return ss, nil
	})
}
