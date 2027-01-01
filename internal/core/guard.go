package core

import (
	"context"
	"errors"
	"time"
)

// ErrRefused: the guard did not let a message through to an agent.
var ErrRefused = errors.New("not delivered")

// ErrHeld: it waits for the owner of the project. Always with ErrRefused.
var ErrHeld = errors.New("held back")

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
	// GuardPurpose: no attack, but a prank or something that clearly goes
	// against what the project is for. Its owner decides, nobody is blocked.
	GuardPurpose = "purpose"
)

// What was decided about a report of the category GuardPurpose.
const (
	GuardAllowed = "allowed"
	GuardRefused = "refused"
)

// GuardReport tells the administrators what the guard stopped, or, of the
// category GuardPurpose, the owner of the project.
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
	// Held: the message can still be delivered by whoever decides. Text is all
	// of it then.
	Held bool `json:"held,omitempty"`
	// Decision is GuardAllowed or GuardRefused once the owner has decided.
	Decision string `json:"decision,omitempty"`
	// For is who decides about one of the category GuardPurpose: the owner of
	// the project. Worked out anew whenever it is shown.
	For string `json:"for,omitempty"`
	// Sum names the whole text, so that it passes once it was allowed.
	Sum string `json:"sum,omitempty"`
	// Then is what the text was for, other than a message to a session.
	Then *GuardThen `json:"then,omitempty"`
	// Blocked: the user was blocked for this.
	Blocked bool `json:"blocked"`
	// Closed is when an administrator dealt with it, zero while it is open.
	Closed   time.Time `json:"closed_at,omitzero"`
	ClosedBy string    `json:"closed_by,omitempty"`
}

// GuardThen is what is done with a text that was held once it is let through.
type GuardThen struct {
	// Question is the ID of the question it answers.
	Question string `json:"question,omitempty"`
	// Idea is added as it is; its files are kept under its ID.
	Idea *Idea `json:"idea,omitempty"`
	// Again: it cannot be done from here (files came with it, or it changes
	// something), so its author has to send it once more.
	Again bool `json:"again,omitempty"`
}

// TopicGuard carries every report, new or changed. It is for administrators
// only; of the category GuardPurpose for who decides and who wrote it.
const TopicGuard = "guard" // GuardReport

// Guard decides whose messages are checked before an agent sees them, and
// what follows when one is an attack.
type Guard interface {
	// Checks reports whether messages of the user are checked: everybody's
	// but the administrators' and the installation's own ("").
	Checks(ctx context.Context, userID string) bool
	// Holds reports whether what the user asks for in the project is held
	// back when it goes against what the project is for: everybody's but its
	// owner's, administrators included.
	Holds(ctx context.Context, userID, projectID string) bool
	// Allowed reports whether the owner let this very text of the user through.
	Allowed(ctx context.Context, userID, projectID, sum string) bool
	// Barred reports whether agents must not work for the user: blocked,
	// disabled or removed. Never an administrator who can log in.
	Barred(ctx context.Context, userID string) bool
	// Violation blocks the user of the report, stops what works for them and
	// files the report.
	Violation(ctx context.Context, r GuardReport) error
	// File files a report that blocks nobody.
	File(ctx context.Context, r GuardReport) error
}

type thenKey struct{}

// WithThen says what the text that ctx has checked is for.
func WithThen(ctx context.Context, t GuardThen) context.Context {
	return context.WithValue(ctx, thenKey{}, t)
}

// Then returns what WithThen said, nil if nothing.
func Then(ctx context.Context) *GuardThen {
	if t, ok := ctx.Value(thenKey{}).(GuardThen); ok {
		return &t
	}
	return nil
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
