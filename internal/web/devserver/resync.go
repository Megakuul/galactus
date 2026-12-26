package main

import (
	"net/http"

	"github.com/megakuul/galactus/internal/core"
)

const (
	resyncTitle = "Resync requirements"
	memoryTitle = "Write the project memory"
)

// resyncRoutes stands in for the session that checks all requirements of a
// project: one at a time, with the usual scripted reply.
func (s *server) resyncRoutes(api func(string, func(*http.Request) (any, error))) {
	api("POST /projects/{id}/resync", func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		for _, x := range s.sess {
			if x.ProjectID == id && x.Title == resyncTitle && x.State != core.SessionIdle && x.State != core.SessionClosed {
				return obj{"session": x, "started": false}, nil
			}
		}
		x, err := s.startSession(s.userL(r), core.StartSession{ProjectID: id, Title: resyncTitle,
			Prompt: "Compare everything that was ever asked for in this project with what is really there, and finish what is missing."})
		if err != nil {
			return nil, err
		}
		return obj{"session": x, "started": true}, nil
	})
	api("POST /projects/{id}/memory", func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		for _, x := range s.sess {
			if x.ProjectID == id && x.Title == memoryTitle && x.State != core.SessionIdle && x.State != core.SessionClosed {
				return obj{"session": x, "started": false}, nil
			}
		}
		if len(s.memory[id].Missing()) == 0 {
			return nil, conflict("the project has all its project memory files")
		}
		x, err := s.startSession(s.userL(r), core.StartSession{ProjectID: id, Title: memoryTitle,
			Prompt: "Write the project memory files this repository lacks, from its code and the documents it has."})
		if err != nil {
			return nil, err
		}
		return obj{"session": x, "started": true}, nil
	})
}
