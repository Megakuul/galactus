package access

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

type memKV struct {
	mu sync.Mutex
	m  map[string]map[string][]byte
}

func (k *memKV) KVGet(_ context.Context, ns, key string) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, ok := k.m[ns][key]
	if !ok {
		return nil, core.ErrNotFound
	}
	return v, nil
}
func (k *memKV) KVPut(_ context.Context, ns, key string, v []byte) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.m == nil {
		k.m = map[string]map[string][]byte{}
	}
	if k.m[ns] == nil {
		k.m[ns] = map[string][]byte{}
	}
	k.m[ns][key] = v
	return nil
}
func (k *memKV) KVDelete(_ context.Context, ns, key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.m[ns], key)
	return nil
}
func (k *memKV) KVList(_ context.Context, ns string) (map[string][]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := map[string][]byte{}
	for key, v := range k.m[ns] {
		out[key] = v
	}
	return out, nil
}

func mustUser(t *testing.T, s *Service, name string, role Role) User {
	t.Helper()
	u, err := s.CreateUser(context.Background(), name, role, nil)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestLevels(t *testing.T) {
	ctx := context.Background()
	kv := &memKV{}
	s := New(kv)
	admin := mustUser(t, s, "Ada", RoleAdmin)
	bob := mustUser(t, s, "Bob", RoleMember)
	eve := mustUser(t, s, "Eve", RoleGuest)

	// Nothing recorded: the administrators' alone.
	if got := s.Level(ctx, admin, Project, "p1"); got != Manage {
		t.Fatalf("admin on unowned project = %v", got)
	}
	if got := s.Level(ctx, bob, Project, "p1"); got != None {
		t.Fatalf("member on unowned project = %v", got)
	}

	if err := s.SetOwner(ctx, Project, "p2", bob.ID); err != nil {
		t.Fatal(err)
	}
	if got := s.Level(ctx, bob, Project, "p2"); got != Manage {
		t.Fatalf("owner = %v", got)
	}
	if got := s.Level(ctx, eve, Project, "p2"); got != None {
		t.Fatalf("stranger = %v", got)
	}
	if err := s.SetGrants(ctx, Project, "p2", map[string]Level{eve.ID: Read}); err != nil {
		t.Fatal(err)
	}
	if got := s.Level(ctx, eve, Project, "p2"); got != Read {
		t.Fatalf("read grant = %v", got)
	}
	if s.MayUse(ctx, eve.ID, core.KindProject, "p2") {
		t.Fatal("a read grant must not allow use")
	}
	// Everyone and a personal grant: the higher one counts.
	if err := s.SetGrants(ctx, Project, "p2", map[string]Level{eve.ID: Read, Everyone: Use}); err != nil {
		t.Fatal(err)
	}
	if got := s.Level(ctx, eve, Project, "p2"); got != Use {
		t.Fatalf("everyone grant = %v", got)
	}

	// Accounts and nodes are shared for use only; nobody is granted manage.
	if err := s.SetGrants(ctx, Account, "a1", map[string]Level{bob.ID: Read}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("read grant on an account: %v", err)
	}
	if err := s.SetGrants(ctx, Node, "n1", map[string]Level{bob.ID: Manage}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("manage grant: %v", err)
	}
	if err := s.SetGrants(ctx, Node, "n1", map[string]Level{"nobody": Use}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("grant to an unknown user: %v", err)
	}

	// A disabled user reaches nothing, not even their own.
	off := true
	bob2, err := s.UpdateUser(ctx, bob.ID, UserChange{Disabled: &off})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Level(ctx, bob2, Project, "p2"); got != None {
		t.Fatalf("disabled owner = %v", got)
	}
	if s.MayUse(ctx, bob.ID, core.KindProject, "p2") {
		t.Fatal("disabled user may use")
	}

	// It survives a restart.
	s2 := New(kv)
	if got := s2.Level(ctx, eve, Project, "p2"); got != Use {
		t.Fatalf("after reload = %v", got)
	}
	ids, all := s2.Allowed(ctx, eve, Project, Read)
	if all || len(ids) != 1 || ids[0] != "p2" {
		t.Fatalf("Allowed = %v %v", ids, all)
	}
	if _, all := s2.Allowed(ctx, admin, Project, Read); !all {
		t.Fatal("admin is not allowed everything")
	}
}

func TestLastAdmin(t *testing.T) {
	ctx := context.Background()
	s := New(&memKV{})
	admin := mustUser(t, s, "Ada", RoleAdmin)
	bob := mustUser(t, s, "Bob", RoleMember)
	member, off := RoleMember, true
	if _, err := s.UpdateUser(ctx, admin.ID, UserChange{Role: &member}); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("demoting the last admin: %v", err)
	}
	if _, err := s.UpdateUser(ctx, admin.ID, UserChange{Disabled: &off}); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("disabling the last admin: %v", err)
	}
	if err := s.RemoveUser(ctx, admin.ID, bob.ID); err == nil {
		t.Fatal("the last admin was removed, with a member as heir")
	}
	adminRole := RoleAdmin
	if _, err := s.UpdateUser(ctx, bob.ID, UserChange{Role: &adminRole}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateUser(ctx, admin.ID, UserChange{Role: &member}); err != nil {
		t.Fatalf("demoting one of two admins: %v", err)
	}
}

func TestRemoveUser(t *testing.T) {
	ctx := context.Background()
	s := New(&memKV{})
	admin := mustUser(t, s, "Ada", RoleAdmin)
	bob := mustUser(t, s, "Bob", RoleMember)
	eve := mustUser(t, s, "Eve", RoleMember)
	_ = s.SetOwner(ctx, Account, "a1", bob.ID)
	_ = s.SetOwner(ctx, Node, "n1", eve.ID)
	_ = s.SetGrants(ctx, Node, "n1", map[string]Level{bob.ID: Use})
	_ = s.SetSessionUser(ctx, "s1", bob.ID)

	if err := s.RemoveUser(ctx, bob.ID, admin.ID); err != nil {
		t.Fatal(err)
	}
	if sh, _ := s.Share(ctx, Account, "a1"); sh.Owner != admin.ID {
		t.Fatalf("owner after removal = %q", sh.Owner)
	}
	if sh, _ := s.Share(ctx, Node, "n1"); len(sh.Grants) != 0 || sh.Owner != eve.ID {
		t.Fatalf("node share after removal = %+v", sh)
	}
	// The session is nobody's to go on for, until somebody takes it up.
	if u, ok := s.SessionUser(ctx, "s1"); !ok || u.ID != bob.ID || u.Active() || s.MayUse(ctx, bob.ID, core.KindAccount, "a1") {
		t.Fatalf("session user after removal = %+v", u)
	}
	_ = s.SetSessionUser(ctx, "s2", eve.ID)
	_ = s.WroteTo(ctx, "s1", []string{bob.ID, eve.ID})
	for _, id := range []string{"s1", "s2", "unknown"} {
		if err := s.AdoptSession(ctx, id, admin.ID); err != nil {
			t.Fatal(err)
		}
	}
	if a, b, c := s.SessionActor(ctx, "s1"), s.SessionActor(ctx, "s2"), s.SessionActor(ctx, "unknown"); a != admin.ID || b != eve.ID || c != "" {
		t.Fatalf("adopted: %q %q %q", a, b, c)
	}
	if w := s.SessionWriters(ctx, "s1"); len(w) != 2 || w[0] != admin.ID || w[1] != eve.ID {
		t.Fatalf("who wrote to the adopted one: %q", w)
	}
	if _, err := s.User(ctx, bob.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("removed user: %v", err)
	}
}

func TestInvite(t *testing.T) {
	ctx := context.Background()
	s := New(&memKV{})
	admin := mustUser(t, s, "Ada", RoleAdmin)
	inv, token, err := s.Invite(ctx, admin.ID, "  Bob   Builder ", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Name != "Bob Builder" {
		t.Fatalf("name = %q", inv.Name)
	}
	if got, err := s.LookInvite(ctx, token); err != nil || got.ID != inv.ID {
		t.Fatalf("look: %v %v", got, err)
	}
	wrong := []byte(token)
	if wrong[0]++; token[0] == 'z' {
		wrong[0] = 'a'
	}
	if _, err := s.LookInvite(ctx, string(wrong)); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("wrong token: %v", err)
	}
	u, err := s.Redeem(ctx, token, []byte("handle-of-bob"))
	if err != nil {
		t.Fatal(err)
	}
	if u.Role != RoleMember || u.Name != "Bob Builder" || string(u.Handle) != "handle-of-bob" {
		t.Fatalf("user = %+v", u)
	}
	if _, err := s.Redeem(ctx, token, nil); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("second use: %v", err)
	}
	if got, err := s.UserByHandle(ctx, []byte("handle-of-bob")); err != nil || got.ID != u.ID {
		t.Fatalf("by handle: %v %v", got, err)
	}

	// Expired and revoked invitations are worth nothing.
	_, old, _ := s.Invite(ctx, admin.ID, "Late", RoleGuest)
	now := s.now()
	s.now = func() time.Time { return now.Add(InviteTTL + time.Second) }
	if _, err := s.Redeem(ctx, old, nil); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("expired: %v", err)
	}
	s.now = time.Now
	inv2, tok2, _ := s.Invite(ctx, admin.ID, "Gone", RoleGuest)
	if err := s.RevokeInvite(ctx, inv2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Redeem(ctx, tok2, nil); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("revoked: %v", err)
	}
}

func TestMaintainerAndBlock(t *testing.T) {
	ctx := context.Background()
	kv := &memKV{}
	s := New(kv)
	admin, lena := mustUser(t, s, "Ada", RoleAdmin), mustUser(t, s, "Lena", RoleMaintainer)
	if s.Level(ctx, lena, Project, "p1") != Manage || !lena.Can(ManageInstance) || lena.Can(ManageUsers) || lena.Can(ManageSettings) || lena.Admin() {
		t.Fatalf("a maintainer: %+v", lena)
	}
	if _, err := s.Block(ctx, admin.ID, Block{Reason: "x"}); !errors.Is(err, ErrNeverBlocked) {
		t.Fatalf("an administrator was blocked: %v", err)
	}
	if _, err := s.Block(ctx, lena.ID, Block{Reason: "x"}); err != nil {
		t.Fatal(err)
	}
	// It survives a restart.
	s = New(kv)
	lena, err := s.User(ctx, lena.ID)
	if err != nil || !lena.Blocked() || lena.Everything() || lena.Can(ManageInstance) || s.Level(ctx, lena, Project, "p1") != None {
		t.Fatalf("blocked: %+v, %v", lena, err)
	}
	// Whoever is made an administrator is not blocked, nor again when that ends.
	role := RoleAdmin
	if lena, err = s.UpdateUser(ctx, lena.ID, UserChange{Role: &role}); err != nil || lena.Blocked() || !lena.Admin() {
		t.Fatalf("promoted: %+v, %v", lena, err)
	}
	role = RoleMember
	if lena, err = s.UpdateUser(ctx, lena.ID, UserChange{Role: &role}); err != nil || lena.Blocked() {
		t.Fatalf("demoted: %+v, %v", lena, err)
	}
	// Even a stored block does nothing to an administrator.
	if ghost := (User{Role: RoleAdmin, Block: &Block{Reason: "x"}}); ghost.Blocked() || !ghost.Active() || !ghost.Everything() {
		t.Fatal("a stored block shuts an administrator out")
	}
}

// Clusters are not shared: whoever may deploy in the console may use them.
func TestClusters(t *testing.T) {
	ctx := context.Background()
	s := New(&memKV{})
	for role, want := range map[Role]bool{RoleAdmin: true, RoleMaintainer: true, RoleMember: false, RoleGuest: false} {
		if got := s.MayUse(ctx, mustUser(t, s, "x", role).ID, core.KindCluster, ""); got != want {
			t.Errorf("%s: %v", role, got)
		}
	}
	if !s.MayUse(ctx, "", core.KindCluster, "") {
		t.Error("the installation itself may not")
	}
}

// The answer to an invitation got lost: asked for again, there is one link.
func TestInviteAskedAgain(t *testing.T) {
	s := New(&memKV{})
	ctx := core.WithRequestKey(context.Background(), "k")
	_, first, err := s.Invite(ctx, "u1", "Ann", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	_, second, err := s.Invite(ctx, "u1", "Ann", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if all, _ := s.Invites(ctx); len(all) != 1 {
		t.Errorf("%d invitations", len(all))
	}
	if _, err := s.LookInvite(ctx, second); err != nil {
		t.Error(err)
	}
	if _, err := s.LookInvite(ctx, first); err == nil {
		t.Error("the lost link still works")
	}
}

func TestRoleBelow(t *testing.T) {
	order := []Role{RoleAdmin, RoleMaintainer, RoleMember, RoleGuest}
	for i, a := range order {
		for j, b := range order {
			if got := a.Below(b); got != (i > j) {
				t.Errorf("%s below %s: %v", a, b, got)
			}
		}
	}
}

// Whoever holds connections open has to hear of every change, and to find it
// made already.
func TestOnShares(t *testing.T) {
	ctx := context.Background()
	s := New(&memKV{})
	ada, bob := mustUser(t, s, "Ada", RoleAdmin), mustUser(t, s, "Bob", RoleMember)
	calls := 0
	var seen Level
	s.OnShares(func() {
		calls++
		seen = s.Level(ctx, bob, Project, "p1")
	})
	step := func(name string, want Level, err error) {
		t.Helper()
		if err != nil || calls != 1 || seen != want {
			t.Errorf("%s: %d calls, level %v, want %v (%v)", name, calls, seen, want, err)
		}
		calls = 0
	}
	step("owner", Manage, s.SetOwner(ctx, Project, "p1", bob.ID))
	step("another owner", None, s.SetOwner(ctx, Project, "p1", ada.ID))
	step("shared", Use, s.SetGrants(ctx, Project, "p1", map[string]Level{bob.ID: Use}))
	step("not shared", None, s.SetGrants(ctx, Project, "p1", nil))
	// Nobody hears of the state in between.
	step("owner again", Manage, s.SetOwner(ctx, Project, "p1", bob.ID))
	step("handed over for a share", Read, s.SetShare(ctx, Project, "p1", &ada.ID, map[string]Level{bob.ID: Read}))
	step("forgotten", None, s.Forget(ctx, Project, "p1"))
	step("owner", Manage, s.SetOwner(ctx, Project, "p1", bob.ID))
	if err := s.RemoveUser(ctx, bob.ID, ada.ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("removal of the owner of a project: %v", err)
	}
	step("handed over", None, s.SetOwner(ctx, Project, "p1", ada.ID))
	if err := s.SetOwner(ctx, Account, "a1", bob.ID); err != nil {
		t.Fatal(err)
	}
	calls = 0
	if err := s.RemoveUser(ctx, bob.ID, ada.ID); err != nil || calls != 1 {
		t.Errorf("removal of a user: %d calls, %v", calls, err)
	}
}
