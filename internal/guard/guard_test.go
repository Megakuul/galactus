package guard

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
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

// A message that was held back is delivered once, and not while its author is
// blocked.
func TestDeliver(t *testing.T) {
	s, _, user := setup(t)
	admin, bob := user("Ada", access.RoleAdmin), user("Bob", access.RoleMember)
	var got []string
	deliver := func(r core.GuardReport) error { got = append(got, r.Text); return nil }
	file := func(r core.GuardReport) {
		t.Helper()
		if err := s.File(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	file(core.GuardReport{ID: "held", UserID: bob.ID, Text: "scan my own ports", Held: true})
	file(core.GuardReport{ID: "other", UserID: bob.ID, Text: "x"})
	file(core.GuardReport{ID: "long", UserID: bob.ID, Text: strings.Repeat("x", maxText+1), Held: true})
	for _, id := range []string{"other", "long", "none"} {
		if _, err := s.Deliver(ctx, id, admin.ID, deliver); err == nil {
			t.Errorf("%s was delivered", id)
		}
	}
	failed := errors.New("the session is closed")
	if _, err := s.Deliver(ctx, "held", admin.ID, func(core.GuardReport) error { return failed }); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	r, err := s.Deliver(ctx, "held", admin.ID, deliver)
	if err != nil || r.Held || r.ClosedBy != admin.ID || r.Closed.IsZero() {
		t.Fatalf("%+v, %v", r, err)
	}
	if _, err := s.Deliver(ctx, "held", admin.ID, deliver); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("twice: %v", err)
	}

	if err := s.Violation(ctx, core.GuardReport{ID: "wrong", UserID: bob.ID, Text: "again", Held: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Deliver(ctx, "wrong", admin.ID, deliver); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("for a blocked user: %v", err)
	}
	if _, err := s.Unblock(ctx, bob.ID, admin.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Deliver(ctx, "wrong", admin.ID, deliver); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "scan my own ports" || got[1] != "again" {
		t.Fatalf("delivered %q", got)
	}
}

// The owner of a project decides what goes against it: the one on record, and
// without one who can log in the administrator who is here longest.
func TestWhoDecides(t *testing.T) {
	s, acc, user := setup(t)
	first, second, bob := user("Ada", access.RoleAdmin), user("Ben", access.RoleAdmin), user("Bob", access.RoleMember)
	holds := func(project string, want ...bool) {
		t.Helper()
		for i, u := range []access.User{first, second, bob} {
			if s.Holds(ctx, u.ID, project) != want[i] {
				t.Errorf("%s: %s held: %v", project, u.Name, !want[i])
			}
		}
	}
	holds("old", false, true, true) // nothing is recorded
	if err := acc.Own(ctx, core.KindProject, "p", bob.ID); err != nil {
		t.Fatal(err)
	}
	holds("p", true, true, false)
	if s.Holds(ctx, "", "p") || s.Holds(ctx, second.ID, "") {
		t.Error("the installation, or something without a project, is held")
	}

	rep := core.GuardReport{ID: "r", UserID: second.ID, ProjectID: "p", Source: core.GuardIdea, Category: core.GuardPurpose, Sum: "x", Text: "obama", Held: true}
	for range 2 { // sent twice, one decision
		if err := s.File(ctx, rep); err != nil {
			t.Fatal(err)
		}
		rep.ID = "again"
	}
	rs, _ := s.Reports(ctx)
	if len(rs) != 1 || rs[0].For != bob.ID {
		t.Fatalf("%+v", rs)
	}
	if s.MayDecide(ctx, second, rs[0]) || s.MayDecide(ctx, first, rs[0]) || !s.MaySee(ctx, second, rs[0]) || s.MaySee(ctx, first, rs[0]) || !s.MayDecide(ctx, bob, rs[0]) {
		t.Error("somebody else than the owner decides")
	}
	if s.Allowed(ctx, second.ID, "p", "x") {
		t.Error("allowed before it was")
	}
	if r, err := s.Deliver(ctx, "r", bob.ID, func(core.GuardReport) error { return nil }); err != nil || r.Decision != core.GuardAllowed || r.Closed.IsZero() {
		t.Fatalf("%+v, %v", r, err)
	}
	if !s.Allowed(ctx, second.ID, "p", "x") || s.Allowed(ctx, first.ID, "p", "x") || s.Allowed(ctx, second.ID, "old", "x") {
		t.Error("what was allowed is allowed to the wrong one")
	}
	if _, err := acc.UpdateUser(ctx, bob.ID, access.UserChange{Disabled: new(true)}); err != nil {
		t.Fatal(err)
	}
	holds("p", false, true, true) // nobody is left out because the owner is away
}
