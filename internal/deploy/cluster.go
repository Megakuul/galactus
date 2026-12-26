package deploy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/clusteragent"
	"github.com/megakuul/galactus/internal/core"
)

// Clusters (docs/cluster.md). The records in the store say which service runs
// where; everything on the machines is derived from them.
// A change is made on the machines first, checked, and recorded once it
// works. Whatever is cut off in between is undone by the next look at the
// machines, which makes them run what is recorded.

var _ core.Clusters = (*Service)(nil)

const (
	nsClusters        = "deploy.clusters"
	nsClusterMachines = "deploy.cluster.machines"
	nsClusterServices = "deploy.cluster.services"

	// clusterReserveMB is kept free of services on every machine, for the
	// system, the proxy and builds.
	clusterReserveMB = 768
	clusterPortBase  = 20000
	clusterPortEnd   = clusteragent.Port // not included
	clusterNetPort   = 51871
	// clusterAskPort is where the proxy asks itself which domains it may order
	// certificates for (proxyConfig).
	clusterAskPort = 9180
	// clusterSyncTime bounds one look at a machine.
	clusterSyncTime = 90 * time.Second
	// clusterRetry is the pause before a move that failed is tried again.
	clusterRetry = 10 * time.Minute
)

// clusterNet is the private network of a cluster's machines, the same in each:
// no machine is in two of them (nix/cluster-base.nix opens its firewall for
// the interface, not for these addresses).
var clusterNet = netip.MustParsePrefix("10.87.0.0/24")

type (
	clusterMachine = core.ClusterMachine
	clusterService = core.ClusterService
	leftover       = core.ClusterLeftover
)

// machineSeen is what the last look at a machine showed.
type machineSeen struct {
	ok  time.Time // last answer; the start of galactusd before the first
	err string    // why the last look failed; empty: it did not
	// looked: there was one since the start. trouble is what a machine that
	// answers could not be brought to do.
	looked  bool
	trouble string
	machineReport
	retry map[string]time.Time // service ID -> no automatic move before
}

// narrator is where a change tells what it does.
type narrator interface {
	io.Writer
	Printf(format string, args ...any)
}

func (t *tailBuffer) Printf(format string, args ...any) { fmt.Fprintf(t, format+"\n", args...) }

// clusterMachines returns the machines of a cluster, or of all with "".
func (s *Service) clusterMachines(ctx context.Context, clusterID string) ([]clusterMachine, error) {
	ms, err := kvListJSON[clusterMachine](ctx, s.store, nsClusterMachines)
	ms = slices.DeleteFunc(ms, func(m clusterMachine) bool { return clusterID != "" && m.ClusterID != clusterID })
	slices.SortFunc(ms, func(a, b clusterMachine) int { return strings.Compare(a.Name, b.Name) })
	return ms, err
}

// clusterServices returns the services of a cluster, or of all with "".
func (s *Service) clusterServices(ctx context.Context, clusterID string) ([]clusterService, error) {
	v, err := kvListJSON[clusterService](ctx, s.store, nsClusterServices)
	v = slices.DeleteFunc(v, func(v clusterService) bool { return clusterID != "" && v.ClusterID != clusterID })
	slices.SortFunc(v, func(a, b clusterService) int {
		return cmp.Or(strings.Compare(a.ProjectID, b.ProjectID), strings.Compare(a.Name, b.Name))
	})
	return v, err
}

// defaultFailover lets a service with data go on with a copy, unless somebody
// chose. It reports whether that is new.
func defaultFailover(v *clusterService) bool {
	if !v.Spec.Persistent || v.FailoverChosen || v.FailoverMinutes != 0 || v.FailoverLossMinutes != 0 {
		return false
	}
	v.FailoverLossMinutes = core.DefaultFailoverLoss
	return true
}

// defaultFailovers does that for the services from before there were copies.
func (s *Service) defaultFailovers() error {
	svcs, err := s.clusterServices(s.ctx, "")
	if err != nil {
		return err
	}
	for _, v := range svcs {
		if defaultFailover(&v) {
			if err := kvPutJSON(s.ctx, s.store, nsClusterServices, v.ID, v); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) clusterRecords(ctx context.Context, clusterID string) ([]clusterMachine, []clusterService, error) {
	ms, err := s.clusterMachines(ctx, clusterID)
	if err != nil {
		return nil, nil, err
	}
	svcs, err := s.clusterServices(ctx, clusterID)
	return ms, svcs, err
}

func (s *Service) clusterServiceByID(ctx context.Context, id string) (clusterService, clusterMachine, error) {
	var v clusterService
	var m clusterMachine
	if err := kvGetJSON(ctx, s.store, nsClusterServices, id, &v); err != nil {
		return v, m, fmt.Errorf("cluster service %q: %w", id, err)
	}
	if err := kvGetJSON(ctx, s.store, nsClusterMachines, v.MachineID, &m); err != nil {
		return v, m, fmt.Errorf("the machine of %s: %w", v.Name, err)
	}
	return v, m, nil
}

var errClusterBusy = fmt.Errorf("%w: the cluster is being changed; try again in a minute", core.ErrConflict)

func (s *Service) clusterLock(id string) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.clusterLocks[id]
	if l == nil {
		l = make(chan struct{}, 1)
		s.clusterLocks[id] = l
	}
	return l
}

// lockCluster waits until nothing else changes what runs in the cluster.
func (s *Service) lockCluster(ctx context.Context, id string) (unlock func(), err error) {
	l := s.clusterLock(id)
	select {
	case l <- struct{}{}:
		return func() { <-l }, nil
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errClusterBusy
		}
		return nil, ctx.Err()
	}
}

// lockClusterSoon is for requests somebody waits for.
func (s *Service) lockClusterSoon(ctx context.Context, id string) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return s.lockCluster(ctx, id)
}

func (s *Service) machineDown(id string) (why string, since time.Time, down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.clusterSeen[id]
	return v.err, v.ok, v.err != ""
}

// goneLocked: a machine was silent for so long that evacuate sees to its
// services.
func (s *Service) goneLocked(id string) bool {
	v := s.clusterSeen[id]
	return v.err != "" && s.now().Sub(v.ok) >= s.tm.clusterGone
}

// answersLocked: one of the machines of a cluster does. Otherwise nothing of
// it moves by itself.
func (s *Service) answersLocked(ms []clusterMachine) bool {
	return slices.ContainsFunc(ms, func(m clusterMachine) bool { return s.clusterSeen[m.ID].err == "" })
}

// triedLocked: moving a service off its machine failed since that fell silent.
func (s *Service) triedLocked(v clusterService) bool {
	seen := s.clusterSeen[v.MachineID]
	retry, ok := seen.retry[v.ID]
	return ok && retry.Add(-clusterRetry).After(seen.ok)
}

// ------------------------------------------------------------------- state

func (s *Service) Clusters(ctx context.Context) ([]core.ClusterView, error) {
	cs, err := s.clusterList(ctx)
	if err != nil {
		return nil, err
	}
	ms, svcs, err := s.clusterRecords(ctx, "")
	if err != nil {
		return nil, err
	}
	left, err := s.leftovers(ctx, "")
	if err != nil {
		return nil, err
	}
	backed := map[string]time.Time{}
	for _, v := range svcs {
		var note backupNote
		if v.Spec.Persistent && kvGetJSON(ctx, s.store, nsBackup, noteKey(v), &note) == nil {
			backed[v.ID] = note.LastSuccess
		}
	}
	guards, err := s.guards(ctx, "")
	if err != nil {
		return nil, err
	}
	lost := map[string]*core.IfLost{}
	for _, v := range svcs {
		mates := slices.DeleteFunc(slices.Clone(ms), func(o clusterMachine) bool { return o.ClusterID != v.ClusterID })
		lost[v.ID] = s.ifLost(v, mates, svcs, guards, backed[v.ID])
	}
	out := make([]core.ClusterView, len(cs))
	at := map[string]*core.ClusterView{}
	for i, c := range cs {
		c.DNS = s.dnsState(c.ID)
		out[i] = core.ClusterView{Cluster: c, Machines: []clusterMachine{}, Services: []clusterService{}, Leftovers: []leftover{}, Secrets: []core.ProjectSecret{}}
		at[c.ID] = &out[i]
	}
	for _, l := range left {
		if v := at[l.ClusterID]; v != nil {
			v.Leftovers = append(v.Leftovers, l)
		}
	}
	for i, m := range ms {
		mates := slices.DeleteFunc(slices.Clone(ms), func(o clusterMachine) bool { return o.ClusterID != m.ClusterID })
		ms[i].Stranded = s.stranded(m, mates, svcs)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	failed := ""
	for _, m := range ms {
		if s.updatesBack[m.ID] {
			failed = m.Name
		}
	}
	for _, m := range ms {
		seen, looked := s.clusterSeen[m.ID]
		m.Reachable, m.LastSeen, m.Error = looked && seen.err == "", seen.ok, cmp.Or(seen.err, seen.trouble)
		m.Update, m.UpdateDetail, m.UpdateRetryAt = seen.update, seen.updateDetail, seen.updateRetry
		if m.Update == core.SystemUpdateOff && failed != "" && !s.updatesBack[m.ID] {
			m.UpdateDetail = "waits until the update works on " + failed
		}
		m.Gone = s.goneLocked(m.ID)
		if v := at[m.ClusterID]; v != nil {
			v.Machines = append(v.Machines, m)
		}
	}
	for _, c := range svcs {
		seen := s.clusterSeen[c.MachineID]
		c.Moving, c.IfLost = s.clusterBusy[c.ID], lost[c.ID]
		if r, ok := s.restores[c.ID]; ok && (r.EndedAt.IsZero() || c.UpdatedAt.Before(r.EndedAt)) {
			c.Restore = &r
		}
		switch {
		case seen.err != "":
			c.State = core.ServiceDown
		case seen.units[c.ID].Active == "active":
			c.State = core.ServiceRunning
		case seen.units[c.ID].Active != "":
			c.State = core.ServiceFailing
		}
		if g := guards[c.ID]; g.live() && g.Owner == c.MachineID && seen.err == "" && c.State != core.ServiceRunning {
			if a := s.agents[c.MachineID]; a.err == nil && a.status.Services[c.ID].Stopped {
				c.IfLost = nil // it is that far already
				c.Halted = "its server does not reach enough of the other servers, so one of them may be running it by now. It stopped here, so that it never runs twice on the same data, and starts again when they answer"
			}
		}
		if v := at[c.ClusterID]; v != nil {
			c.LastBackup = backed[c.ID]
			if s.goneLocked(c.MachineID) && c.Spec.Persistent && c.FailoverMinutes > 0 && s.answersLocked(v.Machines) && !s.triedLocked(c) {
				c.FailoverAt = seen.ok.Add(time.Duration(c.FailoverMinutes) * time.Minute)
			}
			c.Waiting = s.goneLocked(c.MachineID) && !s.guardedLocked(guards[c.ID], c) && (c.Spec.Persistent || !s.answersLocked(v.Machines) || s.triedLocked(c))
			if g := guards[c.ID]; c.Waiting && c.FailoverLossMinutes > 0 {
				c.CopyProblem = cmp.Or(s.unarmed[c.ID], "the server died while Galactus was changing something there")
				if g.live() && g.Owner == c.MachineID {
					a := s.agents[g.Standby]
					c.CopyProblem = cmp.Or(a.status.Services[c.ID].Why, "the server that has it does not say why")
					if a.err != nil {
						c.CopyProblem = "the server that has it does not answer either"
					}
				}
			}
			for _, d := range c.Spec.Domains {
				if s.keepsCert(d) {
					c.DomainCertificates = append(c.DomainCertificates, *s.certificateLocked(d))
				}
			}
			v.Services = append(v.Services, c)
		}
	}
	for id, v := range at {
		v.Secrets = s.secretsLocked(id)
	}
	for h, domains := range s.ownDomains {
		if v := at[h.clusterID]; v != nil {
			if i := entry(v.Services, h.projectID); i >= 0 {
				v.Services[i].OwnDomains = slices.Clone(domains)
			}
		}
	}
	for _, a := range s.addresses {
		if v := at[a.ClusterID]; v != nil {
			if i := entry(v.Services, a.ProjectID); i >= 0 {
				v.Services[i].URL = s.urlLocked(a)
				if d := s.domains[a.ClusterID]; d != "" {
					v.Services[i].AddressError = s.certTries[a.Name+"."+d].err
					v.Services[i].Certificate = s.certificateLocked(a.Name + "." + d)
				}
				v.Services[i].Published = a.Public == v.Services[i].Name
			}
		}
	}
	return out, nil
}

func (s *Service) Cluster(ctx context.Context, idOrName string) (core.ClusterView, error) {
	c, err := s.clusterNamed(ctx, idOrName)
	if err != nil {
		return core.ClusterView{}, err
	}
	all, err := s.Clusters(ctx)
	if err != nil {
		return core.ClusterView{}, err
	}
	for _, v := range all {
		if v.ID == c.ID {
			return v, nil
		}
	}
	return core.ClusterView{}, fmt.Errorf("cluster %q: %w", idOrName, core.ErrNotFound)
}

func (s *Service) publishClusters() {
	if v, err := s.Clusters(context.WithoutCancel(s.ctx)); err == nil {
		s.publish(core.TopicClusters, v)
	}
}

// --------------------------------------------------------------- machines

func (s *Service) checkJoin(ctx context.Context, req core.ClusterJoin) error {
	switch {
	case !nameRE.MatchString(req.Name):
		return invalidf("machine name %q: use lowercase letters, digits and dashes", req.Name)
	case !hostRE.MatchString(req.Host):
		return invalidf("host %q is not a host name or IP address", req.Host)
	case req.Port < 0 || req.Port > 65535:
		return invalidf("port %d is out of range", req.Port)
	case req.User != "" && req.User != "root":
		return invalidf("Galactus logs in to cluster machines as root")
	case !idRE.MatchString(req.KeyID):
		return invalidf("choose an SSH key")
	}
	var key core.SSHKey
	if err := kvGetJSON(ctx, s.store, nsKeys, req.KeyID, &key); err != nil {
		return err
	}
	var c core.Cluster
	if err := kvGetJSON(ctx, s.store, nsClusters, req.ClusterID, &c); err != nil {
		return fmt.Errorf("cluster %q: %w", req.ClusterID, err)
	}
	// A machine belongs to one cluster, so its address is looked for in all.
	ms, err := s.clusterMachines(ctx, "")
	if err != nil {
		return err
	}
	for _, m := range ms {
		if m.Host == req.Host || (m.Name == req.Name && m.ClusterID == req.ClusterID) {
			return fmt.Errorf("%w: %s (%s) is in %s already", core.ErrConflict, m.Name, m.Host, s.clusterName(ctx, m.ClusterID))
		}
	}
	return nil
}

func (s *Service) JoinCluster(ctx context.Context, req core.ClusterJoin) (clusterMachine, error) {
	if req.Port == 0 {
		req.Port = 22
	}
	id := core.RequestID(ctx, "machine")
	if old := (clusterMachine{}); id != "" && kvGetJSON(ctx, s.store, nsClusterMachines, id, &old) == nil {
		return old, nil // the answer to the first request got lost
	}
	if err := s.checkJoin(ctx, req); err != nil {
		return clusterMachine{}, err
	}
	m := clusterMachine{ID: cmp.Or(id, core.NewID()), ClusterID: req.ClusterID, Name: req.Name, Host: req.Host, Port: req.Port, KeyID: req.KeyID, CreatedAt: s.now()}
	_, done := s.audit(core.AuditEntry{ClusterID: m.ClusterID, Action: "add machine", Detail: fmt.Sprintf("%s (%s)", m.Name, m.Host)})
	m, err := s.join(ctx, m, req)
	if err != nil {
		done("failed: " + err.Error())
		return clusterMachine{}, err
	}
	done("added")
	return m, nil
}

func (s *Service) join(ctx context.Context, m clusterMachine, req core.ClusterJoin) (clusterMachine, error) {
	pctx, cancel := context.WithTimeout(ctx, s.tm.probe)
	defer cancel()
	var err error
	if m.HostKey, err = s.rem.pin(pctx, m); err != nil {
		return m, invalidf("first contact with %s failed: %v", m.Host, err)
	}
	info, err := s.rem.clusterJoin(pctx, m)
	if err != nil {
		return m, invalidf("%s: %v", m.Name, err)
	}
	m.NetKey, m.System, m.MemoryMB = info.NetKey, info.System, info.MemoryMB-clusterReserveMB
	if m.MemoryMB < defaultServiceMemory {
		return m, invalidf("%s has %d MB of memory; a cluster machine needs more than %d", m.Name, info.MemoryMB, clusterReserveMB+defaultServiceMemory)
	}
	// Two joining at once must not get the same address, nor one machine into
	// two clusters.
	s.joinLock.Lock()
	defer s.joinLock.Unlock()
	unlock, err := s.lockClusterSoon(ctx, m.ClusterID)
	if err != nil {
		return m, err
	}
	defer unlock()
	// Another machine may have joined while this one was looked at.
	if err := s.checkJoin(ctx, req); err != nil {
		return m, err
	}
	all, err := s.clusterMachines(ctx, "")
	if err != nil {
		return m, err
	}
	for _, o := range all {
		if o.NetKey == m.NetKey {
			return m, fmt.Errorf("%w: %s is this machine", core.ErrConflict, o.Name)
		}
	}
	ms, svcs, err := s.clusterRecords(ctx, m.ClusterID)
	if err != nil {
		return m, err
	}
	if m.Address, err = freeAddress(ms); err != nil {
		return m, err
	}
	ms = append(ms, m)
	// The new one has to take its configuration; the others get theirs with
	// the next look if they do not answer now.
	if err := s.syncMachines(ctx, ms, svcs, nil)[m.ID]; err != nil {
		s.forgetMachine(ctx, m)
		return m, fmt.Errorf("%s did not take its configuration: %w", m.Name, err)
	}
	if err := kvPutJSON(ctx, s.store, nsClusterMachines, m.ID, m); err != nil {
		return m, err
	}
	s.publishClusters()
	return m, nil
}

func freeAddress(ms []clusterMachine) (string, error) {
	for a := clusterNet.Addr().Next(); clusterNet.Contains(a.Next()); a = a.Next() {
		if !slices.ContainsFunc(ms, func(m clusterMachine) bool { return m.Address == a.String() }) {
			return a.String(), nil
		}
	}
	return "", invalidf("the cluster has as many machines as its network has addresses")
}

func (s *Service) forgetMachine(ctx context.Context, m clusterMachine) {
	s.rem.disconnect(m)
	s.mu.Lock()
	delete(s.clusterSeen, m.ID)
	delete(s.agents, m.ID)
	s.mu.Unlock()
	_ = s.store.KVDelete(context.WithoutCancel(ctx), nsSilent, m.ID)
	_ = s.store.KVDelete(context.WithoutCancel(ctx), nsClusterMachines, m.ID)
}

// lockMachine locks the cluster of a machine and returns the machine as it is
// then.
func (s *Service) lockMachine(ctx context.Context, id string) (m clusterMachine, unlock func(), err error) {
	if err := kvGetJSON(ctx, s.store, nsClusterMachines, id, &m); err != nil {
		return m, nil, fmt.Errorf("cluster machine %q: %w", id, err)
	}
	if unlock, err = s.lockClusterSoon(ctx, m.ClusterID); err != nil {
		return m, nil, err
	}
	if err := kvGetJSON(ctx, s.store, nsClusterMachines, id, &m); err != nil {
		unlock()
		return m, nil, fmt.Errorf("cluster machine %q: %w", id, err)
	}
	return m, unlock, nil
}

func (s *Service) DrainMachine(ctx context.Context, id string, drain bool) error {
	m, unlock, err := s.lockMachine(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	what := "drain"
	if !drain {
		what = "resume"
	}
	_, done := s.audit(core.AuditEntry{ClusterID: m.ClusterID, Action: what, Detail: m.Name})
	m.Drained = drain
	if err := kvPutJSON(ctx, s.store, nsClusterMachines, m.ID, m); err != nil {
		done("failed: " + err.Error())
		return err
	}
	done("done")
	s.mu.Lock()
	if seen, ok := s.clusterSeen[m.ID]; ok {
		seen.retry = nil
		s.clusterSeen[m.ID] = seen
	}
	s.mu.Unlock()
	s.publishClusters()
	s.background(func() { s.evacuate(m.ClusterID) })
	return nil
}

func (s *Service) RemoveMachine(ctx context.Context, id string) error {
	m, unlock, err := s.lockMachine(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	ms, svcs, err := s.clusterRecords(ctx, m.ClusterID)
	if err != nil {
		return err
	}
	var here []string
	for _, v := range svcs {
		if v.MachineID == id {
			here = append(here, v.Name)
		}
	}
	if len(here) > 0 {
		return fmt.Errorf("%w: %s still runs %s; drain it first, or move them", core.ErrConflict, m.Name, strings.Join(here, ", "))
	}
	if _, _, down := s.machineDown(m.ID); !down {
		guards, err := s.guards(ctx, m.ClusterID)
		if err != nil {
			return err
		}
		var ids []string
		for id, g := range guards {
			if g.Standby == m.ID {
				ids = append(ids, id)
			}
		}
		if err := s.suspend(ctx, ms, svcs, ids...); err != nil {
			return err
		}
	}
	_, done := s.audit(core.AuditEntry{ClusterID: m.ClusterID, Action: "remove machine", Detail: fmt.Sprintf("%s (%s)", m.Name, m.Host)})
	// Best effort: it stops serving, and knows none of the others any more.
	sctx, cancel := context.WithTimeout(ctx, clusterSyncTime)
	_, err = s.rem.clusterSync(sctx, m, clusterSpec(m, []clusterMachine{m}, nil, front{}, s.known(ctx, m.ClusterID)), io.Discard)
	cancel()
	s.forgetMachine(ctx, m)
	if err != nil {
		done("removed; it could not be told: " + err.Error())
	} else {
		done("removed")
	}
	s.syncMachines(ctx, slices.DeleteFunc(ms, func(o clusterMachine) bool { return o.ID == id }), svcs, nil)
	s.publishClusters()
	return nil
}

// ------------------------------------------------------ what a machine gets

// unitWord writes v as one word of a unit file: specifiers and quotes are
// taken literally.
func unitWord(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "\t", `\t`).Replace(v) + `"`
}

func serviceAddr(v clusterService, ms []clusterMachine) string {
	for _, m := range ms {
		if m.ID == v.MachineID {
			return fmt.Sprintf("%s:%d", m.Address, v.Port)
		}
	}
	return ""
}

// serviceUnit is the systemd unit of v on m. all tells it where the other
// services of its project are, so it changes, and the service restarts, when
// one of them moves. secrets: it gets some (syncSpec.Secrets).
func serviceUnit(v clusterService, m clusterMachine, ms []clusterMachine, all []clusterService, secrets bool) string {
	var b strings.Builder
	name := clusterPrefix + v.ID
	fmt.Fprintf(&b, `# Written by Galactus; changes are overwritten.
[Unit]
Description=Galactus: %s of project %s
After=network-online.target galactus-cluster-net.service
Wants=network-online.target galactus-cluster-net.service
StartLimitIntervalSec=0

[Service]
Type=exec
SyslogIdentifier=%s
Environment=%s
Environment=%s
`, v.Name, v.ProjectID, v.Name, unitWord("HOST="+m.Address), unitWord(fmt.Sprintf("PORT=%d", v.Port)))
	for _, k := range sortedKeys(v.Spec.Env) {
		b.WriteString("Environment=" + unitWord(k+"="+v.Spec.Env[k]) + "\n")
	}
	for _, o := range all {
		if addr := serviceAddr(o, ms); o.ProjectID == v.ProjectID && o.ID != v.ID && addr != "" {
			key := "GALACTUS_" + strings.ToUpper(strings.ReplaceAll(o.Name, "-", "_")) + "_ADDR"
			b.WriteString("Environment=" + unitWord(key+"="+addr) + "\n")
		}
	}
	if secrets {
		// These win over the declaration's env.
		b.WriteString("EnvironmentFile=" + secretFile(clusterBase, v.ID) + "\n")
	}
	b.WriteString("ExecStart=" + v.StorePath + "/" + v.Spec.Command[0])
	for _, a := range v.Spec.Command[1:] {
		b.WriteString(" " + strings.ReplaceAll(unitWord(a), "$", "$$"))
	}
	if v.Spec.Persistent {
		b.WriteString("\nStateDirectory=" + name + "\nStateDirectoryMode=0700\nWorkingDirectory=/var/lib/" + name)
	}
	fmt.Fprintf(&b, `
Restart=always
RestartSec=5
MemoryMax=%dM
DynamicUser=yes
User=ga%s
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
CapabilityBoundingSet=
# Its own port and none of the others: one that is free now may be given to
# another project, whose visitors would then come here.
SocketBindDeny=tcp:%d-%d
SocketBindDeny=tcp:%d
SocketBindAllow=tcp:%d
# What is not meant for services: the machine's own keys and credentials.
InaccessiblePaths=-%s -%s

[Install]
WantedBy=multi-user.target
`, v.Spec.MemoryMB, v.ID, clusterPortBase, clusteragent.Port, clusterAskPort, v.Port, clusterBase, remoteBase)
	return b.String()
}

// proxyConfig is the Caddyfile, the same on every machine: each answers for
// every domain and address and passes requests on to where the service runs.
func proxyConfig(ms []clusterMachine, svcs []clusterService, f front) string {
	var known, sites strings.Builder
	for _, v := range svcs {
		addr := serviceAddr(v, ms)
		for _, d := range v.Spec.Domains {
			cert := "{\n\t\ton_demand\n\t}"
			if c, ok := f.own[d]; ok {
				file := clusterProxyCerts + "/" + c.file
				cert = file + " " + file
			} else {
				known.WriteString(" domain=" + d)
			}
			sites.WriteString(f.plain(d, "\timport dns_check\n"))
			// The retries hide a restart: requests wait for the new version.
			fmt.Fprintf(&sites, `
%s {
	tls %s
	import dns_check
	encode zstd gzip
	handle {
		reverse_proxy %s {
			lb_try_duration 20s
			lb_try_interval 250ms
		}
	}
}
`, d, cert, addr)
		}
	}
	allow := ""
	if known.Len() > 0 {
		allow = "\t@known query" + known.String() + "\n\thandle @known {\n\t\trespond 200\n\t}\n"
	}
	check := ""
	if sites.Len() > 0 {
		// The answer to reachOf, also over HTTPS because a proxy in front may
		// redirect to it. The certificate authority's own questions never get
		// this far: they go to the control plane or Caddy itself answers them.
		check = fmt.Sprintf(`
(dns_check) {
	handle %s%s* {
		header Cache-Control no-store
		respond %s 200
	}
}
`, challengePath, checkPrefix, checkMark(svcs[0].ClusterID))
	}
	// Until the control plane has the certificate for a domain (certs.go), a
	// machine fetches its own when somebody asks for the domain: that is one the
	// DNS leads to. The others would only fail and use up the certificate
	// authority's rate limit.
	return `# Written by Galactus; changes are overwritten.
{
	admin unix//run/galactus-cluster-proxy/admin.sock
	on_demand_tls {
		ask http://127.0.0.1:` + strconv.Itoa(clusterAskPort) + `/
	}
	{$GALACTUS_PROXY_GLOBAL}
}

http://127.0.0.1:` + strconv.Itoa(clusterAskPort) + ` {
	bind 127.0.0.1
` + allow + `	handle {
		respond 404
	}
}
` + check + sites.String() + f.sites()
}

// peersConfig is the WireGuard configuration of m, without its private key.
func peersConfig(m clusterMachine, ms []clusterMachine) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Interface]\nListenPort = %d\n", clusterNetPort)
	for _, o := range ms {
		if o.ID == m.ID {
			continue
		}
		host := o.Host
		if a, err := netip.ParseAddr(host); err == nil && a.Is6() {
			host = "[" + host + "]"
		}
		fmt.Fprintf(&b, "\n[Peer]\nPublicKey = %s\nAllowedIPs = %s/32\nEndpoint = %s:%d\nPersistentKeepalive = 25\n", o.NetKey, o.Address, host, clusterNetPort)
	}
	return b.String()
}

// clusterSpec is what m gets besides its units. routed are the services
// requests are passed on to.
func clusterSpec(m clusterMachine, ms []clusterMachine, routed []clusterService, f front, known map[string]int64) syncSpec {
	late := map[string]bool{}
	for _, v := range routed {
		if v.Spec.Persistent && v.FailoverMinutes > 0 {
			late[v.ID] = true
		}
	}
	return syncSpec{
		Units: map[string]string{}, Secrets: map[string]string{},
		Late:  late,
		Net:   fmt.Sprintf("ADDRESS=%s/%d", m.Address, clusterNet.Bits()),
		Peers: peersConfig(m, ms),
		Proxy: proxyConfig(ms, routed, f),
		Certs: f.files(),
		Known: known,
	}
}

func placedOn(m clusterMachine, svcs []clusterService) []clusterService {
	var out []clusterService
	for _, v := range svcs {
		if v.MachineID == m.ID {
			out = append(out, v)
		}
	}
	return out
}

// syncMachines makes every machine run what svcs places on it, all at once,
// and notes which of them answered. The caller holds the cluster lock.
func (s *Service) syncMachines(ctx context.Context, ms []clusterMachine, svcs []clusterService, log io.Writer) map[string]error {
	f := s.frontFor(ms, svcs)
	known := map[string]int64{}
	if len(ms) > 0 {
		known = s.known(ctx, ms[0].ClusterID)
	}
	return s.syncEach(ctx, ms, func(m clusterMachine) syncSpec {
		spec := clusterSpec(m, ms, svcs, f, known)
		for _, v := range placedOn(m, svcs) {
			s.addUnit(&spec, v, m, ms, svcs)
		}
		spec.Final = true
		return spec
	}, log)
}

func (s *Service) syncEach(ctx context.Context, ms []clusterMachine, spec func(clusterMachine) syncSpec, log io.Writer) map[string]error {
	if log == nil {
		log = io.Discard
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	errs := map[string]error{}
	for _, m := range ms {
		sp := spec(m)
		wg.Go(func() {
			sctx, cancel := context.WithTimeout(ctx, clusterSyncTime)
			defer cancel()
			said, err := s.rem.clusterSync(sctx, m, sp, log)
			if ctx.Err() != nil {
				err = ctx.Err()
			} else {
				s.saw(m.ID, said, err)
			}
			mu.Lock()
			errs[m.ID] = err
			mu.Unlock()
		})
	}
	wg.Wait()
	return errs
}

// nsSilent has how long a machine that does not answer has been silent, for
// the next galactusd.
const nsSilent = "deploy.silent"

func (s *Service) saw(id string, said machineReport, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.clusterSeen[id]
	defer func(was machineSeen) {
		if v.err != "" {
			_ = kvPutJSON(s.ctx, s.store, nsSilent, id, s.now().Sub(v.ok))
		} else if was.err != "" || !was.looked {
			_ = s.store.KVDelete(s.ctx, nsSilent, id)
		}
	}(v)
	v.looked, v.trouble = true, ""
	switch {
	case err == nil:
		v.ok, v.err, v.machineReport = s.now(), "", said
	case exitCode(err) >= 0:
		// It answers, but something of its configuration failed. That is no
		// reason to take its services away.
		v.ok, v.err = s.now(), ""
		v.trouble = "it answers, but its network or proxy could not be set up (" + lastLine(err.Error()) + "); on the machine: systemctl status 'galactus-cluster-*'"
	default:
		v.err = lastLine(err.Error())
	}
	s.clusterSeen[id] = v
}

// ---------------------------------------------------------------- placement

// room is what is left on m next to svcs.
func room(m clusterMachine, svcs []clusterService) int {
	free := m.MemoryMB
	for _, v := range svcs {
		if v.MachineID == m.ID {
			free -= v.Spec.MemoryMB
		}
	}
	return free
}

// place chooses the machine for a service that needs need MB: the emptiest
// that takes it, so that load and the damage of a lost machine are spread.
func (s *Service) place(ms []clusterMachine, svcs []clusterService, name string, need int, not string) (clusterMachine, error) {
	var best clusterMachine
	most := -1
	var why []string
	for _, m := range ms {
		free := room(m, svcs)
		_, _, down := s.machineDown(m.ID)
		switch {
		case m.ID == not:
		case m.Drained:
			why = append(why, m.Name+" is drained")
		case down:
			why = append(why, m.Name+" cannot be reached")
		case free < need:
			why = append(why, fmt.Sprintf("%s has %d MB left", m.Name, max(free, 0)))
		case free > most:
			best, most = m, free
		}
	}
	if most < 0 {
		if len(why) == 0 {
			why = []string{"there is no other machine"}
		}
		return best, invalidf("no machine of the cluster can take %s, which reserves %d MB: %s", name, need, strings.Join(why, ", "))
	}
	return best, nil
}

// stranded names the services on m that would find no room on the others if m
// was lost. Those with data come last: they wait for the user (evacuate).
func (s *Service) stranded(m clusterMachine, ms []clusterMachine, svcs []clusterService) []string {
	if len(ms) < 2 {
		return nil
	}
	here := placedOn(m, svcs)
	slices.SortStableFunc(here, func(a, b clusterService) int {
		switch {
		case a.Spec.Persistent == b.Spec.Persistent:
			return 0
		case b.Spec.Persistent:
			return -1
		}
		return 1
	})
	then := slices.Clone(svcs)
	var out []string
	for _, v := range here {
		to, err := s.place(ms, then, v.Name, v.Spec.MemoryMB, m.ID)
		if err != nil {
			out = append(out, v.Name)
			continue
		}
		then[slices.IndexFunc(then, func(o clusterService) bool { return o.ID == v.ID })].MachineID = to.ID
	}
	return out
}

// plan returns the services of a whole cluster with those of one project
// replaced by specs. A service with data that left some behind is the one it
// was. prefer names the machines a plan made earlier chose.
func (s *Service) plan(ms []clusterMachine, svcs []clusterService, left []leftover, h hold, specs map[string]core.ClusterServiceSpec, prefer map[string]string) ([]clusterService, error) {
	var next []clusterService
	old := map[string]clusterService{}
	ports := map[int]bool{}
	for _, v := range svcs {
		ports[v.Port] = true
		if v.ProjectID == h.projectID {
			old[v.Name] = v
			continue
		}
		next = append(next, v)
		for _, d := range v.Spec.Domains {
			for name, spec := range specs {
				if slices.Contains(spec.Domains, d) {
					return nil, invalidf("%s wants the domain %s, which another project's service %s has", name, d, v.Name)
				}
			}
		}
	}
	machine := map[string]clusterMachine{}
	for _, m := range ms {
		machine[m.ID] = m
	}
	back := map[string]bool{}
	for name, spec := range specs {
		had := old[name].Spec.Persistent
		switch i := leftBy(left, h.projectID, name); {
		case spec.Persistent && !had && i >= 0:
			v := left[i].ClusterService
			if ports[v.Port] {
				v.Port = 0
			}
			// Without its machine only the backups are left, which are found
			// by the ID.
			_, here := machine[v.MachineID]
			v.Spec.Persistent, back[name] = here, here
			old[name] = v
		case !spec.Persistent && had:
			// Data belongs to an ID, so it is left behind with that.
			delete(old, name)
		}
	}
	names := sortedKeys(specs)
	for _, name := range names {
		for _, d := range specs[name].Domains {
			if err := s.reservedDomain(d); err != nil {
				return nil, fmt.Errorf("%s: leave it out of \"domains\": %w", name, err)
			}
		}
	}
	// Data cannot choose its place, so it goes first; then the big ones,
	// while there is room for them.
	slices.SortStableFunc(names, func(a, b string) int {
		fixed := func(n string) int {
			if specs[n].Persistent && old[n].ID != "" {
				return 0
			}
			return 1
		}
		return cmp.Or(fixed(a)-fixed(b), specs[b].MemoryMB-specs[a].MemoryMB)
	})
	for _, name := range names {
		spec := specs[name]
		v, exists := old[name]
		if !exists {
			v = clusterService{ID: core.NewID(), ClusterID: h.clusterID, ProjectID: h.projectID, Name: name}
		}
		for p := clusterPortBase; p < clusterPortEnd && v.Port == 0; p++ {
			if !ports[p] {
				v.Port = p
			}
		}
		if v.Port == 0 {
			return nil, invalidf("the cluster has no free port left")
		}
		ports[v.Port] = true
		hadData := exists && v.Spec.Persistent
		v.Spec, v.MoveError, v.Restored = spec, "", nil
		defaultFailover(&v)
		want := cmp.Or(prefer[name], v.MachineID)
		m, ok := machine[want]
		_, _, down := s.machineDown(want)
		fits := ok && !down && room(m, next) >= spec.MemoryMB
		switch {
		case back[name] && down:
			return nil, fmt.Errorf("%w: %s has data from before on %s, which cannot be reached. Deploy again when it answers. If it is gone for good, the user removes it from the cluster; %s then starts empty, and its backups can be restored", core.ErrConflict, name, m.Name, name)
		case back[name] && !fits:
			return nil, invalidf("%s has data from before on %s, where %d MB are left for the %d it reserves: other services have to leave %s first, or the user deletes that data on the page of the cluster", name, m.Name, max(room(m, next), 0), spec.MemoryMB, m.Name)
		case hadData && spec.Persistent && !fits:
			if down {
				return nil, fmt.Errorf("%w: %s has its data on %s, which cannot be reached", core.ErrConflict, name, m.Name)
			}
			return nil, invalidf("%s has its data on %s, where %d MB are left for the %d it reserves; move it first", name, m.Name, max(room(m, next), 0), spec.MemoryMB)
		case fits && (!m.Drained || hadData):
		default:
			var err error
			if m, err = s.place(ms, next, name, spec.MemoryMB, ""); err != nil {
				return nil, err
			}
		}
		if v.MachineID != m.ID {
			v.MachineID, v.PlacedAt = m.ID, s.now()
		}
		next = append(next, v)
	}
	return next, nil
}

// --------------------------------------------------------------- switching

func sameRun(a, b clusterService) bool {
	return a.MachineID == b.MachineID && a.StorePath == b.StorePath && reflect.DeepEqual(a.Spec, b.Spec)
}

// switchError: a change failed; restored says whether going back worked.
type switchError struct {
	err      error
	restored bool
}

func (e *switchError) Error() string {
	if e.restored {
		return e.err.Error() + "; what ran before runs again"
	}
	return e.err.Error() + "; not every machine could be put back yet, which is tried again every " + defaultTimings().clusterTick.String()
}
func (e *switchError) Unwrap() error { return e.err }

// switchTo takes the cluster from old to next. New versions are started and
// checked while requests still go to where they went before; only then are
// they recorded and routed to, and what is not needed any more is stopped.
// The caller holds the cluster lock. ctx only ends the health check early: the
// machines' updates are quick, and two of one machine must not overlap. settle,
// if set, is asked before the change is made final and says no when it was
// canceled.
func (s *Service) switchTo(ctx context.Context, ms []clusterMachine, old, next []clusterService, log narrator, settle func() bool) error {
	before := map[string]clusterService{}
	for _, v := range old {
		before[v.ID] = v
	}
	var fresh []clusterService
	touched := map[string]bool{}
	after := map[string]string{}
	for _, v := range next {
		after[v.ID] = v.MachineID
		if o, ok := before[v.ID]; !ok || !sameRun(o, v) {
			fresh = append(fresh, v)
			touched[v.MachineID] = true
		}
	}
	// Nobody takes them over while they change.
	var change []string
	for _, v := range fresh {
		change = append(change, v.ID)
	}
	for _, o := range old {
		if _, ok := after[o.ID]; !ok {
			change = append(change, o.ID)
		}
	}
	if err := s.suspend(ctx, ms, old, change...); err != nil {
		return fmt.Errorf("%w (nothing was changed)", err)
	}
	first := slices.DeleteFunc(slices.Clone(ms), func(m clusterMachine) bool { return !touched[m.ID] })
	f := s.frontFor(ms, old)
	known := map[string]int64{}
	if len(ms) > 0 {
		known = s.known(ctx, ms[0].ClusterID)
	}
	errs := s.syncEach(s.ctx, first, func(m clusterMachine) syncSpec {
		spec := clusterSpec(m, ms, old, f, known)
		for _, v := range placedOn(m, next) {
			s.addUnit(&spec, v, m, ms, next)
		}
		for _, o := range placedOn(m, old) {
			// Still in use until the change is through. Not with data: two
			// processes would write to two copies of it.
			if after[o.ID] != m.ID && !o.Spec.Persistent {
				s.addUnit(&spec, o, m, ms, old)
			}
		}
		return spec
	}, log)
	err := func() error {
		for _, m := range first {
			if err := errs[m.ID]; err != nil {
				return fmt.Errorf("%s: %w", m.Name, err)
			}
		}
		return s.checkHealth(ctx, ms, fresh, log)
	}()
	if s.ctx.Err() != nil {
		return s.ctx.Err()
	}
	if settle != nil && !settle() {
		err = errCanceled
	}
	if err != nil {
		log.Printf("%v", err)
		log.Printf("going back to what ran before")
		restored := true
		for id, rerr := range s.syncMachines(s.ctx, ms, old, log) {
			if rerr != nil && touched[id] {
				restored = false
			}
		}
		return &switchError{err, restored}
	}
	kctx := context.WithoutCancel(ctx)
	for _, v := range fresh {
		if err := kvPutJSON(kctx, s.store, nsClusterServices, v.ID, v); err != nil {
			return err
		}
		if _, ok := before[v.ID]; !ok {
			_ = s.store.KVDelete(kctx, nsLeftovers, v.ID)
		}
	}
	for _, o := range old {
		if _, ok := after[o.ID]; !ok {
			if err := s.dropService(kctx, o); err != nil {
				return err
			}
		}
	}
	errs = s.syncMachines(s.ctx, ms, next, log)
	for _, m := range ms {
		if err := errs[m.ID]; err != nil {
			log.Printf("%s is not up to date and will be when it answers: %v", m.Name, err)
		}
	}
	return nil
}

func (s *Service) checkHealth(ctx context.Context, ms []clusterMachine, svcs []clusterService, log narrator) error {
	for _, v := range svcs {
		i := slices.IndexFunc(ms, func(m clusterMachine) bool { return m.ID == v.MachineID })
		if i < 0 {
			return fmt.Errorf("the machine of %s is gone", v.Name)
		}
		p := healthProbe{ServiceID: v.ID, Strict: v.Spec.HealthPath != "", Seconds: v.Spec.HealthSeconds}
		if v.Spec.HealthPath != "" || v.Spec.Public || len(v.Spec.Domains) > 0 {
			p.URL = "http://" + serviceAddr(v, ms) + cmp.Or(v.Spec.HealthPath, "/")
		}
		if err := s.rem.clusterHealth(ctx, ms[i], p, log); err != nil {
			return fmt.Errorf("%s does not work on %s: %w", v.Name, ms[i].Name, err)
		}
		log.Printf("%s works on %s", v.Name, ms[i].Name)
	}
	return nil
}

// ------------------------------------------------------------ the lookout

// background runs f unless the service is closed, which it reports.
func (s *Service) background(f func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return false
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		f()
	}()
	return true
}

// startCluster looks at the machines from now on, again and again.
func (s *Service) startCluster() {
	if s.tm.clusterTick <= 0 {
		return
	}
	if ms, err := s.clusterMachines(s.ctx, ""); err == nil {
		s.mu.Lock()
		for _, m := range ms {
			// A restart does not start the clock again, but the time nobody
			// looked does not count as silence.
			var silent time.Duration
			_ = kvGetJSON(s.ctx, s.store, nsSilent, m.ID, &silent)
			s.clusterSeen[m.ID] = machineSeen{ok: s.now().Add(-silent)}
		}
		s.mu.Unlock()
	}
	s.background(func() {
		last := ""
		for {
			s.look()
			s.setUpUpdates()
			if v, err := s.Clusters(s.ctx); err == nil {
				for _, c := range v {
					for i := range c.Machines {
						c.Machines[i].LastSeen = time.Time{}
					}
				}
				if b, _ := json.Marshal(v); string(b) != last {
					last = string(b)
					s.publishClusters()
				}
			}
			if !s.sleep(s.ctx, s.tm.clusterTick) {
				return
			}
		}
	})
}

// look sees to every cluster, all at once: one with silent machines takes
// longer and must not hold up the others.
func (s *Service) look() {
	cs, err := s.clusterList(s.ctx)
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	for _, c := range cs {
		wg.Go(func() { s.lookAt(c.ID) })
	}
	wg.Wait()
}

// lookAt makes every machine of a cluster run what is recorded, and sees to
// services whose machine is gone or drained.
func (s *Service) lookAt(clusterID string) {
	l := s.clusterLock(clusterID)
	select {
	case l <- struct{}{}:
	default:
		return // being changed: whoever does it looks at the machines too
	}
	ms, svcs, err := s.clusterRecords(s.ctx, clusterID)
	if err == nil && len(ms) > 0 {
		// What the servers did by themselves comes first: they are made to run
		// what is recorded.
		s.hear(s.ctx, ms)
		svcs, err = s.adopt(s.ctx, clusterID, ms, svcs)
	}
	if err == nil && len(ms) > 0 {
		errs := s.syncMachines(s.ctx, ms, svcs, nil)
		s.arm(s.ctx, clusterID, ms, slices.DeleteFunc(slices.Clone(ms), func(m clusterMachine) bool { return errs[m.ID] != nil && exitCode(errs[m.ID]) < 0 }), svcs)
	}
	<-l
	if err == nil && len(ms) > 0 && s.ctx.Err() == nil {
		s.background(func() { s.evacuate(clusterID) })
	}
}

// evacuate moves services off machines of a cluster that are drained or have
// been silent for too long, one after the other.
func (s *Service) evacuate(clusterID string) {
	s.mu.Lock()
	if s.evacuating[clusterID] {
		s.mu.Unlock()
		return
	}
	s.evacuating[clusterID] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.evacuating, clusterID)
		s.mu.Unlock()
	}()
	ms, svcs, err := s.clusterRecords(s.ctx, clusterID)
	if err != nil {
		return
	}
	alive := slices.ContainsFunc(ms, func(m clusterMachine) bool { _, _, down := s.machineDown(m.ID); return !down })
	if !alive {
		return // more likely this server is cut off than all of them
	}
	for _, m := range ms {
		_, since, down := s.machineDown(m.ID)
		gone := down && s.now().Sub(since) >= s.tm.clusterGone
		if !gone && !(m.Drained && !down) {
			continue
		}
		for _, v := range placedOn(m, svcs) {
			// Data stays with a machine that is gone: starting without it, or
			// with an old backup, is for the owner to decide, now or before.
			var req core.MoveRequest
			if gone && v.Spec.Persistent {
				if v.FailoverMinutes == 0 || s.now().Sub(since) < time.Duration(v.FailoverMinutes)*time.Minute {
					continue
				}
				req.FromBackup = true
			}
			if gone && s.guarded(v) && s.now().Sub(since) < s.tm.clusterGone+s.tm.takeover {
				continue // another server does it, which is recorded with a look
			}
			s.mu.Lock()
			wait := s.now().Before(s.clusterSeen[m.ID].retry[v.ID])
			s.mu.Unlock()
			if wait || s.ctx.Err() != nil {
				continue
			}
			why := m.Name + " is drained"
			if gone {
				why = m.Name + " has not answered since " + since.Format(time.RFC3339)
			}
			err := s.moveNow(v.ID, req, why)
			if err != nil && !errors.Is(err, core.ErrConflict) {
				s.mu.Lock()
				seen := s.clusterSeen[m.ID]
				seen.retry = maps.Clone(seen.retry)
				if seen.retry == nil {
					seen.retry = map[string]time.Time{}
				}
				seen.retry[v.ID] = s.now().Add(clusterRetry)
				s.clusterSeen[m.ID] = seen
				s.mu.Unlock()
			}
		}
	}
}
