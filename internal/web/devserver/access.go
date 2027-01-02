package main

import (
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Users, invitations and sharing, the way internal/access and internal/api
// decide them: a user has one role; every project, account and node has one
// owner ("" for the administrators) and grants for single users or for
// everyone. Something a user may not see answers 404, something they may see
// but not do answers 403, and lists are cut down to what they may see.

const (
	roleAdmin      = "admin"
	roleMaintainer = "maintainer"
	roleMember     = "member"
	roleGuest      = "guest"

	everyone  = "*"
	inviteTTL = 7 * 24 * time.Hour
)

var rolePermissions = map[string][]string{
	roleAdmin:      {"users.manage", "settings.manage", "instance.manage", "projects.create", "accounts.add", "nodes.enrol"},
	roleMaintainer: {"instance.manage", "projects.create", "accounts.add", "nodes.enrol"},
	roleMember:     {"projects.create", "accounts.add", "nodes.enrol"},
	roleGuest:      {},
}

type user struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	Disabled  bool      `json:"disabled"`
	CreatedAt time.Time `json:"created_at"`
	Block     *block    `json:"-"`
}

func (u *user) admin() bool { return u != nil && u.Role == roleAdmin && !u.Disabled }

// blocked: an administrator never is.
func (u *user) blocked() bool { return u.Block != nil && u.Role != roleAdmin }

// mayAnswer: whoever may work in its project: locked.
func (s *server) mayAnswer(u *user, q *core.Question) bool {
	return u.active() && s.projectLevel(u, q.ProjectID) >= levelUse
}

func (u *user) active() bool { return u != nil && !u.Disabled && !u.blocked() }

// everything: reaches every project, account and node.
func (u *user) everything() bool {
	return u.active() && (u.Role == roleAdmin || u.Role == roleMaintainer)
}

func (u *user) can(permission string) bool {
	if !u.active() {
		return false
	}
	for _, p := range rolePermissions[u.Role] {
		if p == permission {
			return true
		}
	}
	return false
}

type invite struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	By        string    `json:"invited_by"`
	User      string    `json:"user_id,omitempty"` // the existing user it is for
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// level is how far a user's access to one thing goes. Levels are ordered.
type level int

const (
	levelNone level = iota
	levelRead
	levelUse
	levelManage
)

func (l level) String() string {
	return [...]string{"none", "read", "use", "manage"}[l]
}

func (l level) MarshalText() ([]byte, error) { return []byte(l.String()), nil }

type share struct {
	Owner  string
	Grants map[string]level
}

const (
	kindProject = "project"
	kindAccount = "account"
	kindNode    = "node"
)

var (
	errHidden  = fmt.Errorf("%w", core.ErrNotFound)
	errRefused = fmt.Errorf("%w: your role or what is shared with you does not allow this", core.ErrForbidden)
)

func atLeast(have, want level) error {
	switch {
	case have >= want:
		return nil
	case have == levelNone:
		return errHidden
	}
	return errRefused
}

func cleanName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || len(name) > 64 {
		return "", invalid("invalid: a name of 1 to 64 characters is required")
	}
	return name, nil
}

func validRole(role string) bool { return rolePermissions[role] != nil }

// ------------------------------------------------------------------ who

// userL is the logged-in user of a request, nil when nobody is: locked.
func (s *server) userL(r *http.Request) *user {
	u := s.users[s.who[s.loginKey(r)]]
	if !u.active() {
		return nil
	}
	return u
}

// asUser is the user the demo answers as: locked.
func (s *server) asUser() string {
	switch s.opt.as {
	case roleMaintainer:
		return userLena
	case roleMember:
		return userMira
	case roleGuest:
		return userJonas
	}
	return userAdmin
}

// firstAdmin is the administrator a login falls back to: locked.
func (s *server) firstAdmin() *user {
	if u := s.users[userAdmin]; u.admin() {
		return u
	}
	for _, u := range sorted(s.users, func(a, b *user) bool { return a.CreatedAt.Before(b.CreatedAt) }) {
		if u.admin() {
			return u
		}
	}
	return nil
}

// admins counts the active administrators other than except: locked.
func (s *server) admins(except string) int {
	n := 0
	for _, u := range s.users {
		if u.ID != except && u.admin() {
			n++
		}
	}
	return n
}

// endLogins logs a user out everywhere, except in the session keep: locked.
func (s *server) endLogins(uid, keep string) {
	for key, id := range s.who {
		if id == uid && key != keep {
			delete(s.who, key)
			delete(s.logins, key)
		}
	}
}

func stateUser(u *user) any {
	if u == nil {
		return nil
	}
	return obj{"id": u.ID, "name": u.Name, "role": u.Role, "permissions": rolePermissions[u.Role]}
}

// lookInvite returns the invitation a token stands for: locked.
func (s *server) lookInvite(token string) *invite {
	inv := s.invites[token]
	if inv == nil || !time.Now().Before(inv.ExpiresAt) {
		return nil
	}
	return inv
}

// ---------------------------------------------------------------- levels

// levelOf is how far u's access to a project, account or node goes: locked.
func (s *server) levelOf(u *user, kind, id string) level {
	if !u.active() {
		return levelNone
	}
	if u.everything() {
		return levelManage
	}
	sh := s.shares[kind+"/"+id]
	if sh == nil {
		return levelNone
	}
	if sh.Owner != "" && sh.Owner == u.ID {
		return levelManage
	}
	return max(sh.Grants[u.ID], sh.Grants[everyone])
}

// projectLevel: things without a project (unsorted ideas) are the
// administrators' and maintainers'.
func (s *server) projectLevel(u *user, id string) level {
	if id == "" {
		if u.everything() {
			return levelManage
		}
		return levelNone
	}
	return s.levelOf(u, kindProject, id)
}

func (s *server) sessionLevel(u *user, id string) level {
	if u.everything() {
		return levelManage
	}
	ss := s.sess[id]
	if ss == nil {
		return levelNone
	}
	return s.projectLevel(u, ss.ProjectID)
}

// previewLevel: a preview shows what runs for a project; one without a
// project belongs to the node.
func (s *server) previewLevel(u *user, p *core.Preview) level {
	switch {
	case u.everything():
		return levelManage
	case p.ProjectID != "":
		return s.projectLevel(u, p.ProjectID)
	case p.SessionID != "":
		return s.sessionLevel(u, p.SessionID)
	case s.levelOf(u, kindNode, p.NodeID) == levelManage:
		return levelManage
	}
	return levelNone
}

// allow checks something the request body names: locked.
func (s *server) allow(u *user, kind, id string, want level) error {
	have := s.levelOf(u, kind, id)
	if kind == kindProject {
		have = s.projectLevel(u, id)
	}
	err := atLeast(have, want)
	if err != nil && have == levelNone {
		return fmt.Errorf("%s %q: %w", kind, id, core.ErrNotFound)
	}
	return err
}

// own records the caller as the owner of what they just created: locked.
func (s *server) own(r *http.Request, kind, id string) {
	owner := ""
	if u := s.userL(r); u != nil {
		owner = u.ID
	}
	s.shares[kind+"/"+id] = &share{Owner: owner, Grants: map[string]level{}}
}

// ----------------------------------------------------------------- guard

// guard decides whether the caller may use a route, named by the pattern it
// was registered with: locked. Lists are open here and cut down by cut;
// what a request body names is checked by the handler with allow. A route
// this does not recognise is for administrators only.
func (s *server) guard(pattern string, r *http.Request) error {
	u := s.userL(r)
	if u == nil {
		return &apiError{http.StatusUnauthorized, "login required"}
	}
	if u.admin() {
		return nil
	}
	method, path, _ := strings.Cut(pattern, " ")
	if adminOnly(method, path) {
		if path == "/sessions/{id}/terminal" && s.sessionLevel(u, r.PathValue("id")) == levelNone {
			return errHidden
		}
		return errRefused
	}
	if u.everything() {
		return nil
	}
	id := r.PathValue("id")
	read := method == "GET"
	want := levelUse
	if read {
		want = levelRead
	}
	permitted := func(p string) error {
		if read || u.can(p) {
			return nil
		}
		return errRefused
	}
	switch {
	case path == "/meta", path == "/overview", path == "/agents", path == "/events", path == "/users", strings.HasPrefix(path, "/approvals"),
		path == "/shares", path == "/shares/{kind}/{id}", path == "/audiences/{id}", strings.HasPrefix(path, "/push/"),
		path == "/sessions", path == "/questions", path == "/ideas", path == "/ideas/auto", path == "/pull-requests", path == "/deliveries", path == "/previews", path == "/nodes":
		return nil
	case path == "/projects", path == "/projects/import":
		return permitted("projects.create")
	case path == "/accounts/at-limit":
		return permitted("settings.manage")
	case path == "/accounts":
		return permitted("accounts.add")
	case path == "/nodes/enrol-token":
		return permitted("nodes.enrol")
	case strings.HasPrefix(path, "/projects/{id}/onward/"):
		return atLeast(s.projectLevel(u, id), levelUse)
	case strings.HasPrefix(path, "/projects/{id}/chat"):
		return atLeast(s.projectLevel(u, id), levelUse)
	case path == "/projects/{id}/trusted": // whose owner alone may change it, the handler sees to
		return atLeast(s.projectLevel(u, id), levelRead)
	case strings.HasPrefix(path, "/projects/{id}/export"):
		return atLeast(s.projectLevel(u, id), levelManage)
	case path == "/projects/{id}/repository":
		if err := atLeast(s.projectLevel(u, id), levelManage); err != nil {
			return err
		}
		return permitted("projects.create")
	case strings.HasPrefix(path, "/projects/{id}"):
		if !read {
			want = levelManage
		}
		return atLeast(s.projectLevel(u, id), want)
	case strings.HasPrefix(path, "/sessions/{id}"):
		return atLeast(s.sessionLevel(u, id), want)
	case path == "/questions/{id}/answer", path == "/questions/{id}/pass", path == "/questions/{id}/people":
		want = levelUse
		if q := s.questions[id]; q != nil {
			return atLeast(s.projectLevel(u, q.ProjectID), want)
		}
		return errHidden
	case strings.HasPrefix(path, "/ideas/{id}"):
		if i := s.ideas[id]; i != nil {
			return atLeast(s.projectLevel(u, i.ProjectID), want)
		}
		return errHidden
	case strings.HasPrefix(path, "/jobs/{id}"):
		if j := s.jobs[id]; j != nil {
			return atLeast(s.projectLevel(u, j.ProjectID), want)
		}
		return errHidden
	case strings.HasPrefix(path, "/previews/{id}"):
		if p := s.previews[id]; p != nil {
			return atLeast(s.previewLevel(u, p), want)
		}
		return errHidden
	case strings.HasPrefix(path, "/accounts/{id}"):
		return atLeast(s.levelOf(u, kindAccount, id), levelManage)
	case path == "/nodes/{id}" && read:
		return atLeast(s.levelOf(u, kindNode, id), levelUse)
	case strings.HasPrefix(path, "/nodes/{id}"):
		return atLeast(s.levelOf(u, kindNode, id), levelManage)
	}
	return errRefused
}

func keep[T any](v []T, ok func(T) bool) []T {
	out := make([]T, 0, len(v))
	for _, e := range v {
		if ok(e) {
			out = append(out, e)
		}
	}
	return out
}

// cut reduces the answer of a list route to what the caller may see: locked.
func (s *server) cut(r *http.Request, v any) any {
	u := s.userL(r)
	if u.everything() {
		return v
	}
	sees := func(project string) bool { return s.projectLevel(u, project) >= levelRead }
	switch l := v.(type) {
	case []projectView:
		return keep(l, func(p projectView) bool { return sees(p.ID) })
	case []*core.Session:
		return keep(l, func(x *core.Session) bool { return sees(x.ProjectID) })
	case []*core.Question:
		return keep(l, func(x *core.Question) bool { return sees(x.ProjectID) })
	case []*core.Idea:
		return keep(l, func(x *core.Idea) bool { return sees(x.ProjectID) })
	case []core.PullRequestOpened:
		return keep(l, func(x core.PullRequestOpened) bool { return sees(x.ProjectID) })
	case []core.Delivered:
		return keep(l, func(x core.Delivered) bool { return sees(x.ProjectID) })
	case []*core.Deployment:
		return keep(l, func(x *core.Deployment) bool { return sees(x.ProjectID) })
	case []*core.Preview:
		return keep(l, func(x *core.Preview) bool { return s.previewLevel(u, x) >= levelRead })
	case []*core.Account:
		return keep(l, func(x *core.Account) bool { return s.levelOf(u, kindAccount, x.ID) >= levelUse })
	case []*core.Node:
		return keep(l, func(x *core.Node) bool { return s.levelOf(u, kindNode, x.ID) >= levelUse })
	}
	return v
}

// visible decides whether a message of the event stream is for the user:
// locked. What it does not recognise is for administrators only.
func (s *server) visible(u *user, topic string, payload any) bool {
	if u == nil {
		return false
	}
	if topic == core.TopicGuard {
		if g, ok := payload.(core.GuardReport); ok && g.Category == core.GuardPurpose {
			return g.For == u.ID || g.UserID == u.ID
		}
		return u.admin()
	}
	if v, ok := payload.(core.Seen); ok {
		return v.UserID == u.ID
	}
	if u.everything() {
		return true
	}
	project := func(id string) bool { return s.projectLevel(u, id) >= levelRead }
	switch v := payload.(type) {
	case core.Event:
		return s.sessionLevel(u, v.SessionID) >= levelRead
	case *core.Session:
		return project(v.ProjectID)
	case *core.Question:
		return project(v.ProjectID)
	case *core.Idea:
		return project(v.ProjectID)
	case *core.Job:
		return project(v.ProjectID)
	case core.PullRequestOpened:
		return project(v.ProjectID)
	case core.Approval:
		return project(v.ProjectID)
	case core.Delivered:
		return project(v.ProjectID)
	case *core.Project:
		return project(v.ID)
	case *core.Preview:
		return s.previewLevel(u, v) >= levelRead
	case *core.Node:
		return s.levelOf(u, kindNode, v.ID) >= levelUse
	case *core.Account:
		return s.levelOf(u, kindAccount, v.ID) >= levelUse
	case string:
		// "removed" messages carry a bare ID, which says nothing to a user
		// who never saw the thing.
		return topic == core.TopicNodeRemoved || topic == core.TopicAccountRemoved || topic == core.TopicProjectRemoved || topic == core.TopicIdeaRemoved
	}
	return false
}

// ---------------------------------------------------------------- routes

type shareInfo struct {
	Owner  string           `json:"owner"`
	Level  level            `json:"level"`
	Grants map[string]level `json:"grants,omitempty"`
}

// shareInfo is what the user is told about one thing: locked.
func (s *server) shareInfo(u *user, kind, id string) (shareInfo, bool) {
	lvl := s.levelOf(u, kind, id)
	if lvl == levelNone {
		return shareInfo{}, false
	}
	out := shareInfo{Level: lvl}
	if sh := s.shares[kind+"/"+id]; sh != nil {
		out.Owner = sh.Owner
		if lvl == levelManage {
			out.Grants = map[string]level{}
			for g, l := range sh.Grants {
				out.Grants[g] = l
			}
		}
	}
	return out, true
}

// exists: locked.
func (s *server) exists(kind, id string) bool {
	switch kind {
	case kindProject:
		return s.projects[id] != nil
	case kindAccount:
		return s.accounts[id] != nil
	case kindNode:
		return s.nodes[id] != nil
	}
	return false
}

type userInfo struct {
	*user
	Passkeys *int   `json:"passkeys,omitempty"`
	Blocked  bool   `json:"blocked"`
	Block    *block `json:"block,omitempty"`
}

// describe is a user as the API shows them; why they are blocked is for
// administrators.
func (s *server) describe(u *user, forAdmin bool) userInfo {
	info := userInfo{user: u, Blocked: u.blocked()}
	if forAdmin && info.Blocked {
		info.Block = u.Block
	}
	return info
}

var roleOrder = []string{roleAdmin, roleMaintainer, roleMember, roleGuest}

func (s *server) accessRoutes(api apiFunc) {
	s.guardRoutes(api)
	s.approvalRoutes(api)
	api("GET /users", func(r *http.Request) (any, error) {
		me := s.userL(r)
		counts := map[string]int{}
		for _, k := range s.passkeys {
			counts[k.User]++
		}
		out := []userInfo{}
		for _, u := range sorted(s.users, func(a, b *user) bool {
			if x, y := slices.Index(roleOrder, a.Role), slices.Index(roleOrder, b.Role); x != y {
				return x < y
			}
			if a.Name != b.Name {
				return a.Name < b.Name
			}
			return a.ID < b.ID
		}) {
			info := s.describe(u, me.admin())
			if me.admin() {
				n := counts[u.ID]
				info.Passkeys = &n
			}
			out = append(out, info)
		}
		return out, nil
	})
	api("PATCH /users/{id}", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		var in struct {
			Name     *string `json:"name"`
			Role     *string `json:"role"`
			Disabled *bool   `json:"disabled"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		id := r.PathValue("id")
		if id == s.userL(r).ID && (in.Role != nil || in.Disabled != nil) {
			return nil, conflict("you cannot change your own role or disable yourself")
		}
		u := s.users[id]
		if u == nil {
			return nil, fmt.Errorf("user %q: %w", id, core.ErrNotFound)
		}
		next := *u
		if in.Name != nil {
			name, err := cleanName(*in.Name)
			if err != nil {
				return nil, err
			}
			next.Name = name
		}
		if in.Role != nil {
			if !validRole(*in.Role) {
				return nil, invalid("invalid: role %q (want admin, maintainer, member or guest)", *in.Role)
			}
			next.Role = *in.Role
		}
		if in.Disabled != nil {
			next.Disabled = *in.Disabled
		}
		if u.admin() && !next.admin() && s.admins(id) == 0 {
			return nil, conflict("conflict: this is the last administrator")
		}
		if next.Role == roleAdmin {
			next.Block = nil
		}
		*u = next
		if u.Disabled {
			s.endLogins(u.ID, "")
		}
		return s.describe(u, true), nil
	})
	api("DELETE /users/{id}", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		id, me := r.PathValue("id"), s.userL(r)
		u := s.users[id]
		switch {
		case u == nil:
			return nil, fmt.Errorf("user %q: %w", id, core.ErrNotFound)
		case id == me.ID:
			return nil, conflict("conflict: you cannot remove yourself")
		case u.admin() && s.admins(id) == 0:
			return nil, conflict("conflict: this is the last administrator")
		}
		// What they owned goes to the administrator who removes them; what
		// was shared with them is withdrawn.
		for _, sh := range s.shares {
			delete(sh.Grants, id)
			if sh.Owner == id {
				sh.Owner = me.ID
				delete(sh.Grants, me.ID)
			}
		}
		s.passkeys = keep(s.passkeys, func(k passkey) bool { return k.User != id })
		s.endLogins(id, "")
		delete(s.users, id)
		return empty{}, nil
	})

	newInvite := func(r *http.Request, inv *invite) any {
		token := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(randBytes(20)))
		sum := sha256.Sum256([]byte(token))
		now := time.Now().UTC()
		inv.ID, inv.By, inv.CreatedAt, inv.ExpiresAt = hex.EncodeToString(sum[:])[:16], s.userL(r).ID, now, now.Add(inviteTTL)
		s.invites[token] = inv
		// Shown once. In the fragment, so it reaches no request log.
		return obj{"invite": inv, "token": token, "url": "http://" + r.Host + "/#/invite/" + token}
	}
	api("POST /users/{id}/passkey-link", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		u := s.users[r.PathValue("id")]
		if u == nil {
			return nil, notFound("user")
		}
		if !u.active() {
			return nil, conflict("%s is disabled or blocked and could not log in with it", u.Name)
		}
		return newInvite(r, &invite{Name: u.Name, Role: u.Role, User: u.ID}), nil
	})
	api("GET /invites", func(r *http.Request) (any, error) {
		out := []*invite{}
		for token, inv := range s.invites {
			if !time.Now().Before(inv.ExpiresAt) {
				delete(s.invites, token)
				continue
			}
			out = append(out, inv)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
		return out, nil
	})
	api("POST /invites", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		var in struct {
			Name string `json:"name"`
			Role string `json:"role"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.Role == "" {
			in.Role = roleMember
		}
		name, err := cleanName(in.Name)
		if err != nil {
			return nil, err
		}
		if !validRole(in.Role) {
			return nil, invalid("invalid: role %q (want admin, maintainer, member or guest)", in.Role)
		}
		return newInvite(r, &invite{Name: name, Role: in.Role}), nil
	})
	api("DELETE /invites/{id}", func(r *http.Request) (any, error) {
		for token, inv := range s.invites {
			if inv.ID == r.PathValue("id") {
				delete(s.invites, token)
				return empty{}, nil
			}
		}
		return nil, fmt.Errorf("invitation %q: %w", r.PathValue("id"), core.ErrNotFound)
	})

	api("GET /shares", func(r *http.Request) (any, error) {
		u := s.userL(r)
		out := map[string]map[string]shareInfo{kindProject: {}, kindAccount: {}, kindNode: {}}
		add := func(kind, id string) {
			if info, ok := s.shareInfo(u, kind, id); ok {
				out[kind][id] = info
			}
		}
		for id := range s.projects {
			add(kindProject, id)
		}
		for id := range s.accounts {
			add(kindAccount, id)
		}
		for id := range s.nodes {
			add(kindNode, id)
		}
		return out, nil
	})
	api("PUT /shares/{kind}/{id}", func(r *http.Request) (any, error) {
		kind, id := r.PathValue("kind"), r.PathValue("id")
		if kind != kindProject && kind != kindAccount && kind != kindNode {
			return nil, errHidden
		}
		u := s.userL(r)
		if err := atLeast(s.levelOf(u, kind, id), levelManage); err != nil {
			return nil, err
		}
		var in struct {
			Grants map[string]string `json:"grants"`
			Owner  *string           `json:"owner"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if !s.exists(kind, id) {
			return nil, errHidden
		}
		sh := s.shares[kind+"/"+id]
		if sh == nil {
			sh = &share{Grants: map[string]level{}}
		}
		owner := sh.Owner
		if !u.admin() && owner != u.ID {
			return nil, errRefused
		}
		if in.Owner != nil {
			if kind == kindProject {
				if *in.Owner == "" {
					return nil, invalid("a project needs an owner")
				}
				if owner != u.ID {
					return nil, errRefused
				}
				if err := s.fresh(r); err != nil {
					return nil, err
				}
				delete(s.trusted, id)
			} else if !u.admin() {
				return nil, errRefused
			}
			if *in.Owner != "" && s.users[*in.Owner] == nil {
				return nil, invalid("unknown user %s", *in.Owner)
			}
			owner = *in.Owner
		}
		grants := sh.Grants
		if in.Grants != nil {
			grants = map[string]level{}
			for g, name := range in.Grants {
				var l level
				switch name {
				case "none", "":
					continue
				case "read":
					l = levelRead
				case "use":
					l = levelUse
				default:
					return nil, invalid("invalid: level %q (want read or use)", name)
				}
				if kind != kindProject && l != levelUse {
					return nil, invalid("invalid: an %s is shared for use", kind)
				}
				if g != everyone && s.users[g] == nil {
					return nil, invalid("invalid: unknown user %q", g)
				}
				grants[g] = l
			}
		}
		delete(grants, owner)
		s.shares[kind+"/"+id] = &share{Owner: owner, Grants: grants}
		info, _ := s.shareInfo(u, kind, id)
		return info, nil
	})
}
