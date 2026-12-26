package core

import "time"

type TroubleKind string

const (
	TroubleService TroubleKind = "service" // of a project, keeps failing
	TroubleBackup  TroubleKind = "backup"  // failed, or is overdue
	TroubleUpdate  TroubleKind = "update"  // of a server's system, or of Galactus
	TroubleDisk    TroubleKind = "disk"    // of the control plane
)

// Trouble is something that went wrong in the background, does not go away by
// itself and is worth a message (D165). A lost server is a LostServer and a
// lost login part of its account.
type Trouble struct {
	// ID stays the same while it lasts, e.g. "service/ID".
	ID   string      `json:"id"`
	Kind TroubleKind `json:"kind"`
	// Severe: it has become worse than when it was first told, and is told again.
	Severe bool `json:"severe,omitempty"`
	// Quiet: it was told within the last day and is back. It is shown, but no
	// message is sent.
	Quiet bool   `json:"quiet,omitempty"`
	Title string `json:"title"`
	Text  string `json:"text"`
	// URL is where in the console something can be done about it.
	URL   string    `json:"url"`
	Since time.Time `json:"since"`
}

// TopicTrouble carries all there is, when that changes and every minute while
// there is any.
const TopicTrouble = "trouble" // []Trouble
