package main

import (
	"net/http"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// seenRoutes: what each user has seen, as internal/api/seen.go keeps it.
func (s *server) seenRoutes(api apiFunc) {
	api("GET /me/seen", func(r *http.Request) (any, error) {
		marks := s.seen[s.userL(r).ID]
		if marks == nil {
			marks = map[string]string{}
		}
		return core.Seen{Marks: marks}, nil
	})
	api("PUT /me/seen", func(r *http.Request) (any, error) {
		var in core.Seen
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		me := s.userL(r).ID
		if s.seen[me] == nil {
			s.seen[me] = map[string]string{}
		}
		news := map[string]string{}
		for k, v := range in.Marks {
			at, err := time.Parse(time.RFC3339Nano, v)
			before, _ := time.Parse(time.RFC3339Nano, s.seen[me][k])
			if err == nil && at.After(before) {
				s.seen[me][k], news[k] = v, v
			}
		}
		if len(news) > 0 {
			s.publish(core.TopicSeen, core.Seen{UserID: me, Marks: news})
		}
		return obj{}, nil
	})
}
