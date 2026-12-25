package deploy

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// The data and the backups of a service belong to its ID, and a service is
// found by its name. So that a renamed, forgotten or removed one does not lose
// its data with its record, that is kept here: a service of the same name gets
// the ID back (plan), also by a rollback, until the user deletes the data.

const nsLeftovers = "deploy.cluster.leftovers"

// leftovers returns those of a cluster, or of all with "", the newest first.
func (s *Service) leftovers(ctx context.Context, clusterID string) ([]leftover, error) {
	left, err := kvListJSON[leftover](ctx, s.store, nsLeftovers)
	if err != nil || len(left) == 0 {
		return nil, err
	}
	svcs, err := s.clusterServices(ctx, clusterID)
	left = slices.DeleteFunc(left, func(l leftover) bool {
		return (clusterID != "" && l.ClusterID != clusterID) ||
			// It runs again, and only the record of before could not be deleted.
			slices.ContainsFunc(svcs, func(v clusterService) bool { return v.ID == l.ID })
	})
	slices.SortFunc(left, func(a, b leftover) int {
		return cmp.Or(b.RemovedAt.Compare(a.RemovedAt), strings.Compare(a.ID, b.ID))
	})
	return left, err
}

// leftBy is the index of what a service of this name left, -1 for nothing.
func leftBy(left []leftover, projectID, name string) int {
	return slices.IndexFunc(left, func(l leftover) bool { return l.ProjectID == projectID && l.Name == name })
}

// dropService forgets a service that is not run any more, but not its data.
func (s *Service) dropService(ctx context.Context, v clusterService) error {
	if v.Spec.Persistent {
		if err := kvPutJSON(ctx, s.store, nsLeftovers, v.ID, leftover{ClusterService: v, RemovedAt: s.now()}); err != nil {
			return err
		}
	}
	return s.store.KVDelete(ctx, nsClusterServices, v.ID)
}

// mayDropData refuses a change after which services with data are left behind.
// An agent that renames one means to keep the data.
func mayDropData(old, next []clusterService, specs map[string]core.ClusterServiceSpec) error {
	for _, o := range old {
		if !o.Spec.Persistent || slices.ContainsFunc(next, func(v clusterService) bool { return v.ID == o.ID }) {
			continue
		}
		what := fmt.Sprintf("%s does not declare the service %s any more", DeclarationFile, o.Name)
		if _, ok := specs[o.Name]; ok {
			what = fmt.Sprintf("%s does not declare %s as \"persistent\" any more", DeclarationFile, o.Name)
		}
		return invalidf("%s, which has data in the cluster. Under another name a service starts empty. Nothing was changed. Keep %q with \"persistent\": true; if it is really to go, the user removes it on the page of the cluster in the control panel first, and then you deploy again", what, o.Name)
	}
	return nil
}

// machineByID returns the name of a machine, "" if it is not among ms.
func machineByID(ms []clusterMachine, id string) string {
	if i := slices.IndexFunc(ms, func(m clusterMachine) bool { return m.ID == id }); i >= 0 {
		return ms[i].Name
	}
	return ""
}

func (s *Service) DeleteLeftover(ctx context.Context, id string) error {
	find := func() (leftover, error) {
		left, err := s.leftovers(ctx, "")
		if err != nil {
			return leftover{}, err
		}
		if i := slices.IndexFunc(left, func(l leftover) bool { return l.ID == id }); i >= 0 {
			return left[i], nil
		}
		return leftover{}, fmt.Errorf("data of a removed service %q: %w", id, core.ErrNotFound)
	}
	l, err := find()
	if err != nil {
		return err
	}
	h := hold{l.ClusterID, l.ProjectID}
	if err := s.acquire(h, "the deletion of the data of "+l.Name); err != nil {
		return err
	}
	defer s.release(h)
	// A deployment may have given it back meanwhile.
	if l, err = find(); err != nil {
		return err
	}
	ms, err := s.clusterMachines(ctx, l.ClusterID)
	if err != nil {
		return err
	}
	name := machineByID(ms, l.MachineID)
	if _, _, down := s.machineDown(l.MachineID); name != "" && down {
		return fmt.Errorf("%w: %s cannot be reached, so the data of %s on it cannot be deleted. Try again when it answers. If it is gone for good, remove it from the cluster first", core.ErrConflict, name, l.Name)
	}
	_, done := s.audit(core.AuditEntry{ClusterID: l.ClusterID, ProjectID: l.ProjectID, Action: "delete data", Detail: l.Name + " on " + cmp.Or(name, "a removed machine") + " (" + l.ID + ")"})
	dctx, cancel := context.WithTimeout(ctx, s.tm.hook)
	defer cancel()
	for _, m := range ms {
		if _, _, down := s.machineDown(m.ID); down {
			continue
		}
		log := &tailBuffer{max: 2000}
		// The others may have an old copy, from before it was moved.
		if derr := s.rem.clusterDeleteState(dctx, m, l.ID, log); derr != nil && m.ID == l.MachineID {
			err = fmt.Errorf("the data of %s could not be deleted: %w %s", l.Name, derr, strings.TrimSpace(log.String()))
		}
	}
	if err == nil {
		err = s.store.KVDelete(ctx, nsLeftovers, l.ID)
	}
	if err != nil {
		done("failed: " + err.Error())
		return err
	}
	_ = s.store.KVDelete(ctx, nsBackup, noteKey(l.ClusterService))
	_ = s.store.KVDelete(ctx, nsBackupSent, sentKey(l.ClusterService))
	done("deleted")
	s.publishClusters()
	return nil
}
