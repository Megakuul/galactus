package core

import (
	"context"
	"errors"
	"slices"
	"time"
)

// What somebody else than its owner asked for in a project reaches the default
// branch, a pull request or a deployment only after the owner approved exactly
// those commits (docs/DECISIONS.md, D209). The rule is in internal/approval;
// these are the types of the parts that ask it and show it.

// ErrApproval: the work was not let out, it needs the approval of the
// project's owner.
var ErrApproval = errors.New("not delivered")

// ErrApprovalRefused: the owner refused it. Always with ErrApproval.
var ErrApprovalRefused = errors.New("refused by the owner")

// What an Approval is about.
const (
	LeaveDelivery = "delivery" // the default branch, or a pull request
	LeaveDeploy   = "deploy"
	LeaveRollback = "rollback"
)

// What was decided about an Approval.
const (
	ApprovalApproved = "approved"
	ApprovalRefused  = "refused"
	// ApprovalReplaced: the work changed, was closed or needs none any more
	// before the owner decided.
	ApprovalReplaced = "replaced"
)

// How somebody had a part in what a session works on.
const (
	AskedStart    = "start"    // started it
	AskedMessage  = "message"  // wrote to it, its first message and ideas included
	AskedAnswer   = "answer"   // answered a question of it
	AskedTerminal = "terminal" // used its terminal
	AskedFile     = "file"     // put a file into it
	AskedShip     = "ship"     // pressed the button that delivers or deploys
)

// AskedHow completes a sentence that begins with the person's name.
func AskedHow(how string) string {
	switch how {
	case AskedStart:
		return "started the session"
	case AskedAnswer:
		return "answered a question"
	case AskedTerminal:
		return "used the terminal"
	case AskedFile:
		return "added a file"
	case AskedShip:
		return "had it delivered"
	}
	return "wrote to the session"
}

// Asked is one part somebody had in a session's work.
type Asked struct {
	// UserID is "" when nobody can tell who it was.
	UserID string    `json:"user_id"`
	Name   string    `json:"name,omitempty"`
	How    string    `json:"how"`
	Text   string    `json:"text,omitempty"` // their own words, where there are any
	At     time.Time `json:"at,omitzero"`
}

// Approval is one request to the owner of a project.
type Approval struct {
	ID         string    `json:"id"`
	At         time.Time `json:"at"`
	ProjectID  string    `json:"project_id"`
	SessionID  string    `json:"session_id"`
	CheckoutID string    `json:"checkout_id"`
	Title      string    `json:"title"` // of the session
	Action     string    `json:"action"`
	// Target is the cluster of a deployment, TargetID its ID.
	Target   string `json:"target,omitempty"`
	TargetID string `json:"target_id,omitempty"`
	// Commit is what is approved, with everything below it that Base, the
	// default branch at that time, did not have.
	Commit string `json:"commit"`
	Base   string `json:"base,omitempty"`
	// Asked is what others than the owner had to do with it.
	Asked   []Asked       `json:"asked"`
	Commits []LeftCommit  `json:"commits"`
	Files   []ChangedFile `json:"files"`
	// MoreCommits and MoreFiles were left out of the lists.
	MoreCommits int `json:"more_commits,omitempty"`
	MoreFiles   int `json:"more_files,omitempty"`
	// Images are pictures of the result that the session made; NoImages is its
	// reason for none although files of the look changed.
	Images   []Attachment `json:"images,omitempty"`
	NoImages string       `json:"no_images,omitempty"`
	// For is the owner, worked out anew whenever it is shown.
	For       string    `json:"for"`
	Decision  string    `json:"decision,omitempty"`
	DecidedAt time.Time `json:"decided_at,omitzero"`
	DecidedBy string    `json:"decided_by,omitempty"`
	// Used is when what was approved took place, where it is for one time.
	Used time.Time `json:"used,omitzero"`
}

// Open reports whether the owner has yet to decide.
func (a Approval) Open() bool { return a.Decision == "" }

type LeftCommit struct {
	Commit  string `json:"commit"`
	Subject string `json:"subject"`
	Author  string `json:"author"`
}

type ChangedFile struct {
	Path    string `json:"path"`
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
	Binary  bool   `json:"binary,omitempty"`
}

// TopicApproval carries every Approval, new or changed. It is for those who
// may see the project.
const TopicApproval = "approval" // Approval

// Leaving is work that is about to leave a session.
type Leaving struct {
	ProjectID string
	// SessionID is who delivers, "" for a person in the console; CheckoutID
	// the working tree (Session.Checkout), whose sessions all count.
	SessionID  string
	CheckoutID string
	Action     string
	Target     string
	TargetID   string
	Commit     string
	Base       string
	Work       LeavingWork
}

// LeavingWork answers what Git knows of a Leaving.
type LeavingWork interface {
	// Commits are those the base does not have, newest first.
	Commits(ctx context.Context) ([]LeftCommit, error)
	Files(ctx context.Context) ([]ChangedFile, error)
	// SameAs reports whether the work is the approved commit, or what Git makes
	// by itself of that commit and the default branch, with nothing added.
	SameAs(ctx context.Context, approved string) (bool, error)
	// With returns the branches of other sessions some of its commits are from.
	With(ctx context.Context) ([]string, error)
}

// Gate lets work out or not. Whoever writes a default branch, opens a pull
// request or deploys asks it last, and takes an error as no.
type Gate interface {
	// Leave returns nil when the work may go. Otherwise the owner is asked and
	// the error wraps ErrApproval.
	Leave(ctx context.Context, l Leaving) error
	// Look is Leave without asking the owner.
	Look(ctx context.Context, l Leaving) error
	// ByHand reports whether the user of ctx may change what the project
	// delivers themselves: its owner and whom they trust.
	ByHand(ctx context.Context, projectID string) error
}

type askersKey struct{}

// WithAsker says who is behind what ctx does where no user is logged in: the
// person of the Discord bot.
func WithAsker(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, askersKey{}, userID)
}

// Askers are all whose words ctx hands over: who is logged in, who wrote the
// text, or the person of the bot. "" among them is somebody nobody can name.
// Empty: no person at all.
func Askers(ctx context.Context) []string {
	var out []string
	add := func(id string) {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	for _, k := range []any{askersKey{}, actorKey{}} {
		if id, _ := ctx.Value(k).(string); id != "" {
			add(id)
		}
	}
	if id, ok := ctx.Value(authorKey{}).(string); ok {
		add(id)
	}
	return out
}

type picturesKey struct{}

// Pictures are what a session shows the owner of its work.
type Pictures struct {
	// ID is what Images are kept under (internal/attach, "questions").
	ID     string
	Images []Attachment
	// None is why there are none.
	None string
}

func WithPictures(ctx context.Context, p Pictures) context.Context {
	return context.WithValue(ctx, picturesKey{}, p)
}

func PicturesOf(ctx context.Context) Pictures {
	p, _ := ctx.Value(picturesKey{}).(Pictures)
	return p
}
