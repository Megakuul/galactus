package main

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// cleanupFor stands in for the session manager's cleanup: idle sessions are
// scheduled or, once that time is over, kept for undelivered work. Nothing
// is closed. Locked.
func (s *server) cleanupFor(r *http.Request) core.CleanupStatus {
	out := core.CleanupStatus{Settings: s.cleanup, Sessions: []core.CleanupSession{}}
	if !s.cleanup.Enabled {
		return out
	}
	u := s.userL(r)
	for _, ss := range s.sess {
		if ss.State != core.SessionIdle || s.projectLevel(u, ss.ProjectID) < levelRead {
			continue
		}
		c := core.CleanupSession{SessionID: ss.ID, ProjectID: ss.ProjectID, State: core.CleanupScheduled,
			At: ss.UpdatedAt.Add(time.Duration(s.cleanup.OtherMinutes) * time.Minute)}
		if c.At.Before(time.Now()) {
			c.State, c.Reason, c.At = core.CleanupKept, "2 commits on "+ss.Branch+" that main does not have and no pull request shows", time.Time{}
		}
		out.Sessions = append(out.Sessions, c)
	}
	slices.SortFunc(out.Sessions, func(a, b core.CleanupSession) int { return strings.Compare(a.SessionID, b.SessionID) })
	return out
}

func (s *server) cleanupRoutes(api func(string, func(*http.Request) (any, error))) {
	api("GET /sessions/cleanup", func(r *http.Request) (any, error) { return s.cleanupFor(r), nil })
	api("PUT /sessions/cleanup", func(r *http.Request) (any, error) {
		in := s.cleanup
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if err := in.Validate(); err != nil {
			return nil, err
		}
		s.cleanup = in
		return s.cleanupFor(r), nil
	})
}
