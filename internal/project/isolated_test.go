package project

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestIsolation(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	e.store.accounts = map[string]core.Account{
		"a": {ID: "a", Provider: core.AgentClaude}, "b": {ID: "b", Provider: core.AgentClaude}, "x": {ID: "x", Provider: core.AgentCodex},
	}
	for name, ids := range map[string][]string{"none": nil, "unknown": {"a", "nope"}, "no default agent": {"x"}} {
		if _, err := e.svc.Create(ctx, core.CreateProject{Name: "demo", Isolated: true, Accounts: ids}); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "demo", Isolated: true, Accounts: []string{"x", "a", "a"}})
	if err != nil || !p.Isolated || !reflect.DeepEqual(p.Accounts, []string{"a", "x"}) {
		t.Fatalf("%+v %v", p, err)
	}
	on, off := true, false
	str := func(s string) *string { return &s }
	if _, err := e.svc.Update(ctx, p.ID, core.UpdateProject{AccountID: str("b")}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("pinned to an account that is not on the list: %v", err)
	}
	// An account that no longer exists does not block other changes.
	delete(e.store.accounts, "x")
	if p, err = e.svc.Update(ctx, p.ID, core.UpdateProject{AccountID: str("a")}); err != nil || !reflect.DeepEqual(p.Accounts, []string{"a"}) {
		t.Fatalf("%+v %v", p, err)
	}
	if p, err = e.svc.Update(ctx, p.ID, core.UpdateProject{Isolated: &off, AccountID: str("")}); err != nil || p.Isolated || len(p.Accounts) != 0 {
		t.Fatalf("%+v %v", p, err)
	}
	// Open sessions elsewhere are in the way, closed ones are not.
	e.store.sessions = map[string]core.Session{"s": {ID: "s", ProjectID: p.ID, AccountID: "b", Title: "work", State: core.SessionIdle}}
	in := core.UpdateProject{Isolated: &on, Accounts: &[]string{"a"}}
	if _, err := e.svc.Update(ctx, p.ID, in); !errors.Is(err, core.ErrConflict) {
		t.Errorf("isolated under an open session: %v", err)
	}
	e.store.sessions["s"] = core.Session{ID: "s", ProjectID: p.ID, AccountID: "b", State: core.SessionClosed}
	if _, err := e.svc.Update(ctx, p.ID, in); err != nil {
		t.Error(err)
	}
}

func (f *fakeStore) ListAccounts(context.Context) ([]core.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Collect(maps.Values(f.accounts)), nil
}

func (f *fakeStore) ListSessions(_ context.Context, projectID string) ([]core.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Session
	for _, s := range f.sessions {
		if projectID == "" || s.ProjectID == projectID {
			out = append(out, s)
		}
	}
	return out, nil
}
