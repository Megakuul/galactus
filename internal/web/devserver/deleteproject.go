package main

import (
	"maps"
	"slices"

	"github.com/megakuul/galactus/internal/core"
)

// deleteProject forgets a project and what belongs to it: locked.
func (s *server) deleteProject(p *core.Project) {
	for id, x := range s.sess {
		if x.ProjectID != p.ID {
			continue
		}
		s.stopRunner(id)
		delete(s.sess, id)
		delete(s.events, id)
		delete(s.queue, id)
	}
	maps.DeleteFunc(s.questions, func(_ string, q *core.Question) bool { return q.ProjectID == p.ID })
	maps.DeleteFunc(s.ideas, func(_ string, i *core.Idea) bool { return i.ProjectID == p.ID })
	maps.DeleteFunc(s.jobs, func(_ string, j *core.Job) bool { return j.ProjectID == p.ID })
	maps.DeleteFunc(s.previews, func(_ string, v *core.Preview) bool { return v.ProjectID == p.ID })
	for _, c := range s.clusters {
		c.Secrets = slices.DeleteFunc(slices.Clone(c.Secrets), func(x core.ProjectSecret) bool { return x.ProjectID == p.ID })
	}
	maps.DeleteFunc(s.deployments, func(_ string, d *core.Deployment) bool { return d.ProjectID == p.ID })
	s.prs = slices.DeleteFunc(s.prs, func(x core.PullRequestOpened) bool { return x.ProjectID == p.ID })
	delete(s.memory, p.ID)
	delete(s.projects, p.ID)
	s.publish(core.TopicProjectRemoved, p.ID)
}
