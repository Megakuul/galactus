package main

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/usageprobe"
)

// The demo's stand-in for internal/autoidea: the same settings and states,
// but usage is not looked at, and an idea that may start does so after a few
// seconds instead of at the next minute.

const autoIdeaDelay = 8 * time.Second

func (s *server) autoIdeaStatus() core.AutoIdeaStatus {
	out := core.AutoIdeaStatus{Settings: s.autoIdeas, Ideas: []core.AutoIdea{}}
	for _, i := range s.ideas {
		if x := s.sess[i.SessionID]; i.Auto && x != nil && (x.State == core.SessionRunning || x.State == core.SessionWaiting) {
			out.Working++
		}
	}
	if !s.autoIdeas.Enabled {
		return out
	}
	slots := cmp.Or(s.autoIdeas.MaxParallel, 2) - out.Working // 0: as many as fit, which here is two
	for _, i := range sorted(s.ideas, func(a, b *core.Idea) bool { return a.CreatedAt.Before(b.CreatedAt) }) {
		if i.SessionID != "" {
			continue
		}
		a := core.AutoIdea{IdeaID: i.ID, ProjectID: i.ProjectID}
		rested := i.CreatedAt.Add(time.Duration(s.autoIdeas.WaitMinutes) * time.Minute)
		p := s.projects[i.ProjectID]
		switch {
		case i.Hold:
			a.State = core.AutoIdeaHeld
		case i.ProjectID == "":
			a.State, a.Reason = core.AutoIdeaUnsorted, "it needs a project first"
		case p == nil || p.Archived:
			a.State, a.Reason = core.AutoIdeaBlocked, "its project is archived"
		case s.ideaEdits[i.ID]:
			a.State = core.AutoIdeaEditing
		case len(s.aheadL(i)) > 0:
			a.State, a.Reason = core.AutoIdeaAfter, core.AheadReason(i.ProjectID, s.aheadL(i))
		case !usageprobe.Unattended(p.DefaultAgent) && p.StandIn == core.StandInOff:
			a.State, a.Reason = core.AutoIdeaBlocked, usageprobe.StandInWhy(p.DefaultAgent)+"; choose who does it instead under “Work that starts by itself” in the project's settings"
		case rested.After(time.Now()):
			a.State, a.At = core.AutoIdeaResting, rested
		case slots <= 0:
			a.State = core.AutoIdeaQueued
		default:
			slots--
			a.State = core.AutoIdeaNext
		}
		if p != nil && !usageprobe.Unattended(p.DefaultAgent) && (a.State == core.AutoIdeaResting || a.State == core.AutoIdeaQueued || a.State == core.AutoIdeaNext) {
			a.StandIn = fmt.Sprintf("with %s, because %s", usageprobe.Names(usageprobe.StandIns(*p)), usageprobe.StandInWhy(p.DefaultAgent))
		}
		out.Ideas = append(out.Ideas, a)
	}
	return out
}

// startNextIdea starts what is next, and looks again while it is switched on.
func (s *server) startNextIdea(generation int) {
	if generation != s.autoIdeasGen || !s.autoIdeas.Enabled {
		return
	}
	st := s.autoIdeaStatus()
	if k := slices.IndexFunc(st.Ideas, func(a core.AutoIdea) bool { return a.State == core.AutoIdeaNext }); k >= 0 {
		i := s.ideas[st.Ideas[k].IdeaID]
		for _, u := range s.users {
			if !u.admin() {
				continue
			}
			agent := core.AgentKind("")
			if p := s.projects[i.ProjectID]; !usageprobe.Unattended(p.DefaultAgent) {
				agent = usageprobe.StandIns(*p)[0]
			}
			if ss, err := s.startSession(u, core.StartSession{ProjectID: i.ProjectID, Agent: agent, Title: firstLine(i.Text), Prompt: i.Text}); err == nil {
				i.SessionID, i.Auto = ss.ID, true
				s.publish(core.TopicIdea, i)
			}
			break
		}
	}
	s.after(autoIdeaDelay, func() { s.startNextIdea(generation) })
}

func (s *server) autoIdeaRoutes(api func(string, func(*http.Request) (any, error))) {
	api("GET /ideas/auto", func(r *http.Request) (any, error) {
		return s.autoIdeasFor(r), nil
	})
	api("PUT /ideas/auto", func(r *http.Request) (any, error) {
		in := s.autoIdeas
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if err := in.Validate(); err != nil {
			return nil, err
		}
		s.autoIdeas = in
		s.autoIdeasGen++
		gen := s.autoIdeasGen
		s.after(autoIdeaDelay, func() { s.startNextIdea(gen) })
		return s.autoIdeasFor(r), nil
	})
	api("POST /ideas/{id}/hold", func(r *http.Request) (any, error) {
		var in struct {
			Hold *bool `json:"hold"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		i := s.ideas[r.PathValue("id")]
		switch {
		case i == nil:
			return nil, notFound("idea")
		case in.Hold == nil:
			return nil, invalid("hold is required")
		case i.SessionID != "":
			return nil, conflict("the idea was already started")
		}
		i.Hold = *in.Hold
		s.publish(core.TopicIdea, i)
		return i, nil
	})
}

func (s *server) autoIdeasFor(r *http.Request) core.AutoIdeaStatus {
	u := s.userL(r)
	st := s.autoIdeaStatus()
	st.Ideas = slices.DeleteFunc(st.Ideas, func(a core.AutoIdea) bool { return s.projectLevel(u, a.ProjectID) < levelRead })
	return st
}
