package core

// Priority orders what waits: the messages queued in a session and the ideas
// of the inbox. Among equals the order they came in stays.
type Priority string

const (
	PriorityHigh   Priority = "high"
	PriorityNormal Priority = "" // the zero value, so nothing old needs changing
	PriorityLow    Priority = "low"
)

// Valid reports whether p is one of the three priorities.
func (p Priority) Valid() bool {
	return p == PriorityHigh || p == PriorityNormal || p == PriorityLow
}

// Rank is higher for what goes first.
func (p Priority) Rank() int {
	switch p {
	case PriorityHigh:
		return 1
	case PriorityLow:
		return -1
	}
	return 0
}
