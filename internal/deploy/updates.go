package deploy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Turning on the updates of machines that were installed before there were
// any. The machine does it by itself (updates.sh), so it can go back without
// SSH; here is decided which one, and when: one at a time over all clusters,
// and no further one after a version was taken back, until it works there.

const (
	nsClusterUpdates = "deploy.cluster.updates"
	// updateSetupKey is the one record there: the machine at work. While that
	// one is silent no other is started, also after a restart of galactusd.
	updateSetupKey = "setup"
	// updateSetupStart is how long a machine may still say that nothing was
	// started: a look at it may have begun before.
	updateSetupStart = 2 * time.Minute
)

type updateSetup struct {
	MachineID string    `json:"machine_id"`
	StartedAt time.Time `json:"started_at"`
	AuditKey  string    `json:"audit_key"`
}

// setUpUpdates sees to the machine at work, and starts the next one. It is
// called after every look at the machines.
func (s *Service) setUpUpdates() {
	s.updatesLock.Lock()
	defer s.updatesLock.Unlock()
	ms, free, err := s.updatesFree(s.ctx)
	if err != nil || !free {
		return
	}
	s.mu.Lock()
	var next, again *clusterMachine
	held := slices.ContainsFunc(ms, func(m clusterMachine) bool { return s.clusterSeen[m.ID].updateBack })
	for i, m := range ms {
		seen := s.clusterSeen[m.ID]
		switch {
		case !seen.looked || seen.err != "" || s.clusterAtWorkLocked(m.ClusterID):
		case seen.update == core.SystemUpdateOff && !held && next == nil:
			next = &ms[i]
		case seen.update == core.SystemUpdateSetupFailed && (seen.updateBack || !held) && !s.now().Before(seen.updateRetry) && again == nil:
			again = &ms[i]
		}
	}
	s.mu.Unlock()
	if next == nil {
		next = again
	}
	if next != nil {
		_ = s.startUpdates(s.ctx, *next, false)
	}
}

// clusterAtWorkLocked: something is deployed, moved, backed up or restored in
// the cluster. The caller holds mu.
func (s *Service) clusterAtWorkLocked(id string) bool {
	for h := range s.busy {
		if h.clusterID == id {
			return true
		}
	}
	return s.backingUp
}

// updatesFree says whether no machine is at work. It closes the record of the
// one that was.
func (s *Service) updatesFree(ctx context.Context) ([]clusterMachine, bool, error) {
	ms, err := s.clusterMachines(ctx, "")
	if err != nil {
		return nil, false, err
	}
	var at updateSetup
	if err := kvGetJSON(ctx, s.store, nsClusterUpdates, updateSetupKey, &at); err != nil && !errors.Is(err, core.ErrNotFound) {
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range ms {
		seen := s.clusterSeen[m.ID]
		if seen.update == core.SystemUpdateSetup {
			return ms, false, nil
		}
		if m.ID != at.MachineID {
			continue
		}
		result := ""
		switch {
		case !seen.looked || seen.err != "" || seen.update == "":
			return ms, false, nil // it may be in the middle of it
		case seen.update == core.SystemUpdateOff:
			if s.now().Sub(at.StartedAt) < updateSetupStart {
				return ms, false, nil
			}
			result = "failed: it did not start"
		case seen.update == core.SystemUpdateSetupFailed:
			result = "failed: " + seen.updateDetail
		case seen.update == core.SystemUpdateDisabled:
			result = "left alone: its configuration switches updates off"
		case seen.update == core.SystemUpdateManual:
			result = "left alone: " + seen.updateDetail
		default:
			result = "done"
		}
		defer s.setAuditResult(at.AuditKey, result)
	}
	if at.MachineID != "" {
		err = s.store.KVDelete(ctx, nsClusterUpdates, updateSetupKey)
	}
	return ms, err == nil, err
}

// startUpdates starts it on m. The caller holds updatesLock.
func (s *Service) startUpdates(ctx context.Context, m clusterMachine, again bool) error {
	key, done := s.audit(core.AuditEntry{ClusterID: m.ClusterID, Action: "turn on updates", Detail: m.Name})
	// Recorded first: when the answer is lost, it may run all the same.
	err := kvPutJSON(ctx, s.store, nsClusterUpdates, updateSetupKey, updateSetup{MachineID: m.ID, StartedAt: s.now(), AuditKey: key})
	if err == nil {
		sctx, cancel := context.WithTimeout(ctx, s.tm.probe)
		defer cancel()
		err = s.rem.clusterUpdates(sctx, m, again)
	}
	if err != nil {
		done("failed: " + err.Error())
		return err
	}
	s.mu.Lock()
	seen := s.clusterSeen[m.ID]
	seen.update, seen.updateDetail, seen.updateRetry, seen.updateBack = core.SystemUpdateSetup, "", time.Time{}, false
	s.clusterSeen[m.ID] = seen
	s.mu.Unlock()
	s.publishClusters()
	return nil
}

func (s *Service) SetUpUpdates(ctx context.Context, id string) error {
	s.updatesLock.Lock()
	defer s.updatesLock.Unlock()
	ms, free, err := s.updatesFree(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(ms, func(m clusterMachine) bool { return m.ID == id })
	if i < 0 {
		return fmt.Errorf("cluster machine %q: %w", id, core.ErrNotFound)
	}
	if !free {
		return fmt.Errorf("%w: updates are being set up on a server already; one at a time", core.ErrConflict)
	}
	s.mu.Lock()
	seen, atWork := s.clusterSeen[id], s.clusterAtWorkLocked(ms[i].ClusterID)
	s.mu.Unlock()
	switch {
	case !seen.looked || seen.err != "":
		return fmt.Errorf("%w: %s does not answer", core.ErrConflict, ms[i].Name)
	case seen.update != core.SystemUpdateOff && seen.update != core.SystemUpdateSetupFailed:
		return fmt.Errorf("%w: there is nothing to set up on %s", core.ErrConflict, ms[i].Name)
	case atWork:
		return fmt.Errorf("%w: something is being deployed, moved or backed up in the cluster; try again when it is done", core.ErrConflict)
	}
	return s.startUpdates(ctx, ms[i], true)
}
