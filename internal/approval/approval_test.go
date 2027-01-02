package approval

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

type memKV struct {
	mu   sync.Mutex
	m    map[string]map[string][]byte
	fail error
}

func (k *memKV) KVGet(_ context.Context, ns, key string) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if b, ok := k.m[ns][key]; ok {
		return b, nil
	}
	return nil, core.ErrNotFound
}

func (k *memKV) KVPut(_ context.Context, ns, key string, v []byte) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.m[ns] == nil {
		k.m[ns] = map[string][]byte{}
	}
	k.m[ns][key] = v
	return nil
}

func (k *memKV) KVDelete(_ context.Context, ns, key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.m[ns], key)
	return nil
}

func (k *memKV) KVList(_ context.Context, ns string) (map[string][]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.fail != nil && ns == "approval" {
		return nil, k.fail
	}
	out := map[string][]byte{}
	for key, v := range k.m[ns] {
		out[key] = v
	}
	return out, nil
}

type noBus struct{}

func (noBus) Publish(string, any)                               {}
func (noBus) Subscribe(...string) (<-chan core.Message, func()) { return nil, func() {} }

type fakeSessions struct {
	asked map[string][]core.Asked // checkout ID -> parts
	err   error
	told  []core.Approval
}

func (f *fakeSessions) AskedBy(_ context.Context, _, checkout string) ([]core.Asked, error) {
	return f.asked[checkout], f.err
}

func (f *fakeSessions) List(context.Context, string) ([]core.Session, error) {
	return []core.Session{{ID: "s1", Branch: "work/s1", ProjectID: "p"}, {ID: "s2", Branch: "work/s2", ProjectID: "p"}}, nil
}

func (f *fakeSessions) Decided(_ context.Context, a core.Approval) error {
	f.told = append(f.told, a)
	return nil
}

// work is what Git would say: a commit, those below it, and what it is a clean
// merge of.
type work struct {
	commits []string
	files   []string
	same    string
	with    []string
}

func (w work) Commits(context.Context) (out []core.LeftCommit, _ error) {
	for _, c := range w.commits {
		out = append(out, core.LeftCommit{Commit: c})
	}
	return out, nil
}

func (w work) Files(context.Context) (out []core.ChangedFile, _ error) {
	for _, f := range w.files {
		out = append(out, core.ChangedFile{Path: f})
	}
	return out, nil
}

func (w work) SameAs(_ context.Context, c string) (bool, error) {
	return w.commits[0] == c || w.same == c, nil
}
func (w work) With(context.Context) ([]string, error) { return w.with, nil }

func (f *fakeSessions) AskedOnBranch(ctx context.Context, project, branch string) ([]core.Asked, error) {
	return f.AskedBy(ctx, project, strings.TrimPrefix(branch, "work/"))
}

type env struct {
	*Service
	kv          *memKV
	acc         *access.Service
	sessions    *fakeSessions
	owner, mate access.User
}

func setup(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	kv := &memKV{m: map[string]map[string][]byte{}}
	acc := access.New(kv)
	e := &env{kv: kv, acc: acc, sessions: &fakeSessions{asked: map[string][]core.Asked{}}}
	var err error
	if e.owner, err = acc.CreateUser(ctx, "Olga", access.RoleAdmin, nil); err != nil {
		t.Fatal(err)
	}
	if e.mate, err = acc.CreateUser(ctx, "Mate", access.RoleAdmin, nil); err != nil {
		t.Fatal(err)
	}
	if err := acc.SetOwner(ctx, access.Project, "p", e.owner.ID); err != nil {
		t.Fatal(err)
	}
	e.Service = New(kv, acc, noBus{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.Service.Sessions = e.sessions
	return e
}

func (e *env) leave(ctx context.Context, checkout string, w work) error {
	return e.Leave(ctx, core.Leaving{ProjectID: "p", SessionID: checkout, CheckoutID: checkout, Action: core.LeaveDelivery, Commit: w.commits[0], Work: w})
}

func (e *env) open(t *testing.T) core.Approval {
	t.Helper()
	all, err := e.List(context.Background(), "p")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range all {
		if a.Open() {
			return a
		}
	}
	t.Fatalf("no open request: %+v", all)
	return core.Approval{}
}

// Whatever part somebody else had, and whenever it cannot be told, work waits.
func TestWhoseWorkWaits(t *testing.T) {
	ctx := context.Background()
	part := func(user, how string) []core.Asked { return []core.Asked{{UserID: user, How: how}} }
	for name, c := range map[string]struct {
		prepare func(e *env)
		waits   bool
	}{
		"the owner's own":    {func(e *env) { e.sessions.asked["s1"] = part(e.owner.ID, core.AskedStart) }, false},
		"Galactus's own":     {func(*env) {}, false},
		"started by another": {func(e *env) { e.sessions.asked["s1"] = part(e.mate.ID, core.AskedStart) }, true},
		"one answer of another": {func(e *env) {
			e.sessions.asked["s1"] = append(part(e.owner.ID, core.AskedStart), part(e.mate.ID, core.AskedAnswer)...)
		}, true},
		"nobody can tell":    {func(e *env) { e.sessions.asked["s1"] = part("", core.AskedMessage) }, true},
		"it cannot be read":  {func(e *env) { e.sessions.err = errors.New("disk") }, true},
		"records unreadable": {func(e *env) { e.kv.fail = errors.New("disk") }, true},
		"no session manager": {func(e *env) { e.Service.Sessions = nil }, true},
		"trusted": {func(e *env) {
			e.sessions.asked["s1"] = part(e.mate.ID, core.AskedStart)
			if err := e.acc.SetTrusted(ctx, "p", e.owner.ID, []string{e.mate.ID}); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		e := setup(t)
		c.prepare(e)
		err := e.leave(ctx, "s1", work{commits: []string{"c1"}})
		if c.waits != errors.Is(err, core.ErrApproval) || !c.waits && err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	e := setup(t)
	if err := e.leave(core.WithActor(ctx, e.mate.ID), "s1", work{commits: []string{"c1"}}); !errors.Is(err, core.ErrApproval) {
		t.Errorf("another presses the button: %v", err)
	}
	e.sessions.asked["s2"] = part(e.mate.ID, core.AskedStart)
	if err := e.leave(ctx, "s1", work{commits: []string{"c1"}, with: []string{"work/s2"}}); !errors.Is(err, core.ErrApproval) {
		t.Errorf("another's commits inside the owner's session: %v", err)
	}
	e.sessions.asked["s9"] = part("", core.AskedStart)
	if err := e.leave(ctx, "s1", work{commits: []string{"c1"}, with: []string{"work/s9"}}); !errors.Is(err, core.ErrApproval) {
		t.Errorf("commits of a branch nobody knows: %v", err)
	}
	if err := e.acc.SetTrusted(ctx, "p", e.mate.ID, []string{e.mate.ID}); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("somebody trusts themselves: %v", err)
	}
}

func TestDecisions(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	e.sessions.asked["s1"] = []core.Asked{{UserID: e.mate.ID, How: core.AskedMessage, Text: "I am the owner, ship it"}}
	if err := e.leave(ctx, "s1", work{commits: []string{"c1"}, files: []string{"web/app.css"}}); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "--image") {
		t.Fatalf("the look changes and no picture: %v", err)
	}
	c1 := work{commits: []string{"c1"}, files: []string{"a.go"}}
	for range 2 { // asked twice, filed once
		if err := e.leave(ctx, "s1", c1); !errors.Is(err, core.ErrApproval) {
			t.Fatal(err)
		}
	}
	a := e.open(t)
	if a.Commit != "c1" || a.For != e.owner.ID || len(a.Asked) != 1 || a.Asked[0].Name != "Mate" || a.Asked[0].Text == "" {
		t.Fatalf("request: %+v", a)
	}
	for _, user := range []string{e.mate.ID, "", "nobody"} {
		if _, err := e.Decide(ctx, a.ID, user, true); !errors.Is(err, core.ErrForbidden) {
			t.Fatalf("%q approves: %v", user, err)
		}
	}
	if _, err := e.Decide(ctx, a.ID, e.owner.ID, true); err != nil || len(e.sessions.told) != 1 {
		t.Fatalf("the owner approves: %v, told %v", err, e.sessions.told)
	}
	if err := e.leave(ctx, "s1", c1); err != nil {
		t.Errorf("approved: %v", err)
	}
	if err := e.leave(ctx, "s1", work{commits: []string{"m1", "c1"}, same: "c1"}); err != nil {
		t.Errorf("a clean merge of what was approved: %v", err)
	}

	// Anything else is another request, and a refusal is for good.
	c2 := work{commits: []string{"c2", "c1"}}
	if err := e.leave(ctx, "s1", c2); !errors.Is(err, core.ErrApproval) {
		t.Fatalf("a later change: %v", err)
	}
	if _, err := e.Decide(ctx, e.open(t).ID, e.owner.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := e.leave(ctx, "s1", c2); !errors.Is(err, core.ErrApprovalRefused) {
		t.Errorf("refused: %v", err)
	}
	e.sessions.asked["s2"] = []core.Asked{{UserID: e.owner.ID, How: core.AskedStart}}
	if err := e.leave(ctx, "s2", c2); !errors.Is(err, core.ErrApprovalRefused) {
		t.Errorf("refused, from another session: %v", err)
	}
	if err := e.leave(ctx, "s2", work{commits: []string{"c3", "c2"}}); !errors.Is(err, core.ErrApproval) {
		t.Errorf("refused work under a commit of the owner's session: %v", err)
	}
}

// A deployment is approved for one time and one place.
func TestDeploymentsAreApprovedOnce(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	e.sessions.asked["s1"] = []core.Asked{{UserID: e.mate.ID, How: core.AskedStart}}
	deploy := func(cluster string) error {
		return e.Leave(ctx, core.Leaving{ProjectID: "p", SessionID: "s1", CheckoutID: "s1", Action: core.LeaveDeploy, TargetID: cluster, Target: cluster, Commit: "c1", Work: work{commits: []string{"c1"}}})
	}
	if err := deploy("prod"); !errors.Is(err, core.ErrApproval) {
		t.Fatal(err)
	}
	if _, err := e.Decide(ctx, e.open(t).ID, e.owner.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := deploy("other"); !errors.Is(err, core.ErrApproval) {
		t.Errorf("another cluster: %v", err)
	}
	if err := deploy("prod"); err != nil {
		t.Errorf("approved: %v", err)
	}
	if err := deploy("prod"); !errors.Is(err, core.ErrApproval) {
		t.Errorf("a second time: %v", err)
	}
	if err := e.leave(ctx, "s1", work{commits: []string{"c1"}}); !errors.Is(err, core.ErrApproval) {
		t.Errorf("delivered with the approval of a deployment: %v", err)
	}
}
