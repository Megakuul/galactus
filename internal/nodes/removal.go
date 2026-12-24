package nodes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// nsRemovals: node ID -> JSON array of the workspaces the node is still to
// delete, because their project was. A node hears of them whenever it
// connects until it says that they are gone; a helper that is too old to
// know the message ignores it. The IDs are hashes and say nothing about the
// project.
const nsRemovals = "nodes.removals"

// DropProject ends the jobs of a project that is being deleted, deletes their
// output and has the nodes delete its workspaces. Those that are offline do
// so when they are back. The records of the jobs are the caller's to delete.
func (s *Service) DropProject(ctx context.Context, projectID string) error {
	if projectID == "" {
		return core.ErrInvalid
	}
	if err := s.endJobs(ctx, projectID); err != nil {
		return err
	}
	jobs, err := s.store.ListJobs(ctx, "", 0)
	if err != nil {
		return err
	}
	sessions, err := s.store.ListSessions(ctx, projectID)
	if err != nil {
		return err
	}
	workspaces := map[string]bool{workspaceID(core.JobRequest{ProjectID: projectID}): true}
	for _, x := range sessions {
		workspaces[workspaceID(core.JobRequest{ProjectID: projectID, SessionID: x.ID})] = true
	}
	onNode := map[string]map[string]bool{}
	note := func(node, workspace string) {
		if onNode[node] == nil {
			onNode[node] = map[string]bool{}
		}
		onNode[node][workspace] = true
	}
	var errs []error
	for _, j := range jobs {
		if j.ProjectID != projectID {
			continue
		}
		ws := workspaceID(core.JobRequest{ProjectID: projectID, SessionID: j.SessionID})
		workspaces[ws] = true
		note(j.NodeID, ws)
		if validJobID(j.ID) {
			files, _ := filepath.Glob(filepath.Join(s.cfg.JobLogsDir(), j.ID+".*"))
			for _, f := range files {
				if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
					errs = append(errs, err)
				}
			}
		}
	}

	s.mu.Lock()
	for _, x := range sessions {
		delete(s.served, x.ID)
	}
	var changed []*nodeState
	for id, ns := range s.nodes {
		// A job that moved is recorded for its last node only.
		for _, ws := range ns.synced {
			if workspaces[ws] {
				note(id, ws)
			}
		}
		n := len(ns.removals)
		for ws := range onNode[id] {
			if !slices.Contains(ns.removals, ws) {
				ns.removals = append(ns.removals, ws)
			}
		}
		if len(ns.removals) > n {
			changed = append(changed, ns)
		}
	}
	s.mu.Unlock()
	for _, ns := range changed {
		if err := s.saveRemovals(ctx, ns); err != nil {
			errs = append(errs, err)
			continue
		}
		s.sendRemovals(ns)
	}
	return errors.Join(errs...)
}

// endJobs cancels the open jobs of a project and waits until their last
// record is written: it would otherwise come after the deletion.
func (s *Service) endJobs(ctx context.Context, projectID string) error {
	ctx, cancel := context.WithTimeout(ctx, s.cancelGrace+15*time.Second)
	defer cancel()
	canceled := map[string]bool{}
	for {
		var open []*job
		s.mu.Lock()
		for _, m := range []map[string]*job{s.jobs, s.recent} {
			for _, j := range m {
				if j.rec.ProjectID == projectID {
					open = append(open, j)
				}
			}
		}
		s.mu.Unlock()
		if len(open) == 0 {
			return nil
		}
		for _, j := range open {
			if !canceled[j.id] {
				canceled[j.id] = true
				_ = j.Cancel()
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%d job(s) of the project have not ended: %w", len(open), ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (s *Service) saveRemovals(ctx context.Context, ns *nodeState) error {
	ns.pmu.Lock()
	defer ns.pmu.Unlock()
	s.mu.Lock()
	id, gone, left := ns.node.ID, s.nodes[ns.node.ID] != ns, len(ns.removals)
	raw, err := json.Marshal(ns.removals)
	s.mu.Unlock()
	if gone || err != nil {
		return err
	}
	if left > 0 {
		return s.store.KVPut(ctx, nsRemovals, id, raw)
	}
	if err := s.store.KVDelete(ctx, nsRemovals, id); err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	}
	return nil
}

// sendRemovals tells a connected node what to delete.
func (s *Service) sendRemovals(ns *nodeState) {
	s.mu.Lock()
	c, ids := ns.conn, slices.Clone(ns.removals)
	s.mu.Unlock()
	if c == nil || len(ids) == 0 {
		return
	}
	if err := c.send(proto.MsgWorkspacesRemove, "", proto.Workspaces{IDs: ids}); err != nil {
		s.log.Debug("could not tell the node what to delete; it hears of it when it reconnects", "node", c.name(), "err", err)
	}
}

// RetryRemovals reminds the connected nodes of what they have not deleted
// yet, for example because a job was still ending.
func (s *Service) RetryRemovals() {
	s.mu.Lock()
	all := make([]*nodeState, 0, len(s.nodes))
	for _, ns := range s.nodes {
		all = append(all, ns)
	}
	s.mu.Unlock()
	for _, ns := range all {
		s.sendRemovals(ns)
	}
}

// OfflineRemovals are the names of the nodes that are not connected and still
// have files of deleted projects.
func (s *Service) OfflineRemovals() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := []string{}
	for _, ns := range s.nodes {
		if ns.conn == nil && len(ns.removals) > 0 {
			names = append(names, ns.node.Name)
		}
	}
	slices.Sort(names)
	return names
}

func (c *conn) onWorkspacesRemoved(r proto.Workspaces) {
	s, ns := c.s, c.ns
	if r.Error != "" {
		s.log.Warn("a node could not delete all files of a deleted project; it is told again later", "node", c.name(), "err", r.Error)
	}
	gone := func(id string) bool { return slices.Contains(r.IDs, id) }
	s.mu.Lock()
	n := len(ns.removals)
	ns.removals = slices.DeleteFunc(ns.removals, gone)
	changed := len(ns.removals) != n
	if changed {
		ns.synced = slices.DeleteFunc(ns.synced, gone)
	}
	s.mu.Unlock()
	if !changed {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(s.bg, 10*time.Second)
		defer cancel()
		if err := s.saveRemovals(ctx, ns); err != nil && s.bg.Err() == nil {
			s.log.Warn("could not store what a node still has to delete", "err", err)
		}
		s.saveSynced(ns)
	}()
}
