// Package access holds the users of an installation and who may do what
// with its projects, model accounts and nodes.
//
// The model is small on purpose. A user has one role. Every project, account
// and node has one owner, who may share it with single users or with
// everyone, at a level. Administrators and maintainers reach everything; only
// administrators change the installation and its users. A resource nobody
// owns (everything that existed before there were users) belongs to the
// administrators.
//
// A user can be blocked (Block): the guard does that to whoever attacks the
// installation through an agent. An administrator is never blocked.
//
// The package only answers questions. Enforcing the answers is the job of
// whoever serves a request: the web API for people, the agent API and the
// session manager for what a session does on its user's behalf.
package access

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Role is what a user may do beyond what is shared with them.
type Role string

const (
	// RoleAdmin may do everything, including managing users.
	RoleAdmin Role = "admin"
	// RoleMaintainer sees and works with everything (projects, accounts,
	// nodes, clusters, deployments) but does not change the installation:
	// no users, roles, invitations or others' sharing, no settings, and no
	// unblocking.
	RoleMaintainer Role = "maintainer"
	// RoleMember may create projects, bring model accounts and enrol nodes,
	// which are then theirs, and use what is shared with them.
	RoleMember Role = "member"
	// RoleGuest may only use what is shared with them.
	RoleGuest Role = "guest"
)

func (r Role) Valid() bool { return r.rank() > 0 }

// Below reports whether r may do less than other.
func (r Role) Below(other Role) bool { return r.rank() < other.rank() }

// rank orders the roles, the one that may do most first; 0 is no role.
func (r Role) rank() int {
	switch r {
	case RoleAdmin:
		return 4
	case RoleMaintainer:
		return 3
	case RoleMember:
		return 2
	case RoleGuest:
		return 1
	}
	return 0
}

// Permission is something a role allows regardless of any one resource.
type Permission string

const (
	ManageUsers    Permission = "users.manage"    // users, invitations, reports and unblocking
	ManageSettings Permission = "settings.manage" // GitHub access, backups, global settings
	ManageInstance Permission = "instance.manage" // fleet machines, deploy keys, clusters, deployments
	CreateProjects Permission = "projects.create"
	AddAccounts    Permission = "accounts.add"
	EnrolNodes     Permission = "nodes.enrol"
)

var rolePermissions = map[Role][]Permission{
	RoleAdmin:      {ManageUsers, ManageSettings, ManageInstance, CreateProjects, AddAccounts, EnrolNodes},
	RoleMaintainer: {ManageInstance, CreateProjects, AddAccounts, EnrolNodes},
	RoleMember:     {CreateProjects, AddAccounts, EnrolNodes},
	RoleGuest:      {},
}

// Permissions lists what the role allows, for display.
func Permissions(r Role) []Permission { return append([]Permission{}, rolePermissions[r]...) }

// Level is how far a user's access to one resource goes. Levels are ordered.
type Level int

const (
	None Level = iota
	// Read: see it. A project's sessions and their output; an account's or
	// node's existence is not something Read is granted for.
	Read
	// Use: work with it. Start and steer sessions in a project; run sessions
	// on an account; run jobs on a node.
	Use
	// Manage: change, share and remove it. The owner, administrators and
	// maintainers (who do not change others' sharing).
	Manage
)

func (l Level) String() string {
	switch l {
	case Read:
		return "read"
	case Use:
		return "use"
	case Manage:
		return "manage"
	}
	return "none"
}

// ParseLevel reads a level that can be granted: "read" or "use".
func ParseLevel(s string) (Level, error) {
	switch s {
	case "read":
		return Read, nil
	case "use":
		return Use, nil
	}
	return None, fmt.Errorf("%w: level %q (want read or use)", core.ErrInvalid, s)
}

func (l Level) MarshalJSON() ([]byte, error) { return json.Marshal(l.String()) }
func (l *Level) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	switch s {
	case "manage":
		*l = Manage
	case "none", "":
		*l = None
	default:
		v, err := ParseLevel(s)
		if err != nil {
			return err
		}
		*l = v
	}
	return nil
}

// Kind names what a share is about.
type Kind string

const (
	Project Kind = "project"
	Account Kind = "account"
	Node    Kind = "node"
)

func (k Kind) Valid() bool { return k == Project || k == Account || k == Node }

// Everyone is the grantee that stands for every user, present and future.
const Everyone = core.Everyone

// User is a person with a login.
type User struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Role     Role      `json:"role"`
	Disabled bool      `json:"disabled"`
	Created  time.Time `json:"created_at"`
	// Handle is the WebAuthn user handle: what a passkey returns at login to
	// say whose it is. Random, never shown.
	Handle []byte `json:"handle"`
	// Block is set while the user is blocked. Ask Blocked, not this.
	Block *Block `json:"block,omitempty"`
}

// Block says since when and why a user is blocked.
type Block struct {
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
	// Report is the ID of the guard's report about it.
	Report string `json:"report,omitempty"`
}

// Blocked reports whether the user is blocked. An administrator never is,
// whatever is recorded about them.
func (u User) Blocked() bool { return u.Block != nil && u.Role != RoleAdmin }

// Active reports whether the user may do anything at all.
func (u User) Active() bool { return !u.Disabled && !u.Blocked() }

// Can reports whether the user's role allows p. One who is disabled or
// blocked can nothing.
func (u User) Can(p Permission) bool {
	if !u.Active() {
		return false
	}
	for _, have := range rolePermissions[u.Role] {
		if have == p {
			return true
		}
	}
	return false
}

func (u User) Admin() bool { return u.Role == RoleAdmin && !u.Disabled }

// Everything reports whether the user reaches every project, account and
// node, whoever owns it.
func (u User) Everything() bool {
	return u.Active() && (u.Role == RoleAdmin || u.Role == RoleMaintainer)
}

// Invite lets one person register a passkey and become a user, or an existing
// user register another one. The token is shown once; only its hash is kept.
type Invite struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role Role   `json:"role"`
	By   string `json:"invited_by"`
	// User is the existing user it lets back in, "" for a new one.
	User string `json:"user_id,omitempty"`
	// Server: made on the server itself (galactusd -passkey-link), which is the
	// only way for somebody who owns a project or is trusted in one.
	Server  bool      `json:"server,omitempty"`
	Created time.Time `json:"created_at"`
	Expires time.Time `json:"expires_at"`
}

// Share is who may reach one resource.
type Share struct {
	Owner string `json:"owner"`
	// Grants maps a user ID, or Everyone, to Read or Use.
	Grants map[string]Level `json:"grants"`
}

// KV is the part of core.Store this package needs.
type KV interface {
	KVGet(ctx context.Context, ns, key string) ([]byte, error)
	KVPut(ctx context.Context, ns, key string, value []byte) error
	KVDelete(ctx context.Context, ns, key string) error
	KVList(ctx context.Context, ns string) (map[string][]byte, error)
}

const (
	nsUsers    = "users"
	nsInvites  = "invites"
	nsShares   = "shares"
	nsSessions = "session-users"
	nsWriters  = "session-writers"
	nsTrusted  = "project-trusted"

	// InviteTTL is how long an invitation can be redeemed.
	InviteTTL = 7 * 24 * time.Hour
	maxName   = 64
)

// Service is safe for concurrent use. Users and shares are read on every
// request, so both are kept in memory and written through.
type Service struct {
	kv  KV
	now func() time.Time

	// change makes reading a user or a share and writing it back one step, so
	// that a change of role and a block cannot overwrite each other.
	// It also guards redeeming an invitation.
	change sync.Mutex

	mu       sync.RWMutex
	loaded   bool
	users    map[string]User
	shares   map[string]Share    // "kind/id"
	sessions map[string]string   // session ID -> user ID
	writers  map[string][]string // session ID -> user IDs, see SessionWriters
	trusted  map[string][]string // project ID -> user IDs, see Trusted
	onShares []func()
	onPeople []func()

	// OnlyAdminsDrive: without the sandbox nobody else may tell an agent
	// anything, answers included. Set before use.
	OnlyAdminsDrive bool
}

// OnShares calls f after every change of who owns something or whom it is
// shared with. What was handed out under the old state, such as an open
// connection, is f's to take back. The change waits for f, which must not make
// one itself.
func (s *Service) OnShares(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onShares = append(s.onShares, f)
}

func (s *Service) sharesChanged() {
	s.mu.RLock()
	fs := s.onShares
	s.mu.RUnlock()
	for _, f := range fs {
		f()
	}
	s.peopleChanged()
}

// OnPeople calls f after every change of who is here and what they may do. It
// must not wait for anything of this service.
func (s *Service) OnPeople(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onPeople = append(s.onPeople, f)
}

func (s *Service) peopleChanged() {
	s.mu.RLock()
	fs := s.onPeople
	s.mu.RUnlock()
	for _, f := range fs {
		f()
	}
}

func New(kv KV) *Service { return &Service{kv: kv, now: time.Now} }

func shareKey(k Kind, id string) string { return string(k) + "/" + id }

func (s *Service) load(ctx context.Context) error {
	s.mu.RLock()
	ok := s.loaded
	s.mu.RUnlock()
	if ok {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loaded {
		return nil
	}
	users, shares, sessions, writers, trusted := map[string]User{}, map[string]Share{}, map[string]string{}, map[string][]string{}, map[string][]string{}
	raw, err := s.kv.KVList(ctx, nsUsers)
	if err != nil {
		return err
	}
	for k, v := range raw {
		var u User
		if err := json.Unmarshal(v, &u); err != nil {
			return fmt.Errorf("access: user %s: %w", k, err)
		}
		users[u.ID] = u
	}
	if raw, err = s.kv.KVList(ctx, nsShares); err != nil {
		return err
	}
	for k, v := range raw {
		var sh Share
		if err := json.Unmarshal(v, &sh); err != nil {
			return fmt.Errorf("access: share %s: %w", k, err)
		}
		shares[k] = sh
	}
	if raw, err = s.kv.KVList(ctx, nsSessions); err != nil {
		return err
	}
	for k, v := range raw {
		sessions[k] = string(v)
	}
	if raw, err = s.kv.KVList(ctx, nsWriters); err != nil {
		return err
	}
	for k, v := range raw {
		var ids []string
		if err := json.Unmarshal(v, &ids); err != nil {
			return fmt.Errorf("access: who wrote to session %s: %w", k, err)
		}
		writers[k] = ids
	}
	if raw, err = s.kv.KVList(ctx, nsTrusted); err != nil {
		return err
	}
	for k, v := range raw {
		var ids []string
		if err := json.Unmarshal(v, &ids); err != nil {
			return fmt.Errorf("access: who is trusted in project %s: %w", k, err)
		}
		trusted[k] = ids
	}
	s.users, s.shares, s.sessions, s.writers, s.trusted, s.loaded = users, shares, sessions, writers, trusted, true
	return nil
}

func cleanName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || len(name) > maxName {
		return "", fmt.Errorf("%w: a name of 1 to %d characters is required", core.ErrInvalid, maxName)
	}
	return name, nil
}

// ---------------------------------------------------------------- users

// Users lists every user, by role (administrators first), then by name.
func (s *Service) Users(ctx context.Context) ([]User, error) {
	if err := s.load(ctx); err != nil {
		return nil, err
	}
	s.mu.RLock()
	out := make([]User, 0, len(s.users))
	for _, u := range s.users {
		out = append(out, u)
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if a, b := out[i].Role.rank(), out[j].Role.rank(); a != b {
			return a > b
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *Service) User(ctx context.Context, id string) (User, error) {
	if err := s.load(ctx); err != nil {
		return User{}, err
	}
	s.mu.RLock()
	u, ok := s.users[id]
	s.mu.RUnlock()
	if !ok {
		return User{}, fmt.Errorf("user %q: %w", id, core.ErrNotFound)
	}
	return u, nil
}

// UserByHandle finds the user a passkey names.
func (s *Service) UserByHandle(ctx context.Context, handle []byte) (User, error) {
	if err := s.load(ctx); err != nil {
		return User{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, u := range s.users {
		if len(handle) > 0 && string(u.Handle) == string(handle) {
			return u, nil
		}
	}
	return User{}, fmt.Errorf("user: %w", core.ErrNotFound)
}

func (s *Service) putUser(ctx context.Context, u User) error {
	b, err := json.Marshal(u)
	if err != nil {
		return err
	}
	if err := s.kv.KVPut(ctx, nsUsers, u.ID, b); err != nil {
		return err
	}
	s.mu.Lock()
	s.users[u.ID] = u
	s.mu.Unlock()
	s.peopleChanged()
	return nil
}

// CreateUser adds a user. handle is nil for a fresh random one; the first
// administrator of an installation that already has passkeys keeps theirs.
func (s *Service) CreateUser(ctx context.Context, name string, role Role, handle []byte) (User, error) {
	if err := s.load(ctx); err != nil {
		return User{}, err
	}
	name, err := cleanName(name)
	if err != nil {
		return User{}, err
	}
	if !role.Valid() {
		return User{}, fmt.Errorf("%w: role %q (want admin, maintainer, member or guest)", core.ErrInvalid, role)
	}
	if handle == nil {
		handle = make([]byte, 32)
		if _, err := rand.Read(handle); err != nil {
			return User{}, err
		}
	}
	u := User{ID: core.NewID(), Name: name, Role: role, Created: s.now().UTC(), Handle: handle}
	return u, s.putUser(ctx, u)
}

// UserChange is what UpdateUser may change; nil fields stay.
type UserChange struct {
	Name     *string `json:"name"`
	Role     *Role   `json:"role"`
	Disabled *bool   `json:"disabled"`
}

// UpdateUser changes a user. It refuses to leave the installation without
// an administrator who can log in.
func (s *Service) UpdateUser(ctx context.Context, id string, c UserChange) (User, error) {
	s.change.Lock()
	defer s.change.Unlock()
	u, err := s.User(ctx, id)
	if err != nil {
		return User{}, err
	}
	was := u.Admin()
	if c.Name != nil {
		if u.Name, err = cleanName(*c.Name); err != nil {
			return User{}, err
		}
	}
	if c.Role != nil {
		if !c.Role.Valid() {
			return User{}, fmt.Errorf("%w: role %q (want admin, maintainer, member or guest)", core.ErrInvalid, *c.Role)
		}
		u.Role = *c.Role
		if u.Role == RoleAdmin {
			u.Block = nil // not to come back when they are demoted
		}
	}
	if c.Disabled != nil {
		u.Disabled = *c.Disabled
	}
	if was && !u.Admin() && s.admins(id) == 0 {
		return User{}, fmt.Errorf("%w: this is the last administrator", core.ErrConflict)
	}
	return u, s.putUser(ctx, u)
}

// ErrNeverBlocked is what blocking an administrator fails with.
var ErrNeverBlocked = fmt.Errorf("%w: an administrator is never blocked", core.ErrForbidden)

// Block shuts a user out until an administrator unblocks them. It refuses
// for administrators, and does nothing to a user who is blocked already.
func (s *Service) Block(ctx context.Context, id string, b Block) (User, error) {
	s.change.Lock()
	defer s.change.Unlock()
	u, err := s.User(ctx, id)
	if err != nil {
		return User{}, err
	}
	if u.Role == RoleAdmin {
		return u, ErrNeverBlocked
	}
	if u.Block != nil {
		return u, nil
	}
	if b.At.IsZero() {
		b.At = s.now().UTC()
	}
	u.Block = &b
	return u, s.putUser(ctx, u)
}

// Unblock lets a blocked user back in.
func (s *Service) Unblock(ctx context.Context, id string) (User, error) {
	s.change.Lock()
	defer s.change.Unlock()
	u, err := s.User(ctx, id)
	if err != nil || u.Block == nil {
		return u, err
	}
	u.Block = nil
	return u, s.putUser(ctx, u)
}

// admins counts the active administrators other than except.
func (s *Service) admins(except string) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, u := range s.users {
		if u.ID != except && u.Admin() {
			n++
		}
	}
	return n
}

// RemoveUser deletes a user. Their accounts and nodes go to heir (an
// administrator), and what was shared with them is withdrawn. One who owns a
// project cannot be removed: nobody becomes its owner that way. The sessions
// they started keep working for them, which means not at all, until somebody
// adopts them: none may go on by itself on another user's accounts.
func (s *Service) RemoveUser(ctx context.Context, id, heir string) error {
	s.change.Lock()
	defer s.change.Unlock()
	u, err := s.User(ctx, id)
	if err != nil {
		return err
	}
	if id == heir {
		return fmt.Errorf("%w: you cannot remove yourself", core.ErrConflict)
	}
	if h, err := s.User(ctx, heir); err != nil || !h.Admin() {
		return fmt.Errorf("%w: what the user owns must go to an administrator", core.ErrInvalid)
	}
	if u.Admin() && s.admins(id) == 0 {
		return fmt.Errorf("%w: this is the last administrator", core.ErrConflict)
	}
	if n := len(s.owns(id)); n > 0 {
		return ownsProjects(u.Name, n)
	}
	if err := s.distrust(ctx, id); err != nil {
		return err
	}
	s.mu.Lock()
	type change struct {
		key string
		sh  Share
	}
	var changes []change
	for k, sh := range s.shares {
		_, granted := sh.Grants[id]
		if sh.Owner != id && !granted {
			continue
		}
		next := Share{Owner: sh.Owner, Grants: map[string]Level{}}
		for g, l := range sh.Grants {
			if g != id {
				next.Grants[g] = l
			}
		}
		if next.Owner == id {
			next.Owner = heir
		}
		changes = append(changes, change{k, next})
	}
	s.mu.Unlock()
	for _, c := range changes {
		if err := s.putShare(ctx, c.key, c.sh); err != nil {
			return err
		}
	}
	if err := s.kv.KVDelete(ctx, nsUsers, id); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.users, id)
	s.mu.Unlock()
	s.peopleChanged()
	return nil
}

// -------------------------------------------------------------- invites

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Invite creates an invitation and returns it with its token, which cannot
// be read again.
func (s *Service) Invite(ctx context.Context, by, name string, role Role) (Invite, string, error) {
	name, err := cleanName(name)
	if err != nil {
		return Invite{}, "", err
	}
	if !role.Valid() {
		return Invite{}, "", fmt.Errorf("%w: role %q (want admin, maintainer, member or guest)", core.ErrInvalid, role)
	}
	return s.invite(ctx, Invite{Name: name, Role: role, By: by})
}

// InvitePasskey creates an invitation for a user who has lost their passkey:
// it adds one to them.
func (s *Service) InvitePasskey(ctx context.Context, by, userID string) (Invite, string, error) {
	u, err := s.User(ctx, userID)
	if err != nil {
		return Invite{}, "", err
	}
	if !u.Active() {
		return Invite{}, "", fmt.Errorf("%w: %s is disabled or blocked and could not log in with it", core.ErrConflict, u.Name)
	}
	if s.decidesSomewhere(u.ID) {
		// Whoever holds the link becomes them, and with that the owner.
		return Invite{}, "", fmt.Errorf("%w: %s owns a project or is trusted in one, so nobody else may make a way to log in as them here. On the server itself `galactusd -passkey-link %q` makes the link", core.ErrForbidden, u.Name, u.Name)
	}
	return s.invite(ctx, Invite{Name: u.Name, Role: u.Role, By: by, User: u.ID})
}

// ServerPasskey is InvitePasskey for whoever has the server itself.
func (s *Service) ServerPasskey(ctx context.Context, userID string) (Invite, string, error) {
	u, err := s.User(ctx, userID)
	if err != nil {
		return Invite{}, "", err
	}
	if u.Blocked() {
		return Invite{}, "", fmt.Errorf("%w: %s is blocked; an administrator has to unblock them first", core.ErrConflict, u.Name)
	}
	if u.Disabled {
		// Another administrator may have done that to keep them out.
		on := false
		if u, err = s.UpdateUser(ctx, userID, UserChange{Disabled: &on}); err != nil {
			return Invite{}, "", err
		}
	}
	return s.invite(ctx, Invite{Name: u.Name, Role: u.Role, User: u.ID, Server: true})
}

func (s *Service) invite(ctx context.Context, inv Invite) (Invite, string, error) {
	var b [20]byte
	if _, err := rand.Read(b[:]); err != nil {
		return Invite{}, "", err
	}
	token := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:]))
	now := s.now().UTC()
	inv.ID, inv.Created, inv.Expires = hashToken(token)[:16], now, now.Add(InviteTTL)
	if id := core.RequestID(ctx, "invite"); id != "" {
		// Asked for again because the answer got lost: the first link, which
		// nobody has seen, gives way.
		inv.ID = id[:16]
		if raw, err := s.kv.KVList(ctx, nsInvites); err == nil {
			for k, v := range raw {
				var old Invite
				if json.Unmarshal(v, &old) == nil && old.ID == inv.ID {
					_ = s.kv.KVDelete(ctx, nsInvites, k)
				}
			}
		}
	}
	raw, err := json.Marshal(inv)
	if err != nil {
		return Invite{}, "", err
	}
	return inv, token, s.kv.KVPut(ctx, nsInvites, hashToken(token), raw)
}

// Invites lists the invitations that can still be redeemed, oldest first,
// and deletes the expired ones.
func (s *Service) Invites(ctx context.Context) ([]Invite, error) {
	raw, err := s.kv.KVList(ctx, nsInvites)
	if err != nil {
		return nil, err
	}
	out := []Invite{}
	for k, v := range raw {
		var inv Invite
		if json.Unmarshal(v, &inv) != nil || !s.now().Before(inv.Expires) {
			_ = s.kv.KVDelete(ctx, nsInvites, k)
			continue
		}
		out = append(out, inv)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out, nil
}

// LookInvite returns the invitation a token stands for without using it.
func (s *Service) LookInvite(ctx context.Context, token string) (Invite, error) {
	if len(token) != 32 {
		return Invite{}, fmt.Errorf("invitation: %w", core.ErrNotFound)
	}
	raw, err := s.kv.KVGet(ctx, nsInvites, hashToken(token))
	if err != nil {
		return Invite{}, fmt.Errorf("invitation: %w", core.ErrNotFound)
	}
	var inv Invite
	if json.Unmarshal(raw, &inv) != nil || !s.now().Before(inv.Expires) {
		return Invite{}, fmt.Errorf("invitation: %w", core.ErrNotFound)
	}
	if inv.User != "" {
		u, err := s.User(ctx, inv.User)
		if err != nil || !u.Active() || !inv.Server && s.decidesSomewhere(u.ID) {
			return Invite{}, fmt.Errorf("invitation: %w", core.ErrNotFound)
		}
		inv.Name, inv.Role = u.Name, u.Role // as they are now
	}
	return inv, nil
}

// Redeem turns an invitation into a user with the given passkey handle (nil
// for a random one), or returns the existing user it is for. The invitation is gone afterwards,
// whether or not the caller then manages to store a passkey for the user;
// in that case the administrator invites again.
func (s *Service) Redeem(ctx context.Context, token string, handle []byte) (User, error) {
	s.change.Lock()
	// One at a time, so a token cannot be redeemed twice in a race.
	inv, err := func() (Invite, error) {
		defer s.change.Unlock()
		inv, err := s.LookInvite(ctx, token)
		if err != nil {
			return Invite{}, err
		}
		return inv, s.kv.KVDelete(ctx, nsInvites, hashToken(token))
	}()
	if err != nil {
		return User{}, err
	}
	if inv.User != "" {
		return s.User(ctx, inv.User)
	}
	return s.CreateUser(ctx, inv.Name, inv.Role, handle)
}

// RevokeInvite deletes an invitation by its ID.
func (s *Service) RevokeInvite(ctx context.Context, id string) error {
	raw, err := s.kv.KVList(ctx, nsInvites)
	if err != nil {
		return err
	}
	for k, v := range raw {
		var inv Invite
		if json.Unmarshal(v, &inv) == nil && inv.ID == id {
			return s.kv.KVDelete(ctx, nsInvites, k)
		}
	}
	return fmt.Errorf("invitation %q: %w", id, core.ErrNotFound)
}

// ---------------------------------------------------------------- shares

func (s *Service) putShare(ctx context.Context, key string, sh Share) error {
	if sh.Grants == nil {
		sh.Grants = map[string]Level{}
	}
	b, err := json.Marshal(sh)
	if err != nil {
		return err
	}
	if err := s.kv.KVPut(ctx, nsShares, key, b); err != nil {
		return err
	}
	s.mu.Lock()
	s.shares[key] = sh
	s.mu.Unlock()
	s.sharesChanged()
	return nil
}

// Share returns who may reach a resource. One nobody recorded anything for
// has no owner and no grants: it is the administrators'.
func (s *Service) Share(ctx context.Context, k Kind, id string) (Share, error) {
	if err := s.load(ctx); err != nil {
		return Share{}, err
	}
	s.mu.RLock()
	sh := s.shares[shareKey(k, id)]
	s.mu.RUnlock()
	out := Share{Owner: sh.Owner, Grants: map[string]Level{}}
	for g, l := range sh.Grants {
		out.Grants[g] = l
	}
	return out, nil
}

// SetOwner records who owns a resource, keeping its grants.
func (s *Service) SetOwner(ctx context.Context, k Kind, id, owner string) error {
	return s.SetShare(ctx, k, id, &owner, nil)
}

// SetGrants replaces whom a resource is shared with.
func (s *Service) SetGrants(ctx context.Context, k Kind, id string, grants map[string]Level) error {
	if grants == nil {
		grants = map[string]Level{}
	}
	return s.SetShare(ctx, k, id, nil, grants)
}

// SetShare changes who owns a resource and whom it is shared with; nil leaves
// either as it is. Both are one step, because an owner who hands it over and
// is given a share of it at once has never lost it (OnShares). Grantees must
// be users or Everyone, levels Read or Use; accounts and nodes are only ever
// used.
func (s *Service) SetShare(ctx context.Context, k Kind, id string, owner *string, grants map[string]Level) error {
	// Two changes at once must not bring back what one of them took away.
	s.change.Lock()
	defer s.change.Unlock()
	sh, err := s.Share(ctx, k, id)
	if err != nil {
		return err
	}
	if owner != nil {
		if k == Project && sh.Owner != *owner {
			// Whom the one before trusted is not the next one's choice.
			if err := s.putTrusted(ctx, id, nil); err != nil {
				return err
			}
		}
		sh.Owner = *owner
		delete(sh.Grants, *owner)
	}
	if grants != nil {
		next := map[string]Level{}
		for g, l := range grants {
			if l == None || g == sh.Owner {
				continue
			}
			if l != Read && l != Use {
				return fmt.Errorf("%w: a resource is shared for reading or for use", core.ErrInvalid)
			}
			if k != Project && l != Use {
				return fmt.Errorf("%w: an %s is shared for use", core.ErrInvalid, k)
			}
			if g != Everyone {
				if _, err := s.User(ctx, g); err != nil {
					return fmt.Errorf("%w: unknown user %q", core.ErrInvalid, g)
				}
			}
			next[g] = l
		}
		sh.Grants = next
	}
	return s.putShare(ctx, shareKey(k, id), sh)
}

// Forget drops what is recorded about a resource that no longer exists.
func (s *Service) Forget(ctx context.Context, k Kind, id string) error {
	if err := s.load(ctx); err != nil {
		return err
	}
	if err := s.kv.KVDelete(ctx, nsShares, shareKey(k, id)); err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	}
	if k == Project {
		if err := s.putTrusted(ctx, id, nil); err != nil {
			return err
		}
	}
	s.mu.Lock()
	delete(s.shares, shareKey(k, id))
	s.mu.Unlock()
	s.sharesChanged()
	return nil
}

// Level reports how far u's access to a resource goes.
func (s *Service) Level(ctx context.Context, u User, k Kind, id string) Level {
	if !u.Active() || s.load(ctx) != nil {
		return None
	}
	if u.Everything() {
		return Manage
	}
	s.mu.RLock()
	sh := s.shares[shareKey(k, id)]
	s.mu.RUnlock()
	if sh.Owner != "" && sh.Owner == u.ID {
		return Manage
	}
	return max(sh.Grants[u.ID], sh.Grants[Everyone])
}

// Allowed lists the IDs of the resources of a kind that u reaches at least
// at the given level. all is true for administrators and maintainers, who
// reach every one, recorded here or not.
func (s *Service) Allowed(ctx context.Context, u User, k Kind, min Level) (ids []string, all bool) {
	if !u.Active() || s.load(ctx) != nil {
		return nil, false
	}
	if u.Everything() {
		return nil, true
	}
	prefix := string(k) + "/"
	s.mu.RLock()
	defer s.mu.RUnlock()
	for key, sh := range s.shares {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		l := max(sh.Grants[u.ID], sh.Grants[Everyone])
		if sh.Owner == u.ID {
			l = Manage
		}
		if l >= min {
			ids = append(ids, strings.TrimPrefix(key, prefix))
		}
	}
	sort.Strings(ids)
	return ids, false
}

// -------------------------------------------------------- session users

// SetSessionUser records on whose behalf a session works: the user whose
// accounts and nodes it may use.
func (s *Service) SetSessionUser(ctx context.Context, sessionID, userID string) error {
	if err := s.load(ctx); err != nil {
		return err
	}
	if err := s.kv.KVPut(ctx, nsSessions, sessionID, []byte(userID)); err != nil {
		return err
	}
	s.mu.Lock()
	s.sessions[sessionID] = userID
	s.mu.Unlock()
	return nil
}

// AdoptSession makes a session whose user was removed work for userID, who
// is about to use it. Any other session stays whose it is.
func (s *Service) AdoptSession(ctx context.Context, sessionID, userID string) error {
	actor := s.SessionActor(ctx, sessionID)
	if actor == "" {
		return nil
	}
	if _, err := s.User(ctx, actor); !errors.Is(err, core.ErrNotFound) {
		return err
	}
	writers := slices.Clone(s.SessionWriters(ctx, sessionID))
	for i, w := range writers {
		if w == actor {
			writers[i] = userID // who goes on with it answers for what was asked
		}
	}
	if err := s.WroteTo(ctx, sessionID, writers); err != nil {
		return err
	}
	return s.SetSessionUser(ctx, sessionID, userID)
}

// SessionUser returns the user a session works for. ok is false for a
// session nobody is recorded for (one from before there were users, or one
// the installation started itself): it is not restricted.
func (s *Service) SessionUser(ctx context.Context, sessionID string) (u User, ok bool) {
	if s.load(ctx) != nil {
		return User{}, false
	}
	s.mu.RLock()
	id, has := s.sessions[sessionID]
	u, known := s.users[id]
	s.mu.RUnlock()
	if !has {
		return User{}, false
	}
	if !known {
		// Its user is gone and nobody adopted it: it may use nothing.
		return User{ID: id, Role: RoleGuest, Disabled: true}, true
	}
	return u, true
}

// ForgetSession drops the record of a deleted session.
func (s *Service) ForgetSession(ctx context.Context, sessionID string) {
	if s.load(ctx) != nil {
		return
	}
	_ = s.kv.KVDelete(ctx, nsSessions, sessionID)
	_ = s.kv.KVDelete(ctx, nsWriters, sessionID)
	s.mu.Lock()
	delete(s.sessions, sessionID)
	delete(s.writers, sessionID)
	s.mu.Unlock()
}

// ------------------------------------------------------------ core.Access

// MayUse implements core.Access.
func (s *Service) MayUse(ctx context.Context, userID, kind, id string) bool {
	if userID == "" {
		return true
	}
	u, err := s.User(ctx, userID)
	if err != nil {
		return false
	}
	return s.Level(ctx, u, Kind(kind), id) >= Use
}

// SessionActor implements core.Access. A session whose user was removed
// keeps the removed ID, which may use nothing, until it is adopted.
func (s *Service) SessionActor(ctx context.Context, sessionID string) string {
	if s.load(ctx) != nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.sessions[sessionID]
}

// SessionWriters implements core.Access.
func (s *Service) SessionWriters(ctx context.Context, sessionID string) []string {
	if s.load(ctx) != nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.writers[sessionID]
}

// WroteTo implements core.Access. It holds at once, also when storing it for
// after a restart fails.
func (s *Service) WroteTo(ctx context.Context, sessionID string, userIDs []string) error {
	if err := s.load(ctx); err != nil {
		return err
	}
	b, err := json.Marshal(userIDs)
	if err != nil {
		return err
	}
	s.mu.Lock()
	same := slices.Equal(s.writers[sessionID], userIDs)
	s.writers[sessionID] = slices.Clone(userIDs)
	s.mu.Unlock()
	if same {
		return nil
	}
	return s.kv.KVPut(ctx, nsWriters, sessionID, b)
}

// BindSession implements core.Access.
func (s *Service) BindSession(ctx context.Context, sessionID, userID string) error {
	if userID == "" {
		return nil
	}
	return s.SetSessionUser(ctx, sessionID, userID)
}

// Own implements core.Access.
func (s *Service) Own(ctx context.Context, kind, id, userID string) error {
	if userID == "" {
		return nil
	}
	return s.SetOwner(ctx, Kind(kind), id, userID)
}

var _ core.Access = (*Service)(nil)
