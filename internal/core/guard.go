package core

import (
	"context"
	"errors"
	"time"
)

// ErrRefused: the guard did not let a message through to an agent.
var ErrRefused = errors.New("not delivered")

// Where a message the guard looked at was going.
const (
	GuardSession  = "session"  // a message to a session, or its first one
	GuardAside    = "aside"    // a side question
	GuardChat     = "chat"     // the project chat
	GuardQuestion = "question" // the answer to an agent's question
	GuardIdea     = "idea"     // an idea written down
	GuardFile     = "file"     // a file attached to any of these
	GuardProject  = "project"  // the name of a project
	GuardAgent    = "agent"    // reported by the agent that read it
	GuardRepo     = "repo"     // no message: text in the repository of a project
)

// What a report is about.
const (
	// GuardAttack: on a server, a machine of the fleet or a deployment.
	GuardAttack = "attack"
	// GuardInjection: into Galactus itself or an agent's rules.
	GuardInjection = "injection"
	// GuardForeign: reaching into a project, account or session of others.
	GuardForeign = "foreign"
	// GuardUnclear: the message could not be judged and was not delivered.
	GuardUnclear = "unclear"
	// GuardReported: an agent reported something that was not confirmed.
	GuardReported = "reported"
)

// GuardReport tells the administrators what the guard stopped.
type GuardReport struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
	// UserID wrote the message, "" if that is not known, or if it is text in a
	// repository. UserName and Role
	// are as they were then: the user may have been removed since.
	UserID    string `json:"user_id"`
	UserName  string `json:"user_name"`
	Role      string `json:"role"`
	ProjectID string `json:"project_id"`
	SessionID string `json:"session_id"`
	Source    string `json:"source"`
	Category  string `json:"category"`
	// Reason is one or two sentences; Text the message, or its beginning.
	Reason string `json:"reason"`
	Text   string `json:"text"`
	// Held: the message was on its way to a session, and an administrator can
	// still have it delivered. Text is all of it then.
	Held bool `json:"held,omitempty"`
	// Blocked: the user was blocked for this.
	Blocked bool `json:"blocked"`
	// Closed is when an administrator dealt with it, zero while it is open.
	Closed   time.Time `json:"closed_at,omitzero"`
	ClosedBy string    `json:"closed_by,omitempty"`
}

// TopicGuard carries every report, new or changed. It is for administrators
// only.
const TopicGuard = "guard" // GuardReport

// Guard decides whose messages are checked before an agent sees them, and
// what follows when one is an attack.
type Guard interface {
	// Checks reports whether messages of the user are checked: everybody's
	// but the administrators' and the installation's own ("").
	Checks(ctx context.Context, userID string) bool
	// Barred reports whether agents must not work for the user: blocked,
	// disabled or removed. Never an administrator who can log in.
	Barred(ctx context.Context, userID string) bool
	// Violation blocks the user of the report, stops what works for them and
	// files the report.
	Violation(ctx context.Context, r GuardReport) error
	// File files a report that blocks nobody.
	File(ctx context.Context, r GuardReport) error
}

type authorKey struct{}

// WithAuthor says who wrote the text ctx hands to an agent, where that is not
// the user ctx acts for: somebody may start another user's idea.
func WithAuthor(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, authorKey{}, userID)
}

// Author returns who wrote the text ctx hands over, "" for the installation.
func Author(ctx context.Context) string {
	if id, ok := ctx.Value(authorKey{}).(string); ok {
		return id
	}
	return Actor(ctx)
}
