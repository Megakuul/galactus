package runner

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"

	"github.com/megakuul/galactus/internal/proto"
)

// The values of Info.Isolation and proto.Capabilities.Isolation.
const (
	IsolatedContainer = "container"
	IsolatedSandbox   = "sandbox"
	NotIsolated       = "none"
)

// launchers are the ways this machine can run jobs, by isolation level. What
// a level needs is found out once, when it is first asked for: a runtime
// installed later is noticed at the next start of the helper.
type launchers struct {
	none     func() (launcher, error)
	auto     launcher
	standard func() (launcher, error)
	strong   func() (launcher, error)
}

func (l *launchers) get(level proto.Isolation) (launcher, error) {
	switch level {
	case proto.IsolationNone:
		return l.none()
	case proto.IsolationStandard:
		return l.standard()
	case proto.IsolationStrong:
		return l.strong()
	}
	return l.auto, nil
}

func always(l launcher) func() (launcher, error) {
	return func() (launcher, error) { return l, nil }
}

func never(format string, args ...any) func() (launcher, error) {
	err := fmt.Errorf(format, args...)
	return func() (launcher, error) { return nil, err }
}

func once(f func() (launcher, error)) func() (launcher, error) { return sync.OnceValues(f) }

// SetIsolation sets the level the control plane asks for. It returns at once
// and holds for every job that has not started its command yet; running jobs
// go on as they were started. The effective level is never below the owner's.
//
// It is separate from SetLimits because that can take a while and is applied
// late: a job that arrives right behind a stricter level must already get it.
func (r *Runner) SetIsolation(level proto.Isolation) {
	r.mu.Lock()
	changed := r.asked.Norm() != level.Norm()
	r.asked = level
	r.mu.Unlock()
	if changed && r.cfg.IsolationChanged != nil {
		r.cfg.IsolationChanged()
	}
}

// Level is the isolation level in force.
func (r *Runner) Level() proto.Isolation {
	r.mu.Lock()
	asked := r.asked
	r.mu.Unlock()
	owner := r.ownerPolicy().Isolation
	if asked == "" {
		// The console has no wish: the owner's word stands, "none" included.
		return proto.StricterIsolation(owner, proto.IsolationNone)
	}
	return proto.StricterIsolation(owner, asked)
}

// choose returns how a job that starts now is run, or why none is. It is
// asked when a job is accepted and again right before its command is built.
// Nothing in a job's specification takes part in the decision.
func (r *Runner) choose() (launcher, error) {
	level := r.Level()
	l, err := r.launchers.get(level)
	if err == nil {
		return l, nil
	}
	if level == proto.IsolationNone {
		return nil, err
	}
	lower := fmt.Sprintf("its owner chooses a lower level on the machine with `galactus-node config %s=...`", FlagIsolation)
	if !r.ownerPolicy().Isolation.AtLeast(level) {
		lower = "a lower isolation level is chosen on the node's page in the console"
	}
	return nil, fmt.Errorf("this node only runs isolated jobs (isolation level %q), and that does not work here: %w. No job runs on this node until that changes or %s", level, err, lower)
}

// Isolated reports whether jobs of this runner are kept away from the files
// of the helper's user.
func (i Info) Isolated() bool {
	return i.Isolation == IsolatedContainer || i.Isolation == IsolatedSandbox
}

// WhyNotIsolated is the reason jobs are not isolated here, in words for the
// people on both ends: what the runner found when it looked for a container
// runtime, or that this platform has none to look for.
func (i Info) WhyNotIsolated() string {
	var why []string
	for _, n := range i.Notes {
		l := strings.ToLower(n)
		// The launcher's notes also cover cgroups and limits; only those
		// about the container runtime answer this question.
		if strings.Contains(l, "container") || strings.Contains(l, "rootless") || strings.Contains(l, "podman") || strings.Contains(l, "docker") || strings.Contains(l, "bubblewrap") {
			why = append(why, n)
		}
	}
	if len(why) > 0 {
		return strings.Join(why, "; ")
	}
	if runtime.GOOS == "windows" {
		return "galactus-node cannot isolate jobs on Windows, they always run as the helper's user"
	}
	return "the helper was started to run jobs without isolation (--mode native)"
}

// Info describes how a job that starts now would be run.
func (r *Runner) Info() Info {
	level := r.Level()
	l, err := r.choose()
	var info Info
	if err != nil {
		// What the machine could do is still worth reporting.
		info = r.launchers.auto.info()
		info.Refused = err.Error()
	} else {
		info = l.info()
	}
	info.Level = level
	info.Notes = append(append([]string{}, info.Notes...), r.notes...)
	if r.storeNote != "" && info.Isolated() {
		info.Notes = append(info.Notes, r.storeNote)
	}
	info.Unavailable = map[proto.Isolation]string{}
	for _, lv := range []proto.Isolation{proto.IsolationStandard, proto.IsolationStrong} {
		if _, err := r.launchers.get(lv); err != nil {
			info.Unavailable[lv] = err.Error()
		}
	}
	return info
}

// helperFor is where a job started by l finds the helper binary.
func (r *Runner) helperFor(l launcher) string {
	if l.info().Isolation == IsolatedContainer {
		return helperInContainer
	}
	return r.cfg.HelperPath
}

var errStrongLinuxOnly = errors.New("strong isolation needs Linux containers")
