package deploy

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// ----------------------------------------------------------- deployments

func (s *Service) Deploy(ctx context.Context, req core.DeployRequest) (core.Deployment, error) {
	c, err := s.clusterNamed(ctx, req.Cluster)
	if err != nil {
		return core.Deployment{}, err
	}
	if d, err := s.Get(ctx, core.RequestID(ctx, kindDeploy)); err == nil {
		return d, nil // the same request, sent again
	}
	key, done := s.audit(core.AuditEntry{ClusterID: c.ID, ProjectID: req.ProjectID, SessionID: req.SessionID, Automatic: req.Automatic, Action: "deploy",
		Detail: fmt.Sprintf("deploy project=%s ref=%s skip_backup=%t", req.ProjectID, orDash(req.Ref), req.SkipBackup)})
	rec, lg, src, err := s.prepareDeploy(ctx, c, req)
	if err != nil {
		done("rejected: " + err.Error())
		return core.Deployment{}, err
	}
	rec.AuditKey = key
	done("running")
	return s.runDeployment(rec, lg, core.DeployLive, func(ctx context.Context) error { return s.saveSource(ctx, rec.ProjectID, src) }), nil
}

// runDeployment rolls rec out in the background; source makes sure that its
// commit is among the saved ones.
func (s *Service) runDeployment(rec *record, lg *deployLog, okState core.DeploymentState, source func(context.Context) error) core.Deployment {
	s.save(rec)
	dep := rec.Deployment
	s.background(func() {
		defer s.end(rec, lg)
		var err error
		if s.awaitBegin(rec.run.ctx) {
			err = source(rec.run.ctx)
		} else {
			err = rec.run.ctx.Err()
		}
		if err == nil {
			err = s.persist(rec.run.ctx, func(why string) {
				lg.Printf("%s", why)
				// It can be canceled again until the next attempt decides.
				s.mu.Lock()
				rec.run.settled = false
				s.mu.Unlock()
			}, func() error { return s.rollout(rec, lg) })
		} else if errors.Is(err, errIsOut) {
			err = nil
		}
		if err != nil {
			ms, _ := s.clusterMachines(s.ctx, rec.ClusterID)
			err = s.beforeActivation(rec, lg, err, ms...)
		}
		if err == nil && rec.URL != "" {
			// It may have moved to the cluster's domain meanwhile.
			rec.URL = cmp.Or(s.projectURL(rec.ProjectID, rec.ClusterID), rec.URL)
		}
		s.finish(rec, lg, okState, err)
		if err == nil && s.ctx.Err() == nil {
			s.afterRollout(rec, lg)
		}
		s.publishClusters()
	})
	return dep
}

// prepareDeploy does everything that can be refused at once: the caller gets
// an error it can act on (bad ref, invalid declaration, no room) instead of a
// deployment that fails a second later.
func (s *Service) prepareDeploy(ctx context.Context, c core.Cluster, req core.DeployRequest) (*record, *deployLog, source, error) {
	fail := func(err error) (*record, *deployLog, source, error) { return nil, nil, source{}, err }
	p, err := s.projects.Get(ctx, req.ProjectID)
	if err != nil {
		return fail(fmt.Errorf("project %q: %w", req.ProjectID, err))
	}
	if req.SkipBackup && req.SessionID != "" {
		return fail(fmt.Errorf("%w: a session may not skip the backup before a deployment; only the owner can", core.ErrForbidden))
	}
	// First of all: no declaration helps, and no agent has to write one.
	if ms, err := s.clusterMachines(ctx, c.ID); err != nil {
		return fail(err)
	} else if len(ms) == 0 {
		return fail(invalidf("the cluster %s has no machines yet; the user adds them in the control panel", c.Name))
	}
	h := hold{c.ID, p.ID}
	if err := s.acquire(h, "a deployment"); err != nil {
		return fail(err)
	}
	ok := false
	defer func() {
		if !ok {
			s.release(h)
		}
	}()
	src, err := s.resolveSource(ctx, p, req.SessionID, req.Ref)
	if err != nil {
		return fail(err)
	}
	data, found, err := s.readFile(ctx, src, DeclarationFile)
	if err != nil {
		return fail(err)
	}
	// undeclared is a refusal an agent can do something about.
	undeclared := func(err error) (*record, *deployLog, source, error) {
		_, svcs, aerr := s.clusterRecords(ctx, c.ID)
		if aerr != nil {
			return fail(aerr)
		}
		domains, aerr := s.wantedDomains(h, req.Domains, svcs)
		if aerr != nil {
			return fail(aerr)
		}
		url, aerr := s.claimWanted(ctx, p, c, req.Address)
		if aerr != nil {
			return fail(aerr)
		}
		if aerr := s.setOwnDomains(ctx, h, domains); aerr != nil {
			return fail(aerr)
		}
		return fail(&core.UndeclaredError{Cluster: c, URL: url, Err: err})
	}
	if !found {
		return undeclared(invalidf("commit %s does not say what the project runs: add \"cluster\": {\"services\": {...}} to %s (docs/cluster.md)", src.commit[:12], DeclarationFile))
	}
	d, err := ParseDeclaration(data)
	if err != nil {
		return undeclared(err)
	}
	// Refused now rather than after the build.
	ms, svcs, err := s.clusterRecords(ctx, c.ID)
	if err != nil {
		return fail(err)
	}
	domains, err := s.wantedDomains(h, req.Domains, svcs)
	if err != nil {
		return fail(err)
	}
	specs, has := withDomains(d.Services, domains)
	if !has && len(req.Domains) > 0 {
		return fail(invalidf("no service of the project can have the domain %s: set \"public\": true in %s on the one that answers requests", req.Domains[0], DeclarationFile))
	}
	left, err := s.leftovers(ctx, c.ID)
	if err != nil {
		return fail(err)
	}
	next, err := s.plan(ms, svcs, left, h, specs, nil)
	if err != nil {
		return fail(err)
	}
	if req.SessionID != "" || req.Automatic {
		if err := mayDropData(mine(svcs, p.ID), next, specs); err != nil {
			return fail(err)
		}
	}
	if !req.SkipBackup && slices.ContainsFunc(next, func(v clusterService) bool { return v.ProjectID == p.ID && v.Spec.Persistent }) {
		if _, err := s.backupCreds(); err != nil {
			return fail(fmt.Errorf("a persistent service needs backups: %w. Nothing was changed. Set one up; the owner (not a session) can also deploy with skip_backup", err))
		}
	}
	if err := s.checkSecrets(c, p, d.Services); err != nil {
		return fail(err)
	}
	if !req.Automatic {
		if err := s.mayDeploy(ctx, c, p.ID, req.SessionID, src.commit, core.LeaveDeploy); err != nil {
			return fail(err)
		}
	}
	url, err := s.addressFor(ctx, p, c, req.Address, next)
	if err != nil {
		return fail(err)
	}
	if err := s.setOwnDomains(ctx, h, domains); err != nil {
		return fail(err)
	}
	rec := &record{
		Deployment: core.Deployment{ID: cmp.Or(core.RequestID(ctx, kindDeploy), core.NewID()), ProjectID: p.ID, ClusterID: c.ID, SessionID: req.SessionID, Automatic: req.Automatic, StartedBy: startedBy(ctx, req.SessionID, req.Automatic),
			Commit: src.commit, State: core.DeployPending, URL: url, StartedAt: s.now()},
		Kind: kindDeploy, SkipBackup: req.SkipBackup, Services: d.Services,
	}
	lg, err := s.start(rec)
	if err != nil {
		return fail(err)
	}
	ok = true
	return rec, lg, src, nil
}

// startedBy is the user who pressed the button, "" when a session or an update did.
func startedBy(ctx context.Context, sessionID string, automatic bool) string {
	if sessionID != "" || automatic {
		return ""
	}
	return core.Actor(ctx)
}

// mine are the services of one project, by name.
func mine(svcs []clusterService, projectID string) []clusterService {
	return slices.DeleteFunc(slices.Clone(svcs), func(v clusterService) bool { return v.ProjectID != projectID })
}

// rollout builds the services of rec where they will run and switches to
// them. It returns nil when all of them work and are routed to.
func (s *Service) rollout(rec *record, lg *deployLog) error {
	ctx := rec.run.ctx
	lg.Printf("deploying commit %s to the cluster %s: %s", rec.Commit, s.clusterName(ctx, rec.ClusterID), strings.Join(sortedKeys(rec.Services), ", "))
	if rec.Automatic {
		lg.Printf("nobody had to ask for it: the project's default branch moved to this commit")
	}
	if rec.Kind == kindDeploy {
		if err := s.backupBeforeRollout(ctx, rec, lg); err != nil {
			return err
		}
	}
	s.setState(rec, core.DeployBuilding)
	prefer := map[string]string{}
	built := map[string]string{} // machine/service name -> store path
	// Building takes long, so the cluster is not held meanwhile. If it has
	// changed so much that a service has to go elsewhere, that one is built
	// there too.
	for range 5 {
		ms, svcs, err := s.clusterRecords(ctx, rec.ClusterID)
		if err != nil {
			return err
		}
		left, err := s.leftovers(ctx, rec.ClusterID)
		if err != nil {
			return err
		}
		next, err := s.plan(ms, svcs, left, hold{rec.ClusterID, rec.ProjectID}, s.specsOf(rec), prefer)
		if err != nil {
			return err
		}
		for _, v := range mine(next, rec.ProjectID) {
			prefer[v.Name] = v.MachineID
			if built[v.MachineID+"/"+v.Name] != "" {
				continue
			}
			m := ms[slices.IndexFunc(ms, func(m clusterMachine) bool { return m.ID == v.MachineID })]
			lg.Printf("building %s on %s", v.Name, m.Name)
			v.Commit = rec.Commit
			path, err := s.buildService(ctx, v, m, lg)
			if err != nil {
				return fmt.Errorf("%s: %w (nothing was changed)", v.Name, err)
			}
			built[v.MachineID+"/"+v.Name] = path
		}
		again, err := s.switchRollout(ctx, rec, prefer, built, lg)
		if err != nil || !again {
			return err
		}
		lg.Printf("the cluster has changed meanwhile")
	}
	return errors.New("the cluster keeps changing; deploy again when it is quiet (nothing was changed)")
}

func (s *Service) switchRollout(ctx context.Context, rec *record, prefer, built map[string]string, lg *deployLog) (again bool, err error) {
	unlock, err := s.lockCluster(ctx, rec.ClusterID)
	if err != nil {
		return false, err
	}
	defer unlock()
	ms, svcs, err := s.clusterRecords(ctx, rec.ClusterID)
	if err != nil {
		return false, err
	}
	left, err := s.leftovers(ctx, rec.ClusterID)
	if err != nil {
		return false, err
	}
	next, err := s.plan(ms, svcs, left, hold{rec.ClusterID, rec.ProjectID}, s.specsOf(rec), prefer)
	if err != nil {
		return false, err
	}
	for i := range next {
		v := &next[i]
		if v.ProjectID != rec.ProjectID {
			continue
		}
		if v.StorePath = built[v.MachineID+"/"+v.Name]; v.StorePath == "" {
			return true, nil
		}
		v.Commit, v.DeploymentID, v.UpdatedAt = rec.Commit, rec.ID, s.now()
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if was, err := s.closeUnlessSame(ctx, rec.ProjectID, rec.ClusterID, next); err != nil {
		return false, err
	} else if was != "" {
		lg.Printf("the address was open to everyone for %s, which it does not lead to any more: it needs a login again", was)
	}
	s.setState(rec, core.DeployActivating)
	if err := s.switchTo(ctx, ms, svcs, next, lg, func() bool { return s.settle(rec) }); err != nil {
		var se *switchError
		if errors.As(err, &se) {
			if se.restored {
				return false, withOutcome(outcomeReverted, err)
			}
			return false, withOutcome(outcomeUnknown, err)
		}
		return false, err
	}
	for _, v := range next {
		if i := slices.IndexFunc(left, func(l leftover) bool { return l.ID == v.ID }); i < 0 {
			continue
		} else if m := machineByID(ms, left[i].MachineID); m != "" {
			lg.Printf("%s has the data again that it left on %s", v.Name, m)
		} else {
			lg.Printf("%s starts without data: the server that had it is not in the cluster any more. Its backups can be restored from its menu on the page of the cluster", v.Name)
		}
	}
	for _, o := range mine(svcs, rec.ProjectID) {
		if slices.ContainsFunc(next, func(v clusterService) bool { return v.ID == o.ID }) {
			continue
		}
		if _, ok := rec.Services[o.Name]; !ok {
			lg.Printf("%s is not declared any more and was stopped", o.Name)
		}
		if o.Spec.Persistent {
			lg.Printf("the data of %s stays in %s on %s and is not backed up any more. A persistent service named %s gets it back", o.Name, clusterStateDir(o.ID), machineByID(ms, o.MachineID), o.Name)
		}
		s.dropBackup(ctx, ms, o, lg)
	}
	return false, nil
}

// buildService builds what v runs on m, from the saved source of v.Commit.
func (s *Service) buildService(ctx context.Context, v clusterService, m clusterMachine, log io.Writer) (string, error) {
	f, err := os.Open(s.sourcePath(v.ProjectID, v.Commit))
	if err != nil {
		return "", fmt.Errorf("the source of commit %.12s is not kept any more; deploy it again", v.Commit)
	}
	defer f.Close()
	uctx, cancel := context.WithTimeout(ctx, s.tm.upload)
	dir, err := s.rem.upload(uctx, m, v.ProjectID, v.Commit, f, log)
	cancel()
	if err != nil {
		return "", err
	}
	bctx, cancel := context.WithTimeout(ctx, s.tm.build)
	defer cancel()
	path, err := s.rem.clusterBuild(bctx, m, v.ID, v.Commit, dir, v.Spec.Package, log)
	if err != nil {
		return "", fmt.Errorf("the build on %s failed: %w", m.Name, err)
	}
	return path, nil
}

// afterRollout: nothing in it can fail the deployment, which is live.
func (s *Service) afterRollout(rec *record, lg *deployLog) {
	ctx, cancel := context.WithTimeout(s.ctx, s.tm.hook)
	defer cancel()
	ms, svcs, err := s.clusterRecords(ctx, rec.ClusterID)
	if err != nil {
		return
	}
	switch i := entry(svcs, rec.ProjectID); {
	case i >= 0 && s.projectURL(rec.ProjectID, rec.ClusterID) != "":
		who := "behind the login"
		a, _ := s.addressOf(rec.ProjectID, rec.ClusterID)
		if a.Public != "" {
			who = "open to everyone"
		}
		url := s.projectURL(rec.ProjectID, rec.ClusterID)
		lg.Printf("%s answers at %s (%s)", svcs[i].Name, url, who)
		if app, ok := s.App(a.Name); ok && app.Origin == "" && s.domainOf(rec.ClusterID) != "" {
			lg.Printf("it opens as soon as the certificate for it is there")
		}
	case i < 0:
	default:
		lg.Printf("%s has no address of its own: the cluster has no domain, and no preview domain is configured", svcs[i].Name)
	}
	if i := entry(svcs, rec.ProjectID); i >= 0 && len(svcs[i].Spec.Domains) > 0 {
		lg.Printf("%s also answers at %s, for everyone, once the DNS records point to the cluster (see DNS records on its page)", svcs[i].Name, strings.Join(svcs[i].Spec.Domains, ", "))
	}
	for _, m := range ms {
		if names := s.stranded(m, ms, svcs); len(names) > 0 {
			lg.Printf("note: if %s is lost, the other servers have no room for %s", m.Name, strings.Join(names, ", "))
		}
		here := placedOn(m, mine(svcs, rec.ProjectID))
		for _, v := range here {
			s.rem.clusterTidy(ctx, m, v.ID, v.Commit)
			s.scheduleBackup(ctx, v, m, lg)
		}
		if len(here) > 0 {
			s.rem.cleanup(ctx, m, rec.ProjectID, rec.Commit)
		}
	}
	s.pruneSources(ctx, rec.ProjectID)
	// Until another server can go on with it, the new version is on its own.
	s.wakeLook(rec.ClusterID)
}

// Rollback deploys the version before the latest one that went live. It
// returns at once; the deployment ends in state rolled_back or failed. Data is
// not touched: restoring a backup is a separate, user-only action.
func (s *Service) Rollback(ctx context.Context, projectID, clusterID, sessionID string) (core.Deployment, error) {
	c, err := s.clusterNamed(ctx, clusterID)
	if err != nil {
		return core.Deployment{}, err
	}
	if d, err := s.Get(ctx, core.RequestID(ctx, kindRollback)); err == nil {
		return d, nil
	}
	key, done := s.audit(core.AuditEntry{ClusterID: c.ID, ProjectID: projectID, SessionID: sessionID, Action: "rollback", Detail: "rollback project=" + projectID})
	rec, lg, err := s.prepareRollback(ctx, c, projectID, sessionID)
	if err != nil {
		done("rejected: " + err.Error())
		return core.Deployment{}, err
	}
	rec.AuditKey = key
	done("running")
	return s.runDeployment(rec, lg, core.DeployRolledBack, func(context.Context) error { return nil }), nil
}

// lastLive picks from recs the deployments of a project that went live in a
// cluster, newest first, one per commit.
func lastLive(recs []record, projectID, clusterID string) []record {
	var out []record
	for _, r := range recs {
		if r.ProjectID == projectID && r.ClusterID == clusterID && (r.State == core.DeployLive || r.State == core.DeployRolledBack) &&
			!slices.ContainsFunc(out, func(o record) bool { return o.Commit == r.Commit }) {
			out = append(out, r)
		}
	}
	return out
}

func (s *Service) prepareRollback(ctx context.Context, c core.Cluster, projectID, sessionID string) (*record, *deployLog, error) {
	h := hold{c.ID, projectID}
	if err := s.acquire(h, "a rollback"); err != nil {
		return nil, nil, err
	}
	ok := false
	defer func() {
		if !ok {
			s.release(h)
		}
	}()
	recs, err := s.records(ctx)
	if err != nil {
		return nil, nil, err
	}
	live := lastLive(recs, projectID, c.ID)
	switch {
	case len(live) == 0:
		return nil, nil, fmt.Errorf("project %s has no live deployment in the cluster %s: %w", projectID, c.Name, core.ErrNotFound)
	case live[0].State == core.DeployRolledBack:
		return nil, nil, fmt.Errorf("%w: the latest change already was a rollback; deploy a commit instead of rolling back further", core.ErrConflict)
	case len(live) < 2:
		return nil, nil, fmt.Errorf("%w: there is no earlier version in the cluster %s to go back to", core.ErrConflict, c.Name)
	}
	to := live[1]
	if _, err := os.Stat(s.sourcePath(projectID, to.Commit)); err != nil {
		return nil, nil, fmt.Errorf("%w: the source of commit %.12s is not kept any more; deploy it again", core.ErrConflict, to.Commit)
	}
	p, err := s.projects.Get(ctx, projectID)
	if err != nil {
		return nil, nil, fmt.Errorf("project %q: %w", projectID, err)
	}
	if err := s.checkSecrets(c, p, to.Services); err != nil {
		return nil, nil, err
	}
	if err := s.mayDeploy(ctx, c, projectID, sessionID, to.Commit, core.LeaveRollback); err != nil {
		return nil, nil, err
	}
	rec := &record{
		Deployment: core.Deployment{ID: cmp.Or(core.RequestID(ctx, kindRollback), core.NewID()), ProjectID: projectID, ClusterID: c.ID, SessionID: sessionID, StartedBy: startedBy(ctx, sessionID, false),
			Commit: to.Commit, State: core.DeployPending, URL: s.projectURL(projectID, c.ID), StartedAt: s.now(), Rollback: true},
		Kind: kindRollback, Services: to.Services,
	}
	lg, err := s.start(rec)
	if err != nil {
		return nil, nil, err
	}
	lg.Printf("rolling back from commit %.12s to %.12s", live[0].Commit, to.Commit)
	ok = true
	return rec, lg, nil
}

// ---------------------------------------------------------------- sources

// The source of what runs is kept here, because a service has to be built
// again where it moves to, and by then the session that committed it may be
// gone with its repository.

func (s *Service) sourcesDir() string { return filepath.Join(s.dir, "cluster") }

func (s *Service) sourcePath(projectID, commit string) string {
	return filepath.Join(s.sourcesDir(), projectID+"-"+commit+".tar")
}

func (s *Service) hasSource(projectID, commit string) bool {
	_, err := os.Stat(s.sourcePath(projectID, commit))
	return err == nil
}

func (s *Service) saveSource(ctx context.Context, projectID string, src source) error {
	if s.hasSource(projectID, src.commit) {
		return nil
	}
	path := s.sourcePath(projectID, src.commit)
	if err := mkPrivateDir(s.sourcesDir()); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.sourcesDir(), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	ctx, cancel := context.WithTimeout(ctx, s.tm.upload)
	defer cancel()
	tar, wait, err := s.archive(ctx, src)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, tar)
	tar.Close()
	if err := errors.Join(wait(), err, f.Close()); err != nil {
		return fmt.Errorf("saving the source: %w", err)
	}
	return os.Rename(f.Name(), path)
}

// pruneSources keeps what runs, what a rollback would return to and what is
// being deployed, in any cluster: they share the sources.
func (s *Service) pruneSources(ctx context.Context, projectID string) {
	svcs, err := s.clusterServices(ctx, "")
	if err != nil {
		return
	}
	recs, err := s.records(ctx)
	if err != nil {
		return
	}
	keep := map[string]bool{}
	for _, v := range svcs {
		keep[s.sourcePath(v.ProjectID, v.Commit)] = true
	}
	clusters := map[string]bool{}
	for _, r := range recs {
		clusters[r.ClusterID] = true
		if r.ProjectID == projectID && !terminal(r.State) {
			keep[s.sourcePath(projectID, r.Commit)] = true
		}
	}
	for id := range clusters {
		live := lastLive(recs, projectID, id)
		for _, r := range live[:min(2, len(live))] {
			keep[s.sourcePath(projectID, r.Commit)] = true
		}
	}
	files, _ := filepath.Glob(filepath.Join(s.sourcesDir(), projectID+"-*.tar"))
	for _, f := range files {
		if !keep[f] {
			_ = os.Remove(f)
		}
	}
}

// ------------------------------------------------------------------ moves

func (s *Service) checkMove(ctx context.Context, id string, req core.MoveRequest) (v clusterService, from, to clusterMachine, err error) {
	if v, from, err = s.clusterServiceByID(ctx, id); err != nil {
		return
	}
	ms, svcs, err := s.clusterRecords(ctx, v.ClusterID)
	if err != nil {
		return
	}
	_, _, down := s.machineDown(from.ID)
	switch {
	case req.FromBackup && !v.Spec.Persistent:
		err = invalidf("%s has no data, so there is nothing to take from a backup", v.Name)
	case req.FromBackup && !down && !s.lookedAt(from.ID):
		err = s.notLooked(from.Name)
	case req.FromBackup && !down:
		err = fmt.Errorf("%w: %s answers, so %s can move with its current data; to go back to a backup, restore it", core.ErrConflict, from.Name, v.Name)
	case !req.FromBackup && v.Spec.Persistent && down:
		err = fmt.Errorf("%w: the data of %s is on %s, which cannot be reached. Wait for it, or move the service with its latest backup", core.ErrConflict, v.Name, from.Name)
	}
	if err != nil {
		return
	}
	candidates := ms
	if req.MachineID != "" {
		candidates = slices.DeleteFunc(slices.Clone(ms), func(m clusterMachine) bool { return m.ID != req.MachineID })
		if len(candidates) == 0 {
			err = fmt.Errorf("cluster machine %q: %w", req.MachineID, core.ErrNotFound)
			return
		}
		if req.MachineID == from.ID {
			err = invalidf("%s runs on %s already", v.Name, from.Name)
			return
		}
	}
	to, err = s.place(candidates, svcs, v.Name, v.Spec.MemoryMB, from.ID)
	return
}

// notLooked: a galactusd that has just started has not asked the machine yet.
// The page waits and asks again.
func (s *Service) notLooked(name string) error {
	return fmt.Errorf("%w: it does not know yet whether %s answers", core.ErrRestarting, name)
}

func (s *Service) lookedAt(machineID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clusterSeen[machineID].looked
}

func (s *Service) MoveService(ctx context.Context, id string, req core.MoveRequest) error {
	if s.asked(ctx, core.RequestID(ctx, workMove)) != nil {
		return nil
	}
	v, _, to, err := s.checkMove(ctx, id, req)
	if err != nil {
		return err
	}
	req.MachineID = to.ID
	_, err = s.begin(ctx, work{Kind: workMove, ClusterID: v.ClusterID, ProjectID: v.ProjectID, ServiceID: v.ID, Name: v.Name, Move: req})
	return err
}

// moveNow moves a service and returns when that is done.
func (s *Service) moveNow(id string, req core.MoveRequest, why string) error {
	v, _, err := s.clusterServiceByID(s.ctx, id)
	if err != nil {
		return err
	}
	if err := s.acquire(hold{v.ClusterID, v.ProjectID}, "a move of "+v.Name); err != nil {
		return err
	}
	defer s.release(hold{v.ClusterID, v.ProjectID})
	return s.move(id, req, why, nil)
}

// move moves a service. w is set for a move somebody asked for, which goes on
// after a break; one that Galactus wants is planned anew by evacuate.
func (s *Service) move(id string, req core.MoveRequest, why string, w *work) error {
	if w != nil && w.Restarts > 0 {
		// It may have been through already.
		if v, _, err := s.clusterServiceByID(s.ctx, id); err == nil && v.MachineID == req.MachineID {
			return nil
		}
		why += ", taken up after a restart of Galactus"
	}
	if w != nil && req.FromBackup {
		// Whether the old machine is there decides.
		if v, _, err := s.clusterServiceByID(s.ctx, id); err == nil {
			for i := 0; i < 120 && !s.lookedAt(v.MachineID) && s.sleep(s.ctx, time.Second); i++ {
			}
		}
	}
	s.mu.Lock()
	s.clusterBusy[id] = true
	s.mu.Unlock()
	s.publishClusters()
	defer func() {
		s.mu.Lock()
		delete(s.clusterBusy, id)
		s.mu.Unlock()
		s.publishClusters()
	}()
	v, from, to, err := s.checkMove(s.ctx, id, req)
	detail := fmt.Sprintf("%s from %s to %s: %s", v.Name, orDash(from.Name), orDash(to.Name), why)
	if req.FromBackup {
		detail += ", with its latest backup"
	}
	_, done := s.audit(core.AuditEntry{ClusterID: v.ClusterID, ProjectID: v.ProjectID, Action: "move", Detail: detail})
	if err == nil {
		log := &tailBuffer{max: 4000}
		once := func() error { return s.moveTo(withMark(s.ctx, v.ID), v, from, to, req.FromBackup, log) }
		if w == nil {
			err = once()
		} else {
			err = s.persist(s.ctx, func(string) {}, once)
		}
		if err != nil {
			if out := strings.TrimSpace(log.String()); out != "" {
				err = fmt.Errorf("%w\n%s", err, out)
			}
			err = s.maskErr(hold{v.ClusterID, v.ProjectID}, err)
		}
	}
	if s.ctx.Err() != nil {
		return s.ctx.Err()
	}
	if err != nil {
		done("failed: " + err.Error())
		if cur, _, gerr := s.clusterServiceByID(s.ctx, id); gerr == nil && !errors.Is(err, errAnswers) {
			cur.MoveError = err.Error()
			_ = kvPutJSON(s.ctx, s.store, nsClusterServices, id, cur)
		}
		return err
	}
	done("moved")
	return nil
}

var errAnswers = fmt.Errorf("%w: its machine answers again, with the current data", core.ErrConflict)

// answersNow asks a machine that was silent, without waiting for the next look.
func (s *Service) answersNow(ctx context.Context, m clusterMachine, serviceID string) bool {
	ctx, cancel := context.WithTimeout(ctx, s.tm.probe)
	defer cancel()
	_, err := s.rem.backupState(ctx, m, serviceID)
	return err == nil || exitCode(err) >= 0
}

// leftBehind: a snapshot has data that v no longer uses. A machine that was
// lost can come back, or only be cut off, and go on with its backups.
func leftBehind(v clusterService, si snapshotInfo) bool {
	return !v.PlacedAt.IsZero() && si.Time.After(v.PlacedAt) && si.tag("machine") != v.MachineID
}

// SetFailover chooses what becomes of a service with data whose machine is lost.
func (s *Service) SetFailover(ctx context.Context, id string, f core.Failover) error {
	v, _, err := s.clusterServiceByID(ctx, id)
	if err != nil {
		return err
	}
	switch {
	case !v.Spec.Persistent:
		return invalidf("%s has no data, so it starts on another server by itself anyway", v.Name)
	case f.Minutes != 0 && f.LossMinutes != 0:
		return invalidf("either a copy on a second server or the latest backup, not both")
	case f.Minutes != 0 && (f.Minutes < core.MinFailover || f.Minutes > core.MaxFailover):
		return invalidf("between %d and %d minutes, or 0 to wait for you", core.MinFailover, core.MaxFailover)
	case f.LossMinutes < 0 || f.LossMinutes > core.MaxFailoverLoss:
		return invalidf("the copy may be between 1 and %d minutes old", core.MaxFailoverLoss)
	}
	// A deployment or a move writes the same record.
	h := hold{v.ClusterID, v.ProjectID}
	if err := s.acquire(h, "a change of "+v.Name); err != nil {
		return err
	}
	defer s.release(h)
	// And so does a look at the cluster, when servers took it over.
	unlock, err := s.lockClusterSoon(ctx, v.ClusterID)
	if err != nil {
		return err
	}
	defer unlock()
	if v, _, err = s.clusterServiceByID(ctx, id); err != nil {
		return err
	}
	what := "wait for the user"
	switch {
	case f.Minutes > 0:
		what = fmt.Sprintf("start from the latest backup after %d minutes", f.Minutes)
	case f.LossMinutes > 0:
		what = "go on with a copy on a second server, at most " + minutes(f.LossMinutes) + " old"
	}
	_, done := s.audit(core.AuditEntry{ClusterID: v.ClusterID, ProjectID: v.ProjectID, Action: "set failover", Detail: v.Name + ": " + what})
	v.FailoverMinutes, v.FailoverLossMinutes, v.FailoverChosen = f.Minutes, f.LossMinutes, true
	if err := kvPutJSON(ctx, s.store, nsClusterServices, id, v); err != nil {
		done("failed: " + err.Error())
		return err
	}
	done("set")
	s.publishClusters()
	s.wakeLook(v.ClusterID)
	return nil
}

func (s *Service) moveTo(ctx context.Context, v clusterService, from, to clusterMachine, fromBackup bool, log narrator) error {
	var snapshot snapshotInfo
	if fromBackup {
		list, err := s.serviceSnapshots(ctx, v, to)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(list, func(si snapshotInfo) bool { return !leftBehind(v, si) })
		if i < 0 {
			return fmt.Errorf("there is no backup of %s", v.Name)
		}
		snapshot = list[i]
	}
	path, err := s.buildService(ctx, v, to, log)
	if err != nil {
		return err
	}
	unlock, err := s.lockCluster(ctx, v.ClusterID)
	if err != nil {
		return err
	}
	defer unlock()
	ms, svcs, err := s.clusterRecords(ctx, v.ClusterID)
	if err != nil {
		return err
	}
	// Room may have been taken while this was built.
	if to, err = s.place(slices.DeleteFunc(slices.Clone(ms), func(m clusterMachine) bool { return m.ID != to.ID }), svcs, v.Name, v.Spec.MemoryMB, ""); err != nil {
		return err
	}
	// Neither goes another server on with it now, nor does the agent start
	// again what is stopped below.
	if err := s.suspend(ctx, ms, svcs, v.ID); err != nil {
		return err
	}
	if v.Spec.Persistent {
		// A move that broke off may still be writing there.
		sctx, cancel := context.WithTimeout(ctx, s.tm.probe)
		err := s.rem.stop(sctx, to, v.ID, log)
		cancel()
		if err != nil {
			return err
		}
	}
	next := slices.Clone(svcs)
	i := slices.IndexFunc(next, func(o clusterService) bool { return o.ID == v.ID })
	if i < 0 || next[i].StorePath != v.StorePath || next[i].MachineID != v.MachineID {
		return fmt.Errorf("%w: %s has changed meanwhile", core.ErrConflict, v.Name)
	}
	next[i].MachineID, next[i].StorePath, next[i].MoveError, next[i].UpdatedAt = to.ID, path, "", s.now()
	next[i].PlacedAt, next[i].Restored = s.now(), nil
	if fromBackup {
		next[i].Restored = &core.ServiceRestored{MachineID: from.ID, Machine: from.Name, Backup: snapshot.Time, At: s.now()}
	}
	back := func(err error) error {
		s.syncMachines(s.ctx, ms, svcs, nil)
		return fmt.Errorf("%w; it stays on %s", err, from.Name)
	}
	switch {
	case fromBackup:
		if _, _, down := s.machineDown(from.ID); !down {
			return back(errAnswers)
		}
		if err := s.restoreData(ctx, v, to, snapshot.ID, false, nil, log); err != nil {
			return back(err)
		}
		// All this takes a while, and its real data beats any backup.
		if s.answersNow(ctx, from, v.ID) {
			return back(errAnswers)
		}
	case v.Spec.Persistent:
		// Stopped first: what is copied has to be the last word.
		cctx, cancel := context.WithTimeout(ctx, s.tm.backup)
		defer cancel()
		if err := s.rem.clusterStop(cctx, from, v.ID, log); err != nil {
			return back(err)
		}
		if err := s.rem.clusterCopyState(cctx, from, to, v.ID, log); err != nil {
			return back(fmt.Errorf("copying the data of %s: %w", v.Name, err))
		}
	}
	if err := s.switchTo(ctx, ms, svcs, next, log, nil); err != nil {
		return err
	}
	if v.Spec.Persistent {
		s.scheduleBackup(ctx, next[i], to, log)
		if !fromBackup {
			s.dropBackup(ctx, ms, v, log)
		}
	}
	return nil
}

func (s *Service) RemoveService(ctx context.Context, id string) error {
	v, m, err := s.clusterServiceByID(ctx, id)
	if err != nil {
		return err
	}
	if err := s.acquire(hold{v.ClusterID, v.ProjectID}, "the removal of "+v.Name); err != nil {
		return err
	}
	defer s.release(hold{v.ClusterID, v.ProjectID})
	unlock, err := s.lockClusterSoon(ctx, v.ClusterID)
	if err != nil {
		return err
	}
	defer unlock()
	_, done := s.audit(core.AuditEntry{ClusterID: v.ClusterID, ProjectID: v.ProjectID, Action: "remove service", Detail: v.Name + " on " + m.Name})
	ms, svcs, err := s.clusterRecords(ctx, v.ClusterID)
	if err == nil {
		err = s.suspend(ctx, ms, svcs, v.ID)
	}
	if err == nil {
		_, err = s.closeUnlessSame(ctx, v.ProjectID, v.ClusterID, slices.DeleteFunc(svcs, func(o clusterService) bool { return o.ID == id }))
	}
	if err == nil {
		err = s.dropService(ctx, v)
	}
	if err != nil {
		done("failed: " + err.Error())
		return err
	}
	if ms, svcs, err = s.clusterRecords(ctx, v.ClusterID); err != nil {
		return err
	}
	s.syncMachines(ctx, ms, svcs, nil)
	s.dropBackup(ctx, ms, v, io.Discard)
	done("removed")
	s.publishClusters()
	return nil
}

func (s *Service) ServiceLogs(ctx context.Context, id string, lines int, w io.Writer) error {
	v, m, err := s.clusterServiceByID(ctx, id)
	if err != nil {
		return err
	}
	if lines <= 0 || lines > 5000 {
		lines = 200
	}
	r := s.masker(hold{v.ClusterID, v.ProjectID})
	if r == nil {
		return s.rem.clusterLogs(ctx, m, v.ID, lines, w)
	}
	var out bytes.Buffer
	err = s.rem.clusterLogs(ctx, m, v.ID, lines, &out)
	if _, werr := r.WriteString(w, out.String()); err == nil {
		err = werr
	}
	return err
}

// ---------------------------------------------------------------- backups

// serviceBackup describes the data of a service to the backup code. Each has
// a script, a schedule and snapshots of its own.
func serviceBackup(v clusterService, reason string, creds backupCreds) backupSpec {
	return backupSpec{ServiceID: v.ID, ClusterID: v.ClusterID, MachineID: v.MachineID, Commit: v.Commit, Reason: reason, Dir: clusterStateDir(v.ID), Creds: creds}
}

func (s *Service) backupBeforeRollout(ctx context.Context, rec *record, lg *deployLog) error {
	ms, svcs, err := s.clusterRecords(ctx, rec.ClusterID)
	if err != nil {
		return err
	}
	left, err := s.leftovers(ctx, rec.ClusterID)
	if err != nil {
		return err
	}
	all := mine(svcs, rec.ProjectID)
	for _, l := range left {
		// The new version is about to get this data.
		if rec.Services[l.Name].Persistent && l.ProjectID == rec.ProjectID && machineByID(ms, l.MachineID) != "" {
			all = append(all, l.ClusterService)
		}
	}
	for _, v := range all {
		if !v.Spec.Persistent {
			continue
		}
		if rec.SkipBackup {
			lg.Printf("backup of %s skipped on request (skip_backup)", v.Name)
			continue
		}
		if slices.Contains(rec.BackedUp, v.ID) {
			continue
		}
		s.setState(rec, core.DeployBackingUp)
		lg.Printf("backing up %s", v.Name)
		if _, err := s.backupService(ctx, v, ms, "pre-deploy", lg); err != nil {
			return fmt.Errorf("the backup of %s before the deploy failed: %w (nothing was changed)", v.Name, err)
		}
		rec.BackedUp = append(rec.BackedUp, v.ID)
		s.save(rec)
	}
	return nil
}

func (s *Service) backupService(ctx context.Context, v clusterService, ms []clusterMachine, reason string, log io.Writer) (core.BackupSnapshot, error) {
	creds, err := s.backupCreds()
	if err != nil {
		return core.BackupSnapshot{}, err
	}
	if lg, ok := log.(*deployLog); ok {
		lg.addSecrets(creds.secrets())
	}
	i := slices.IndexFunc(ms, func(m clusterMachine) bool { return m.ID == v.MachineID })
	if i < 0 {
		return core.BackupSnapshot{}, fmt.Errorf("the machine of %s is gone", v.Name)
	}
	ctx, cancel := context.WithTimeout(ctx, s.tm.backup)
	defer cancel()
	out := &tailBuffer{max: 4000}
	id, size, err := s.rem.backup(ctx, ms[i], serviceBackup(v, reason, creds), io.MultiWriter(out, log))
	if err != nil {
		if tail := plainFailure(redact(out.String(), creds.secrets())); out.String() != "" {
			err = fmt.Errorf("%w: %s", err, tail)
		}
		if !errors.Is(ctx.Err(), context.Canceled) {
			s.noteBackup(v, time.Time{}, err.Error())
		}
		return core.BackupSnapshot{}, err
	}
	now := s.now()
	s.noteBackup(v, now, "")
	return core.BackupSnapshot{ID: id, Time: now, SizeBytes: size, Commit: v.Commit}, nil
}

func (s *Service) scheduleBackup(ctx context.Context, v clusterService, m clusterMachine, log narrator) {
	if !v.Spec.Persistent {
		return
	}
	if err := s.deliverBackup(ctx, v, m, log); err != nil {
		log.Printf("warning: %s has no scheduled backups: %v", v.Name, err)
	}
}

// dropBackup ends the scheduled backup of a service that has left v's machine.
func (s *Service) dropBackup(ctx context.Context, ms []clusterMachine, v clusterService, log io.Writer) {
	if i := slices.IndexFunc(ms, func(m clusterMachine) bool { return m.ID == v.MachineID }); i >= 0 && v.Spec.Persistent {
		if err := s.rem.removeBackup(ctx, ms[i], v.ID, log); err != nil {
			fmt.Fprintf(log, "warning: the scheduled backup of %s could not be removed: %v\n", v.Name, err)
		}
	}
}

func (s *Service) serviceSnapshots(ctx context.Context, v clusterService, m clusterMachine) ([]snapshotInfo, error) {
	creds, err := s.storedBackups()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.tm.hook)
	defer cancel()
	list, err := s.rem.snapshots(ctx, m, creds, v.ID, v.ClusterID)
	sort.SliceStable(list, func(i, j int) bool { return list[i].Time.After(list[j].Time) })
	return list, err
}

func (s *Service) ServiceSnapshots(ctx context.Context, id string) ([]core.BackupSnapshot, error) {
	v, m, err := s.clusterServiceByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if _, _, down := s.machineDown(m.ID); down {
		// The repository is the same from everywhere.
		ms, err := s.clusterMachines(ctx, v.ClusterID)
		if err != nil {
			return nil, err
		}
		for _, o := range ms {
			if _, _, down := s.machineDown(o.ID); !down {
				m = o
				break
			}
		}
	}
	list, err := s.serviceSnapshots(ctx, v, m)
	if err != nil {
		return nil, err
	}
	out := publicSnapshots(list)
	for i, si := range list {
		out[i].LeftBehind = leftBehind(v, si)
	}
	return out, nil
}

// restoreData puts a snapshot in the place of v's data on m. live says that v
// runs there and has to be stopped and started around it.
func (s *Service) restoreData(ctx context.Context, v clusterService, m clusterMachine, snapshot string, live bool, step func(string), log io.Writer) error {
	creds, err := s.storedBackups()
	if err != nil {
		return err
	}
	unit := ""
	if live {
		unit = clusterUnit(v.ID)
	}
	ctx, cancel := context.WithTimeout(ctx, s.tm.backup)
	defer cancel()
	out := &tailBuffer{max: 4000}
	if err := s.rem.restore(ctx, m, serviceBackup(v, "pre-restore", creds), snapshot, unit, step, out); err != nil {
		said := redact(out.String(), creds.secrets())
		fmt.Fprintln(log, said)
		return &restoreError{fmt.Errorf("restoring the data of %s: %w", v.Name, err), said}
	}
	return nil
}

func (s *Service) RestoreService(ctx context.Context, id, snapshotID string) error {
	asked := core.RequestID(ctx, workRestore)
	if s.asked(ctx, asked) != nil {
		return nil // under way or over: its record says how it went
	}
	v, m, err := s.clusterServiceByID(ctx, id)
	if err != nil {
		return err
	}
	if !v.Spec.Persistent {
		return invalidf("%s has no data to restore", v.Name)
	}
	if !snapshotRE.MatchString(snapshotID) {
		return invalidf("%q is not a snapshot ID", snapshotID)
	}
	list, err := s.serviceSnapshots(ctx, v, m)
	if err != nil {
		return err
	}
	// Only its own snapshots are listed: no other data can end up here.
	list = slices.DeleteFunc(list, func(i snapshotInfo) bool { return !strings.HasPrefix(i.ID, snapshotID) })
	if len(list) != 1 {
		return fmt.Errorf("no single snapshot %q of %s: %w", snapshotID, v.Name, core.ErrNotFound)
	}
	err = s.beginRestore(ctx, v, core.ServiceRestore{Snapshot: list[0].ID, Backup: list[0].Time.UTC(), SizeBytes: list[0].Size, Step: core.RestoreSave}, nil)
	if err == nil && asked != "" {
		s.putWork(&work{ID: asked, Kind: workRestore, ServiceID: v.ID, Ended: s.now()})
	}
	return err
}

// Backup saves the data of all persistent services of a project in a cluster
// and returns the last snapshot.
func (s *Service) Backup(ctx context.Context, projectID, clusterID, sessionID string) (core.BackupSnapshot, error) {
	w := s.asked(ctx, core.RequestID(ctx, workBackup))
	if w == nil {
		c, err := s.clusterNamed(ctx, clusterID)
		if err != nil {
			return core.BackupSnapshot{}, err
		}
		svcs, err := s.clusterServices(ctx, c.ID)
		if err != nil {
			return core.BackupSnapshot{}, err
		}
		if !slices.ContainsFunc(mine(svcs, projectID), func(v clusterService) bool { return v.Spec.Persistent }) {
			return core.BackupSnapshot{}, invalidf("no service of this project in the cluster %s is persistent: there is nothing to back up", c.Name)
		}
		if w, err = s.begin(ctx, work{Kind: workBackup, ClusterID: c.ID, ProjectID: projectID, SessionID: sessionID}); err != nil {
			return core.BackupSnapshot{}, err
		}
	}
	err := s.wait(ctx, w)
	if err != nil {
		return core.BackupSnapshot{}, err
	}
	return w.Last, nil
}

func (s *Service) backupProject(w *work) error {
	ctx := withMark(s.ctx, w.ID)
	ms, svcs, err := s.clusterRecords(ctx, w.ClusterID)
	if err != nil {
		return err
	}
	_, done := s.audit(core.AuditEntry{ClusterID: w.ClusterID, ProjectID: w.ProjectID, SessionID: w.SessionID, Action: "backup", Detail: "backup project=" + w.ProjectID})
	for _, v := range mine(svcs, w.ProjectID) {
		if _, ok := w.Done[v.ID]; ok || !v.Spec.Persistent {
			continue
		}
		var snap core.BackupSnapshot
		err := s.persist(ctx, func(string) {}, func() (err error) {
			snap, err = s.backupService(ctx, v, ms, "manual", io.Discard)
			return err
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			err = fmt.Errorf("%s: %w", v.Name, err)
			done("failed: " + err.Error())
			return err
		}
		if w.Done == nil {
			w.Done = map[string]core.BackupSnapshot{}
		}
		w.Done[v.ID], w.Last = snap, snap
		s.putWork(w)
	}
	done("snapshot " + w.Last.ID)
	return nil
}

func (s *Service) Snapshots(ctx context.Context, projectID, clusterID string) ([]core.BackupSnapshot, error) {
	c, err := s.clusterNamed(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	svcs, err := s.clusterServices(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	out := []core.BackupSnapshot{}
	for _, v := range mine(svcs, projectID) {
		if v.Spec.Persistent {
			l, err := s.ServiceSnapshots(ctx, v.ID)
			if err != nil {
				return nil, err
			}
			out = append(out, l...)
		}
	}
	slices.SortStableFunc(out, func(a, b core.BackupSnapshot) int { return b.Time.Compare(a.Time) })
	return out, nil
}

// BackupStatus is as good as the worst of the project's services.
func (s *Service) BackupStatus(ctx context.Context, projectID, clusterID string) (core.BackupStatus, error) {
	c, err := s.clusterNamed(ctx, clusterID)
	if err != nil {
		return core.BackupStatus{}, err
	}
	st := core.BackupStatus{ProjectID: projectID, ClusterID: c.ID}
	ms, svcs, err := s.clusterRecords(ctx, c.ID)
	if err != nil {
		return st, err
	}
	machines := map[string]clusterMachine{}
	for _, m := range ms {
		machines[m.ID] = m
	}
	_, credErr := s.backupCreds()
	first := true
	for _, v := range mine(svcs, projectID) {
		if !v.Spec.Persistent {
			continue
		}
		if credErr != nil {
			st.LastError = credErr.Error()
			return st, nil
		}
		st.Configured = true
		note := s.lookAtBackup(ctx, v, machines[v.MachineID])
		if first || note.LastSuccess.Before(st.LastSuccess) {
			st.LastSuccess = note.LastSuccess
		}
		first = false
		if note.LastError != "" {
			st.LastError = v.Name + ": " + note.LastError
		}
		if note.Warning != "" {
			st.Warning = v.Name + ": " + note.Warning
		}
	}
	return st, nil
}
