package main

import (
	"archive/tar"
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// The file of a project, like the one of internal/app/moveproject.go but
// without code.

type movedProject struct {
	Format     int             `json:"format"`
	Galactus   string          `json:"galactus"`
	ExportedAt time.Time       `json:"exported_at"`
	Project    core.Project    `json:"project"`
	Branches   []string        `json:"branches"`
	Ideas      []movedIdea     `json:"ideas"`
	Questions  []core.Question `json:"questions"`
}

type movedIdea struct {
	core.Idea
	Started string `json:"started,omitempty"`
	Done    bool   `json:"done,omitempty"`
}

func (s *server) moveProjectRoutes(api apiFunc, raw func(string, http.HandlerFunc)) {
	gather := func(id string) (movedProject, core.ProjectExport) {
		p := s.projects[id]
		m := movedProject{Format: 1, Galactus: "demo", ExportedAt: time.Now().UTC(), Project: *p, Branches: []string{"main", "demo"}}
		look := core.ProjectExport{Unsaved: []core.UnsavedSession{}, Secrets: []string{}, Clusters: []string{}}
		for _, i := range sorted(s.ideas, func(a, b *core.Idea) bool { return a.CreatedAt.After(b.CreatedAt) }) {
			if i.ProjectID == id {
				m.Ideas = append(m.Ideas, movedIdea{Idea: *i, Started: i.SessionID, Done: i.Done != ""})
			}
		}
		for _, q := range sorted(s.questions, func(a, b *core.Question) bool { return a.AskedAt.After(b.AskedAt) }) {
			if q.ProjectID == id && !q.Answered {
				m.Questions = append(m.Questions, *q)
			}
		}
		for _, x := range sorted(s.sess, func(a, b *core.Session) bool { return a.CreatedAt.After(b.CreatedAt) }) {
			if x.ProjectID != id {
				continue
			}
			if look.Sessions++; x.State == core.SessionRunning && len(look.Unsaved) < 2 {
				look.Unsaved = append(look.Unsaved, core.UnsavedSession{SessionID: x.ID, Title: x.Title, Files: 3})
			}
		}
		for _, d := range s.deployments {
			if c := s.clusters[d.ClusterID]; d.ProjectID == id && c != nil && !slices.Contains(look.Clusters, c.Name) {
				look.Clusters = append(look.Clusters, c.Name)
			}
		}
		slices.Sort(look.Clusters)
		look.Ideas, look.Questions = len(m.Ideas), len(m.Questions)
		return m, look
	}
	api("GET /projects/{id}/export/look", func(r *http.Request) (any, error) {
		if s.projects[r.PathValue("id")] == nil {
			return nil, notFound("project")
		}
		_, look := gather(r.PathValue("id"))
		return look, nil
	})
	raw("GET /projects/{id}/export", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		if s.projects[r.PathValue("id")] == nil {
			s.mu.Unlock()
			writeErr(w, notFound("project"))
			return
		}
		m, _ := gather(r.PathValue("id"))
		s.mu.Unlock()
		b, err := json.Marshal(m)
		if err != nil {
			writeErr(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": m.Project.Slug + "-" + m.ExportedAt.Format("2006-01-02") + ".galactus.tar"}))
		t := tar.NewWriter(w)
		_ = t.WriteHeader(&tar.Header{Name: "project.json", Mode: 0o600, Size: int64(len(b))})
		_, _ = t.Write(b)
		_ = t.Close()
	})
	api("POST /projects/import", func(r *http.Request) (any, error) {
		t := tar.NewReader(r.Body)
		h, err := t.Next()
		if err != nil || h.Name != "project.json" {
			return nil, invalid("this is no usable export of a project: it does not begin with project.json")
		}
		b, err := io.ReadAll(t)
		if err != nil {
			return nil, err
		}
		var m movedProject
		if err := json.NewDecoder(bytes.NewReader(b)).Decode(&m); err != nil {
			return nil, invalid("this is no usable export of a project: project.json cannot be read")
		}
		q := r.URL.Query()
		p := m.Project
		p.Name = cmp.Or(strings.TrimSpace(q.Get("name")), p.Name)
		id := slug(p.Name)
		switch {
		case id == "":
			return nil, invalid("the project needs a name with at least one letter or digit")
		case s.projects[id] != nil:
			return nil, conflict("a project named %q already exists", s.projects[id].Name)
		}
		out := core.ProjectImported{Ideas: len(m.Ideas), Questions: len(m.Questions), Notes: []string{}}
		if p.Accounts = nil; p.Isolated {
			p.Accounts = strings.Split(q.Get("accounts"), ",")
		}
		if err := s.checkIsolation(&p); err != nil {
			return nil, err
		}
		if p.GitHubRepo != "" && q.Get("link") == "" {
			out.Notes = append(out.Notes, "It is not linked to a GitHub repository. It was "+p.GitHubRepo+"; its settings can link it.")
			p.GitHubRepo = ""
		}
		p.ID, p.Slug, p.CreatedAt, p.Archived = id, id, time.Now().UTC(), false
		s.projects[id] = &p
		s.own(r, kindProject, id)
		s.memory[id] = core.Memory{}
		held := false
		for _, x := range m.Ideas {
			i := x.Idea
			i.ID, i.ProjectID, i.Files, i.Done, i.SessionID = core.NewID(), id, nil, "", ""
			if x.Started != "" || x.Done {
				i.SessionID = "imported-" + x.Started
			}
			if x.Done {
				i.Done = core.IdeaDoneUser
			}
			if i.SessionID == "" && !i.Hold && q.Get("start") == "" {
				i.Hold, held = true, true
			}
			s.ideas[i.ID] = &i
			s.publish(core.TopicIdea, &i)
		}
		if held {
			out.Notes = append(out.Notes, "Its ideas are kept for later, so that nothing starts by itself. Let each one start under Ideas.")
		}
		for _, x := range m.Questions {
			x.ID, x.ProjectID, x.SessionID, x.Images = core.NewID(), id, "", nil
			s.questions[x.ID] = &x
			s.publish(core.TopicQuestion, &x)
		}
		s.publish(core.TopicProject, &p)
		out.Project = p
		return out, nil
	})
}
