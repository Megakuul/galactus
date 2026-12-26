package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// MayDropProject says why the project cannot be deleted yet: what it runs in
// a cluster is live, may hold data, and is removed by hand.
func (s *Service) MayDropProject(ctx context.Context, projectID string) error {
	svcs, err := s.clusterServices(ctx, "")
	if err != nil {
		return err
	}
	var names []string
	for _, v := range mine(svcs, projectID) {
		names = append(names, v.Name)
	}
	if len(names) > 0 {
		return fmt.Errorf("%w: the project still runs in a cluster (%s); remove these services there first", core.ErrConflict, strings.Join(names, ", "))
	}
	left, err := s.leftovers(ctx, "")
	if err != nil {
		return err
	}
	for _, l := range left {
		if l.ProjectID == projectID {
			names = append(names, l.Name)
		}
	}
	if len(names) > 0 {
		return fmt.Errorf("%w: the project still has data in a cluster, of services that were removed (%s); delete it there first", core.ErrConflict, strings.Join(names, ", "))
	}
	recs, err := s.records(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(recs, func(r record) bool { return r.ProjectID == projectID && !terminal(r.State) }) {
		return fmt.Errorf("%w: a deployment of the project has not ended", core.ErrConflict)
	}
	return nil
}

// DropProject deletes what is kept about the deployments of a project that
// is being deleted: records, logs, saved sources, its addresses, its
// secrets and its entries of the audit trail.
func (s *Service) DropProject(ctx context.Context, projectID string) error {
	if projectID == "" {
		return core.ErrInvalid
	}
	clusters, err := s.Clusters(ctx)
	if err != nil {
		return err
	}
	for _, c := range clusters {
		h := hold{c.ID, projectID}
		if err := s.acquire(h, "its deletion"); err != nil {
			return err
		}
		defer s.release(h)
	}
	if err := s.MayDropProject(ctx, projectID); err != nil {
		return err
	}
	var errs []error
	note := func(err error) {
		if err != nil && !errors.Is(err, core.ErrNotFound) && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	// Not records: it leaves out those from before there were clusters.
	recs, err := kvListJSON[record](ctx, s.store, nsDeployments)
	note(err)
	for _, r := range recs {
		if r.ProjectID == projectID {
			note(os.Remove(s.logPath(r.ID)))
			note(s.store.KVDelete(ctx, nsDeployments, r.ID))
		}
	}
	files, _ := filepath.Glob(filepath.Join(s.sourcesDir(), projectID+"-*"))
	for _, f := range files {
		note(os.RemoveAll(f))
	}

	svcs, err := s.clusterServices(ctx, "")
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	s.addressLock.Lock()
	s.mu.Lock()
	var names []string
	for name, a := range s.addresses {
		if a.ProjectID == projectID {
			names = append(names, name)
			delete(s.addresses, name)
		}
	}
	s.mu.Unlock()
	for _, name := range names {
		note(s.store.KVDelete(ctx, nsAddresses, name))
		note(s.dropCerts(name, svcs))
	}
	s.addressLock.Unlock()

	s.mu.Lock()
	var own []hold
	for h := range s.ownDomains {
		if h.projectID == projectID {
			own = append(own, h)
			delete(s.ownDomains, h)
		}
	}
	s.mu.Unlock()
	for _, h := range own {
		note(s.store.KVDelete(ctx, nsOwnDomains, ownDomainsKey(h)))
	}

	note(s.dropSecrets(func(h hold) bool { return h.projectID == projectID }))
	for _, c := range clusters {
		note(s.store.KVDelete(ctx, nsFollowed, ownDomainsKey(hold{c.ID, projectID})))
	}

	audits, err := s.store.KVList(ctx, nsAudit)
	note(err)
	for key, raw := range audits {
		var a auditRecord
		if json.Unmarshal(raw, &a) == nil && (a.ProjectID == projectID || strings.Contains(a.Detail, projectID)) {
			note(s.store.KVDelete(ctx, nsAudit, key))
		}
	}

	// Notes about the backups of services that are gone. They begin with
	// the ID of the service, and nothing else says whose it was.
	left, err := s.leftovers(ctx, "")
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, l := range left {
		svcs = append(svcs, l.ClusterService)
	}
	for _, ns := range []string{nsBackup, nsBackupSent} {
		notes, err := s.store.KVList(ctx, ns)
		note(err)
		for key := range notes {
			id, _, ok := strings.Cut(key, "/")
			if ok && !slices.ContainsFunc(svcs, func(v clusterService) bool { return v.ID == id }) {
				note(s.store.KVDelete(ctx, ns, key))
			}
		}
	}
	return errors.Join(errs...)
}
