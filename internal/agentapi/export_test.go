package agentapi

import "time"

// SetQueueTimings shortens the queue notices for tests.
func (s *Server) SetQueueTimings(after, refresh, repeat time.Duration) {
	s.queuedAfter, s.queueRefresh, s.queueRepeat = after, refresh, repeat
}

// SetDownPatience shortens the wait for machines that are down.
func (s *Server) SetDownPatience(d time.Duration) { s.downPatience = d }

// SetLimits lowers the per-session bounds for tests.
func (s *Server) SetLimits(streams, openQuestions, artifacts int) {
	s.maxStreams, s.maxOpenQuestions, s.maxArtifacts = streams, openQuestions, artifacts
}
