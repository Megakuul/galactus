package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// The list of clusters. What is in one is in cluster.go.

func (s *Service) clusterList(ctx context.Context) ([]core.Cluster, error) {
	cs, err := kvListJSON[core.Cluster](ctx, s.store, nsClusters)
	slices.SortFunc(cs, func(a, b core.Cluster) int { return strings.Compare(a.Name, b.Name) })
	return cs, err
}

// clusterNamed finds a cluster by its ID or its name.
func (s *Service) clusterNamed(ctx context.Context, idOrName string) (core.Cluster, error) {
	cs, err := s.clusterList(ctx)
	if err != nil {
		return core.Cluster{}, err
	}
	for _, c := range cs {
		if c.ID == idOrName || c.Name == idOrName {
			return c, nil
		}
	}
	return core.Cluster{}, fmt.Errorf("cluster %q: %w", idOrName, core.ErrNotFound)
}

// clusterName is for messages.
func (s *Service) clusterName(ctx context.Context, id string) string {
	if c, err := s.clusterNamed(ctx, id); err == nil {
		return c.Name
	}
	return id
}

// checkClusterName refuses names that would make clusterNamed ambiguous. id is
// the cluster that is to have the name.
func (s *Service) checkClusterName(ctx context.Context, id, name string) error {
	if !nameRE.MatchString(name) {
		return invalidf("cluster name %q: use lowercase letters, digits and dashes, at most 64", name)
	}
	cs, err := s.clusterList(ctx)
	if err != nil {
		return err
	}
	for _, c := range cs {
		if c.ID != id && (c.Name == name || c.ID == name) {
			return fmt.Errorf("%w: the name %q belongs to another cluster", core.ErrConflict, name)
		}
	}
	return nil
}

func (s *Service) CreateCluster(ctx context.Context, name string) (core.Cluster, error) {
	s.clustersLock.Lock()
	defer s.clustersLock.Unlock()
	if err := s.checkClusterName(ctx, "", name); err != nil {
		return core.Cluster{}, err
	}
	c := core.Cluster{ID: core.NewID(), Name: name, CreatedAt: s.now()}
	if err := kvPutJSON(ctx, s.store, nsClusters, c.ID, c); err != nil {
		return core.Cluster{}, err
	}
	_, done := s.audit(core.AuditEntry{ClusterID: c.ID, Action: "create cluster", Detail: name})
	done("created")
	s.publishClusters()
	return c, nil
}

func (s *Service) RenameCluster(ctx context.Context, id, name string) (core.Cluster, error) {
	s.clustersLock.Lock()
	defer s.clustersLock.Unlock()
	var c core.Cluster
	if err := kvGetJSON(ctx, s.store, nsClusters, id, &c); err != nil {
		return c, fmt.Errorf("cluster %q: %w", id, err)
	}
	if err := s.checkClusterName(ctx, id, name); err != nil {
		return c, err
	}
	_, done := s.audit(core.AuditEntry{ClusterID: c.ID, Action: "rename cluster", Detail: c.Name + " to " + name})
	c.Name = name
	if err := kvPutJSON(ctx, s.store, nsClusters, id, c); err != nil {
		done("failed: " + err.Error())
		return c, err
	}
	done("renamed")
	s.publishClusters()
	return c, nil
}

func (s *Service) DeleteCluster(ctx context.Context, id string) error {
	s.clustersLock.Lock()
	defer s.clustersLock.Unlock()
	var c core.Cluster
	if err := kvGetJSON(ctx, s.store, nsClusters, id, &c); err != nil {
		return fmt.Errorf("cluster %q: %w", id, err)
	}
	// Held, so that no machine joins meanwhile.
	unlock, err := s.lockClusterSoon(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	ms, err := s.clusterMachines(ctx, id)
	if err != nil {
		return err
	}
	if len(ms) > 0 {
		return fmt.Errorf("%w: %s still has %d machine(s); remove them first", core.ErrConflict, c.Name, len(ms))
	}
	s.mu.Lock()
	i := slices.IndexFunc(s.installs, func(j *machineJob) bool { return j.m.ClusterID == id })
	installing := ""
	if i >= 0 {
		installing = s.installs[i].m.Name
	}
	s.mu.Unlock()
	if installing != "" {
		return fmt.Errorf("%w: %s is being installed for %s", core.ErrConflict, installing, c.Name)
	}
	_, done := s.audit(core.AuditEntry{ClusterID: id, Action: "delete cluster", Detail: c.Name})
	if err := s.store.KVDelete(ctx, nsClusters, id); err != nil {
		done("failed: " + err.Error())
		return err
	}
	done("deleted")
	s.publishClusters()
	return nil
}

// ---------------------------------------------------------------- migration

// Until there could be several clusters, the one there was had no record: it
// was the deployment target with this ID. It keeps the ID, which is in its
// history and in the tags of its backups.
const (
	firstClusterID   = "cluster"
	firstClusterName = "hetzer"
)

// migrateCluster gives that cluster its record and puts what belongs to it
// into it. Records only gain a field, so an older galactusd still reads them.
// The cluster is recorded last: if this is cut off, it is done again.
func (s *Service) migrateCluster(ctx context.Context) error {
	var c core.Cluster
	if err := kvGetJSON(ctx, s.store, nsClusters, firstClusterID, &c); !errors.Is(err, core.ErrNotFound) {
		return err
	}
	cs, err := s.clusterList(ctx)
	if err != nil {
		return err
	}
	if len(cs) > 0 {
		return nil // this instance started out with named clusters
	}
	found := false
	always := func(map[string]any) bool { return true }
	never := func(map[string]any) bool { return false }
	for _, kind := range []struct {
		ns      string
		belongs func(rec map[string]any) bool
		// proof tells from a record that there is a cluster, and not only
		// that there was one.
		proof func(rec map[string]any) bool
	}{
		{nsClusterMachines, always, always},
		{nsClusterServices, always, always},
		{nsMachines, func(r map[string]any) bool { return r["role"] == string(core.MachineCluster) }, func(r map[string]any) bool {
			return r["state"] == string(core.MachineQueued) || r["state"] == string(core.MachineInstalling)
		}},
		{nsDeployments, func(r map[string]any) bool { return r["target_id"] == firstClusterID }, never},
		{nsAudit, func(r map[string]any) bool { return r["target_id"] == firstClusterID }, never},
	} {
		all, err := s.store.KVList(ctx, kind.ns)
		if err != nil {
			return err
		}
		for key, raw := range all {
			var rec map[string]any
			d := json.NewDecoder(strings.NewReader(string(raw)))
			d.UseNumber()
			if err := d.Decode(&rec); err != nil {
				return fmt.Errorf("%s/%s: %w", kind.ns, key, err)
			}
			if !kind.belongs(rec) {
				continue
			}
			found = found || kind.proof(rec)
			if id, _ := rec["cluster_id"].(string); id != "" {
				continue
			}
			rec["cluster_id"] = firstClusterID
			if err := kvPutJSON(ctx, s.store, kind.ns, key, rec); err != nil {
				return err
			}
		}
	}
	if !found {
		return nil
	}
	c = core.Cluster{ID: firstClusterID, Name: firstClusterName, CreatedAt: s.now()}
	ms, err := s.clusterMachines(ctx, firstClusterID)
	if err != nil {
		return err
	}
	for _, m := range ms {
		if m.CreatedAt.Before(c.CreatedAt) {
			c.CreatedAt = m.CreatedAt
		}
	}
	return kvPutJSON(ctx, s.store, nsClusters, c.ID, c)
}
