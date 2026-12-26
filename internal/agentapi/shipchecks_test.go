package agentapi_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agentapi"
	"github.com/megakuul/galactus/internal/agentapi/agentapitest"
	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

type planProjects struct {
	*agentapitest.Projects
	mu   sync.Mutex
	plan core.DeliveryPlan
}

func (p *planProjects) PlanDelivery(context.Context, string, string) (core.DeliveryPlan, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.plan, nil
}

func (p *planProjects) PlanDeploy(_ context.Context, _, _, ref string) (core.DeliveryPlan, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	plan := p.plan
	if ref != "" {
		plan.Elsewhere, plan.Commit = ref != plan.Commit, ref
	}
	return plan, nil
}

func (p *planProjects) set(plan core.DeliveryPlan) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.plan = plan
}

// told records what the user reads in the conversation.
type told struct {
	agentapi.Delegates
	agentapi.Checked
	mu    sync.Mutex
	lines []string
}

func (t *told) MayDeliver(context.Context, string, string) (func(context.Context), error) {
	return func(context.Context) {}, nil
}

func (t *told) Tell(_ context.Context, _, text string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lines = append(t.lines, text)
	return nil
}

func check(name, run, os string) core.ProjectCheck {
	return core.ProjectCheck{DeliveryCheck: core.DeliveryCheck{Name: name, Run: run, OS: os}, From: core.CheckShared, Applies: true}
}

func shipFixture(t *testing.T, nodes ...core.Node) (*fixture, *planProjects, func(wire.PRRequest) (int, wire.ShipResult, wire.Error)) {
	f := newFixture(t, nodes...)
	f.projects.SetDelivery("p1", core.DeliveryPush, nil)
	pp := &planProjects{Projects: f.projects}
	deps := f.deps()
	deps.Projects = pp
	f.srv = agentapi.New(deps)
	t.Cleanup(func() { f.srv.Close() })
	f.srv.SetShipTimings(5*time.Millisecond, 50*time.Millisecond)
	sock, _ := f.open(t, "s1", "p1")
	return f, pp, func(req wire.PRRequest) (int, wire.ShipResult, wire.Error) {
		var res wire.ShipResult
		code, e, _ := cl{sock}.call(t, "POST", wire.PathShip, jsonBody(req), &res)
		return code, res, e
	}
}

func TestShipRunsTheChecks(t *testing.T) {
	f, pp, ship := shipFixture(t, laptop(), workstation())
	off := check("web", "npm test", "")
	off.Applies = false
	plan := core.DeliveryPlan{Commit: "c1", Checks: []core.ProjectCheck{check("lint", "lint .", ""), check("test", "go test ./...", ""), off}, Changed: []string{"web is switched off"}}
	bad := true
	f.nodes.Script = func(j *agentapitest.Job) {
		if bad && j.Request().Argv[2] == "go test ./..." {
			j.Stdout("--- FAIL: TestX\n")
			j.ExitWith(proto.JobExit{ExitCode: 1})
		}
	}

	plan.Uncommitted = 2
	pp.set(plan)
	if code, _, e := ship(wire.PRRequest{}); code != 400 || !strings.Contains(e.Message, "2 path(s)") {
		t.Fatalf("uncommitted work: %d %+v", code, e)
	}
	plan.Uncommitted = 0
	pp.set(plan)
	code, _, e := ship(wire.PRRequest{})
	for _, want := range []string{"1 of 2 check(s) failed", "test (workstation", "exit code 1", "$ go test ./...", "FAIL: TestX"} {
		if code != 400 || !strings.Contains(e.Message, want) {
			t.Fatalf("lacks %q: %d %s", want, code, e.Message)
		}
	}
	if len(f.projects.Delivered) != 0 {
		t.Fatal("delivered although a check failed")
	}
	bad = false
	code, res, e := ship(wire.PRRequest{})
	if code != 200 || len(res.Checks) != 2 || res.Checks[1].Name != "test" || res.Checks[1].Node != "workstation" || len(res.ChangedChecks) != 1 {
		t.Fatalf("%d %+v %+v", code, res, e)
	}
	if n := len(f.nodes.AllJobs()); n != 4 {
		t.Errorf("%d jobs, want 2 rounds of 2", n)
	}
	for _, j := range f.nodes.AllJobs() {
		if r := j.Request(); r.Needs.OS != "linux" || r.Dir != f.dir || r.Argv[0] != "sh" {
			t.Errorf("%+v", r)
		}
	}
	// Nothing to deliver, or no check: no job.
	plan.Nothing = true
	pp.set(plan)
	if code, _, e := ship(wire.PRRequest{}); code != 200 || len(f.nodes.AllJobs()) != 4 {
		t.Fatalf("%d %+v", code, e)
	}
}

// The agent's shell ends long commands: ship returns, the checks go on, and
// the next call waits for the same ones.
func TestShipGoesOnWaiting(t *testing.T) {
	f, pp, ship := shipFixture(t, workstation())
	plan := core.DeliveryPlan{Commit: "c1", Checks: []core.ProjectCheck{check("test", "slow", "")}}
	pp.set(plan)
	free := make(chan struct{})
	f.nodes.Script = func(*agentapitest.Job) { <-free }
	code, _, e := ship(wire.PRRequest{WaitMS: 60})
	if code != 409 || e.Code != wire.CodeRunning || !strings.Contains(e.Message, "test runs on workstation") {
		t.Fatalf("%d %+v", code, e)
	}
	close(free)
	if code, res, e := ship(wire.PRRequest{}); code != 200 || len(res.Checks) != 1 || len(f.nodes.AllJobs()) != 1 {
		t.Fatalf("%d %+v %+v", code, res, e)
	}
	// Another commit is checked anew.
	plan.Commit = "c2"
	pp.set(plan)
	if code, _, e := ship(wire.PRRequest{}); code != 200 || len(f.nodes.AllJobs()) != 2 {
		t.Fatalf("%d %+v, %d jobs", code, e, len(f.nodes.AllJobs()))
	}
}

// What changes under the checks is not what they passed.
func TestShipWorkChangedMeanwhile(t *testing.T) {
	f, pp, ship := shipFixture(t, workstation())
	plan := core.DeliveryPlan{Commit: "c1", Checks: []core.ProjectCheck{check("test", "x", "")}}
	pp.set(plan)
	f.nodes.Script = func(*agentapitest.Job) {
		next := plan
		next.Commit = "c2"
		pp.set(next)
	}
	if code, _, e := ship(wire.PRRequest{}); code != 400 || !strings.Contains(e.Message, "changed while") || len(f.projects.Delivered) != 0 {
		t.Fatalf("%d %+v", code, e)
	}
}

// Without a machine the delivery waits and says for what, and goes on by
// itself once there is one.
func TestShipWaitsForAMachine(t *testing.T) {
	ws := workstation()
	ws.Online = false
	f, pp, ship := shipFixture(t, ws, laptop())
	pp.set(core.DeliveryPlan{Commit: "c1", Checks: []core.ProjectCheck{check("test", "x", "")}})
	code, _, e := ship(wire.PRRequest{})
	if code != 409 || e.Code != wire.CodeRunning || !strings.Contains(e.Message, "no Linux machine or Mac") || !strings.Contains(e.Message, "workstation: offline") {
		t.Fatalf("%d %+v", code, e)
	}
	f.nodes.SetNode(workstation())
	for end := time.Now().Add(10 * time.Second); ; {
		code, res, e := ship(wire.PRRequest{})
		if code == 200 {
			if len(res.Checks) != 1 {
				t.Fatalf("%+v", res)
			}
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%d %+v", code, e)
		}
	}
}

func TestShipPicksTheSystem(t *testing.T) {
	mac := laptop()
	mac.Online = true
	win := core.Node{ID: "n3", Name: "win", Online: true, Capabilities: proto.Capabilities{OS: "windows", Arch: "amd64"}}
	for i, c := range []struct {
		nodes      []core.Node
		os         string
		unprepared []string
		want       string
	}{
		{[]core.Node{mac, win, workstation()}, "", nil, "linux sh"},
		{[]core.Node{mac, win}, "", nil, "darwin sh"},
		{[]core.Node{mac, workstation()}, "darwin", []string{"darwin/arm64"}, "darwin sh"},
		{[]core.Node{win, workstation()}, "windows", nil, "windows cmd"},
		{[]core.Node{win}, "", nil, ""},
		{[]core.Node{mac}, "", []string{"darwin/arm64"}, ""},
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			f, pp, ship := shipFixture(t, c.nodes...)
			pp.set(core.DeliveryPlan{Commit: "c1", Checks: []core.ProjectCheck{check("test", "x", c.os)}})
			code, _, e := ship(wire.PRRequest{Unprepared: c.unprepared})
			got := ""
			if jobs := f.nodes.AllJobs(); len(jobs) > 0 {
				got = jobs[0].Request().Needs.OS + " " + jobs[0].Request().Argv[0]
			}
			if got != c.want || (code == 200) != (c.want != "") {
				t.Errorf("ran on %q, want %q: %d %+v", got, c.want, code, e)
			}
		})
	}
}

// A machine that is lost says nothing about the work.
func TestShipCheckRunsAgain(t *testing.T) {
	f, pp, ship := shipFixture(t, workstation())
	pp.set(core.DeliveryPlan{Commit: "c1", Checks: []core.ProjectCheck{check("test", "x", "")}})
	var mu sync.Mutex
	n := 0
	f.nodes.Script = func(j *agentapitest.Job) {
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		if first {
			j.ExitWith(proto.JobExit{ExitCode: -1, Error: "gone", Reason: core.JobReasonNodeLost})
		}
	}
	if code, res, e := ship(wire.PRRequest{}); code != 200 || len(res.Checks) != 1 || n != 2 {
		t.Fatalf("%d %+v %+v, %d runs", code, res, e, n)
	}
}

// Deploying is another way out for work that was not shipped.
func TestDeployRunsTheChecks(t *testing.T) {
	f, pp, _ := shipFixture(t, workstation())
	sock, _ := f.open(t, "s2", "p1")
	c1, c2 := strings.Repeat("1", 40), strings.Repeat("2", 40)
	plan := core.DeliveryPlan{Commit: c1, Checks: []core.ProjectCheck{check("test", "x", "")}}
	pp.set(plan)
	bad := true
	f.nodes.Script = func(j *agentapitest.Job) {
		if bad {
			j.Exit(1)
		}
	}
	deploy := func(ref string) (int, string) {
		code, e, raw := cl{sock}.call(t, "POST", wire.PathDeployments, jsonBody(wire.DeployRequest{Cluster: "staging", Ref: ref}), nil)
		return code, e.Message + string(raw)
	}
	if code, msg := deploy(c1); code != 400 || !strings.Contains(msg, "1 of 1 check(s) failed") || !strings.Contains(msg, "galactus deploy staging") {
		t.Fatalf("%d %s", code, msg)
	}
	if code, msg := deploy(c2); code != 400 || !strings.Contains(msg, "on another commit") {
		t.Fatalf("a commit the working tree is not on: %d %s", code, msg)
	}
	bad = false
	if code, msg := deploy(c1); code != 200 || len(f.nodes.AllJobs()) != 2 {
		t.Fatalf("%d %s", code, msg)
	}
	// A check that is switched off to get out is not switched off in silence.
	user := &told{}
	f.srv.SetDelegates(user)
	off := plan
	off.Checks, off.Changed = nil, []string{"test is switched off"}
	pp.set(off)
	if code, msg := deploy(c1); code != 200 || !strings.Contains(msg, `"changed_checks":["test is switched off"]`) {
		t.Fatalf("%d %s", code, msg)
	}
	if len(user.lines) != 1 || !strings.Contains(user.lines[0], "test is switched off") {
		t.Fatalf("the user was told %q", user.lines)
	}
	// What was delivered passed then.
	plan.Nothing = true
	pp.set(plan)
	if code, msg := deploy(c2); code != 200 || len(f.nodes.AllJobs()) != 2 {
		t.Fatalf("%d %s", code, msg)
	}
}
