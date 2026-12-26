package agentapi

import (
	"context"
	"fmt"

	"github.com/megakuul/galactus/internal/core"
)

// A session acts for the user who started it. It sees and uses the nodes,
// model accounts and clusters that user may use and no others; a session without a
// user (Deps.Access nil, or started by the installation itself) sees all. While
// it works on what somebody else wrote, that user has to be allowed as well
// (core.SessionMayUse).

// actor is the user the session works for, "" for none.
func (ss *session) actor(ctx context.Context) string {
	if ss.srv.deps.Access == nil {
		return ""
	}
	return ss.srv.deps.Access.SessionActor(ctx, ss.s.ID)
}

func (ss *session) mayUse(ctx context.Context, kind, id string) bool {
	a := ss.srv.deps.Access
	if a == nil {
		return true
	}
	if kind == core.KindAccount {
		// It runs on one of its user's anyway, whoever writes.
		return a.MayUse(ctx, ss.actor(ctx), kind, id)
	}
	return core.SessionMayUse(ctx, a, ss.s.ID, kind, id)
}

// nodes is the fleet as this session may see it. Placing jobs is restricted
// by the scheduler itself (nodes.Service.Access); this covers looking.
func (ss *session) nodes() core.Nodes {
	if ss.srv.deps.Access == nil {
		return ss.srv.deps.Nodes
	}
	return scopedNodes{Nodes: ss.srv.deps.Nodes, ss: ss}
}

type scopedNodes struct {
	core.Nodes
	ss *session
}

func (n scopedNodes) List(ctx context.Context) ([]core.Node, error) {
	all, err := n.Nodes.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]core.Node, 0, len(all))
	for _, node := range all {
		if n.ss.mayUse(ctx, core.KindNode, node.ID) {
			out = append(out, node)
		}
	}
	return out, nil
}

func (n scopedNodes) Get(ctx context.Context, idOrName string) (core.Node, error) {
	node, err := n.Nodes.Get(ctx, idOrName)
	if err != nil {
		return core.Node{}, err
	}
	if !n.ss.mayUse(ctx, core.KindNode, node.ID) {
		return core.Node{}, fmt.Errorf("node %q: %w", idOrName, core.ErrNotFound)
	}
	return node, nil
}

func (n scopedNodes) Screenshot(ctx context.Context, id string) ([]byte, error) {
	if !n.ss.mayUse(ctx, core.KindNode, id) {
		return nil, fmt.Errorf("node %q: %w", id, core.ErrNotFound)
	}
	return n.Nodes.Screenshot(ctx, id)
}
