package core

// AtLimit says, per provider, whether a session goes on with another account
// by itself at a usage limit that lasts longer than five hours. A provider
// that is not here never moves by itself: the terms of OpenAI and Google count
// it as getting around a limit (docs/spikes/subscription-usage.md), so there
// the user moves a session with a button (D156).
type AtLimit struct {
	Claude bool `json:"claude"`
}

// DefaultAtLimit is what holds until somebody changes it (D141).
var DefaultAtLimit = AtLimit{Claude: true}

// Moves reports whether sessions of the agent move by themselves.
func (l AtLimit) Moves(k AgentKind) bool { return k == AgentClaude && l.Claude }

// FreeAccount is the account a session that waits at a limit could go on with.
type FreeAccount struct {
	ID       string    `json:"id"`
	Label    string    `json:"label"`
	Provider AgentKind `json:"provider"`
	// Left is the percentage Galactus may still use of the limit that runs
	// out first, -1 unless the usage of all its limits is known.
	Left float64 `json:"left"`
	// ByItself says that the session is about to move by itself (AtLimit), so
	// nobody has to do anything.
	ByItself bool `json:"by_itself"`
}
