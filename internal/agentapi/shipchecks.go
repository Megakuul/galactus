package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// The checks before a delivery (core.DeliveryCheck). `galactus ship`, and
// `galactus deploy` of work that was not shipped, run them one after the other
// on machines, never here, and let only a commit out that passed. Like `galactus check` they go on when the agent's call is cut
// off, and the next call waits for the same run.

const (
	shipCheckTimeout = time.Hour // for one check
	shipCheckWait    = 9 * time.Minute
	shipCheckTail    = 6000 // characters of a failed check's output
	allChecksTail    = 24000
	shipCheckStarts  = 3
)

// planner is the capability of Deps.Projects (*project.Service has it) to say
// what a delivery has to pass. Without it nothing is asked for.
type planner interface {
	PlanDelivery(ctx context.Context, projectID, checkoutID string) (core.DeliveryPlan, error)
	PlanDeploy(ctx context.Context, projectID, checkoutID, ref string) (core.DeliveryPlan, error)
}

// teller (*session.Manager has it) shows a line in the session's conversation.
type teller interface {
	Tell(ctx context.Context, sessionID, text string) error
}

// shipRun is one run of the checks for one commit.
type shipRun struct {
	key    string
	cancel context.CancelFunc
	done   chan struct{}

	mu   sync.Mutex
	now  string // what it does or waits for
	down time.Time
	// passed and failed are what ended so far. err: it could not go on.
	passed []wire.ShipCheck
	failed []string
	err    error
	told   bool // its failure was given out
}

func (s *shipRun) say(now string, down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
	if !down {
		s.down = time.Time{}
	} else if s.down.IsZero() {
		s.down = time.Now()
	}
}

func (s *shipRun) over() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// again: a run that is over is of no more use, so the checks are run anew.
func (s *shipRun) again() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err != nil || len(s.failed) > 0 && s.told
}

// stalled: no machine is there for it, for longer than patience.
func (s *shipRun) stalled(patience time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.down.IsZero() && time.Since(s.down) >= patience
}

func (s *shipRun) progress() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var parts []string
	for _, c := range s.passed {
		parts = append(parts, c.String()+" passed")
	}
	if n := len(s.failed); n > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", n))
	}
	return strings.Join(append(parts, s.now), "; ")
}

// shipPlan is what the checks of a delivery came to.
type shipPlan struct {
	commit  string
	passed  []wire.ShipCheck
	changed []string
}

// leaving is what goes out with which command.
type leaving struct {
	command string // as the agent runs it again
	deploy  bool
	ref     string // of a deployment
	wait    int64  // milliseconds, 0 for the default
	// unprepared: see core.JobRequest.
	unprepared []string
}

// passChecks runs the project's checks for the work that is about to go out.
// It returns nil after it answered the request itself: refused, or still
// running.
func (ss *session) passChecks(w http.ResponseWriter, r *http.Request, req leaving) *shipPlan {
	pl, ok := ss.srv.deps.Projects.(planner)
	if !ok {
		return &shipPlan{commit: req.ref}
	}
	look := func(ref string) (core.DeliveryPlan, error) {
		if req.deploy {
			return pl.PlanDeploy(r.Context(), ss.s.ProjectID, ss.s.Checkout(), ref)
		}
		return pl.PlanDelivery(r.Context(), ss.s.ProjectID, ss.s.Checkout())
	}
	refuse := func(code, format string, args ...any) *shipPlan {
		status := http.StatusBadRequest
		if code == wire.CodeRunning {
			status = http.StatusConflict
		}
		writeErr(w, status, code, fmt.Sprintf(format, args...))
		return nil
	}
	plan, err := look(req.ref)
	if err != nil {
		writeCoreErr(w, err)
		return nil
	}
	out := &shipPlan{commit: plan.Commit, changed: plan.Changed}
	checks := slices.DeleteFunc(slices.Clone(plan.Checks), func(c core.ProjectCheck) bool { return !c.Applies })
	if plan.Nothing || len(checks) == 0 {
		return out
	}
	if plan.Elsewhere {
		return refuse(wire.CodeBadRequest, "not deployed: commit %.12s is not on the default branch, so the checks of this project have to pass first, and they run on the working tree, which is on another commit. Check it out and deploy again, or ship it", plan.Commit)
	}
	if plan.Uncommitted > 0 {
		return refuse(wire.CodeBadRequest, "not delivered: %d path(s) of the working tree are not committed, and the checks of this project run on the working tree. Commit what belongs to the work and remove or ignore the rest (git status), then run `%s` again", plan.Uncommitted, req.command)
	}
	key := shipKey(plan.Commit, checks)
	defer ss.enter()()

	ss.mu.Lock()
	run := ss.shipping
	if run != nil && run.key != key {
		run.cancel()
	}
	if run == nil || run.key != key || run.over() && run.again() {
		ctx, cancel := context.WithCancel(ss.ctx)
		run = &shipRun{key: key, cancel: cancel, done: make(chan struct{}), now: "starting"}
		ss.shipping = run
		go ss.runShipChecks(ctx, run, checks, req.unprepared)
	}
	ss.mu.Unlock()

	wait := shipCheckWait
	if req.wait > 0 {
		wait = min(time.Duration(req.wait)*time.Millisecond, maxCheckWait)
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	tick := time.NewTicker(ss.srv.shipLook)
	defer tick.Stop()
	for !run.over() {
		stalled, late := run.stalled(ss.srv.shipPatience), false
		if !stalled {
			select {
			case <-run.done:
			case <-tick.C:
			case <-deadline.C:
				late = true
			case <-r.Context().Done():
				return nil
			}
		}
		switch {
		case run.over():
		case stalled:
			return refuse(wire.CodeRunning, "not delivered yet: %s. It waits for a machine; run `%s` again to go on waiting, and do what does not depend on it meanwhile. If nothing else is left, say in your last message which machine is missing", run.progress(), req.command)
		case late:
			return refuse(wire.CodeRunning, "not delivered yet, the checks still run: %s. Run `%s` again to wait for them; do not change the working tree meanwhile", run.progress(), req.command)
		}
	}
	run.mu.Lock()
	run.told = true
	failed, passed, err := run.failed, run.passed, run.err
	run.mu.Unlock()
	switch {
	case err != nil:
		if errors.Is(err, context.Canceled) {
			return refuse(wire.CodeRunning, "not delivered: the checks were interrupted. Run `%s` again", req.command)
		}
		writeCoreErr(w, fmt.Errorf("not delivered: the checks could not run: %w", err))
		return nil
	case len(failed) > 0:
		return refuse(wire.CodeBadRequest, "not delivered: %d of %d check(s) failed.\n\n%s\n\nFix the cause, commit, and run `%s` again. Do not switch off or weaken a check to get through: they are the user's. If a check itself is wrong for this project, ask the user (galactus ask --no-wait)",
			len(failed), len(checks), clipTail(strings.Join(failed, "\n\n"), allChecksTail), req.command)
	}
	// What passed must be what goes out.
	now, err := look(plan.Commit)
	if err != nil {
		writeCoreErr(w, err)
		return nil
	}
	if shipKey(now.Commit, slices.DeleteFunc(slices.Clone(now.Checks), func(c core.ProjectCheck) bool { return !c.Applies })) != key || now.Uncommitted > 0 || now.Elsewhere {
		return refuse(wire.CodeBadRequest, "not delivered: the work changed while its checks ran. Run `%s` again, and leave the working tree alone until it is done", req.command)
	}
	out.passed = passed
	return out
}

func shipKey(commit string, checks []core.ProjectCheck) string {
	b, _ := json.Marshal(checks)
	return commit + string(b)
}

// tellChanged tells the user that work that went out changed the project's checks.
func (ss *session) tellChanged(ctx context.Context, changed []string) {
	if len(changed) == 0 {
		return
	}
	if t, ok := ss.checked().(teller); ok {
		_ = t.Tell(context.WithoutCancel(ctx), ss.s.ID, "The work that just went out changed the project's checks: "+strings.Join(changed, "; "))
	}
}

func (ss *session) runShipChecks(ctx context.Context, run *shipRun, checks []core.ProjectCheck, unprepared []string) {
	defer close(run.done)
	defer run.cancel()
	for _, c := range checks {
		began := time.Now()
		node, exit, tail, err := ss.runShipCheck(ctx, run, c.DeliveryCheck, unprepared)
		run.mu.Lock()
		done := wire.ShipCheck{Name: c.Name, Node: node, Seconds: int(time.Since(began).Seconds())}
		switch {
		case ctx.Err() != nil:
			run.err = context.Canceled
		case err != nil:
			run.err = fmt.Errorf("%s: %w", c.Name, err)
		case exit.ExitCode == 0 && exit.Error == "" && exit.Reason == "":
			run.passed = append(run.passed, done)
		default:
			why := fmt.Sprintf("exit code %d", exit.ExitCode)
			if exit.Error != "" {
				why = exit.Error
			} else if exit.Reason != "" {
				why += ", " + exit.Reason
			}
			text := fmt.Sprintf("--- %s: %s\n$ %s\n%s", done, why, c.Run, strings.TrimSpace(tail))
			if ss.srv.deps.Tests != nil {
				if known := ss.srv.deps.Tests.Known(ctx, ss.s.ProjectID, ss.nodeID(node), tail); known != "" {
					text += "\n\ngalactus: " + known
				}
			}
			run.failed = append(run.failed, text)
		}
		stop := run.err != nil
		run.mu.Unlock()
		if stop {
			return
		}
	}
}

// shipOS picks the system a check runs on. Without a wish that is Linux, then
// macOS: the same work must not pass or fail with whichever machine is free.
// ok is false when no machine of it is on.
func shipOS(nodes []core.Node, want string, unprepared []string, now time.Time) (os string, ok bool) {
	wants := []string{want}
	if want == "" {
		wants = []string{"linux", "darwin"}
	}
	for _, os := range wants {
		for _, n := range nodes {
			if n.Capabilities.OS == os && unavailable(n, now) == "" && (want != "" || !slices.Contains(unprepared, platform(n))) {
				return os, true
			}
		}
	}
	return "", false
}

func shipArgv(os, run string) []string {
	if os == "windows" {
		return []string{"cmd", "/c", run}
	}
	return []string{"sh", "-c", run}
}

func noMachine(nodes []core.Node, c core.DeliveryCheck, now time.Time) string {
	what := map[string]string{"": "Linux machine or Mac that has this project's toolchain", "linux": "Linux machine", "darwin": "Mac", "windows": "Windows machine"}[c.OS]
	var have []string
	for _, n := range nodes {
		why := unavailable(n, now)
		if why == "" {
			why = platform(n)
		}
		have = append(have, n.Name+": "+why)
	}
	if len(have) == 0 {
		have = []string{"none is enrolled"}
	}
	return fmt.Sprintf("%s waits, because no %s is on (%s)", c.Name, what, strings.Join(have, "; "))
}

// runShipCheck runs one check until it ended by itself. err is only for what
// says nothing about the work.
func (ss *session) runShipCheck(ctx context.Context, run *shipRun, c core.DeliveryCheck, unprepared []string) (node string, exit proto.JobExit, tail string, err error) {
	jr := core.JobRequest{ProjectID: ss.s.ProjectID, SessionID: ss.s.ID, Dir: ss.dir, Toolchain: proto.ToolchainAuto, Unprepared: unprepared, TimeoutSec: int(shipCheckTimeout.Seconds())}
	reruns, starts := 0, 0
	for ctx.Err() == nil {
		nodes, err := ss.nodes().List(ctx)
		if err != nil {
			return "", exit, "", err
		}
		os, ok := shipOS(nodes, c.OS, unprepared, time.Now())
		if !ok {
			run.say(noMachine(nodes, c, time.Now()), true)
			pause(ctx, ss.srv.shipLook)
			continue
		}
		jr.Needs.OS, jr.Argv = os, shipArgv(os, c.Run)
		h, entry, err := ss.placeShipCheck(ctx, run, c, jr)
		switch {
		case ctx.Err() != nil:
			return "", exit, "", ctx.Err()
		case errors.Is(err, context.Canceled):
			continue // the machines changed while it was queued
		case errors.Is(err, core.ErrNoCapacity):
			run.say(fmt.Sprintf("%s waits, because no machine that is on can take it: %v", c.Name, err), true)
			pause(ctx, ss.srv.shipLook)
			continue
		case err != nil:
			if starts++; starts >= shipCheckStarts {
				return "", exit, "", err
			}
			pause(ctx, ss.srv.shipLook)
			continue
		}
		node = entry.nodeName
		run.say(fmt.Sprintf("%s runs on %s since %s", c.Name, node, time.Now().UTC().Format("15:04 UTC")), false)
		exit, tail = ss.followShipCheck(ctx, h, entry)
		if ctx.Err() != nil {
			return node, exit, tail, ctx.Err()
		}
		if reruns++; reruns > ss.srv.jobReruns {
			return node, exit, tail, nil
		}
		// Ended by a restart of the machine's helper or a lost machine: that
		// says nothing about the work.
		if exit.Reason != core.JobReasonShutdown && ss.runAgain(&jr.Needs, &exit) == "" {
			return node, exit, tail, nil
		}
	}
	return node, exit, tail, ctx.Err()
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// placeShipCheck waits for a machine. It ends with context.Canceled when none
// of the system asked for is on any more.
func (ss *session) placeShipCheck(ctx context.Context, run *shipRun, c core.DeliveryCheck, jr core.JobRequest) (core.JobHandle, *jobEntry, error) {
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	since := time.Now()
	run.say(c.Name+" is being placed on a machine", false)
	go func() {
		for {
			pause(pctx, ss.srv.shipLook)
			if pctx.Err() != nil {
				return
			}
			nodes, err := ss.nodes().List(pctx)
			if err != nil {
				continue
			}
			if _, ok := shipOS(nodes, jr.Needs.OS, nil, time.Now()); !ok {
				cancel()
				return
			}
			if why := ss.queueExplanation(jr, since); pctx.Err() == nil {
				run.say(c.Name+" is queued: "+why, false)
			}
		}
	}()
	h, err := ss.srv.deps.Nodes.Run(pctx, jr)
	if err != nil {
		return nil, nil, err
	}
	job := h.Job()
	entry := &jobEntry{id: job.ID, nodeName: job.NodeID, job: job, handle: h}
	if n, err := ss.nodes().Get(ctx, job.NodeID); err == nil && n.Name != "" {
		entry.nodeName = n.Name
	}
	ss.addJob(entry)
	return h, entry, nil
}

func (ss *session) followShipCheck(ctx context.Context, h core.JobHandle, entry *jobEntry) (exit proto.JobExit, tail string) {
	stop := context.AfterFunc(ctx, func() {
		if !ss.srv.stopping.Load() {
			entry.cancel()
		}
	})
	defer stop()
	var out []byte
	ended := false
	for msg := range h.Output() {
		switch {
		case msg.State != nil:
			if !msg.State.Notice {
				entry.setState(phaseState(msg.State.Phase))
			}
		case msg.Output != nil:
			if out = append(out, msg.Output.Data...); len(out) > 4*shipCheckTail {
				out = slices.Clone(out[len(out)-2*shipCheckTail:])
			}
		case msg.Exit != nil:
			exit, ended = *msg.Exit, true
		}
	}
	if !ended {
		var err error
		if exit, err = h.Wait(context.WithoutCancel(ctx)); err != nil {
			exit = proto.JobExit{ExitCode: -1, Error: err.Error()}
		}
	}
	entry.end(&exit)
	return exit, clipTail(strings.ToValidUTF8(string(out), "?"), shipCheckTail)
}

// clipTail keeps the end of a text, where a failure is told.
func clipTail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "[...]" + strings.ToValidUTF8(s[len(s)-n:], "")
}
