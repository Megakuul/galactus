package runner

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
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
	// RequireIsolation refuses every job while this runner cannot put jobs
	// in containers (Info.Isolation is not "container"). Unlike the fields
	// above it takes something away: for an owner who would rather have a
	// node that runs nothing than one that runs an agent's commands as
	// their own user.
	RequireIsolation bool
}

// The flags that change the policy, named in refusals so that whoever reads
// the error knows where the decision lies.
const (
	FlagLocalTunnels = "--allow-local-tunnels"
	FlagDisplay      = "--allow-display"
	FlagIsolation    = "--require-isolation"
)

func (r *Runner) policy() Policy {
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

// Isolated reports whether jobs of this runner run in containers.
func (i Info) Isolated() bool { return i.Isolation == "container" }

// WhyNotIsolated is the reason jobs are not isolated here, in words for the
// people on both ends: what the runner found when it looked for a container
// runtime, or that this platform has none to look for.
func (i Info) WhyNotIsolated() string {
	var why []string
	for _, n := range i.Notes {
		l := strings.ToLower(n)
		// The launcher's notes also cover cgroups and limits; only those
		// about the container runtime answer this question.
		if strings.Contains(l, "container") || strings.Contains(l, "rootless") || strings.Contains(l, "podman") || strings.Contains(l, "docker") {
			why = append(why, n)
		}
	}
	if len(why) > 0 {
		return strings.Join(why, "; ")
	}
	switch runtime.GOOS {
	case "darwin":
		return "galactus-node cannot isolate jobs on macOS, they always run as the helper's user"
	case "windows":
		return "galactus-node cannot isolate jobs on Windows, they always run as the helper's user"
	}
	return "the helper was started to run jobs without containers (--mode native)"
}

// IsolationRefusal is the error every job gets on a node whose owner
// requires isolation while the runner has none; nil when jobs may run.
// The helper's own reports (capability notes, `galactus-node status`) use
// the same words.
func IsolationRefusal(p Policy, info Info) error {
	if !p.RequireIsolation || info.Isolated() {
		return nil
	}
	return fmt.Errorf("this node's owner only allows isolated jobs, and no rootless container runtime works here: %s. No job runs on this node until that changes: %s, or the owner lifts the requirement on the node with `galactus-node config %s=false`", info.WhyNotIsolated(), isolationFix(runtime.GOOS, onNixOS()), FlagIsolation)
}

// isolationFix is what makes containers work on this machine.
func isolationFix(goos string, nixOS bool) string {
	switch {
	case goos != "linux":
		return "there is nothing to install that changes this"
	case nixOS:
		return "set `virtualisation.podman.enable = true;` in the NixOS configuration (the services.galactus-node module does), run `nixos-rebuild switch` and restart the helper with `systemctl --user restart galactus-node`"
	}
	return "install podman so that it runs rootless for the helper's user and restart the helper"
}

func onNixOS() bool {
	_, err := os.Stat("/etc/NIXOS")
	return err == nil
}

// refuseUnisolated is asked when a job is accepted and again right before
// its command is built. Nothing in a job's specification takes part in the
// decision: how jobs run is fixed when the helper starts, and whether that
// is good enough is the owner's word alone.
func (r *Runner) refuseUnisolated() error {
	return IsolationRefusal(r.policy(), r.launcher.info())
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
