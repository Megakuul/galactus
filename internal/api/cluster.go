package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// The routes in this file are the user's side of the clusters
// (docs/cluster.md). Projects deploy to one through /deployments. What gives a
// server away or loses data needs a fresh passkey confirmation.

func (s *Server) clusters(w http.ResponseWriter) core.Clusters {
	if s.deps.Clusters == nil {
		missing(w, "clusters")
		return nil
	}
	return s.deps.Clusters
}

// clusterDo answers a request that has no other result than its error.
func (s *Server) clusterDo(w http.ResponseWriter, r *http.Request, fresh bool, do func(c core.Clusters, id string) error) {
	c := s.clusters(w)
	if c == nil || (fresh && !s.requireFresh(w, r)) {
		return
	}
	if err := do(c, r.PathValue("id")); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (s *Server) listClusters(w http.ResponseWriter, r *http.Request) {
	c := s.clusters(w)
	if c == nil {
		return
	}
	v, err := c.Clusters(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	for i := range v {
		v[i].Machines, v[i].Services, v[i].Leftovers, v[i].Secrets = list(v[i].Machines), list(v[i].Services), list(v[i].Leftovers), list(v[i].Secrets)
	}
	writeJSON(w, http.StatusOK, list(v))
}

func (s *Server) clusterDNS(w http.ResponseWriter, r *http.Request) {
	c := s.clusters(w)
	if c == nil {
		return
	}
	v, err := c.ClusterDNS(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	v.Records, v.Domains = list(v.Records), list(v.Domains)
	for i := range v.Domains {
		v.Domains[i].Records, v.Domains[i].Others = list(v.Domains[i].Records), list(v.Domains[i].Others)
	}
	writeJSON(w, http.StatusOK, v)
}

// nameCluster answers a request whose body is a name with the cluster that do
// gave it to.
func (s *Server) nameCluster(w http.ResponseWriter, r *http.Request, do func(c core.Clusters, name string) (core.Cluster, error)) {
	c := s.clusters(w)
	if c == nil {
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	v, err := do(c, strings.TrimSpace(in.Name))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) createCluster(w http.ResponseWriter, r *http.Request) {
	s.nameCluster(w, r, func(c core.Clusters, name string) (core.Cluster, error) { return c.CreateCluster(r.Context(), name) })
}

func (s *Server) renameCluster(w http.ResponseWriter, r *http.Request) {
	s.nameCluster(w, r, func(c core.Clusters, name string) (core.Cluster, error) {
		return c.RenameCluster(r.Context(), r.PathValue("id"), name)
	})
}

// setClusterDomain needs a confirmation: whoever has the domain gets the
// logins to what is behind it.
func (s *Server) setClusterDomain(w http.ResponseWriter, r *http.Request) {
	c := s.clusters(w)
	if c == nil || !s.requireFresh(w, r) {
		return
	}
	var in struct {
		Domain string `json:"domain"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	v, err := c.SetClusterDomain(r.Context(), r.PathValue("id"), in.Domain)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// deleteCluster needs no confirmation: only an empty cluster can go.
func (s *Server) deleteCluster(w http.ResponseWriter, r *http.Request) {
	s.clusterDo(w, r, false, func(c core.Clusters, id string) error { return c.DeleteCluster(r.Context(), id) })
}

func (s *Server) clusterAudit(w http.ResponseWriter, r *http.Request) {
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

func (s *Server) joinCluster(w http.ResponseWriter, r *http.Request) {
	c := s.clusters(w)
	if c == nil || !s.requireFresh(w, r) {
		return
	}
	var in core.ClusterJoin
	if !readJSON(w, r, &in, false) {
		return
	}
	in.ClusterID = r.PathValue("id")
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
	s.clusterDo(w, r, false, func(c core.Clusters, id string) error { return c.DrainMachine(r.Context(), id, in.Drain) })
}

func (s *Server) setUpUpdates(w http.ResponseWriter, r *http.Request) {
	s.clusterDo(w, r, false, func(c core.Clusters, id string) error { return c.SetUpUpdates(r.Context(), id) })
}

func (s *Server) removeMachine(w http.ResponseWriter, r *http.Request) {
	s.clusterDo(w, r, true, func(c core.Clusters, id string) error { return c.RemoveMachine(r.Context(), id) })
}

func (s *Server) removeService(w http.ResponseWriter, r *http.Request) {
	s.clusterDo(w, r, true, func(c core.Clusters, id string) error { return c.RemoveService(r.Context(), id) })
}

func (s *Server) deleteLeftover(w http.ResponseWriter, r *http.Request) {
	s.clusterDo(w, r, true, func(c core.Clusters, id string) error { return c.DeleteLeftover(r.Context(), id) })
}

func (s *Server) publishService(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Public bool `json:"public"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	// Closing it again takes nothing from anyone but strangers.
	s.clusterDo(w, r, in.Public, func(c core.Clusters, id string) error { return c.PublishService(r.Context(), id, in.Public) })
}

func (s *Server) setFailover(w http.ResponseWriter, r *http.Request) {
	var in core.Failover
	if !readJSON(w, r, &in, false) {
		return
	}
	// Waiting loses nothing.
	s.clusterDo(w, r, in != (core.Failover{}), func(c core.Clusters, id string) error { return c.SetFailover(r.Context(), id, in) })
}

// setClusterDNS needs a confirmation: with it Galactus changes where the user's
// domains lead.
func (s *Server) setClusterDNS(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Provider string `json:"provider"` // "" ends it
		Token    string `json:"token"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	s.clusterDo(w, r, in.Provider != "", func(c core.Clusters, id string) error {
		return c.SetClusterDNS(r.Context(), id, in.Provider, in.Token)
	})
}

// setSecrets answers without the values, like everything else.
func (s *Server) setSecrets(w http.ResponseWriter, r *http.Request) {
	c := s.clusters(w)
	if c == nil || !s.requireFresh(w, r) {
		return
	}
	var in struct {
		Values map[string]string `json:"values"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	s.clusterDo(w, r, false, func(c core.Clusters, id string) error {
		return c.SetSecrets(r.Context(), id, r.PathValue("project"), in.Values)
	})
}

func (s *Server) deleteSecret(w http.ResponseWriter, r *http.Request) {
	s.clusterDo(w, r, true, func(c core.Clusters, id string) error {
		return c.DeleteSecret(r.Context(), id, r.PathValue("project"), r.PathValue("name"))
	})
}

func (s *Server) checkDomain(w http.ResponseWriter, r *http.Request) {
	c := s.clusters(w)
	if c == nil {
		return
	}
	var in struct {
		Domain string `json:"domain"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	v, err := c.CheckDomain(r.Context(), r.PathValue("id"), in.Domain)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	v.Steps, v.Addresses, v.Records = list(v.Steps), list(v.Addresses), list(v.Records)
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) reissueCertificate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Domain string `json:"domain"` // empty: the address that leads to the service
	}
	if !readJSON(w, r, &in, true) {
		return
	}
	s.clusterDo(w, r, false, func(c core.Clusters, id string) error { return c.ReissueCertificate(r.Context(), id, in.Domain) })
}

func (s *Server) moveService(w http.ResponseWriter, r *http.Request) {
	var in core.MoveRequest
	if !readJSON(w, r, &in, false) {
		return
	}
	// With a backup, what was written since is given up.
	s.clusterDo(w, r, in.FromBackup, func(c core.Clusters, id string) error { return c.MoveService(r.Context(), id, in) })
}

func (s *Server) serviceLogs(w http.ResponseWriter, r *http.Request) {
	c := s.clusters(w)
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
	c := s.clusters(w)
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
	c := s.clusters(w)
	if c == nil || !s.requireFresh(w, r) {
		return
	}
	var in struct {
		SnapshotID string `json:"snapshot_id"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	s.clusterDo(w, r, false, func(c core.Clusters, id string) error {
		return c.RestoreService(r.Context(), id, in.SnapshotID)
	})
}
