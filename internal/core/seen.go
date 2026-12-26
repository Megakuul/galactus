package core

// TopicSeen is published when a user has seen something on one of their
// devices; only they get it.
const TopicSeen = "seen" // Seen

// Seen are marks a user made: what they saw, and the time up to which.
type Seen struct {
	UserID string            `json:"-"`
	Marks  map[string]string `json:"marks"`
}
