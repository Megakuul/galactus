package deploysetup

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

type fakeDeployments struct {
	core.Deployments
	err error
}

func (f fakeDeployments) Deploy(_ context.Context, req core.DeployRequest) (core.Deployment, error) {
	return core.Deployment{ID: "d", ProjectID: req.ProjectID}, f.err
}

type fakeSessions struct {
	all  []core.Session
	sent []string
}

func (f *fakeSessions) Start(_ context.Context, in core.StartSession) (core.Session, error) {
	s := core.Session{ID: core.NewID(), ProjectID: in.ProjectID, Title: in.Title, State: core.SessionRunning}
	f.all = append(f.all, s)
	f.sent = append(f.sent, in.Prompt)
	return s, nil
}

func (f *fakeSessions) List(context.Context, string) ([]core.Session, error) { return f.all, nil }

func (f *fakeSessions) Send(_ context.Context, id, text string) error {
	f.sent = append(f.sent, id+": "+text)
	return nil
}

func TestDeploy(t *testing.T) {
	ctx := context.Background()
	req := core.DeployRequest{ProjectID: "p", Cluster: "hetzer"}
	undeclared := &core.UndeclaredError{Cluster: core.Cluster{ID: "c", Name: "hetzer"}, URL: "https://shop.preview.test", Err: errors.New("there is no galactus.json")}

	x := &fakeSessions{}
	s := &Setup{Deployments: fakeDeployments{}, Sessions: x}
	if out, err := s.Deploy(ctx, req); err != nil || out.Deployment == nil || out.Session != nil || len(x.all) != 0 {
		t.Fatalf("a project that can be deployed: %+v, %v", out, err)
	}

	s.Deployments = fakeDeployments{err: core.ErrConflict}
	if _, err := s.Deploy(ctx, req); !errors.Is(err, core.ErrConflict) || len(x.all) != 0 {
		t.Fatalf("another refusal: %v", err)
	}

	s.Deployments = fakeDeployments{err: undeclared}
	out, err := s.Deploy(ctx, req)
	if err != nil || out.Session == nil || !out.Started || len(x.all) != 1 {
		t.Fatalf("no declaration: %+v, %v", out, err)
	}
	for _, want := range []string{"there is no galactus.json", "https://shop.preview.test", "galactus deploy hetzer", "without asking"} {
		if !strings.Contains(x.sent[0], want) {
			t.Errorf("the prompt lacks %q:\n%s", want, x.sent[0])
		}
	}
	// A second click finds the session that is at it.
	if again, err := s.Deploy(ctx, req); err != nil || again.Started || again.Session.ID != out.Session.ID || len(x.all) != 1 {
		t.Fatalf("again: %+v, %v", again, err)
	}
	// One that has ended does not stand in the way.
	x.all[0].State = core.SessionIdle
	if again, err := s.Deploy(ctx, req); err != nil || !again.Started || len(x.all) != 2 {
		t.Fatalf("after the first gave up: %+v, %v", again, err)
	}

	// The branch of a session is that session's to prepare.
	own := req
	own.SessionID = x.all[0].ID
	if out, err := s.Deploy(ctx, own); err != nil || out.Started || out.Session.ID != own.SessionID || len(x.all) != 2 || !strings.HasPrefix(x.sent[len(x.sent)-1], own.SessionID+": ") {
		t.Fatalf("from a session: %+v, %v", out, err)
	}
	// A commit that was named is deployed as it is, or not at all.
	named := req
	named.Ref = "v1"
	if _, err := s.Deploy(ctx, named); !errors.Is(err, core.ErrInvalid) || len(x.all) != 2 {
		t.Fatalf("a named commit: %v", err)
	}
}
