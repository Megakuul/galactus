package project

import (
	"context"
	"fmt"
	"slices"

	"github.com/megakuul/galactus/internal/core"
)

// checkIsolation validates the accounts of an isolated project and puts them
// in order. A project that is not isolated keeps no list. before
// is the list it had: accounts on that which were deleted since are dropped
// instead of refused.
func (s *Service) checkIsolation(ctx context.Context, p *core.Project, before []string) error {
	if !p.Isolated {
		p.Accounts = []string{}
		return nil
	}
	p.Accounts = slices.Clone(p.Accounts)
	slices.Sort(p.Accounts)
	p.Accounts = slices.Compact(p.Accounts)
	all, err := s.store.ListAccounts(ctx)
	if err != nil {
		return err
	}
	byID := map[string]core.Account{}
	for _, a := range all {
		byID[a.ID] = a
	}
	p.Accounts = slices.DeleteFunc(p.Accounts, func(id string) bool {
		return byID[id].ID == "" && slices.Contains(before, id)
	})
	works := false
	for _, id := range p.Accounts {
		a, ok := byID[id]
		if !ok {
			return invalid("account %q does not exist", id)
		}
		works = works || a.Provider == p.DefaultAgent
	}
	switch {
	case len(p.Accounts) == 0:
		return invalid("an isolated project needs at least one account")
	case !works:
		return invalid("none of the project's accounts is a %s account, which is its default agent", p.DefaultAgent)
	case p.AccountID != "" && !p.AllowsAccount(p.AccountID):
		return invalid("the project is pinned to account %q, which is not one of its accounts", p.AccountID)
	}
	// A session goes on with the account it has.
	if p.ID == "" {
		return nil // about to be created
	}
	sessions, err := s.store.ListSessions(ctx, p.ID)
	if err != nil {
		return err
	}
	for _, x := range sessions {
		if x.State != core.SessionClosed && !p.AllowsAccount(x.AccountID) {
			label := byID[x.AccountID].Label
			if label == "" {
				label = x.AccountID
			}
			return fmt.Errorf("%w: the session %q still works with the account %q; close it or switch it to one of the project's accounts first", core.ErrConflict, x.Title, label)
		}
	}
	return nil
}
