package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// The routes in this file reach servers that run the user's projects, over
// SSH keys this process holds. Those that can take a production system or
// its data away, or redirect where deployments go, need a fresh passkey
// confirmation (requireFresh); the list is in docs/API.md under
// "Re-authentication".

// deployments returns the collaborator or answers 501.
func (s *Server) deployments(w http.ResponseWriter) core.Deployments {
	if s.deps.Deployments == nil {
		missing(w, "deployment")
		return nil
	}
	return s.deps.Deployments
}

// --------------------------------------------------------------------- keys

func (s *Server) listDeployKeys(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil {
		return
	}
	v, err := d.ListKeys(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(v))
}

func (s *Server) generateDeployKey(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil {
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		httpError(w, http.StatusBadRequest, "name is required")
		return
	}
	k, err := d.GenerateKey(r.Context(), strings.TrimSpace(in.Name))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, k)
}

func (s *Server) importDeployKey(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil {
		return
	}
	// The private key is in this body. It goes to Deployments and nowhere
	// else: not into a log line, not into an error message, not back out.
	var in struct {
		Name       string `json:"name"`
		PrivateKey string `json:"private_key"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.Name) == "" || strings.TrimSpace(in.PrivateKey) == "" {
		httpError(w, http.StatusBadRequest, "name and private_key are required")
		return
	}
	k, err := d.ImportKey(r.Context(), strings.TrimSpace(in.Name), []byte(in.PrivateKey))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, k)
}

func (s *Server) deleteDeployKey(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil || !s.requireFresh(w, r) {
		return
	}
	if err := d.DeleteKey(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// ------------------------------------------------------------------ targets

func (s *Server) listTargets(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil {
		return
	}
	v, err := d.ListTargets(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(v))
}

func validTarget(w http.ResponseWriter, t core.DeployTarget) bool {
	switch {
	case strings.TrimSpace(t.Name) == "", strings.TrimSpace(t.Host) == "", t.KeyID == "":
		httpError(w, http.StatusBadRequest, "name, host and key_id are required")
	case t.Kind != core.TargetTest && t.Kind != core.TargetProduction:
		httpError(w, http.StatusBadRequest, "kind must be test or production")
	case t.Port < 0 || t.Port > 65535:
		httpError(w, http.StatusBadRequest, "port must be between 0 and 65535")
	default:
		return true
	}
	return false
}

func (s *Server) createTarget(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil {
		return
	}
	var in core.DeployTarget
	if !readJSON(w, r, &in, false) || !validTarget(w, in) {
		return
	}
	// A body with an ID would be an update of that target, which has its own
	// route and its own guard.
	in.ID = ""
	t, err := d.PutTarget(r.Context(), in)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// updateTarget can point an existing target, production included, at another
// machine, replace the pinned host key or let agents run commands there.
func (s *Server) updateTarget(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil || !s.requireFresh(w, r) {
		return
	}
	var in core.DeployTarget
	if !readJSON(w, r, &in, false) || !validTarget(w, in) {
		return
	}
	old, err := d.GetTarget(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	// GetTarget also finds by name; the route is by ID.
	if old.ID != r.PathValue("id") {
		httpError(w, http.StatusNotFound, "no target with this id")
		return
	}
	in.ID = old.ID
	in.CreatedAt = old.CreatedAt
	t, err := d.PutTarget(r.Context(), in)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) deleteTarget(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil || !s.requireFresh(w, r) {
		return
	}
	if err := d.DeleteTarget(r.Context(), r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) checkTarget(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil {
		return
	}
	info, err := d.CheckTarget(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) targetAudit(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil {
		return
	}
	limit, ok := queryLimit(w, r)
	if !ok {
		return
	}
	v, err := d.Audit(r.Context(), r.PathValue("id"), limit)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(v))
}

// -------------------------------------------------------------- deployments

func (s *Server) listDeployments(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil {
		return
	}
	limit, ok := queryLimit(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	v, err := d.List(r.Context(), q.Get("project"), q.Get("target"), limit)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(v))
}

func (s *Server) startDeployment(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil {
		return
	}
	var in core.DeployRequest
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.ProjectID == "" || in.Target == "" {
		httpError(w, http.StatusBadRequest, "project_id and target are required")
		return
	}
	dep, err := d.Deploy(r.Context(), in)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, dep)
}

func (s *Server) getDeployment(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil {
		return
	}
	dep, err := d.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, dep)
}

// cancelDeployment answers with the deployment as it is then: still running,
// with canceling set. How it ended comes with the "deployment" topic.
func (s *Server) cancelDeployment(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil {
		return
	}
	dep, err := d.Cancel(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, dep)
}

type projectTarget struct {
	ProjectID  string `json:"project_id"`
	TargetID   string `json:"target_id"`
	SnapshotID string `json:"snapshot_id"`
}

func readProjectTarget(w http.ResponseWriter, r *http.Request) (projectTarget, bool) {
	var in projectTarget
	if !readJSON(w, r, &in, false) {
		return in, false
	}
	if in.ProjectID == "" || in.TargetID == "" {
		httpError(w, http.StatusBadRequest, "project_id and target_id are required")
		return in, false
	}
	return in, true
}

func (s *Server) rollbackDeployment(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil {
		return
	}
	in, ok := readProjectTarget(w, r)
	if !ok {
		return
	}
	dep, err := d.Rollback(r.Context(), in.ProjectID, in.TargetID, "")
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, dep)
}

// ------------------------------------------------------------------ backups

func (s *Server) listBackups(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil {
		return
	}
	q := r.URL.Query()
	project, target := q.Get("project"), q.Get("target")
	if project == "" || target == "" {
		httpError(w, http.StatusBadRequest, "project and target are required")
		return
	}
	status, err := d.BackupStatus(r.Context(), project, target)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	snaps, err := d.Snapshots(r.Context(), project, target)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Status    core.BackupStatus     `json:"status"`
		Snapshots []core.BackupSnapshot `json:"snapshots"`
	}{status, list(snaps)})
}

func (s *Server) startBackup(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil {
		return
	}
	in, ok := readProjectTarget(w, r)
	if !ok {
		return
	}
	snap, err := d.Backup(r.Context(), in.ProjectID, in.TargetID, "")
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

// restoreBackup replaces the live data of a deployment. It is a user action
// only (requirement R10.6), and of all routes the one where a forgotten,
// unlocked browser does the most damage.
func (s *Server) restoreBackup(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil || !s.requireFresh(w, r) {
		return
	}
	in, ok := readProjectTarget(w, r)
	if !ok {
		return
	}
	if in.SnapshotID == "" {
		httpError(w, http.StatusBadRequest, "snapshot_id is required")
		return
	}
	s.log.Warn("api: restoring backup", "project", in.ProjectID, "target", in.TargetID, "snapshot", in.SnapshotID, "client", s.clientIP(r))
	if err := d.Restore(r.Context(), in.ProjectID, in.TargetID, in.SnapshotID); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// --------------------------------------------------------------------- logs

// logStream writes a text/plain response piece by piece. Every piece is
// flushed, so the UI shows output as it appears, and has its own write
// deadline, so a browser that stopped reading does not pin the producer.
type logStream struct {
	w       http.ResponseWriter
	rc      *http.ResponseController
	started bool
	err     error
}

func newLogStream(w http.ResponseWriter) *logStream {
	return &logStream{w: w, rc: http.NewResponseController(w)}
}

// start sends the response head. Until then a failure can still be reported
// with a proper status code.
func (l *logStream) start() error {
	if l.started {
		return l.err
	}
	l.started = true
	h := l.w.Header()
	// Logs are whatever a build or a remote machine printed. As plain text
	// with sniffing off (nosniff is set on every API response) the browser
	// shows them and runs nothing.
	h.Set("Content-Type", "text/plain; charset=utf-8")
	// As for the event stream: no proxy may buffer or compress this.
	h.Set("Cache-Control", "no-store, no-transform")
	h.Set("X-Accel-Buffering", "no")
	l.w.WriteHeader(http.StatusOK)
	_ = l.rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
	l.err = l.rc.Flush()
	return l.err
}

func (l *logStream) Write(p []byte) (int, error) {
	if err := l.start(); err != nil {
		return 0, err
	}
	_ = l.rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
	n, err := l.w.Write(p)
	if err == nil {
		err = l.rc.Flush()
	}
	if err != nil {
		// Sticky: a producer that ignores one failed write gets the same
		// answer for every further one.
		l.err = err
	}
	return n, err
}

// end finishes a stream whose producer returned err. A stream that broke off
// after the head was sent cannot change its status any more; the connection
// is cut instead, so that the client sees a truncated response and not a
// log that looks complete.
func (s *Server) endLogStream(w http.ResponseWriter, r *http.Request, l *logStream, err error) {
	if !l.started {
		if err != nil {
			s.writeErr(w, r, err)
			return
		}
		_ = l.start()
		return
	}
	if err == nil || l.err != nil || r.Context().Err() != nil {
		return
	}
	s.log.Warn("api: log stream broke off", "path", r.URL.Path, "err", err)
	panic(http.ErrAbortHandler)
}

// streamContext ends with the request (client gone, logout) or the server.
func (s *Server) streamContext(r *http.Request) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(s.ctx, cancel)
	return ctx, func() { stop(); cancel() }
}

func (s *Server) deploymentLogs(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil {
		return
	}
	id := r.PathValue("id")
	follow := truthy(r.URL.Query().Get("follow"))
	// Looked up first so that an unknown deployment is a 404 and not an
	// empty stream.
	if _, err := d.Get(r.Context(), id); err != nil {
		s.writeErr(w, r, err)
		return
	}
	ctx, cancel := s.streamContext(r)
	defer cancel()
	l := newLogStream(w)
	if follow {
		// The head goes out at once: a deployment may print nothing for a
		// while, and the UI should know that it is connected.
		if l.start() != nil {
			return
		}
	}
	err := d.Logs(ctx, id, l, follow)
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		err = nil
	}
	s.endLogStream(w, r, l, err)
}

func (s *Server) jobLogs(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := s.streamContext(r)
	defer cancel()
	follow := truthy(r.URL.Query().Get("follow"))
	ch, err := s.deps.Nodes.Output(ctx, r.PathValue("id"), follow)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	l := newLogStream(w)
	if l.start() != nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case m, ok := <-ch:
			if !ok {
				return
			}
			// stdout and stderr in the order they arrived; state changes
			// and the exit are on GET /jobs/{id} and the "job" topic.
			if m.Output == nil || len(m.Output.Data) == 0 {
				continue
			}
			if _, err := l.Write(m.Output.Data); err != nil {
				return
			}
		}
	}
}
