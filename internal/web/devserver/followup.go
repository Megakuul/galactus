package main

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/usageprobe"
)

// followUpsFor stands in for the session manager's follow-up: sessions at
// rest are due for a check, or done once that time is over. Nothing is sent.
// Locked.
func (s *server) followUpsFor(r *http.Request) core.FollowUpStatus {
	out := core.FollowUpStatus{Settings: s.followUp, Sessions: []core.FollowUp{}}
	u := s.userL(r)
	for _, ss := range s.sess {
		if (ss.State != core.SessionIdle && ss.State != core.SessionFailed) || s.projectLevel(u, ss.ProjectID) < levelRead {
			continue
		}
		f := core.FollowUp{SessionID: ss.ID, ProjectID: ss.ProjectID, State: core.FollowUpScheduled, Reason: "it checks that everything you asked for is done",
			At: ss.UpdatedAt.Add(time.Duration(s.followUp.WaitMinutes) * time.Minute)}
		by, why := "it", ""
		if p := s.projects[ss.ProjectID]; p != nil && !usageprobe.Unattended(ss.Agent) && p.StandIn != core.StandInOff {
			by, why = usageprobe.StandIns(*p)[0].Name(), ", because "+usageprobe.StandInWhy(ss.Agent)
			f.Reason = by + " checks whether everything you asked for is done" + why
		}
		switch {
		case ss.State == core.SessionFailed && s.accounts[ss.AccountID] != nil && s.accounts[ss.AccountID].NeedsLogin:
			f.State, f.Reason, f.At, f.NeedsUser = core.FollowUpOff, "its account needs a login", time.Time{}, true
		case !s.followUp.Enabled:
			f.State, f.Reason, f.At = core.FollowUpOff, "checking sessions is switched off", time.Time{}
			f.NeedsUser = ss.State == core.SessionFailed
		case f.At.Before(time.Now()):
			f.State, f.Reason, f.At = core.FollowUpDone, by+" checked that everything you asked for is done", time.Time{}
		}
		out.Sessions = append(out.Sessions, f)
	}
	slices.SortFunc(out.Sessions, func(a, b core.FollowUp) int { return strings.Compare(a.SessionID, b.SessionID) })
	return out
}

func (s *server) followUpRoutes(api func(string, func(*http.Request) (any, error))) {
	api("GET /sessions/follow-ups", func(r *http.Request) (any, error) { return s.followUpsFor(r), nil })
	api("PUT /sessions/follow-ups", func(r *http.Request) (any, error) {
		in := s.followUp
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if err := in.Validate(); err != nil {
			return nil, err
		}
		s.followUp = in
		return s.followUpsFor(r), nil
	})
}
