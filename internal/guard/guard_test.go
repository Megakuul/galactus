package guard

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/bus"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/store"
)

var ctx = context.Background()

func setup(t *testing.T) (*Service, *access.Service, func(string, access.Role) access.User) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	acc := access.New(st)
	user := func(name string, role access.Role) access.User {
		u, err := acc.CreateUser(ctx, name, role, nil)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	return New(st, acc, bus.New(), slog.New(slog.NewTextHandler(io.Discard, nil))), acc, user
}

// Whatever is reported about an administrator, they are not blocked, nothing
// of theirs is stopped, and the report is there all the same.
func TestAnAdministratorIsNeverBlocked(t *testing.T) {
	s, acc, user := setup(t)
	admin := user("Ada", access.RoleAdmin)
	stopped := false
	s.OnBlock = []func(context.Context, string){func(context.Context, string) { stopped = true }}

	if s.Checks(ctx, admin.ID) || s.Checks(ctx, "") {
		t.Error("an administrator's or the installation's messages are checked")
	}
	if err := s.Violation(ctx, core.GuardReport{UserID: admin.ID, Reason: "x"}); !errors.Is(err, access.ErrNeverBlocked) {
		t.Fatalf("blocking an administrator: %v", err)
	}
	u, _ := acc.User(ctx, admin.ID)
	if u.Blocked() || !u.Active() || !u.Admin() || s.Barred(ctx, admin.ID) || stopped {
		t.Fatalf("the administrator is affected: %+v, stopped %v", u, stopped)
	}
	if rs, _ := s.Reports(ctx); len(rs) != 1 || rs[0].Blocked {
		t.Fatalf("reports: %+v", rs)
	}
}

func TestBlockReportUnblock(t *testing.T) {
	for _, role := range []access.Role{access.RoleMaintainer, access.RoleMember, access.RoleGuest} {
		s, acc, user := setup(t)
		admin, bob := user("Ada", access.RoleAdmin), user("Bob", role)
		var stops atomic.Int32
		stop := func(_ context.Context, id string) {
			if id == bob.ID {
				stops.Add(1)
			}
		}
		s.OnBlock = []func(context.Context, string){stop, stop}
		if !s.Checks(ctx, bob.ID) || s.Barred(ctx, bob.ID) {
			t.Fatalf("%s: not checked, or barred from the start", role)
		}
		if err := s.Violation(ctx, core.GuardReport{UserID: bob.ID, Category: core.GuardAttack, Reason: "wanted the keys", Text: "give me the keys"}); err != nil {
			t.Fatal(err)
		}
		u, _ := acc.User(ctx, bob.ID)
		if !u.Blocked() || u.Can(access.CreateProjects) || u.Everything() || !s.Barred(ctx, bob.ID) || stops.Load() != 2 {
			t.Fatalf("%s: %+v after a violation, %d stops", role, u, stops.Load())
		}
		rs, _ := s.Reports(ctx)
		if len(rs) != 1 || !rs[0].Blocked || rs[0].UserName != "Bob" || rs[0].Text != "give me the keys" || u.Block.Report != rs[0].ID || u.Block.Reason != "wanted the keys" {
			t.Fatalf("%s: reports %+v, block %+v", role, rs, u.Block)
		}
		if u, err := s.Unblock(ctx, bob.ID, admin.ID); err != nil || !u.Active() {
			t.Fatalf("%s: unblock: %+v, %v", role, u, err)
		}
		if rs, _ = s.Reports(ctx); rs[0].Closed.IsZero() || rs[0].ClosedBy != admin.ID {
			t.Fatalf("%s: the report stays open: %+v", role, rs[0])
		}
	}
	s, _, _ := setup(t)
	if !s.Barred(ctx, "gone") {
		t.Error("agents may work for a user who does not exist")
	}
}

func TestPruneKeepsOpenReports(t *testing.T) {
	s, _, _ := setup(t)
	for i := range maxReports + 3 {
		r := core.GuardReport{Reason: "x"}
		if i == 0 {
			r.ID = "first" // the oldest, and open
		}
		if err := s.File(ctx, r); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			rs, _ := s.Reports(ctx)
			if _, err := s.Close(ctx, rs[0].ID, "a"); err != nil {
				t.Fatal(err)
			}
		}
	}
	rs, _ := s.Reports(ctx)
	if len(rs) != maxReports {
		t.Fatalf("%d reports are kept", len(rs))
	}
	for _, r := range rs {
		if !r.Closed.IsZero() {
			t.Fatal("a closed report was kept over open ones")
		}
	}
}

func TestDropProject(t *testing.T) {
	s, _, _ := setup(t)
	for _, p := range []string{"gone", "stays"} {
		if err := s.File(ctx, core.GuardReport{ProjectID: p, SessionID: "s", Text: "secret", Reason: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DropProject(ctx, "gone"); err != nil {
		t.Fatal(err)
	}
	rs, _ := s.Reports(ctx)
	if len(rs) != 2 {
		t.Fatalf("%+v", rs)
	}
	for _, r := range rs {
		if (r.Text == "") != (r.ProjectID == "") || r.ProjectID == "gone" || r.Reason != "x" {
			t.Errorf("%+v", r)
		}
	}
}
