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
	// MaxParallel is how many sessions started this way work at once.
	MaxParallel int `json:"max_parallel"`
	// ReservePercent of an account's allowance stays free for the user. The
	// reserve shrinks evenly to nothing until the allowance resets, because
	// what is left then is lost anyway.
	ReservePercent int `json:"reserve_percent"`
}

// DefaultAutoIdeaSettings apply until the user changes them.
var DefaultAutoIdeaSettings = AutoIdeaSettings{WaitMinutes: 60, MaxParallel: 1, ReservePercent: 30}

func (s AutoIdeaSettings) Validate() error {
	switch {
	case s.WaitMinutes < 0 || s.WaitMinutes > 30*24*60:
		return fmt.Errorf("%w: wait_minutes must be between 0 and 43200 (30 days)", ErrInvalid)
	case s.MaxParallel < 1 || s.MaxParallel > 8:
		return fmt.Errorf("%w: max_parallel must be between 1 and 8", ErrInvalid)
	case s.ReservePercent < 0 || s.ReservePercent > 90:
		return fmt.Errorf("%w: reserve_percent must be between 0 and 90", ErrInvalid)
	}
	return nil
}

type AutoIdeaState string

const (
	AutoIdeaHeld     AutoIdeaState = "held"     // Idea.Hold
	AutoIdeaUnsorted AutoIdeaState = "unsorted" // has no project
	AutoIdeaResting  AutoIdeaState = "resting"  // WaitMinutes are not over; At
	AutoIdeaBlocked  AutoIdeaState = "blocked"  // cannot start; Reason, At for the next try
	AutoIdeaCapacity AutoIdeaState = "capacity" // no account has allowance to spare; At if known
	AutoIdeaQueued   AutoIdeaState = "queued"   // MaxParallel is reached
	AutoIdeaNext     AutoIdeaState = "next"     // starts at the next look
)

// AutoIdea is where one idea without a session stands.
type AutoIdea struct {
	IdeaID    string        `json:"idea_id"`
	ProjectID string        `json:"project_id"`
	State     AutoIdeaState `json:"state"`
	Reason    string        `json:"reason,omitempty"`
	At        time.Time     `json:"at,omitzero"`
}

type AutoIdeaStatus struct {
	Settings AutoIdeaSettings `json:"settings"`
	// Working is how many automatically started sessions work right now.
	Working int `json:"working"`
	// Ideas are the ideas without a session, in the order they start: by
	// priority, then oldest first; empty while the
	// automatic start is off.
	Ideas []AutoIdea `json:"ideas"`
}

// AutoIdeas starts sessions for ideas in the background while accounts have
// allowance to spare. Owner: internal/autoidea.
type AutoIdeas interface {
	Status(ctx context.Context) (AutoIdeaStatus, error)
	// Configure stores the settings and applies them at once.
	Configure(ctx context.Context, s AutoIdeaSettings) error
}
