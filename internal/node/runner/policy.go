package runner

import (
	"errors"
	"fmt"
	"io"

	"github.com/megakuul/galactus/internal/proto"
)

// Policy is what the owner of the machine allows the control plane beyond
// running jobs within limits. It is decided on the node, because the node
// is the only place its owner controls: the control plane, and through it
// an agent session, asks; the helper decides. The zero value allows
// nothing extra.
type Policy struct {
	// AllowLocalTunnels permits tunnels that name no job, which reach the
	// node's own loopback ports (its SSH daemon, local databases, admin
	// pages). Tunnels into a job are always limited to that job's ports.
	AllowLocalTunnels bool
	// AllowDisplay permits jobs to be given the machine's real display
	// session (proto.JobSpec.Display). A program on a display can watch
	// and steer everything on it.
	AllowDisplay bool
	// MaxCores and MaxMemoryBytes cap what the control plane can grant
	// jobs with proto.Limits, whatever it sends. Zero: no local cap.
	MaxCores       float64
	MaxMemoryBytes uint64
	// Isolation is the least isolation the owner accepts. Unlike the fields
	// above a value takes something away: from "standard" on, a node that
	// cannot isolate jobs runs none instead of running an agent's commands
	// as the owner's own user. The control plane can only raise it
	// (Runner.SetIsolation).
	Isolation proto.Isolation
}

// The flags that change the policy, named in refusals so that whoever reads
// the error knows where the decision lies.
const (
	FlagLocalTunnels = "--allow-local-tunnels"
	FlagDisplay      = "--allow-display"
	FlagIsolation    = "--isolation"
)

// policy is what the owner allows with the isolation level in force. Not for
// callers that hold r.mu.
func (r *Runner) policy() Policy {
	p := r.ownerPolicy()
	if r.Level() == proto.IsolationStrong {
		// Each of these is a way around the walls of a strongly isolated
		// job, so the level takes them back while it is in force.
		p.AllowLocalTunnels, p.AllowDisplay = false, false
	}
	return p
}

func (r *Runner) ownerPolicy() Policy {
	if r.cfg.Policy == nil {
		return Policy{}
	}
	return r.cfg.Policy()
}

// clamp applies the owner's caps to a budget.
func (p Policy) clamp(b alloc) alloc {
	if p.MaxCores > 0 && b.cores > p.MaxCores {
		b.cores = p.MaxCores
	}
	if p.MaxMemoryBytes > 0 && b.mem > p.MaxMemoryBytes {
		b.mem = p.MaxMemoryBytes
	}
	if b.cores < minCores {
		b.cores = minCores
	}
	if b.mem < minMem {
		b.mem = minMem
	}
	return b
}

var errLocalTunnels = errors.New("tunnels to this node's own localhost are off: only tunnels into a job are allowed unless the owner of the machine starts the helper with " + FlagLocalTunnels)

// dialJobPort connects to a loopback port on behalf of a job that shares
// the node's network namespace (a native job, or a container on the host
// network), after checking that one of the job's own processes listens on
// it. Without the check "a tunnel into job X" would reach every service on
// the machine. The check is best effort (it races with processes starting
// and stopping, and sees only what the platform shows an unprivileged
// user); when it cannot be made at all the tunnel is refused.
func dialJobPort(pids []int, port int) (io.ReadWriteCloser, error) {
	ok, err := jobListens(pids, port)
	if err != nil {
		return nil, fmt.Errorf("cannot check that port %d belongs to the job, so the tunnel is refused: %w", port, err)
	}
	if !ok {
		return nil, fmt.Errorf("no process of the job listens on port %d: a tunnel into a job reaches only ports the job itself has opened", port)
	}
	return dialLocal(port)
}

// procRow is one process, as far as membership of a job's tree goes.
type procRow struct{ pid, ppid, pgid, sid int }

// treeOf returns the processes of a job started as process group (or
// session) leader: every member of that group or session, and everything
// descended from them, so that a child that moved to a group of its own is
// still the job's.
func treeOf(leader int, rows []procRow) []int {
	in := map[int]bool{}
	for _, r := range rows {
		if r.pid == leader || r.pgid == leader || r.sid == leader {
			in[r.pid] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for _, r := range rows {
			if !in[r.pid] && in[r.ppid] {
				in[r.pid], changed = true, true
			}
		}
	}
	out := make([]int, 0, len(in))
	for pid := range in {
		out = append(out, pid)
	}
	return out
}

// PolicyChanged makes a changed policy take effect on running jobs (the
// caps on cores and memory); everything else is asked when needed.
func (r *Runner) PolicyChanged() { r.rebalance(nil) }
