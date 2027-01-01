package core

import "context"

// The kinds of things a user owns and shares (Access).
const (
	KindProject = "project"
	KindAccount = "account"
	KindNode    = "node"
	// KindCluster is owned and shared by nobody yet, so only administrators
	// and maintainers may use one. The ID may be empty: any cluster.
	KindCluster = "cluster"
)

// Everyone stands for every user: as a grantee of a share, and as whom
// something concerns when it is nobody's in particular.
const Everyone = "*"

// Access says what the users of the installation may use. It is asked by
// the parts that act on a user's behalf without the user being there: the
// session manager when it picks a model account, the node scheduler when it
// places a session's job, the agent API when a session looks around.
//
// A user ID of "" stands for nobody in particular: the installation itself
// (the Discord bot, a session from before there were users). It is not
// restricted.
type Access interface {
	// MayUse reports whether the user may work with the thing: run sessions
	// on the account, run jobs on the node, work in the project.
	MayUse(ctx context.Context, userID, kind, id string) bool
	// SessionActor returns the user a session works for, "" for none.
	SessionActor(ctx context.Context, sessionID string) string
	// SessionWriters returns the users whose words the session is working on. It
	// may deploy, spend and use machines only where each of them may as well
	// (SessionMayUse).
	SessionWriters(ctx context.Context, sessionID string) []string
	// WroteTo records those users.
	WroteTo(ctx context.Context, sessionID string, userIDs []string) error
	// BindSession records the user a new session works for.
	BindSession(ctx context.Context, sessionID, userID string) error
	// Own makes the user the owner of something they just created.
	Own(ctx context.Context, kind, id, userID string) error
}

// SessionMayUse reports whether a session may use the thing now: the user it
// works for may, and so may everybody who wrote what it is working on. Otherwise
// somebody could write into the session of an administrator what they may not
// do themselves.
func SessionMayUse(ctx context.Context, a Access, sessionID, kind, id string) bool {
	if !a.MayUse(ctx, a.SessionActor(ctx, sessionID), kind, id) {
		return false
	}
	for _, user := range a.SessionWriters(ctx, sessionID) {
		if !a.MayUse(ctx, user, kind, id) {
			return false
		}
	}
	return true
}

type actorKey struct{}

// WithActor marks ctx as acting for a user. The web API sets it on every
// request of a logged-in user.
func WithActor(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, actorKey{}, userID)
}

// Actor returns the user ctx acts for, "" for none.
func Actor(ctx context.Context) string {
	id, _ := ctx.Value(actorKey{}).(string)
	return id
}

type accountFilterKey struct{}

// WithAccountFilter restricts Accounts.Pick under ctx to the accounts allow
// accepts.
func WithAccountFilter(ctx context.Context, allow func(accountID string) bool) context.Context {
	return context.WithValue(ctx, accountFilterKey{}, allow)
}

// NarrowAccounts restricts Accounts.Pick under ctx further: to the accounts
// that allow accepts as well.
func NarrowAccounts(ctx context.Context, allow func(accountID string) bool) context.Context {
	before := AccountFilter(ctx)
	if before == nil {
		return WithAccountFilter(ctx, allow)
	}
	return WithAccountFilter(ctx, func(id string) bool { return before(id) && allow(id) })
}

// AccountFilter returns the restriction of WithAccountFilter, nil for none.
func AccountFilter(ctx context.Context) func(accountID string) bool {
	f, _ := ctx.Value(accountFilterKey{}).(func(string) bool)
	return f
}
