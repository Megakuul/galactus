package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/deploysetup"
)

// The routes in this file and in cluster.go reach servers that run the user's
// projects, over SSH keys this process holds. Those that can take a service or
// its data away need a fresh passkey confirmation (requireFresh); the list is
// in docs/API.md under "Re-authentication".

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
	v, err := d.List(r.Context(), q.Get("project"), q.Get("cluster"), limit)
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
	if in.ProjectID == "" || in.Cluster == "" {
		httpError(w, http.StatusBadRequest, "project_id and cluster are required")
		return
	}
	// A project that does not say what it runs gets a session that sees to
	// it and deploys. Who may not drive agents is told what is missing.
	var out deploysetup.Result
	var err error
	if s.sandboxed(currentUser(r)) == nil {
		out, err = s.deploySetup.Deploy(r.Context(), in)
	} else {
		var dep core.Deployment
		dep, err = d.Deploy(r.Context(), in)
		out.Deployment = &dep
	}
	if missing := (*core.MissingSecretsError)(nil); errors.As(err, &missing) {
		// The console asks for them and deploys then.
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "missing_secrets": missing.Names})
		return
	}
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if out.Session != nil {
		if out.Started {
			s.bind(r, out.Session.ID)
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"session": out.Session})
		return
	}
	writeJSON(w, http.StatusOK, out.Deployment)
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

type projectCluster struct {
	ProjectID string `json:"project_id"`
	ClusterID string `json:"cluster_id"`
}

func readProjectCluster(w http.ResponseWriter, r *http.Request) (projectCluster, bool) {
	var in projectCluster
	if !readJSON(w, r, &in, false) {
		return in, false
	}
	if in.ProjectID == "" || in.ClusterID == "" {
		httpError(w, http.StatusBadRequest, "project_id and cluster_id are required")
		return in, false
	}
	return in, true
}

func (s *Server) rollbackDeployment(w http.ResponseWriter, r *http.Request) {
	d := s.deployments(w)
	if d == nil {
		return
	}
	in, ok := readProjectCluster(w, r)
	if !ok {
		return
	}
	dep, err := d.Rollback(r.Context(), in.ProjectID, in.ClusterID, "")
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
	project, cluster := q.Get("project"), q.Get("cluster")
	if project == "" || cluster == "" {
		httpError(w, http.StatusBadRequest, "project and cluster are required")
		return
	}
	status, err := d.BackupStatus(r.Context(), project, cluster)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	snaps, err := d.Snapshots(r.Context(), project, cluster)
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
	in, ok := readProjectCluster(w, r)
	if !ok {
		return
	}
	snap, err := d.Backup(r.Context(), in.ProjectID, in.ClusterID, "")
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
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
