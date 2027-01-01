package access

import (
	"context"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func TestConcerns(t *testing.T) {
	ctx := context.Background()
	s := New(&memKV{})
	clock := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { clock = clock.Add(time.Hour); return clock }
	linus, anna, bob := mustUser(t, s, "Linus", RoleAdmin), mustUser(t, s, "Anna", RoleAdmin), mustUser(t, s, "Bob", RoleMember)
	want := func(what, session, project, who string) {
		t.Helper()
		if got := s.Concerns(ctx, session, project); got != who {
			t.Errorf("%s: %q, want %q", what, got, who)
		}
	}
	do := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	want("imported, nobody's project", "", "p", core.Everyone)
	want("started on Discord", "s", "p", linus.ID)
	do(s.SetOwner(ctx, Project, "p", anna.ID))
	want("imported", "", "p", anna.ID)
	do(s.SetSessionUser(ctx, "s", linus.ID))
	want("started by Linus", "s", "p", linus.ID)
	do(s.WroteTo(ctx, "s", []string{anna.ID, linus.ID}))
	want("Anna wrote last", "s", "p", anna.ID)
	do(s.WroteTo(ctx, "s", []string{bob.ID}))
	want("somebody without access wrote last", "s", "p", linus.ID)
	do(s.SetGrants(ctx, Project, "p", map[string]Level{bob.ID: Use}))
	want("with access", "s", "p", bob.ID)
	s.OnlyAdminsDrive = true
	want("without the sandbox", "s", "p", linus.ID)
	s.OnlyAdminsDrive = false
	do(s.RemoveUser(ctx, bob.ID, linus.ID))
	do(s.RemoveUser(ctx, linus.ID, anna.ID))
	want("both are gone", "s", "p", anna.ID)

	if got := s.OwnerOf(ctx, core.KindAccount, "a"); got != core.Everyone {
		t.Errorf("the owner of nobody's account: %q", got)
	}
}
