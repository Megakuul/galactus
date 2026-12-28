package main

import (
	"net/http"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// aheadL and checkAfterL are the demo's stand-ins for internal/inbox/after.go.
func (s *server) aheadL(i *core.Idea) (out []core.IdeaAhead) {
	if i.SessionID != "" {
		return nil
	}
	for _, id := range i.After {
		first := s.ideas[id]
		if first == nil || first.Done != "" {
			continue
		}
		stage, x := core.IdeaNotStarted, s.sess[first.SessionID]
		shipped := slices.ContainsFunc(s.deliveries, func(d core.Delivered) bool { return d.SessionID == first.SessionID })
		switch {
		case first.SessionID == "":
		case shipped && (x == nil || x.State == core.SessionIdle || x.State == core.SessionClosed):
			continue
		case x != nil && x.State != core.SessionClosed:
			stage = core.IdeaWorking
		default:
			stage = core.IdeaStopped
		}
		out = append(out, core.IdeaAhead{Idea: *first, Stage: stage})
	}
	return out
}

func (s *server) checkAfterL(i *core.Idea, after []string) error {
	seen := map[string]bool{}
	for line := slices.Clone(after); len(line) > 0; line = line[1:] {
		first := s.ideas[line[0]]
		switch {
		case line[0] == i.ID:
			return invalid("the ideas would wait for each other, so neither would ever start")
		case first == nil:
			return invalid("the idea it is to wait for does not exist")
		case slices.Contains(after, first.ID) && first.ProjectID != i.ProjectID:
			return invalid("an idea can only wait for others of its project")
		case !seen[first.ID]:
			seen[first.ID] = true
			line = append(line, first.After...)
		}
	}
	return nil
}

func (s *server) ideaEditRoutes(api func(string, func(*http.Request) (any, error))) {
	waiting := func(r *http.Request) (*core.Idea, error) {
		i := s.ideas[r.PathValue("id")]
		switch {
		case i == nil:
			return nil, notFound("idea")
		case i.SessionID != "":
			return nil, conflict("the idea was already started")
		}
		return i, nil
	}
	api("PUT /ideas/{id}", func(r *http.Request) (any, error) {
		var in struct {
			Text  string    `json:"text"`
			Files *[]string `json:"files"`
			After *[]string `json:"after"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		i, err := waiting(r)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Text) == "" {
			return nil, invalid("the idea is empty")
		}
		if in.After != nil {
			if err := s.checkAfterL(i, *in.After); err != nil {
				return nil, err
			}
			i.After = *in.After
		}
		if in.Files != nil {
			prefix := "idea:" + i.ID + "/"
			var files []core.Attachment
			var fresh []string
			for _, ref := range *in.Files {
				if k := slices.IndexFunc(i.Files, func(f core.Attachment) bool { return ref == prefix+f.Name }); k >= 0 {
					files = append(files, i.Files[k])
				} else {
					fresh = append(fresh, ref)
				}
			}
			added, err := s.takeFilesL(prefix, fresh)
			if err != nil {
				return nil, err
			}
			for _, f := range i.Files {
				if !slices.Contains(files, f) {
					delete(s.files, prefix+f.Name)
				}
			}
			i.Files = append(files, added...)
		}
		i.Text = strings.TrimSpace(in.Text)
		i.UserID = s.userL(r).ID
		s.publish(core.TopicIdea, i)
		return i, nil
	})
	api("DELETE /ideas/{id}", func(r *http.Request) (any, error) {
		i, err := waiting(r)
		if err != nil {
			return nil, err
		}
		for _, f := range i.Files {
			delete(s.files, "idea:"+i.ID+"/"+f.Name)
		}
		delete(s.ideas, i.ID)
		delete(s.ideaEdits, i.ID)
		s.publish(core.TopicIdeaRemoved, i.ID)
		for _, o := range s.ideas {
			if slices.Contains(o.After, i.ID) {
				o.After = slices.DeleteFunc(slices.Clone(o.After), func(id string) bool { return id == i.ID })
				s.publish(core.TopicIdea, o)
			}
		}
		return empty{}, nil
	})
	api("POST /ideas/{id}/editing", func(r *http.Request) (any, error) {
		var in struct {
			Editing *bool `json:"editing"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.Editing == nil {
			return nil, invalid("editing is required")
		}
		if !*in.Editing {
			delete(s.ideaEdits, r.PathValue("id"))
			return empty{}, nil
		}
		i, err := waiting(r)
		if err != nil {
			return nil, err
		}
		s.ideaEdits[i.ID] = true
		return empty{}, nil
	})
}
