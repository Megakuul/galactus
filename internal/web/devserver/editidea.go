package main

import (
	"net/http"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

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
