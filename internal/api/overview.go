package api

import (
	"context"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

const (
	overviewSessions    = 50
	overviewPRs         = 10
	overviewDeployments = 10
	overviewTimeout     = 10 * time.Second
)

// overviewNode is a node as the home screen needs it: who is there and how
// busy. The capability report stays on GET /nodes.
type overviewNode struct {
	ID       string       `json:"id"`
	Name     string       `json:"name"`
	Online   bool         `json:"online"`
	LastSeen time.Time    `json:"last_seen"`
	Limits   proto.Limits `json:"limits"`
	Load     proto.Load   `json:"load"`
}

type overviewDeploys struct {
	Running []core.Deployment `json:"running"`
	Recent  []core.Deployment `json:"recent"`
}

type overviewBody struct {
	Questions       []core.Question          `json:"questions"`
	Sessions        []core.Session           `json:"sessions"`
	SessionsRunning int                      `json:"sessions_running"`
	PullRequests    []core.PullRequestOpened `json:"pull_requests"`
	Deployments     overviewDeploys          `json:"deployments"`
	Nodes           []overviewNode           `json:"nodes"`
	NodesOffline    int                      `json:"nodes_offline"`
	Accounts        []core.Account           `json:"accounts"`
	// FollowUps says which of the sessions that stopped need the user.
	FollowUps *core.FollowUpStatus `json:"follow_ups,omitempty"`
	// Errors names the parts that could not be loaded (and are empty above),
	// so that one failing subsystem does not blank the whole screen.
	Errors map[string]string `json:"errors,omitempty"`
}

func deploymentRunning(st core.DeploymentState) bool {
	switch st {
	case core.DeployPending, core.DeployBackingUp, core.DeployBuilding, core.DeployActivating:
		return true
	}
	return false
}

// needsAttention: the session is waiting for the user, in one way or another.
func needsAttention(st core.SessionState) bool {
	switch st {
	case core.SessionIdle, core.SessionWaiting, core.SessionLimited, core.SessionFailed:
		return true
	}
	return false
}

// overview is everything the phone's home screen shows, in one request.
func (s *Server) overview(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), overviewTimeout)
	defer cancel()
	// Every part shows the user their own share of the installation.
	me := currentUser(r)
	var seesMu sync.Mutex
	seesProject := s.sees(r)
	sees := func(projectID string) bool {
		seesMu.Lock()
		defer seesMu.Unlock()
		return seesProject(projectID)
	}
	usesNode, usesAccount := s.uses(r, access.Node), s.uses(r, access.Account)

	out := overviewBody{
		Questions:    []core.Question{},
		Sessions:     []core.Session{},
		PullRequests: []core.PullRequestOpened{},
		Deployments:  overviewDeploys{Running: []core.Deployment{}, Recent: []core.Deployment{}},
		Nodes:        []overviewNode{},
		Accounts:     []core.Account{},
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	part := func(name string, load func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := load(); err != nil {
				mu.Lock()
				if out.Errors == nil {
					out.Errors = map[string]string{}
				}
				out.Errors[name] = err.Error()
				mu.Unlock()
			}
		}()
	}

	part("questions", func() error {
		v, err := s.deps.Inbox.Open(ctx, "")
		if err != nil {
			return err
		}
		v = keep(v, func(q core.Question) bool { return sees(q.ProjectID) })
		sort.SliceStable(v, func(i, j int) bool { return v[i].AskedAt.After(v[j].AskedAt) })
		mu.Lock()
		out.Questions = list(v)
		mu.Unlock()
		return nil
	})
	part("sessions", func() error {
		all, err := s.deps.Sessions.List(ctx, "")
		if err != nil {
			return err
		}
		attention := []core.Session{}
		running := 0
		for _, sess := range all {
			if !sees(sess.ProjectID) {
				continue
			}
			if sess.State == core.SessionRunning {
				running++
			}
			if needsAttention(sess.State) {
				attention = append(attention, sess)
			}
		}
		sort.SliceStable(attention, func(i, j int) bool { return attention[i].UpdatedAt.After(attention[j].UpdatedAt) })
		if len(attention) > overviewSessions {
			attention = attention[:overviewSessions]
		}
		mu.Lock()
		out.Sessions, out.SessionsRunning = attention, running
		mu.Unlock()
		return nil
	})
	if f, ok := s.deps.Sessions.(follower); ok {
		part("follow_ups", func() error {
			st, err := f.FollowUpStatus(ctx)
			if err != nil {
				return err
			}
			st.Sessions = keep(st.Sessions, func(x core.FollowUp) bool { return sees(x.ProjectID) })
			mu.Lock()
			out.FollowUps = &st
			mu.Unlock()
			return nil
		})
	}
	part("pull_requests", func() error {
		n := overviewPRs
		if !me.Everything() {
			// The newest ones of everybody, cut down to the user's.
			n = maxListLimit
		}
		v, err := s.deps.Projects.PullRequests(ctx, "", n)
		if err != nil {
			return err
		}
		v = keep(v, func(p core.PullRequestOpened) bool { return sees(p.ProjectID) })
		if len(v) > overviewPRs {
			v = v[:overviewPRs]
		}
		mu.Lock()
		out.PullRequests = list(v)
		mu.Unlock()
		return nil
	})
	if s.deps.Deployments != nil && me.Can(access.ManageInstance) {
		part("deployments", func() error {
			v, err := s.deps.Deployments.List(ctx, "", "", 5*overviewDeployments)
			if err != nil {
				return err
			}
			d := overviewDeploys{Running: []core.Deployment{}, Recent: []core.Deployment{}}
			for _, dep := range v {
				switch {
				case deploymentRunning(dep.State):
					d.Running = append(d.Running, dep)
				case len(d.Recent) < overviewDeployments:
					d.Recent = append(d.Recent, dep)
				}
			}
			mu.Lock()
			out.Deployments = d
			mu.Unlock()
			return nil
		})
	}
	part("nodes", func() error {
		v, err := s.deps.Nodes.List(ctx)
		if err != nil {
			return err
		}
		nodes := []overviewNode{}
		offline := 0
		for _, n := range v {
			if !usesNode(n.ID) {
				continue
			}
			if !n.Online {
				offline++
				continue
			}
			nodes = append(nodes, overviewNode{ID: n.ID, Name: n.Name, Online: true, LastSeen: n.LastSeen, Limits: n.Limits, Load: n.Load})
		}
		sort.SliceStable(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
		mu.Lock()
		out.Nodes, out.NodesOffline = nodes, offline
		mu.Unlock()
		return nil
	})
	part("accounts", func() error {
		v, err := s.deps.Accounts.List(ctx)
		if err != nil {
			return err
		}
		mu.Lock()
		out.Accounts = keep(v, func(a core.Account) bool { return usesAccount(a.ID) })
		mu.Unlock()
		return nil
	})
	wg.Wait()
	writeJSON(w, http.StatusOK, out)
}
