// Package deploysetup deploys projects on the user's behalf, including those that
// do not say yet what they run: an agent session then writes the declaration
// and deploys. The user only chooses where.
package deploysetup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/megakuul/galactus/internal/core"
)

// Sessions is what this package needs of core.Sessions.
type Sessions interface {
	Start(ctx context.Context, in core.StartSession) (core.Session, error)
	List(ctx context.Context, projectID string) ([]core.Session, error)
	Send(ctx context.Context, sessionID, text string) error
}

// Result is one of its fields.
type Result struct {
	Deployment *core.Deployment
	// Session prepares the project and deploys it. Started: it is new.
	Session *core.Session
	Started bool
}

type Setup struct {
	Deployments core.Deployments
	Sessions    Sessions

	mu sync.Mutex // one session per project and cluster, not one per click
}

// Deploy starts the deployment, or a session that makes the project
// deployable and then deploys it. A deployment of a session's branch leaves
// that to the session itself. A commit the user named is deployed as it is
// or refused.
func (s *Setup) Deploy(ctx context.Context, req core.DeployRequest) (Result, error) {
	d, err := s.Deployments.Deploy(ctx, req)
	if err == nil {
		return Result{Deployment: &d}, nil
	}
	var u *core.UndeclaredError
	if !errors.As(err, &u) || req.Ref != "" {
		return Result{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.Sessions.List(ctx, req.ProjectID)
	if err != nil {
		return Result{}, err
	}
	title := "Deploy to " + u.Cluster.Name
	for _, x := range all {
		if req.SessionID != "" && x.ID == req.SessionID {
			if err := s.Sessions.Send(ctx, x.ID, Prompt(u)); err != nil {
				return Result{}, err
			}
			return Result{Session: &x}, nil
		}
		if req.SessionID == "" && x.Title == title && busy(x.State) {
			return Result{Session: &x}, nil
		}
	}
	if req.SessionID != "" {
		return Result{}, fmt.Errorf("session %q: %w", req.SessionID, core.ErrNotFound)
	}
	x, err := s.Sessions.Start(ctx, core.StartSession{ProjectID: req.ProjectID, Title: title, Prompt: Prompt(u)})
	if err != nil {
		return Result{}, err
	}
	return Result{Session: &x, Started: true}, nil
}

// busy: the session is still at it, or will be again by itself.
func busy(st core.SessionState) bool {
	return st == core.SessionRunning || st == core.SessionWaiting || st == core.SessionLimited
}

// Prompt is the task for the agent.
func Prompt(u *core.UndeclaredError) string {
	var b strings.Builder
	fmt.Fprintf(&b, `Deploy this project to the cluster %q. It cannot be deployed yet:

%s

Make it deployable and deploy it, without asking me anything about it but for missing secrets:

1. Read `+"`galactus deploy --help`"+`. Find out what this project runs, and write galactus.json at the root of the repository: one service for each program that has to run, "public": true on the one people open in the browser or call, and a health_path.
2. Each service is a package of flake.nix, built for the system of the cluster's machines (`+"`galactus clusters --json`"+`). Add what is missing. The program has to listen on $HOST:$PORT and keep its data in $STATE_DIRECTORY; change it where it does not. An API key or password it needs is read from an environment variable whose name goes under "secrets"; I enter the value in the console, and the deployment says when one is missing. A static site needs a small web server in its package.
3. Build the packages on a node, start them there with HOST and PORT set, and see the health check pass.
4. Commit, deliver it with `+"`galactus ship`"+`, then run `+"`galactus deploy %s`"+`. If that fails, fix the cause and deploy again until it is live.
`, u.Cluster.Name, u.Err, u.Cluster.Name)
	if u.URL != "" {
		fmt.Fprintf(&b, "\nThe address is settled: %s. Galactus takes care of its DNS, certificate and login and passes requests on to the public service, so it does not go into galactus.json, and \"domains\" stays out of it.\n", u.URL)
	} else {
		b.WriteString("\nGalactus gives the project its address when it is deployed and prints it then. Do not ask for a domain, and leave \"domains\" out of galactus.json.\n")
	}
	b.WriteString("\nIf the project has nothing that could run as a service (a library, a desktop or phone app), change nothing and say so. When it is live, tell me the address.\n")
	return b.String()
}
