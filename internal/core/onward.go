package core

import (
	"context"
	"time"
)

// "Go on your own" (decision D197): Galactus develops a project further by
// itself, in rounds. A round is a session that understands the project, uses
// it, finds what holds it back and writes ideas of its own, or says that
// nothing more is needed. The ideas start like those of the user, after them.

// IdeaSourceOwn is Idea.Source of an idea Galactus had itself. Its text was
// never the user's: once a user edits it, it is an idea of theirs.
const IdeaSourceOwn = "galactus"

// Own reports whether Galactus had the idea itself.
func (i Idea) Own() bool { return i.Source == IdeaSourceOwn }

// OwnWork is what a session does that Galactus thought of itself, "" for all
// others.
type OwnWork string

const (
	OwnRound OwnWork = "round" // looks at the project and decides how it goes on
	OwnIdea  OwnWork = "idea"  // builds an idea of Galactus
	OwnUndo  OwnWork = "undo"  // takes one back, because the user said so
)

// MaxOwnIdeas is how many ideas of Galactus wait, are built or wait for the
// user in one project at once.
const MaxOwnIdeas = 3

type OnwardState string

const (
	OnwardOff      OnwardState = "off"
	OnwardLooking  OnwardState = "looking"  // a round is at work
	OnwardBuilding OnwardState = "building" // its ideas wait or are being built
	OnwardAnswers  OnwardState = "answers"  // as many ideas as allowed wait for the user
	OnwardDue      OnwardState = "due"      // the next round starts once there is capacity
	OnwardLater    OnwardState = "later"    // the next round starts at At
	OnwardFinished OnwardState = "finished" // nothing more is needed
	OnwardStuck    OnwardState = "stuck"    // several rounds came to no result
)

type OwnIdeaState string

const (
	OwnPlanned     OwnIdeaState = "planned"
	OwnHeld        OwnIdeaState = "held" // kept for later by the user
	OwnWorking     OwnIdeaState = "working"
	OwnAsking      OwnIdeaState = "asking" // waits for an answer of the user
	OwnPullRequest OwnIdeaState = "pull-request"
	OwnDone        OwnIdeaState = "done"
	OwnStopped     OwnIdeaState = "stopped" // ended without a delivery
	OwnMoved       OwnIdeaState = "moved"   // the user moved it to another project
	OwnRefused     OwnIdeaState = "refused"
	// Undoing: a session takes it back, or its pull request waits for the user.
	// UndoFailed: that session ended without a delivery, so it is still there.
	OwnUndoing    OwnIdeaState = "undoing"
	OwnUndoFailed OwnIdeaState = "undo-failed"
	OwnUndone     OwnIdeaState = "undone"
)

// OwnIdeaView is one idea Galactus had, and what became of it.
type OwnIdeaView struct {
	ID        string       `json:"id"`
	Round     int          `json:"round"`
	Title     string       `json:"title"`
	Text      string       `json:"text"`
	Reason    string       `json:"reason"`
	At        time.Time    `json:"at"`
	State     OwnIdeaState `json:"state"`
	SessionID string       `json:"session_id,omitempty"`
	// Why the user refused it or had it undone, if they said so, and when.
	Why       string    `json:"why,omitempty"`
	RefusedAt time.Time `json:"refused_at,omitzero"`
	// Said is why nothing was delivered, mostly in the words of the session.
	Said string `json:"said,omitempty"`
	// UndoSession takes it back.
	UndoSession string `json:"undo_session,omitempty"`
}

type RoundView struct {
	N         int       `json:"n"`
	SessionID string    `json:"session_id"`
	Began     time.Time `json:"began"`
	Ended     time.Time `json:"ended,omitzero"`
	// Found is what it saw and what it takes for the main bottleneck.
	Found string `json:"found,omitempty"`
	// Finished is why nothing more is needed, if that was its result.
	Finished string `json:"finished,omitempty"`
	Failed   bool   `json:"failed,omitempty"` // ended without a result
}

// OnwardDirection is how Galactus understands a project: what the user wants,
// what it should become, what is out of scope.
type OnwardDirection struct {
	Text   string    `json:"text"`
	At     time.Time `json:"at,omitzero"`
	ByUser bool      `json:"by_user"` // the user wrote or corrected it last
}

// Onward is where "Go on your own" stands in a project.
type Onward struct {
	Enabled bool `json:"enabled"`
	// UserID switched it on; its sessions work with their rights.
	UserID    string          `json:"user_id"`
	State     OnwardState     `json:"state"`
	At        time.Time       `json:"at,omitzero"`
	Reason    string          `json:"reason,omitempty"`
	Direction OnwardDirection `json:"direction"`
	Ideas     []OwnIdeaView   `json:"ideas"`  // newest first
	Rounds    []RoundView     `json:"rounds"` // newest first
}

// OwnDue is a round that is to begin.
type OwnDue struct {
	ProjectID string
	UserID    string
}

// OwnIdeaInput and RoundResult are what a round hands in.
type OwnIdeaInput struct {
	Text     string   `json:"text"`
	Reason   string   `json:"reason"`
	Priority Priority `json:"priority,omitempty"`
	After    []string `json:"after,omitempty"`
}

type RoundResult struct {
	Direction string `json:"direction,omitempty"`
	Found     string `json:"found,omitempty"`
	Finished  string `json:"finished,omitempty"`
}

// OwnRounds takes what the session of a round hands in. Owner:
// internal/onward.
type OwnRounds interface {
	AddOwnIdea(ctx context.Context, sessionID string, in OwnIdeaInput) (Idea, error)
	EndRound(ctx context.Context, sessionID string, in RoundResult) error
}
