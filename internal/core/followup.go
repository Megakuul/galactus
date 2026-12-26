package core

import (
	"fmt"
	"time"
)

// FollowUpSettings say whether sessions that came to rest are checked for
// what the user asked for and did not get.
type FollowUpSettings struct {
	Enabled bool `json:"enabled"`
	// WaitMinutes is how long a session has to be at rest before it is
	// checked, so that the user can read and answer first.
	WaitMinutes int `json:"wait_minutes"`
}

// MaxFollowUpMinutes is the longest wait before a check.
const MaxFollowUpMinutes = 7 * 24 * 60

// DefaultFollowUpSettings apply until the user changes them.
var DefaultFollowUpSettings = FollowUpSettings{Enabled: true, WaitMinutes: 10}

func (s FollowUpSettings) Validate() error {
	if s.WaitMinutes < 0 || s.WaitMinutes > MaxFollowUpMinutes {
		return fmt.Errorf("%w: wait_minutes must be between 0 and %d (7 days)", ErrInvalid, MaxFollowUpMinutes)
	}
	return nil
}

type FollowUpState string

const (
	// FollowUpScheduled: something is done about the session at At; Reason
	// says what.
	FollowUpScheduled FollowUpState = "scheduled"
	// FollowUpDone: everything that was asked for is taken care of.
	FollowUpDone FollowUpState = "done"
	// FollowUpAsked: what is left waits for the user's answer to a question.
	FollowUpAsked FollowUpState = "asked"
	// FollowUpOff: nothing happens by itself; Reason.
	FollowUpOff FollowUpState = "off"
)

// FollowUp is where a session at rest stands.
type FollowUp struct {
	SessionID string        `json:"session_id"`
	ProjectID string        `json:"project_id"`
	State     FollowUpState `json:"state"`
	Reason    string        `json:"reason,omitempty"`
	At        time.Time     `json:"at,omitzero"`
	// NeedsUser: it failed, waits at a limit or has something left to do, and
	// Galactus cannot get it going again by itself; Reason says why. Only the user can.
	NeedsUser bool `json:"needs_user,omitempty"`
}

type FollowUpStatus struct {
	Settings FollowUpSettings `json:"settings"`
	// Sessions are the open sessions that are idle or failed, and those at a
	// limit that do not go on by themselves when it lifts.
	Sessions []FollowUp `json:"sessions"`
}
