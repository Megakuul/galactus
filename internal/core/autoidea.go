package core

import (
	"context"
	"fmt"
	"time"
)

// AutoIdeaSettings say when ideas start by themselves.
type AutoIdeaSettings struct {
	Enabled bool `json:"enabled"`
	// WaitMinutes is how long an idea rests after it was written down, so
	// that the user can still change their mind.
	WaitMinutes int `json:"wait_minutes"`
	// MaxParallel is how many sessions started this way work at once at most;
	// 0 leaves the number to what the allowance and the machines carry.
	MaxParallel int `json:"max_parallel"`
	// ReservePercent of an account's allowance stays free for the user. The
	// reserve shrinks evenly to nothing until the allowance resets, because
	// what is left then is lost anyway.
	ReservePercent int `json:"reserve_percent"`
}

// MaxAutoIdeas is the most sessions started for ideas that ever work at once.
const MaxAutoIdeas = 8

// DefaultAutoIdeaSettings apply until the user changes them.
var DefaultAutoIdeaSettings = AutoIdeaSettings{WaitMinutes: 60, MaxParallel: 0, ReservePercent: 30}

func (s AutoIdeaSettings) Validate() error {
	switch {
	case s.WaitMinutes < 0 || s.WaitMinutes > 30*24*60:
		return fmt.Errorf("%w: wait_minutes must be between 0 and 43200 (30 days)", ErrInvalid)
	case s.MaxParallel < 0 || s.MaxParallel > MaxAutoIdeas:
		return fmt.Errorf("%w: max_parallel must be between 1 and %d, or 0 for as many as fit", ErrInvalid, MaxAutoIdeas)
	case s.ReservePercent < 0 || s.ReservePercent > 90:
		return fmt.Errorf("%w: reserve_percent must be between 0 and 90", ErrInvalid)
	}
	return nil
}

type AutoIdeaState string

const (
	AutoIdeaHeld     AutoIdeaState = "held"     // Idea.Hold
	AutoIdeaUnsorted AutoIdeaState = "unsorted" // has no project
	AutoIdeaEditing  AutoIdeaState = "editing"  // somebody is changing it
	AutoIdeaAfter    AutoIdeaState = "after"    // Idea.After are not all done; Reason
	AutoIdeaResting  AutoIdeaState = "resting"  // WaitMinutes are not over; At
	AutoIdeaBlocked  AutoIdeaState = "blocked"  // cannot start; Reason, At for the next try
	AutoIdeaCapacity AutoIdeaState = "capacity" // no account has allowance to spare (At if known), or the disk is nearly full
	AutoIdeaQueued   AutoIdeaState = "queued"   // waits for the sessions before it; Reason unless MaxParallel is reached
	AutoIdeaNext     AutoIdeaState = "next"     // starts at the next look
)

// AutoIdea is where one idea without a session stands.
type AutoIdea struct {
	IdeaID    string        `json:"idea_id"`
	ProjectID string        `json:"project_id"`
	State     AutoIdeaState `json:"state"`
	// StandIn: the project's agent may not work unattended, so another one
	// will do it; it says which and why.
	StandIn string    `json:"stand_in,omitempty"`
	Reason  string    `json:"reason,omitempty"`
	At      time.Time `json:"at,omitzero"`
}

type AutoIdeaStatus struct {
	Settings AutoIdeaSettings `json:"settings"`
	// Working is how many automatically started sessions work right now.
	Working int `json:"working"`
	// Ideas are the ideas without a session, in the order they start: by
	// priority, then oldest first; empty while the
	// automatic start is off.
	Ideas []AutoIdea `json:"ideas"`
	// Rounds likewise are the rounds of "Go on your own" that are to begin,
	// without an IdeaID.
	Rounds []AutoIdea `json:"rounds"`
}

// AutoIdeas starts sessions for ideas in the background while accounts have
// allowance to spare. Owner: internal/autoidea.
type AutoIdeas interface {
	Status(ctx context.Context) (AutoIdeaStatus, error)
	// Configure stores the settings and applies them at once.
	Configure(ctx context.Context, s AutoIdeaSettings) error
}
