package core

import (
	"fmt"
	"time"
)

// CleanupSettings say when sessions that are done are closed by themselves,
// which frees the disk space they hold. The times count from the last thing
// that happened in a session.
type CleanupSettings struct {
	Enabled bool `json:"enabled"`
	// IdeaMinutes: the session was started from an idea, delivered it, and
	// the user did not intervene.
	IdeaMinutes int `json:"idea_minutes"`
	// IntervenedMinutes: started from an idea, and the user took part.
	IntervenedMinutes int `json:"intervened_minutes"`
	// OtherMinutes: every other session.
	OtherMinutes int `json:"other_minutes"`
}

// MaxCleanupMinutes is the longest wait before a session is closed.
const MaxCleanupMinutes = 90 * 24 * 60

// DefaultCleanupSettings apply until the user changes them.
var DefaultCleanupSettings = CleanupSettings{Enabled: true, IdeaMinutes: 10, IntervenedMinutes: 24 * 60, OtherMinutes: 3 * 24 * 60}

func (s CleanupSettings) Validate() error {
	for _, v := range []struct {
		name    string
		minutes int
	}{{"idea_minutes", s.IdeaMinutes}, {"intervened_minutes", s.IntervenedMinutes}, {"other_minutes", s.OtherMinutes}} {
		if v.minutes < 0 || v.minutes > MaxCleanupMinutes {
			return fmt.Errorf("%w: %s must be between 0 and %d (90 days)", ErrInvalid, v.name, MaxCleanupMinutes)
		}
	}
	return nil
}

type CleanupState string

const (
	// CleanupScheduled: closes at At, if its work is delivered by then.
	CleanupScheduled CleanupState = "scheduled"
	// CleanupKept: at rest, but something keeps it open; Reason.
	CleanupKept CleanupState = "kept"
)

// CleanupSession is where an open session at rest stands.
type CleanupSession struct {
	SessionID string       `json:"session_id"`
	ProjectID string       `json:"project_id"`
	State     CleanupState `json:"state"`
	Reason    string       `json:"reason,omitempty"`
	At        time.Time    `json:"at,omitzero"`
}

type CleanupStatus struct {
	Settings CleanupSettings `json:"settings"`
	// Sessions are the idle sessions; empty while the cleanup is off.
	Sessions []CleanupSession `json:"sessions"`
}
