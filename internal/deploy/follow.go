package deploy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Every update of a project's default branch is deployed by itself wherever
// the project runs already (D159). The branch counts, not the way a commit got
// there: `galactus ship`, a merged pull request and a push from elsewhere are
// all seen by looking at it, at once after a delivery and otherwise every
// tm.follow. Each tip is tried once after it arrived. So a rollback, a cancellation or a version
// that failed stands until the branch moves on.

const nsFollowed = "deploy.followed" // ownDomainsKey -> followed

// followed is the tip of the default branch as last seen for a cluster.
type followed struct {
	ProjectID string `json:"project_id"`
	ClusterID string `json:"cluster_id"`
	Commit    string `json:"commit"`
	// Before are the last tips before it, newest first.
	Before []string `json:"before,omitempty"`
	// At is when the branch was first seen at Commit. What a session tried from
	// its own branch before that was no update of the default branch. Zero for
	// the first tip ever seen: a rollback may be older than this record.
	At time.Time `json:"at,omitzero"`
	// Settled: it was deployed, tried, or found running.
	Settled bool `json:"settled,omitempty"`
}

const (
	// followBefore is how many earlier tips are remembered.
	followBefore = 20
	// followTries is how often a deployment that could not even begin is asked
	// for before that counts as a failure. What is wrong with the commit
	// itself counts at once.
	followTries = 3
	// followAgain is the pause after a deployment that failed because servers
	// could not be reached.
	followAgain = 10 * time.Minute
)

type followTry struct {
	commit string
	n      int
}

func (s *Service) startFollowing() {
	if s.tm.follow <= 0 {
		return
	}
	var delivered <-chan core.Message
	stop := func() {}
	if s.bus != nil {
		delivered, stop = s.bus.Subscribe(core.TopicDelivery)
	}
	if !s.background(func() {
		defer stop()
		if !s.awaitBegin(s.ctx) {
			return
		}
		tries := map[hold]followTry{}
		for {
			s.follow(s.ctx, tries)
			select {
			case <-s.ctx.Done():
				return
			case _, ok := <-delivered:
				if !ok {
					delivered = nil
				}
			case <-s.followWake:
			case <-time.After(s.tm.follow):
			}
		}
	}) {
		stop()
	}
}

// wakeFollow has the default branches looked at now: a project whose services
// were busy may have been passed over.
func (s *Service) wakeFollow() {
	select {
	case s.followWake <- struct{}{}:
	default:
	}
}

// follow looks once at the default branch of every project that runs somewhere.
func (s *Service) follow(ctx context.Context, tries map[hold]followTry) {
	svcs, err := s.clusterServices(ctx, "")
	if err != nil {
		return
	}
	running := map[string]map[string]string{} // project -> cluster -> commit
	for _, v := range svcs {
		if running[v.ProjectID] == nil {
			running[v.ProjectID] = map[string]string{}
		}
		running[v.ProjectID][v.ClusterID] = v.Commit
	}
	for _, id := range sortedKeys(running) {
		p, err := s.projects.Get(ctx, id)
		if err != nil || p.Archived {
			continue
		}
		tip, err := s.resolveSource(ctx, p, "", "")
		if err != nil {
			continue // looked at again soon
		}
		for _, clusterID := range sortedKeys(running[id]) {
			if ctx.Err() != nil {
				return
			}
			s.followIn(ctx, hold{clusterID, id}, tip, running[id][clusterID], tries)
		}
	}
}

func (s *Service) followIn(ctx context.Context, h hold, tip source, runs string, tries map[hold]followTry) {
	var f followed
	if err := kvGetJSON(ctx, s.store, nsFollowed, ownDomainsKey(h), &f); err != nil && !errors.Is(err, core.ErrNotFound) {
		return
	}
	if f.Commit != tip.commit {
		was := f
		f = followed{ProjectID: h.projectID, ClusterID: h.clusterID, Commit: tip.commit}
		if was.Commit != "" {
			f.At = s.now()
			f.Before = append([]string{was.Commit}, was.Before[:min(len(was.Before), followBefore-1)]...)
		}
		if kvPutJSON(ctx, s.store, nsFollowed, ownDomainsKey(h), f) != nil {
			return
		}
	}
	seenTo := func() {
		delete(tries, h)
		if !f.Settled {
			f.Settled = true
			_ = kvPutJSON(ctx, s.store, nsFollowed, ownDomainsKey(h), f)
		}
	}
	// A session may have deployed its branch, which is ahead. If the branch
	// itself was at what runs, it was set back, and that is an update.
	if runs == tip.commit || !slices.Contains(f.Before, runs) && s.contains(ctx, tip, runs) {
		seenTo()
		return
	}
	all, err := s.records(ctx)
	if err != nil {
		return
	}
	all = slices.DeleteFunc(all, func(r record) bool { return r.ProjectID != h.projectID || r.ClusterID != h.clusterID })
	i := slices.IndexFunc(all, func(r record) bool {
		return r.Kind == kindDeploy && r.Commit == tip.commit && !r.StartedAt.Before(f.At)
	})
	switch {
	case i == 0 && all[0].Unreachable && s.now().Sub(all[0].EndedAt) > followAgain && s.allAnswer(ctx, h.clusterID):
		// Nothing was wrong with the version.
	case i == 0 && len(all[0].Lacks) > 0 && s.hasSecrets(h, all[0].Lacks):
		// The user has entered what it waited for.
	case i >= 0:
		seenTo()
		return
	case f.Settled:
		return
	}

	req := core.DeployRequest{ProjectID: h.projectID, Cluster: h.clusterID, Ref: tip.commit, Automatic: true}
	_, err = s.Deploy(ctx, req)
	if errors.Is(err, errBusy) || ctx.Err() != nil {
		return // looked at again when that has ended
	}
	if err != nil {
		t := tries[h]
		if t.commit != tip.commit {
			t = followTry{commit: tip.commit}
		}
		t.n++
		tries[h] = t
		if !errors.Is(err, core.ErrInvalid) && t.n < followTries {
			return
		}
		s.refused(h, tip.commit, err)
	}
	seenTo()
}

// contains reports whether commit has the tip among its ancestors.
// One that the repository does not know has not.
func (s *Service) contains(ctx context.Context, tip source, commit string) bool {
	if !commitRE.MatchString(commit) {
		return false
	}
	cmd, err := s.sourceGit(ctx, tip, "merge-base", "--is-ancestor", tip.commit, commit)
	return err == nil && cmd.Run() == nil
}

// allAnswer reports whether every machine of the cluster answered lately.
func (s *Service) allAnswer(ctx context.Context, clusterID string) bool {
	ms, err := s.clusterMachines(ctx, clusterID)
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return !slices.ContainsFunc(ms, func(m clusterMachine) bool {
		seen := s.clusterSeen[m.ID]
		return seen.err != "" || s.now().Sub(seen.ok) > s.tm.clusterGone
	})
}

// refused records an update that could not begin as a deployment that failed.
// Nobody waits for the answer, and the old version goes on running: without
// this only the audit log would know.
func (s *Service) refused(h hold, commit string, err error) {
	now := s.now()
	rec := &record{Kind: kindDeploy, Deployment: core.Deployment{
		ID: core.NewID(), ProjectID: h.projectID, ClusterID: h.clusterID, Commit: commit, Automatic: true,
		State: core.DeployFailed, Outcome: outcomeUnchanged, URL: s.projectURL(h.projectID, h.clusterID),
		StartedAt: now, EndedAt: now,
	}}
	if missing := (*core.MissingSecretsError)(nil); errors.As(err, &missing) {
		missing.Waits = true
		rec.Lacks = missing.Names
	}
	rec.Error = err.Error()
	s.appendLog(rec.ID, fmt.Sprintf("the default branch moved to %.12s, which cannot be deployed", commit))
	s.appendLog(rec.ID, "FAILED: "+rec.Error)
	s.save(rec)
	s.pruneDeployments(h.projectID, h.clusterID)
}

// Updates returns where a project runs, and so where an update of its default
// branch is deployed by itself.
func (s *Service) Updates(ctx context.Context, projectID string) ([]core.UpdatedPlace, error) {
	svcs, err := s.clusterServices(ctx, "")
	if err != nil {
		return nil, err
	}
	out := []core.UpdatedPlace{}
	for _, v := range mine(svcs, projectID) {
		if !slices.ContainsFunc(out, func(p core.UpdatedPlace) bool { return p.ClusterID == v.ClusterID }) {
			out = append(out, core.UpdatedPlace{ClusterID: v.ClusterID, Cluster: s.clusterName(ctx, v.ClusterID), URL: s.projectURL(projectID, v.ClusterID)})
		}
	}
	slices.SortFunc(out, func(a, b core.UpdatedPlace) int { return cmp.Compare(a.Cluster, b.Cluster) })
	return out, nil
}
