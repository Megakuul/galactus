package nodes

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// fakeAccess: sessions named after their user; a user may use the nodes
// listed for them.
type fakeAccess struct {
	nodes map[string][]string
}

func (f *fakeAccess) MayUse(_ context.Context, userID, kind, id string) bool {
	if userID == "" {
		return true
	}
	for _, n := range f.nodes[userID] {
		if kind == core.KindNode && n == id {
			return true
		}
	}
	return false
}
func (f *fakeAccess) SessionActor(_ context.Context, sessionID string) string {
	return strings.TrimPrefix(sessionID, "legacy")
}
func (f *fakeAccess) SessionWriters(context.Context, string) []string   { return nil }
func (f *fakeAccess) WroteTo(context.Context, string, []string) error   { return nil }
func (f *fakeAccess) BindSession(context.Context, string, string) error { return nil }
func (f *fakeAccess) Own(context.Context, string, string, string) error { return nil }

func scopedJob(s *Service, session string) *job {
	j := queueJob(s, session, 0, core.JobNeeds{})
	j.scope = s.Access.SessionActor(context.Background(), session)
	return j
}

// A job only runs on the nodes its session's user may use, however free the
// others are, and is not told about them.
func TestSchedulerRespectsAccess(t *testing.T) {
	node := func(id string) core.Node {
		return core.Node{ID: "id-" + id, Name: id, Online: true, Capabilities: proto.Capabilities{
			OS: "linux", CPU: proto.CPU{Threads: 8}, MemoryBytes: 8 * gib}, Limits: proto.Limits{Cores: 1}}
	}
	s := schedService(t, node("a"), node("b"))
	acc := &fakeAccess{nodes: map[string][]string{"bob": {"id-b"}}}
	s.Access = acc
	s.mu.Lock()
	defer s.mu.Unlock()

	b1 := scopedJob(s, "bob")
	b2 := scopedJob(s, "bob")
	placed := s.scheduleLocked()
	if len(placed) != 1 || placed[0] != b1 || b1.ns.node.ID != "id-b" {
		t.Fatalf("placed %d jobs; bob's first must go to his node", len(placed))
	}
	if b2.ns != nil {
		t.Fatal("bob's second job was placed on a node he may not use")
	}
	// A session without a user is not restricted and takes the free node.
	l1 := scopedJob(s, "legacy")
	if placed := s.scheduleLocked(); len(placed) != 1 || placed[0] != l1 || l1.ns.node.ID != "id-a" {
		t.Fatalf("the unrestricted job was not placed on the free node")
	}

	// Nothing shared: refused, without naming what exists.
	eve := scopedJob(s, "eve")
	err := s.explainJobLocked(s.listLocked(), eve)
	var nc *core.NoCapacityError
	if !errors.As(err, &nc) {
		t.Fatalf("a job no node may run: %v", err)
	}
	if strings.Contains(err.Error(), "id-a") || strings.Contains(err.Error(), "\n- a") || strings.Contains(err.Error(), "\n- b") {
		t.Fatalf("the refusal names nodes the user may not see: %v", err)
	}
	// The node is shared while the job waits: it becomes eligible.
	s.finishLocked(eve, core.JobCanceled, proto.JobExit{})
	s.finishLocked(l1, core.JobDone, proto.JobExit{})
	acc.nodes["bob"] = []string{"id-a", "id-b"}
	if placed := s.scheduleLocked(); len(placed) != 1 || placed[0] != b2 || b2.ns.node.ID != "id-a" {
		t.Fatalf("after sharing, bob's waiting job was not placed on the shared node")
	}
}

// While somebody else's words are being worked on, a job needs a node that
// both users may use.
func TestJobOfWhatSomebodyElseWrote(t *testing.T) {
	s := schedService(t)
	s.Access = &fakeAccess{nodes: map[string][]string{"ann": {"a", "b"}, "bob": {"b", "c"}}}
	for _, x := range []struct {
		scope   string
		writers []string
		may     string
	}{{"ann", []string{"ann", "bob"}, "b"}, {"ann", []string{"ann"}, "ab"}, {"ann", nil, "ab"}, {"", []string{"bob"}, "bc"}, {"", []string{""}, "abc"}} {
		j := queueJob(s, "x", 0, core.JobNeeds{})
		j.scope, j.writers = x.scope, x.writers
		got := ""
		for _, n := range []string{"a", "b", "c"} {
			if !j.denied(core.Node{ID: n}) {
				got += n
			}
		}
		if got != x.may {
			t.Errorf("%q wrote to %q's session: nodes %q, want %q", x.writers, x.scope, got, x.may)
		}
	}
}
