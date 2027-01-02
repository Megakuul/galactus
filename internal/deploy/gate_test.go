package deploy

import (
	"context"
	"errors"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// gateProjects adds to the fake projects what the gate asks of a commit.
type gateProjects struct {
	*fakeProjects
	onDefault bool
}

func (p gateProjects) LeavingWork(context.Context, string, string, string) (core.LeavingWork, string, error) {
	return nil, "base", nil
}
func (p gateProjects) OnDefault(context.Context, string, string) (bool, error) {
	return p.onDefault, nil
}

type shutGate struct{ asked []core.Leaving }

func (g *shutGate) Leave(_ context.Context, l core.Leaving) error {
	g.asked = append(g.asked, l)
	return core.ErrApproval
}
func (g *shutGate) Look(ctx context.Context, l core.Leaving) error { return g.Leave(ctx, l) }
func (g *shutGate) ByHand(context.Context, string) error           { return core.ErrApproval }

// A session neither deploys nor rolls back through a shut gate, and a person
// only what the default branch has.
func TestGateBeforeDeployments(t *testing.T) {
	ctx := context.Background()
	w := newClusterWorld(t, 0, "a")
	if d := w.up("proj1"); d.State != core.DeployLive {
		t.Fatalf("%+v", d)
	}
	w.commit(map[string]string{"new.txt": "x"}, "next")
	if d := w.up("proj1"); d.State != core.DeployLive {
		t.Fatalf("%+v", d)
	}
	x := core.Session{ID: "sess1", ProjectID: "proj1", Branch: "work/sess1", State: core.SessionIdle}
	w.kv.sessions[x.ID] = x
	w.projects.sessions[x.ID] = [2]string{w.work, "main"}
	g := &shutGate{}
	w.svc.Gate = g
	w.svc.projects = gateProjects{fakeProjects: w.projects}
	before, err := w.svc.List(ctx, "proj1", "", 50)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: w.id, SessionID: "sess1"}); !errors.Is(err, core.ErrApproval) {
		t.Errorf("a session deploys: %v", err)
	}
	if _, err := w.svc.Rollback(ctx, "proj1", w.id, "sess1"); !errors.Is(err, core.ErrApproval) {
		t.Errorf("a session rolls back: %v", err)
	}
	if len(g.asked) != 2 || g.asked[0].Action != core.LeaveDeploy || g.asked[1].Action != core.LeaveRollback || g.asked[0].TargetID != w.id || g.asked[0].SessionID != "sess1" {
		t.Errorf("asked: %+v", g.asked)
	}
	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: w.id}); !errors.Is(err, core.ErrApproval) {
		t.Errorf("a person deploys what is not on the default branch: %v", err)
	}
	if after, _ := w.svc.List(ctx, "proj1", "", 50); len(after) != len(before) {
		t.Errorf("%d deployments, there were %d", len(after), len(before))
	}
	w.svc.projects = gateProjects{fakeProjects: w.projects, onDefault: true}
	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Cluster: w.id}); err != nil {
		t.Errorf("a person deploys the default branch: %v", err)
	}
}
