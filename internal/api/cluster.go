package api

import (
	"net/http"
	"strconv"

	"github.com/megakuul/galactus/internal/core"
)

// The routes in this file are the user's side of the production cluster
// (docs/cluster.md). Projects deploy to it through /deployments, with the
// target "cluster". What gives a server away or loses data needs a fresh
// passkey confirmation.

func (s *Server) cluster(w http.ResponseWriter) core.Cluster {
	if s.deps.Cluster == nil {
		missing(w, "the production cluster")
		return nil
	}
	return s.deps.Cluster
}

// clusterDo answers a request that has no other result than its error.
func (s *Server) clusterDo(w http.ResponseWriter, r *http.Request, fresh bool, do func(c core.Cluster, id string) error) {
	c := s.cluster(w)
	if c == nil || (fresh && !s.requireFresh(w, r)) {
		return
	}
	if err := do(c, r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) clusterState(w http.ResponseWriter, r *http.Request) {
	c := s.cluster(w)
	if c == nil {
		return
	}
	v, err := c.ClusterState(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	v.Machines, v.Services = list(v.Machines), list(v.Services)
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) joinCluster(w http.ResponseWriter, r *http.Request) {
	c := s.cluster(w)
	if c == nil || !s.requireFresh(w, r) {
		return
	}
	var in core.ClusterJoin
	if !readJSON(w, r, &in, false) {
		return
	}
	m, err := c.JoinCluster(r.Context(), in)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) drainMachine(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Drain bool `json:"drain"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	s.clusterDo(w, r, false, func(c core.Cluster, id string) error { return c.DrainMachine(r.Context(), id, in.Drain) })
}

func (s *Server) removeMachine(w http.ResponseWriter, r *http.Request) {
	s.clusterDo(w, r, true, func(c core.Cluster, id string) error { return c.RemoveMachine(r.Context(), id) })
}

func (s *Server) removeService(w http.ResponseWriter, r *http.Request) {
	s.clusterDo(w, r, true, func(c core.Cluster, id string) error { return c.RemoveService(r.Context(), id) })
}

func (s *Server) moveService(w http.ResponseWriter, r *http.Request) {
	var in core.MoveRequest
	if !readJSON(w, r, &in, false) {
		return
	}
	// With a backup, what was written since is given up.
	s.clusterDo(w, r, in.FromBackup, func(c core.Cluster, id string) error { return c.MoveService(r.Context(), id, in) })
}

func (s *Server) serviceLogs(w http.ResponseWriter, r *http.Request) {
	c := s.cluster(w)
	if c == nil {
		return
	}
	ctx, cancel := s.streamContext(r)
	defer cancel()
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	l := newLogStream(w)
	s.endLogStream(w, r, l, c.ServiceLogs(ctx, r.PathValue("id"), lines, l))
}

func (s *Server) serviceSnapshots(w http.ResponseWriter, r *http.Request) {
	c := s.cluster(w)
	if c == nil {
		return
	}
	v, err := c.ServiceSnapshots(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list(v))
}

func (s *Server) restoreService(w http.ResponseWriter, r *http.Request) {
	c := s.cluster(w)
	if c == nil || !s.requireFresh(w, r) {
		return
	}
	var in struct {
		SnapshotID string `json:"snapshot_id"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	s.clusterDo(w, r, false, func(c core.Cluster, id string) error {
		return c.RestoreService(r.Context(), id, in.SnapshotID)
	})
}
