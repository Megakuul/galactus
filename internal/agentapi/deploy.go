package agentapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// Deployments (requirement R10). A session may act on every target, but only
// for its own project, and always under its own ID so the audit log names
// it. What stays with the user is not reachable from here at all: restore,
// keys, registering or changing targets, host-key pins, and deploying to
// production without the preceding backup.

const deployOff = "deployments are not available on this control plane"

// deployments returns the service, or nil after answering that there is none.
func (ss *session) deployments(w http.ResponseWriter) core.Deployments {
	if ss.srv.deps.Deployments == nil {
		writeUnavailable(w, deployOff)
		return nil
	}
	return ss.srv.deps.Deployments
}

// target resolves a target name. ok is false after the error was written.
func (ss *session) target(w http.ResponseWriter, r *http.Request, d core.Deployments, name string) (core.DeployTarget, bool) {
	t, err := d.GetTarget(r.Context(), name)
	if err != nil {
		if errors.Is(err, core.ErrNotFound) {
			writeErr(w, http.StatusNotFound, wire.CodeNotFound, "no deployment target "+strconv.Quote(name)+" (see galactus targets)")
		} else {
			writeCoreErr(w, err)
		}
		return core.DeployTarget{}, false
	}
	return t, true
}

// hostKeyAdvice follows every core.ErrHostKeyChanged an agent sees.
const hostKeyAdvice = "The server now identifies itself with another SSH key than the one the user confirmed: it was reinstalled, or the connection is being intercepted. Nothing was done on it. Only the user can check that and re-pin the key; report it with galactus ask --no-wait (target name and what you were doing) and do not retry"

// outcome reads a deployment's end more finely than its state does, from
// core.Deployment.Outcome. Records written before that field existed carry
// the distinction only in the error text, which internal/deploy worded as
// matched below.
func outcome(d core.Deployment) string {
	switch d.State {
	case core.DeployLive:
		return wire.OutcomeLive
	case core.DeployRolledBack:
		return wire.OutcomeRolledBack
	case core.DeployCanceled:
		return wire.OutcomeCanceled
	case core.DeployFailed:
		switch d.Outcome {
		case "unchanged":
			return wire.OutcomeFailed
		case "reverted":
			return wire.OutcomeReverted
		case "unknown":
			return wire.OutcomeAttention
		case "":
		default:
			// An outcome this side does not know yet: assume the worst.
			return wire.OutcomeAttention
		}
		e := d.Error
		switch {
		case strings.Contains(e, "needs attention"), strings.Contains(e, "check the target"),
			strings.Contains(e, "unverified"), strings.Contains(e, "could not be verified"):
			return wire.OutcomeAttention
		case strings.Contains(e, "runs the previous system"):
			return wire.OutcomeReverted
		}
		return wire.OutcomeFailed
	}
	return wire.OutcomeRunning
}

func (ss *session) deploymentView(d core.Deployment, targets map[string]core.DeployTarget) wire.DeploymentView {
	t := targets[d.TargetID]
	name := t.Name
	if name == "" {
		name = d.TargetID
	}
	return wire.DeploymentView{
		Deployment:    d,
		TargetName:    name,
		TargetKind:    t.Kind,
		Outcome:       outcome(d),
		TargetOutcome: d.Outcome,
		ByThisSession: d.SessionID != "" && d.SessionID == ss.s.ID,
	}
}

func targetMap(ctx context.Context, d core.Deployments) map[string]core.DeployTarget {
	m := map[string]core.DeployTarget{}
	if ts, err := d.ListTargets(ctx); err == nil {
		for _, t := range ts {
			m[t.ID] = t
		}
	}
	return m
}

// ---------------------------------------------------------------- targets

func (ss *session) handleTargets(w http.ResponseWriter, r *http.Request) {
	d := ss.deployments(w)
	if d == nil {
		return
	}
	targets, err := d.ListTargets(r.Context())
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	check := r.URL.Query().Get("check") != "0"
	// Probing goes over SSH, one connection per target; a dead server must
	// not hold up the listing for long.
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	tm := map[string]core.DeployTarget{}
	for _, t := range targets {
		tm[t.ID] = t
	}
	views := make([]wire.TargetView, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Go(func() { views[i] = ss.targetView(ctx, d, t, tm, check) })
	}
	wg.Wait()
	slices.SortFunc(views, func(a, b wire.TargetView) int { return strings.Compare(a.Name, b.Name) })
	writeJSON(w, views)
}

func (ss *session) targetView(ctx context.Context, d core.Deployments, t core.DeployTarget, tm map[string]core.DeployTarget, check bool) wire.TargetView {
	v := wire.TargetView{Name: t.Name, Kind: t.Kind, Host: t.Host, AllowExec: t.AllowExec, Ready: t.HostKey != ""}
	if t.Port != 0 && t.Port != 22 {
		v.Host += ":" + strconv.Itoa(t.Port)
	}
	if deps, err := d.List(ctx, ss.s.ProjectID, t.ID, 20); err == nil {
		for i, dep := range deps {
			if dep.ProjectID != ss.s.ProjectID {
				continue
			}
			if v.Current == nil && (dep.State == core.DeployLive || dep.State == core.DeployRolledBack) {
				dv := ss.deploymentView(dep, tm)
				v.Current = &dv
				break
			}
			if i == 0 {
				dv := ss.deploymentView(dep, tm)
				v.Last = &dv
			}
		}
	}
	// A target without a pinned host key is never contacted from here: the
	// first contact pins the key, and that is the user's step.
	if !check || !v.Ready {
		return v
	}
	v.Checked = true
	info, err := d.CheckTarget(ctx, t.ID)
	if errors.Is(err, core.ErrHostKeyChanged) {
		v.HostKeyChanged = true
		v.Error = err.Error() + ". " + hostKeyAdvice
		return v
	}
	if err != nil {
		v.Error = err.Error()
		return v
	}
	v.Reachable, v.Error, v.NixOSVersion, v.System = info.Reachable, info.Error, info.NixOSVersion, info.System
	if v.Current != nil {
		if bs, err := d.BackupStatus(ctx, ss.s.ProjectID, t.ID); err == nil {
			v.Backup = &bs
		}
	}
	return v
}

// ---------------------------------------------------------------- deploy

func (ss *session) handleDeploy(w http.ResponseWriter, r *http.Request) {
	var req wire.DeployRequest
	if !decodeBody(w, r, &req) {
		return
	}
	d := ss.deployments(w)
	if d == nil {
		return
	}
	t, ok := ss.target(w, r, d, req.Target)
	if !ok {
		return
	}
	defer ss.enter()()
	// SkipBackup stays false: a session cannot deploy to production without
	// the backup before it.
	dep, err := d.Deploy(r.Context(), core.DeployRequest{
		ProjectID: ss.s.ProjectID,
		SessionID: ss.s.ID,
		Target:    t.ID,
		Ref:       req.Ref,
		FlakeAttr: req.FlakeAttr,
	})
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, ss.deploymentView(dep, map[string]core.DeployTarget{t.ID: t}))
}

func (ss *session) handleRollback(w http.ResponseWriter, r *http.Request) {
	d := ss.deployments(w)
	if d == nil {
		return
	}
	t, ok := ss.target(w, r, d, r.PathValue("target"))
	if !ok {
		return
	}
	defer ss.enter()()
	dep, err := d.Rollback(r.Context(), ss.s.ProjectID, t.ID, ss.s.ID)
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, ss.deploymentView(dep, map[string]core.DeployTarget{t.ID: t}))
}

func (ss *session) handleDeployments(w http.ResponseWriter, r *http.Request) {
	d := ss.deployments(w)
	if d == nil {
		return
	}
	q := r.URL.Query()
	targetID := ""
	if name := q.Get("target"); name != "" {
		t, ok := ss.target(w, r, d, name)
		if !ok {
			return
		}
		targetID = t.ID
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 20
	}
	deps, err := d.List(r.Context(), ss.s.ProjectID, targetID, limit)
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	tm := targetMap(r.Context(), d)
	out := []wire.DeploymentView{}
	for _, dep := range deps {
		if dep.ProjectID == ss.s.ProjectID {
			out = append(out, ss.deploymentView(dep, tm))
		}
	}
	writeJSON(w, out)
}

// deployment resolves {id}, which may be "latest", to a deployment of this
// session's project. Another project's deployment is reported as missing.
func (ss *session) deployment(w http.ResponseWriter, r *http.Request, d core.Deployments) (core.Deployment, bool) {
	id := r.PathValue("id")
	if id == "latest" {
		targetID := ""
		if name := r.URL.Query().Get("target"); name != "" {
			t, ok := ss.target(w, r, d, name)
			if !ok {
				return core.Deployment{}, false
			}
			targetID = t.ID
		}
		deps, err := d.List(r.Context(), ss.s.ProjectID, targetID, 1)
		if err != nil {
			writeCoreErr(w, err)
			return core.Deployment{}, false
		}
		if len(deps) == 0 || deps[0].ProjectID != ss.s.ProjectID {
			writeErr(w, http.StatusNotFound, wire.CodeNotFound, "this project has not been deployed there yet (see galactus targets)")
			return core.Deployment{}, false
		}
		return deps[0], true
	}
	dep, err := d.Get(r.Context(), id)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		writeCoreErr(w, err)
		return core.Deployment{}, false
	}
	if err != nil || dep.ProjectID != ss.s.ProjectID {
		writeErr(w, http.StatusNotFound, wire.CodeNotFound, "no deployment "+id+" of this project (see galactus deployments)")
		return core.Deployment{}, false
	}
	return dep, true
}

func (ss *session) handleDeployment(w http.ResponseWriter, r *http.Request) {
	d := ss.deployments(w)
	if d == nil {
		return
	}
	dep, ok := ss.deployment(w, r, d)
	if !ok {
		return
	}
	writeJSON(w, ss.deploymentView(dep, targetMap(r.Context(), d)))
}

// flushWriter pushes every write to the client, so a followed log is live.
type flushWriter struct {
	w  io.Writer
	rc *http.ResponseController
}

func (f flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err == nil {
		err = f.rc.Flush()
	}
	return n, err
}

func (ss *session) handleDeploymentLogs(w http.ResponseWriter, r *http.Request) {
	d := ss.deployments(w)
	if d == nil {
		return
	}
	dep, ok := ss.deployment(w, r, d)
	if !ok {
		return
	}
	follow := r.URL.Query().Get("follow") == "1"
	if follow {
		defer ss.enter()()
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	fw := flushWriter{w, http.NewResponseController(w)}
	_ = fw.rc.Flush()
	// The status line is out; an error can only end the stream. The client
	// reads the deployment afterwards and reports from that.
	_ = d.Logs(r.Context(), dep.ID, fw, follow)
}

// ---------------------------------------------------------------- exec

func (ss *session) handleExec(w http.ResponseWriter, r *http.Request) {
	var req wire.ExecRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if len(req.Argv) == 0 || req.Argv[0] == "" {
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, "no command given")
		return
	}
	d := ss.deployments(w)
	if d == nil {
		return
	}
	t, ok := ss.target(w, r, d, r.PathValue("target"))
	if !ok {
		return
	}
	sc, done, ok := ss.upgrade(w, r)
	if !ok {
		return
	}
	defer done()

	ctx, cancel := context.WithCancel(ss.ctx)
	defer cancel()
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		// The remote command ends with the client: nothing else would stop
		// it, and its output has nowhere to go.
		defer cancel()
		defer pw.Close()
		for {
			typ, p, err := wire.ReadFrame(sc.br)
			if err != nil {
				return
			}
			switch typ {
			case wire.FrameStdin:
				if _, err := pw.Write(p); err != nil {
					return
				}
			case wire.FrameStdinEOF:
				pw.Close()
			case wire.FrameCancel:
				cancel()
			}
		}
	}()

	// The decision whether this session may run commands there is made, and
	// recorded, by Deployments.
	code, err := d.Exec(ctx, t.ID, ss.s.ID, req.Argv, pr, frameWriter{sc, wire.FrameStdout}, frameWriter{sc, wire.FrameStderr})
	switch {
	case errors.Is(err, core.ErrForbidden):
		sc.sendJSON(wire.FrameError, wire.Error{Code: wire.CodeForbidden, Message: "target " + t.Name + " does not allow remote commands for agents (" + string(t.Kind) + " target; only the user can change that). The logs of your deployments are available: galactus deploy-logs"})
	case err != nil:
		_, we := coreErr(err)
		we.Message = "could not run the command on " + t.Name + ": " + we.Message
		sc.sendJSON(wire.FrameError, we)
	default:
		sc.sendJSON(wire.FrameExit, proto.JobExit{ExitCode: code})
	}
}

// ---------------------------------------------------------------- backups

func (ss *session) handleBackups(w http.ResponseWriter, r *http.Request) {
	d := ss.deployments(w)
	if d == nil {
		return
	}
	t, ok := ss.target(w, r, d, r.PathValue("target"))
	if !ok {
		return
	}
	st, err := d.BackupStatus(r.Context(), ss.s.ProjectID, t.ID)
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	out := wire.Backups{Status: st, Snapshots: []core.BackupSnapshot{}}
	if snaps, err := d.Snapshots(r.Context(), ss.s.ProjectID, t.ID); err == nil {
		out.Snapshots = append(out.Snapshots, snaps...)
	} else if out.Status.LastError == "" {
		out.Status.LastError = "the snapshots could not be listed: " + err.Error()
	}
	writeJSON(w, out)
}

func (ss *session) handleBackup(w http.ResponseWriter, r *http.Request) {
	d := ss.deployments(w)
	if d == nil {
		return
	}
	t, ok := ss.target(w, r, d, r.PathValue("target"))
	if !ok {
		return
	}
	defer ss.enter()()
	snap, err := d.Backup(r.Context(), ss.s.ProjectID, t.ID, ss.s.ID)
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, snap)
}
