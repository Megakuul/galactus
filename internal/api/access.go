package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// This file is where the API decides who may do what. Every route names its
// rule when it is registered (routes.go), so a route cannot be added without
// one; rules that depend on the request body are checked in the handler,
// and lists are cut down to what the user may see.
//
// Something the user may not even see answers 404, the same as something
// that does not exist: the API does not confirm IDs to those it hides them
// from. Something they may see but not change answers 403.

type userKey struct{}

// currentUser is the logged-in user of an API request.
func currentUser(r *http.Request) access.User {
	u, _ := r.Context().Value(userKey{}).(access.User)
	return u
}

var (
	errHidden  = fmt.Errorf("%w", core.ErrNotFound)
	errRefused = fmt.Errorf("%w: your role or what is shared with you does not allow this", core.ErrForbidden)
)

// rule decides whether the user may call a route.
type rule func(s *Server, r *http.Request, u access.User) error

// ruleOpen: every logged-in user. The handler shows each their own.
func ruleOpen(*Server, *http.Request, access.User) error { return nil }

func ruleAdmin(_ *Server, _ *http.Request, u access.User) error {
	if !u.Admin() {
		return errRefused
	}
	return nil
}

func ruleCan(p access.Permission) rule {
	return func(_ *Server, _ *http.Request, u access.User) error {
		if !u.Can(p) {
			return errRefused
		}
		return nil
	}
}

func atLeast(have, want access.Level) error {
	switch {
	case have >= want:
		return nil
	case have == access.None:
		return errHidden
	}
	return errRefused
}

// ruleOn guards a route about the project, account or node named by {id}.
func ruleOn(k access.Kind, want access.Level) rule {
	return func(s *Server, r *http.Request, u access.User) error {
		return atLeast(s.access.Level(r.Context(), u, k, r.PathValue("id")), want)
	}
}

// ruleAll guards a route with several rules, asked in order.
func ruleAll(rules ...rule) rule {
	return func(s *Server, r *http.Request, u access.User) error {
		for _, may := range rules {
			if err := may(s, r, u); err != nil {
				return err
			}
		}
		return nil
	}
}

// projectLevel is the user's access to a project. Things without a project
// (unsorted ideas) are the administrators' and maintainers'.
func (s *Server) projectLevel(ctx context.Context, u access.User, projectID string) access.Level {
	if projectID == "" {
		if u.Everything() {
			return access.Manage
		}
		return access.None
	}
	return s.access.Level(ctx, u, access.Project, projectID)
}

// sessionProject returns the project of a session. A session never changes
// its project, so the answer is remembered: the event stream asks for every
// event.
func (s *Server) sessionProject(ctx context.Context, sessionID string) (string, error) {
	if v, ok := s.sessionProjects.Load(sessionID); ok {
		return v.(string), nil
	}
	sess, err := s.deps.Sessions.Get(ctx, sessionID)
	if err != nil {
		return "", err
	}
	s.sessionProjects.Store(sessionID, sess.ProjectID)
	return sess.ProjectID, nil
}

func (s *Server) sessionLevel(ctx context.Context, u access.User, sessionID string) access.Level {
	if u.Everything() {
		return access.Manage
	}
	p, err := s.sessionProject(ctx, sessionID)
	if err != nil {
		return access.None
	}
	return s.projectLevel(ctx, u, p)
}

// ruleSession guards a route about the session {id}: a session belongs to
// its project, and whoever may work in the project may steer its sessions.
func ruleSession(want access.Level) rule {
	return func(s *Server, r *http.Request, u access.User) error {
		if err := atLeast(s.sessionLevel(r.Context(), u, r.PathValue("id")), want); err != nil {
			return err
		}
		if want >= access.Use {
			if err := s.sandboxed(u); err != nil {
				return err
			}
			// Before the handler: it may put the session back to work.
			return s.access.AdoptSession(r.Context(), r.PathValue("id"), u.ID)
		}
		return nil
	}
}

// sandboxed refuses to let anyone but an administrator drive an agent when
// sessions run without the sandbox. An agent does what it is told with the
// rights of the galactusd user: without the sandbox that includes every
// other project's working tree and every model account's login, so telling
// an agent what to do would be the same as being an administrator.
func (s *Server) sandboxed(u access.User) error {
	if s.cfg.Sandbox.Disabled && !u.Admin() {
		return fmt.Errorf("%w: the session sandbox is switched off on this installation, so only administrators can drive agents", core.ErrForbidden)
	}
	return nil
}

func ruleJob(want access.Level) rule {
	return func(s *Server, r *http.Request, u access.User) error {
		if u.Everything() {
			return nil
		}
		j, err := s.deps.Nodes.GetJob(r.Context(), r.PathValue("id"))
		if err != nil {
			return errHidden
		}
		return atLeast(s.projectLevel(r.Context(), u, j.ProjectID), want)
	}
}

func ruleQuestion(want access.Level) rule {
	return func(s *Server, r *http.Request, u access.User) error {
		if want >= access.Use {
			// An answer goes to the agent like a message.
			if err := s.sandboxed(u); err != nil {
				return err
			}
		}
		if u.Everything() {
			return nil
		}
		q, err := s.deps.Inbox.Get(r.Context(), r.PathValue("id"))
		if err != nil {
			return errHidden
		}
		return atLeast(s.projectLevel(r.Context(), u, q.ProjectID), want)
	}
}

func ruleIdea(want access.Level) rule {
	return func(s *Server, r *http.Request, u access.User) error {
		if u.Everything() {
			return nil
		}
		i, err := s.deps.Inbox.GetIdea(r.Context(), r.PathValue("id"))
		if err != nil {
			return errHidden
		}
		return atLeast(s.projectLevel(r.Context(), u, i.ProjectID), want)
	}
}

func rulePreview(want access.Level) rule {
	return func(s *Server, r *http.Request, u access.User) error {
		if u.Everything() || s.deps.Previews == nil {
			if !u.Everything() {
				return errRefused
			}
			return nil
		}
		p, err := s.deps.Previews.Get(r.Context(), r.PathValue("id"))
		if err != nil {
			return errHidden
		}
		return atLeast(s.previewLevel(r.Context(), u, p), want)
	}
}

// previewLevel: a preview shows what runs for a project; one without a
// project (a node's localhost, opened by hand) belongs to the node.
func (s *Server) previewLevel(ctx context.Context, u access.User, p core.Preview) access.Level {
	switch {
	case ownScreen(p):
		// Whatever it is filed under: the screen is the machine's.
	case p.ProjectID != "":
		return s.projectLevel(ctx, u, p.ProjectID)
	case p.SessionID != "":
		return s.sessionLevel(ctx, u, p.SessionID)
	}
	if s.access.Level(ctx, u, access.Node, p.NodeID) == access.Manage {
		return access.Manage
	}
	return access.None
}

// ownScreen tells the live view of a machine's real screen, which only who
// manages the machine may see, from the display made for a job.
func ownScreen(p core.Preview) bool { return p.JobID == "" && p.Port == proto.ScreenPort }

// allow checks something the request body names. It has answered when it
// returns false.
func (s *Server) allow(w http.ResponseWriter, r *http.Request, k access.Kind, id string, want access.Level) bool {
	u := currentUser(r)
	var have access.Level
	if k == access.Project {
		have = s.projectLevel(r.Context(), u, id)
	} else {
		have = s.access.Level(r.Context(), u, k, id)
	}
	if err := atLeast(have, want); err != nil {
		if have == access.None {
			// Not the bare "not found" of a path: say which reference.
			err = fmt.Errorf("%s %q: %w", k, id, core.ErrNotFound)
		}
		s.writeErr(w, r, err)
		return false
	}
	return true
}

// keep returns the elements ok accepts, never nil.
func keep[T any](v []T, ok func(T) bool) []T {
	out := make([]T, 0, len(v))
	for _, e := range v {
		if ok(e) {
			out = append(out, e)
		}
	}
	return out
}

// sees returns a filter for lists of things that belong to a project.
func (s *Server) sees(r *http.Request) func(projectID string) bool {
	u := currentUser(r)
	if u.Everything() {
		return func(string) bool { return true }
	}
	memo := map[string]bool{}
	return func(projectID string) bool {
		ok, known := memo[projectID]
		if !known {
			ok = s.projectLevel(r.Context(), u, projectID) >= access.Read
			memo[projectID] = ok
		}
		return ok
	}
}

// uses returns a filter for accounts or nodes: the ones the user may use.
func (s *Server) uses(r *http.Request, k access.Kind) func(id string) bool {
	u := currentUser(r)
	if u.Everything() {
		return func(string) bool { return true }
	}
	return func(id string) bool { return s.access.Level(r.Context(), u, k, id) >= access.Use }
}

// visible decides whether a message of the event stream is for the user.
// What it does not recognise is for administrators and maintainers only, the
// reports of the guard for administrators.
func (s *Server) visible(ctx context.Context, u access.User, topic string, payload any) bool {
	if topic == core.TopicGuard {
		g, ok := deref(payload).(core.GuardReport)
		return ok && s.guard.MaySee(ctx, u, g)
	}
	if a, ok := deref(payload).(core.Approval); ok {
		return s.projectLevel(ctx, u, a.ProjectID) >= access.Read
	}
	if v, ok := payload.(core.Seen); ok || topic == core.TopicSeen {
		return v.UserID == u.ID
	}
	if u.Everything() {
		return true
	}
	project := func(id string) bool { return s.projectLevel(ctx, u, id) >= access.Read }
	switch v := payload.(type) {
	case core.Event:
		return s.sessionLevel(ctx, u, v.SessionID) >= access.Read
	case *core.Event:
		return v != nil && s.sessionLevel(ctx, u, v.SessionID) >= access.Read
	case core.Session:
		s.sessionProjects.Store(v.ID, v.ProjectID)
		return project(v.ProjectID)
	case core.Question:
		return project(v.ProjectID)
	case core.Idea:
		return project(v.ProjectID)
	case core.Job:
		return project(v.ProjectID)
	case core.PullRequestOpened:
		return project(v.ProjectID)
	case core.Delivered:
		return project(v.ProjectID)
	case core.Project:
		return project(v.ID)
	case core.Preview:
		return s.previewLevel(ctx, u, v) >= access.Read
	case core.Node:
		return s.access.Level(ctx, u, access.Node, v.ID) >= access.Use
	case core.Account:
		return s.access.Level(ctx, u, access.Account, v.ID) >= access.Use
	case core.DiskStatus:
		return true // everybody's sessions stop when it is full
	case string:
		// "removed" messages carry a bare ID of something that is gone,
		// which says nothing to a user who never saw it.
		return strings.HasSuffix(topic, ".removed")
	}
	return false
}

// ------------------------------------------------------------------ users

type userInfo struct {
	ID       string      `json:"id"`
	Name     string      `json:"name"`
	Role     access.Role `json:"role"`
	Disabled bool        `json:"disabled"`
	Created  any         `json:"created_at"`
	// Passkeys is how many ways in the user has. Only administrators see it.
	Passkeys *int `json:"passkeys,omitempty"`
	// Blocked: the guard shut the user out. Block says why, to
	// administrators only.
	Blocked bool          `json:"blocked"`
	Block   *access.Block `json:"block,omitempty"`
}

func describeUser(u access.User, forAdmin bool) userInfo {
	info := userInfo{ID: u.ID, Name: u.Name, Role: u.Role, Disabled: u.Disabled, Created: u.Created, Blocked: u.Blocked()}
	if forAdmin && info.Blocked {
		info.Block = u.Block
	}
	return info
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.access.Users(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	me := currentUser(r)
	counts := map[string]int{}
	if me.Admin() {
		keys, err := s.auth.passkeys(r.Context())
		if err != nil {
			s.writeErr(w, r, err)
			return
		}
		for _, k := range keys {
			counts[k.User]++
		}
	}
	out := make([]userInfo, 0, len(users))
	for _, u := range users {
		info := describeUser(u, me.Admin())
		if me.Admin() {
			n := counts[u.ID]
			info.Passkeys = &n
		}
		out = append(out, info)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) {
	if !s.requireFresh(w, r) {
		return
	}
	var in access.UserChange
	if !readJSON(w, r, &in, false) {
		return
	}
	id := r.PathValue("id")
	if id == currentUser(r).ID && (in.Role != nil || in.Disabled != nil) {
		// Another administrator has to do it, so that nobody locks
		// themselves out with one click.
		httpError(w, http.StatusConflict, "you cannot change your own role or disable yourself")
		return
	}
	// Half of it must not be left when the browser goes away.
	r = r.WithContext(context.WithoutCancel(r.Context()))
	s.roles.Lock()
	before, err := s.access.User(r.Context(), id)
	var u access.User
	if err == nil {
		u, err = s.access.UpdateUser(r.Context(), id, in)
	}
	s.roles.Unlock()
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	// What is open was let in under the old role. One who may do more now
	// stays: nothing they have is too much.
	if u.Disabled || u.Role.Below(before.Role) {
		if err := s.auth.endUserSessions(r.Context(), u.ID, ""); err != nil {
			s.writeErr(w, r, err)
			return
		}
		if u.Disabled && in.Disabled != nil {
			s.guard.Stop(r.Context(), u.ID)
		}
	}
	s.log.Info("api: user changed", "user", u.ID, "role", u.Role, "disabled", u.Disabled, "by", currentUser(r).ID)
	writeJSON(w, http.StatusOK, describeUser(u, true))
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) {
	if !s.requireFresh(w, r) {
		return
	}
	id, me := r.PathValue("id"), currentUser(r)
	if id == me.ID {
		httpError(w, http.StatusConflict, "you cannot remove yourself")
		return
	}
	if err := s.access.MayRemove(r.Context(), id); err != nil {
		s.writeErr(w, r, err)
		return
	}
	// Half a removal must not be left when the browser goes away.
	r = r.WithContext(context.WithoutCancel(r.Context()))
	// Nothing of theirs may still run when what they own becomes somebody
	// else's. Disabled first, so that nothing starts again meanwhile.
	off := true
	if _, err := s.access.UpdateUser(r.Context(), id, access.UserChange{Disabled: &off}); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.guard.Stop(r.Context(), id)
	if err := s.access.RemoveUser(r.Context(), id, me.ID); err != nil {
		s.writeErr(w, r, err)
		return
	}
	// The user is gone, so nothing below can let them back in; it is cleanup.
	if err := s.auth.endUserSessions(r.Context(), id, ""); err != nil {
		s.log.Error("api: ending the sessions of a removed user", "user", id, "err", err)
	}
	if err := s.auth.deleteUserPasskeys(r.Context(), id); err != nil {
		s.log.Error("api: deleting the passkeys of a removed user", "user", id, "err", err)
	}
	if in := s.deps.Integrations; in != nil && in.Users != nil {
		if err := in.Users.ForgetUser(id); err != nil {
			s.log.Error("api: deleting the commit identity of a removed user", "user", id, "err", err)
		}
		in.identityChanged()
	}
	if err := s.forgetSeen(r.Context(), id); err != nil {
		s.log.Error("api: deleting what a removed user has seen", "user", id, "err", err)
	}
	s.log.Info("api: user removed", "user", id, "by", me.ID)
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) listInvites(w http.ResponseWriter, r *http.Request) {
	v, err := s.access.Invites(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) createInvite(w http.ResponseWriter, r *http.Request) {
	if !s.requireFresh(w, r) {
		return
	}
	var in struct {
		Name string      `json:"name"`
		Role access.Role `json:"role"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.Role == "" {
		in.Role = access.RoleMember
	}
	inv, token, err := s.access.Invite(r.Context(), currentUser(r).ID, in.Name, in.Role)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.log.Info("api: user invited", "role", inv.Role, "by", inv.By)
	s.writeInvite(w, inv, token)
}

// invitePasskey makes a link for a user who lost their passkey.
func (s *Server) invitePasskey(w http.ResponseWriter, r *http.Request) {
	if !s.requireFresh(w, r) {
		return
	}
	inv, token, err := s.access.InvitePasskey(r.Context(), currentUser(r).ID, r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.log.Info("api: link for a new passkey made", "user", inv.User, "by", inv.By)
	s.writeInvite(w, inv, token)
}

func (s *Server) writeInvite(w http.ResponseWriter, inv access.Invite, token string) {
	writeJSON(w, http.StatusOK, map[string]any{
		"invite": inv,
		// Shown once. In the fragment, so it reaches neither the server's
		// request log nor a proxy's.
		"token": token,
		"url":   strings.TrimRight(s.origin, "/") + "/#/invite/" + token,
	})
}

func (s *Server) deleteInvite(w http.ResponseWriter, r *http.Request) {
	if err := s.access.RevokeInvite(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// ----------------------------------------------------------------- shares

type shareInfo struct {
	// Owner is the owning user's ID, "" for the administrators.
	Owner string `json:"owner"`
	// Level is what the asking user may do: read, use or manage.
	Level access.Level `json:"level"`
	// Grants is whom it is shared with; only who manages it is told.
	Grants map[string]access.Level `json:"grants,omitempty"`
}

func (s *Server) shareInfo(ctx context.Context, u access.User, k access.Kind, id string) (shareInfo, bool) {
	lvl := s.access.Level(ctx, u, k, id)
	if lvl == access.None {
		return shareInfo{}, false
	}
	sh, err := s.access.Share(ctx, k, id)
	if err != nil {
		return shareInfo{}, false
	}
	out := shareInfo{Owner: sh.Owner, Level: lvl}
	if lvl == access.Manage {
		out.Grants = sh.Grants
	}
	return out, true
}

// listShares tells the user what they reach and how: one entry per project,
// account and node they may at least see.
func (s *Server) listShares(w http.ResponseWriter, r *http.Request) {
	ctx, u := r.Context(), currentUser(r)
	out := map[access.Kind]map[string]shareInfo{access.Project: {}, access.Account: {}, access.Node: {}}
	add := func(k access.Kind, id string) {
		if info, ok := s.shareInfo(ctx, u, k, id); ok {
			out[k][id] = info
		}
	}
	projects, err := s.deps.Projects.List(ctx)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	for _, p := range projects {
		add(access.Project, p.ID)
	}
	accounts, err := s.deps.Accounts.List(ctx)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	for _, a := range accounts {
		add(access.Account, a.ID)
	}
	nodes, err := s.deps.Nodes.List(ctx)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	for _, n := range nodes {
		add(access.Node, n.ID)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) putShare(w http.ResponseWriter, r *http.Request) {
	k, id := access.Kind(r.PathValue("kind")), r.PathValue("id")
	if !k.Valid() {
		httpError(w, http.StatusNotFound, "not found")
		return
	}
	u := currentUser(r)
	if err := atLeast(s.access.Level(r.Context(), u, k, id), access.Manage); err != nil {
		s.writeErr(w, r, err)
		return
	}
	var in struct {
		Grants map[string]access.Level `json:"grants"`
		// Owner hands the thing to another user: an account or a node
		// administrators, a project only its owner.
		Owner *string `json:"owner"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	// Whom something is shared with is its owner's and the administrators'
	// to say, and who owns it the administrators' alone. A project is given away
	// by its owner and nobody else: who owns it decides what it delivers.
	if k == access.Project && in.Owner != nil {
		if err := s.ownerOnly(r, id, "hand it over"); err != nil {
			s.writeErr(w, r, err)
			return
		}
		if *in.Owner == "" {
			httpError(w, http.StatusBadRequest, "a project needs an owner")
			return
		}
		if !s.requireFresh(w, r) {
			return
		}
	}
	if !u.Admin() {
		sh, err := s.access.Share(r.Context(), k, id)
		if err != nil {
			s.writeErr(w, r, err)
			return
		}
		if in.Owner != nil && k != access.Project || sh.Owner != u.ID {
			s.writeErr(w, r, errRefused)
			return
		}
	}
	// The thing must exist: a share for an ID nobody has would come alive
	// if something later got that ID.
	if err := s.exists(r.Context(), k, id); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if in.Owner != nil {
		if *in.Owner != "" {
			if _, err := s.access.User(r.Context(), *in.Owner); err != nil {
				httpError(w, http.StatusBadRequest, "unknown user "+*in.Owner)
				return
			}
		}
	}
	if in.Owner != nil || in.Grants != nil {
		if err := s.access.SetShare(r.Context(), k, id, in.Owner, in.Grants); err != nil {
			s.writeErr(w, r, err)
			return
		}
	}
	s.log.Info("api: sharing changed", "kind", k, "id", id, "by", u.ID)
	info, _ := s.shareInfo(r.Context(), u, k, id)
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) exists(ctx context.Context, k access.Kind, id string) error {
	var err error
	switch k {
	case access.Project:
		_, err = s.deps.Projects.Get(ctx, id)
	case access.Account:
		_, err = s.deps.Accounts.Get(ctx, id)
	case access.Node:
		// Nodes are also found by name; a share is kept under the ID.
		var n core.Node
		if n, err = s.deps.Nodes.Get(ctx, id); err == nil && n.ID != id {
			err = errHidden
		}
	}
	return err
}

// own records the user as the owner of what they just created. A thing
// without an owner is the administrators' alone, so a failure here hides it
// from its creator rather than exposing it.
func (s *Server) own(r *http.Request, k access.Kind, id string) {
	if sh, err := s.access.Share(r.Context(), k, id); k == access.Project && err == nil && sh.Owner != "" {
		return // created by an earlier request
	}
	if err := s.access.SetOwner(r.Context(), k, id, currentUser(r).ID); err != nil {
		s.log.Error("api: recording the owner failed; only administrators can reach it", "kind", k, "id", id, "err", err)
	}
}

// bind records the logged-in user as the one a new session works for. The
// session manager does the same when it knows about users; this covers one
// that does not.
func (s *Server) bind(r *http.Request, sessionID string) {
	if s.access.SessionActor(r.Context(), sessionID) != "" {
		return
	}
	if err := s.access.SetSessionUser(r.Context(), sessionID, currentUser(r).ID); err != nil {
		s.log.Error("api: recording the session's user failed", "session", sessionID, "err", err)
	}
}
