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
	// IdeaMinutes: the session's check says that everything is done and
	// nothing is undelivered, or it was started from an idea, delivered it,
	// and the user did not intervene. The other times are for sessions whose
	// end nobody has confirmed.
	IdeaMinutes int `json:"idea_minutes"`
	// IntervenedMinutes: started from an idea, and the user took part.
	IntervenedMinutes int `json:"intervened_minutes"`
	// OtherMinutes: every other session.
	OtherMinutes int `json:"other_minutes"`
	// FolderDays: how long after its end a session's own files (what was
	// attached, the CLI's files, the working tree) stay. Its caches go at
	// once. Counts also while Enabled is false.
	FolderDays int `json:"folder_days"`
}

// MaxFolderDays is the longest time the files of a closed session are kept.
const MaxFolderDays = 365

// MaxCleanupMinutes is the longest wait before a session is closed.
const MaxCleanupMinutes = 90 * 24 * 60

// DefaultCleanupSettings apply until the user changes them.
var DefaultCleanupSettings = CleanupSettings{Enabled: true, IdeaMinutes: 10, IntervenedMinutes: 24 * 60, OtherMinutes: 3 * 24 * 60, FolderDays: 7}

func (s CleanupSettings) Validate() error {
	for _, v := range []struct {
		name    string
		minutes int
	}{{"idea_minutes", s.IdeaMinutes}, {"intervened_minutes", s.IntervenedMinutes}, {"other_minutes", s.OtherMinutes}} {
		if v.minutes < 0 || v.minutes > MaxCleanupMinutes {
			return fmt.Errorf("%w: %s must be between 0 and %d (90 days)", ErrInvalid, v.name, MaxCleanupMinutes)
		}
	}
	if s.FolderDays < 0 || s.FolderDays > MaxFolderDays {
		return fmt.Errorf("%w: folder_days must be between 0 and %d", ErrInvalid, MaxFolderDays)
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
